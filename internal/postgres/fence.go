package postgres

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	fencePrefix    = "postgres.fenced."
	fenceStopWait  = 60
	controlShutOff = 1
)

var ErrFenced = errors.New("the instance is fenced: another server took over as primary")

type PgFence struct {
	At     time.Time `json:"at"`
	Reason string    `json:"reason" doc:"Who fenced it and why"`
	LSN    string    `json:"lsn,omitempty" doc:"Shutdown checkpoint of the clean stop; a standby that replayed past it lost nothing"`
	Clean  bool      `json:"clean" doc:"The server stopped cleanly, so the LSN is final"`
}

func fenceKey(id string) string { return fencePrefix + id }

func unfencedKey(id string) string { return "postgres.unfenced." + id }

func (s *Service) unfencedAt(ctx context.Context, id string) *time.Time {
	raw, err := s.deps.Store.Q.GetSetting(ctx, unfencedKey(id))
	if err != nil {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil
	}
	return &t
}

func (s *Service) fenced(ctx context.Context, id string) (*PgFence, error) {
	var f PgFence
	found, err := store.LoadJSON(ctx, s.deps.Store.Q, fenceKey(id), &f)
	if err != nil || !found {
		return nil, err
	}
	return &f, nil
}

func (s *Service) startable(ctx context.Context, id string) error {
	f, err := s.fenced(ctx, id)
	if err != nil {
		return err
	}
	if f != nil {
		return ErrFenced
	}
	return nil
}

func (s *Service) stopIfFenced(ctx context.Context, cli *client.Client, r db.PgInstance) error {
	bg := context.WithoutCancel(ctx)
	f, err := s.fenced(bg, r.ID)
	if err != nil || f == nil {
		return err
	}
	s.markStopped(bg, r.ID, true)
	timeout := fenceStopWait
	if _, err := cli.ContainerStop(bg, ContainerName(r.Name), client.ContainerStopOptions{Timeout: &timeout}); err != nil && !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("%w; stopping it again failed: %w", ErrFenced, err)
	}
	return ErrFenced
}

func (s *Service) saveFence(ctx context.Context, id string, f PgFence) error {
	return store.SaveJSON(context.WithoutCancel(ctx), s.deps.Store.Q, fenceKey(id), f)
}

func (s *Service) Fence(ctx context.Context, id, reason string) (*PgFence, error) {
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := s.writable(ctx, id); err != nil {
		return nil, err
	}
	f, err := s.fenced(ctx, id)
	if err != nil {
		return nil, err
	}
	if f == nil {
		f = &PgFence{At: s.now().UTC(), Reason: reason}
		if err := s.saveFence(ctx, id, *f); err != nil {
			return nil, err
		}
	}
	store.LogErr("forget unfenced mark", s.deps.Store.Q.DeleteSetting(ctx, unfencedKey(id)))
	s.markStopped(ctx, id, true)
	defer s.changed("updatePgInstance", r.Name)
	cli, err := s.client(ctx, r)
	if err != nil {
		return f, err
	}
	timeout := fenceStopWait
	if _, err := cli.ContainerStop(ctx, ContainerName(r.Name), client.ContainerStopOptions{Timeout: &timeout}); err != nil && !cerrdefs.IsNotFound(err) {
		return f, fmt.Errorf("stop: %w", err)
	}
	dataPath, err := volumePath(ctx, cli, ContainerName(r.Name))
	if err != nil {
		slog.Warn("fenced PostgreSQL without a known stop point", "instance", r.Name, "err", err)
		return f, nil
	}
	state, lsn, err := readControl(dataPath, filepath.Join(pgdataRel(int(r.Major)), "global", "pg_control"))
	if err != nil {
		slog.Warn("fenced PostgreSQL without a known stop point", "instance", r.Name, "err", err)
		return f, nil
	}
	f.Clean = state == controlShutOff
	f.LSN = ""
	if f.Clean {
		f.LSN = lsn
	}
	return f, s.saveFence(ctx, id, *f)
}

func (s *Service) Unfence(ctx context.Context, id string) error {
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return err
	}
	f, err := s.fenced(ctx, id)
	if err != nil || f == nil {
		return err
	}
	if err := s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: unfencedKey(id), Value: s.now().UTC().Format(time.RFC3339Nano), UpdatedAt: store.Now()}); err != nil {
		return err
	}
	if err := s.deps.Store.Q.DeleteSetting(ctx, fenceKey(id)); err != nil {
		return err
	}
	s.changed("updatePgInstance", r.Name)
	return nil
}

func readControl(volume, name string) (uint32, string, error) {
	head, err := readVolumeFile(volume, name, 40)
	if err != nil {
		return 0, "", err
	}
	if len(head) < 40 {
		return 0, "", io.ErrUnexpectedEOF
	}
	state := binary.LittleEndian.Uint32(head[16:20])
	lsn := binary.LittleEndian.Uint64(head[32:40])
	return state, fmt.Sprintf("%X/%X", lsn>>32, lsn&0xffffffff), nil
}
