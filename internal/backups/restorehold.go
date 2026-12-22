package backups

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var ErrRestoreHeld = errors.New("scheduled backups are paused since the panel was restored from a backup; resume them on the Backups page")

const (
	restoreHoldSetting = "backups.restore_hold"
	restoreHoldAlert   = 24 * time.Hour
)

type RestoreHold struct {
	At       time.Time         `json:"at" doc:"When the panel was restored"`
	SetID    string            `json:"set_id"`
	Set      string            `json:"set"`
	Snapshot string            `json:"snapshot"`
	Taken    time.Time         `json:"taken" doc:"When the snapshot was taken"`
	Actor    string            `json:"actor,omitempty"`
	Items    []RestoreHoldItem `json:"items" doc:"Other items of the snapshot, restored on their own from the set"`
}

type RestoreHoldItem struct {
	Key   string `json:"key"`
	Kind  string `json:"kind"`
	Label string `json:"label"`
}

func holdItems(items []BackupItem) []RestoreHoldItem {
	out := []RestoreHoldItem{}
	for _, it := range items {
		if it.Kind != SourcePanel {
			out = append(out, RestoreHoldItem{Key: it.Key, Kind: it.Kind, Label: it.Label})
		}
	}
	return out
}

func setRestoreHold(ctx context.Context, q *db.Queries, h RestoreHold) error {
	raw, err := json.Marshal(h)
	if err != nil {
		return err
	}
	return q.SetSetting(ctx, db.SetSettingParams{Key: restoreHoldSetting, Value: string(raw), UpdatedAt: store.Now()})
}

func (s *Service) RestoreHold(ctx context.Context) *RestoreHold {
	raw, err := s.deps.Store.Q.GetSetting(ctx, restoreHoldSetting)
	if errors.Is(err, sql.ErrNoRows) || err == nil && raw == "" {
		return nil
	}
	h := &RestoreHold{}
	if err != nil {
		slog.Error("read the restore hold", "err", err)
		h.At = s.now().UTC()
		return h
	}
	if err := json.Unmarshal([]byte(raw), h); err != nil {
		slog.Error("read the restore hold", "err", err)
		return &RestoreHold{}
	}
	return h
}

func (s *Service) ResumeSchedules(ctx context.Context) (*RestoreHold, error) {
	h := s.RestoreHold(ctx)
	if h == nil {
		return nil, nil
	}
	if err := s.deps.Store.Q.DeleteSetting(ctx, restoreHoldSetting); err != nil {
		return nil, err
	}
	s.poke()
	return h, nil
}
