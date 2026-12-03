package containers

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/store"
)

const pendingTagsKey = "containers.pending_tags"

type pendingTag struct {
	Runtime  string    `json:"runtime"`
	Image    string    `json:"image"`
	Previous string    `json:"previous,omitempty"`
	At       time.Time `json:"at"`
}

func (s *Service) currentImage(ctx context.Context, h handle, image string) (string, error) {
	cur, err := h.cli.ImageInspect(ctx, image)
	switch {
	case err == nil:
		return cur.ID, nil
	case cerrdefs.IsNotFound(err):
		return "", nil
	}
	return "", runtimeErr(err)
}

func (s *Service) markTag(ctx context.Context, h handle, image string) (string, func(), error) {
	previous, err := s.currentImage(ctx, h, image)
	if err != nil {
		return "", nil, err
	}
	key, at := checkKey(h.rt.Name(), image), s.now()
	err = s.editTags(ctx, func(m map[string]pendingTag) {
		m[key] = pendingTag{Runtime: h.rt.Name(), Image: image, Previous: previous, At: at}
	})
	if err != nil {
		return "", nil, err
	}
	return previous, func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupLimit)
		defer cancel()
		err := s.editTags(cctx, func(m map[string]pendingTag) {
			if m[key].At.Equal(at) {
				delete(m, key)
			}
		})
		if err != nil {
			slog.Warn("clear a pending image tag", "image", image, "err", err)
		}
	}, nil
}

func (s *Service) editTags(ctx context.Context, edit func(map[string]pendingTag)) error {
	if s.deps.Store == nil {
		return nil
	}
	s.tagMu.Lock()
	defer s.tagMu.Unlock()
	m := map[string]pendingTag{}
	if _, err := store.LoadJSON(ctx, s.deps.Store.Q, pendingTagsKey, &m); err != nil {
		return err
	}
	edit(m)
	return store.SaveJSON(ctx, s.deps.Store.Q, pendingTagsKey, m)
}

func (s *Service) recoverTags(ctx context.Context, hs []handle, started time.Time) int {
	if s.deps.Store == nil {
		return 0
	}
	m := map[string]pendingTag{}
	if _, err := store.LoadJSON(ctx, s.deps.Store.Q, pendingTagsKey, &m); err != nil {
		slog.Warn("read pending image tags", "err", err)
		return 1
	}
	if len(m) == 0 {
		return 0
	}
	busy, err := s.swapRuntimes(ctx)
	if err != nil {
		slog.Warn("read interrupted container swaps", "err", err)
		return 1
	}
	left := 0
	for key, p := range m {
		if !p.At.Before(started) {
			continue
		}
		h, ok := handleByName(hs, p.Runtime)
		if !ok || busy[p.Runtime] {
			left++
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, s.limit())
		err := s.putBack(rctx, h, p)
		cancel()
		if err == nil {
			err = s.editTags(ctx, func(m map[string]pendingTag) {
				if m[key].At.Equal(p.At) {
					delete(m, key)
				}
			})
		}
		if err != nil && !errors.Is(err, errHeld) {
			slog.Warn("restore an image tag left by an interrupted update", "image", p.Image, "err", err)
			left++
		}
	}
	return left
}

func (s *Service) putBack(ctx context.Context, h handle, p pendingTag) error {
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	if s.held[checkKey(p.Runtime, p.Image)] > 0 {
		return errHeld
	}
	cur, err := s.currentImage(ctx, h, p.Image)
	if err != nil || cur == p.Previous {
		return err
	}
	if used, err := imageInUse(ctx, h, cur); err != nil || used {
		return err
	}
	if p.Previous != "" {
		_, err = h.cli.ImageTag(ctx, client.ImageTagOptions{Source: p.Previous, Target: p.Image})
		if cerrdefs.IsNotFound(err) {
			slog.Warn("the previous image of an interrupted update is gone; the tag stays", "image", p.Image, "previous", shortID(p.Previous))
			return nil
		}
	} else {
		_, err = h.cli.ImageRemove(ctx, p.Image, client.ImageRemoveOptions{})
	}
	if err == nil {
		slog.Info("restored an image tag left by an interrupted update", "image", p.Image)
	}
	return err
}

func (s *Service) swapRuntimes(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	rows, err := s.deps.Store.Q.ListContainerSwaps(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.Runtime] = true
	}
	return out, nil
}

func imageInUse(ctx context.Context, h handle, id string) (bool, error) {
	res, err := h.cli.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(res.Items, func(c container.Summary) bool { return c.ImageID == id }), nil
}
