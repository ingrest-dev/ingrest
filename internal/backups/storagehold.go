package backups

import (
	"context"
	"errors"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
)

var ErrStorageBusy = errors.New("the storage is used by another backup operation; try again when it ends")

const (
	interactiveWait = 5 * time.Second
	usedEvery       = time.Hour
)

type heldKey struct{}

func heldIn(ctx context.Context, id string) bool {
	m, _ := ctx.Value(heldKey{}).(map[string]bool)
	return m[id]
}

func withHeld(ctx context.Context, id string) context.Context {
	m, _ := ctx.Value(heldKey{}).(map[string]bool)
	next := maps.Clone(m)
	if next == nil {
		next = map[string]bool{}
	}
	next[id] = true
	return context.WithValue(ctx, heldKey{}, next)
}

func serialStorage(v storageView) bool {
	if v.kind != KindRclone {
		return false
	}
	p, ok := providerByID(v.cfg.Provider)
	return ok && p.serial
}

func (s *Service) storageSem(id string) chan struct{} {
	ch, _ := s.sems.LoadOrStore(id, make(chan struct{}, 1))
	return ch.(chan struct{})
}

func (s *Service) hold(ctx context.Context, v storageView, wait time.Duration, log Logger) (context.Context, func(), error) {
	if v.id == "" || heldIn(ctx, v.id) {
		return ctx, func() {}, nil
	}
	used := func() { s.markUsed(ctx, v) }
	if !serialStorage(v) {
		return withHeld(ctx, v.id), used, nil
	}
	sem := s.storageSem(v.id)
	select {
	case sem <- struct{}{}:
	default:
		if log != nil {
			log.Logf("Waiting for storage %s: another operation is using it", v.name)
		}
		var timeout <-chan time.Time
		if wait > 0 {
			t := time.NewTimer(wait)
			defer t.Stop()
			timeout = t.C
		}
		select {
		case sem <- struct{}{}:
		case <-timeout:
			return ctx, func() {}, ErrStorageBusy
		case <-ctx.Done():
			return ctx, func() {}, ctx.Err()
		}
	}
	return withHeld(ctx, v.id), func() { <-sem; used() }, nil
}

func (s *Service) holdAll(ctx context.Context, views []storageView, wait time.Duration, log Logger) (context.Context, func(), error) {
	views = slices.SortedFunc(slices.Values(views), func(a, b storageView) int { return strings.Compare(a.id, b.id) })
	var releases []func()
	release := func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
	for _, v := range views {
		next, rel, err := s.hold(ctx, v, wait, log)
		if err != nil {
			release()
			return ctx, func() {}, err
		}
		ctx = next
		releases = append(releases, rel)
	}
	return ctx, release, nil
}

func (s *Service) holdIDs(ctx context.Context, ids []string, wait time.Duration, log Logger) (context.Context, func(), error) {
	var views []storageView
	for _, id := range ids {
		_, v, err := s.loadStorage(ctx, id)
		if err != nil {
			continue
		}
		views = append(views, v)
	}
	return s.holdAll(ctx, views, wait, log)
}

func (s *Service) markUsed(ctx context.Context, v storageView) {
	if v.kind != KindRclone || strings.HasPrefix(v.id, probePrefix) {
		return
	}
	now := s.now().UTC()
	if last, ok := s.usedAt.Load(v.id); ok && now.Sub(last.(time.Time)) < usedEvery {
		return
	}
	s.usedAt.Store(v.id, now)
	store.LogErr("record the storage use", s.updateStatus(context.WithoutCancel(ctx), v.id, func(st *storageStatus) { st.UsedAt = &now }))
}

func softCancel(cmd *exec.Cmd) {
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
}
