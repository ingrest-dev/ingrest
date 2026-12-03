package backups

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func parseStatus(r db.BackupStorage) storageStatus {
	var st storageStatus
	if r.Status.Valid {
		_ = json.Unmarshal([]byte(r.Status.String), &st)
	}
	return st
}

func (s *Service) updateStatus(ctx context.Context, id string, change func(*storageStatus)) error {
	return s.updateStatusIf(ctx, id, nil, change)
}

func (s *Service) updateStatusIf(ctx context.Context, id string, keep func(db.BackupStorage) bool, change func(*storageStatus)) error {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	cur, err := s.storageRow(ctx, id)
	if err != nil {
		return err
	}
	if keep != nil && !keep(cur) {
		return nil
	}
	st := parseStatus(cur)
	change(&st)
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return s.deps.Store.Q.SetBackupStorageStatus(ctx, db.SetBackupStorageStatusParams{Status: sql.NullString{String: string(raw), Valid: true}, ID: id})
}

func (s *Service) storageAbout(ctx context.Context, v storageView) (*BackupStorageQuota, error) {
	st, err := s.newRcloneStore(ctx, v)
	if err != nil {
		return nil, err
	}
	base := v.rcloneRemote().Name + ":"
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := st.run(ctx, nil, "about", "--json", "--contimeout", "10s", "--retries", "1", "--low-level-retries", "2", base)
	if err != nil {
		return nil, err
	}
	return parseAbout(out, s.now().UTC())
}

func parseAbout(out []byte, at time.Time) (*BackupStorageQuota, error) {
	var q BackupStorageQuota
	if err := json.Unmarshal(out, &q); err != nil {
		return nil, err
	}
	if q.Used == nil && q.Free == nil && q.Total == nil {
		return nil, nil
	}
	q.CheckedAt = at
	return &q, nil
}

func (s *Service) refreshQuota(ctx context.Context, v storageView) {
	if v.kind != KindRclone {
		return
	}
	q, err := s.storageAbout(ctx, v)
	if err != nil {
		return
	}
	store.LogErr("record the storage quota", s.updateStatus(ctx, v.id, func(st *storageStatus) { st.Quota = q }))
}

func accountMoved(a, b storageConfig) bool {
	p, _ := providerByID(b.Provider)
	return a.Provider != b.Provider || locationChanged(p, a.Options, b.Options)
}
