package backups

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type Health struct {
	ID          string
	Name        string
	Notify      bool
	Scheduled   bool
	CreatedAt   time.Time
	LastSuccess *time.Time
	LastStored  *time.Time
	Failures    []HealthFailure
	Device      bool
}

type HealthFailure struct {
	Kind  string
	Error string
	At    time.Time
}

func protectionFailure(ids []string, byID map[string]db.BackupStorage) (HealthFailure, bool) {
	var msgs []string
	var at time.Time
	for _, id := range ids {
		st, ok := byID[id]
		if !ok {
			continue
		}
		p := parseStatus(st).Protection
		if p == nil || p.State != ProtectionFailed || !protectedRow(st) {
			continue
		}
		var codes []string
		for _, x := range p.Problems {
			if x.Blocker {
				codes = append(codes, strings.ReplaceAll(x.Code, "_", " "))
			}
		}
		msgs = append(msgs, st.Name+": not protected ("+strings.Join(codes, ", ")+")")
		if p.CheckedAt.After(at) {
			at = p.CheckedAt
		}
	}
	if len(msgs) == 0 {
		return HealthFailure{}, false
	}
	return HealthFailure{Kind: "storage_protection", Error: strings.Join(msgs, "; "), At: at}, true
}

func (s *Service) healthTimes(ctx context.Context, h *Health) error {
	ok, err := s.deps.Store.Q.LastSucceededBackupRun(ctx, h.ID)
	switch {
	case err == nil:
		h.LastSuccess = &ok.StartedAt
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	stored, err := s.deps.Store.Q.LastStoredBackupRun(ctx, h.ID)
	switch {
	case err == nil:
		h.LastStored = nullTime(stored.FinishedAt)
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	return nil
}

func (s *Service) Health(ctx context.Context) ([]Health, error) {
	rows, err := s.deps.Store.Q.ListBackupSets(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	storages, err := s.deps.Store.Q.ListBackupStorages(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]db.BackupStorage, len(storages))
	for _, st := range storages {
		byID[st.ID] = st
	}
	hold := s.RestoreHold(ctx)
	out := make([]Health, 0, len(rows))
	for _, r := range rows {
		if r.Enabled != 1 {
			continue
		}
		sp, err := setSpec(r)
		if err != nil {
			out = append(out, Health{ID: r.ID, Name: r.Name, Notify: true, CreatedAt: r.CreatedAt, Failures: []HealthFailure{{Kind: "spec", Error: "the set settings cannot be read: " + err.Error(), At: r.UpdatedAt}}})
			continue
		}
		h := Health{ID: r.ID, Name: r.Name, Notify: sp.Notify, Scheduled: sp.Schedule != "" && hold == nil, CreatedAt: r.CreatedAt}
		if hold != nil && sp.Schedule != "" && s.now().Sub(hold.At) > restoreHoldAlert {
			h.Failures = append(h.Failures, HealthFailure{Kind: "held", Error: "scheduled backups are paused since the panel was restored from a backup; resume them on the Backups page", At: hold.At})
		}
		h.Device = deviceSet(r, storages)
		if err := s.healthTimes(ctx, &h); err != nil {
			return nil, err
		}
		for _, kind := range []string{"backup", "check", "test"} {
			last, err := s.deps.Store.Q.LastConnectedBackupRun(ctx, db.LastConnectedBackupRunParams{SetID: r.ID, Kind: kind})
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if last.Status == "succeeded" {
				continue
			}
			msg := last.Error
			if msg == "" && last.Status == "partial" {
				msg = "the run finished only in part"
			}
			h.Failures = append(h.Failures, HealthFailure{Kind: kind, Error: msg, At: last.StartedAt})
		}
		var authErrs []string
		var authAt time.Time
		for _, id := range sp.Storages {
			st, ok := byID[id]
			if !ok {
				continue
			}
			if a := parseStatus(st).Auth; a != nil {
				authErrs = append(authErrs, st.Name+": "+a.Error)
				if a.At.After(authAt) {
					authAt = a.At
				}
			}
		}
		if len(authErrs) > 0 {
			h.Failures = append(h.Failures, HealthFailure{Kind: "storage_auth", Error: strings.Join(authErrs, "; "), At: authAt})
		}
		if f, ok := protectionFailure(sp.Storages, byID); ok {
			h.Failures = append(h.Failures, f)
		}
		out = append(out, h)
	}
	return out, nil
}

func protectedRow(r db.BackupStorage) bool {
	var c storageConfig
	return json.Unmarshal([]byte(r.Config), &c) == nil && c.Protected
}
