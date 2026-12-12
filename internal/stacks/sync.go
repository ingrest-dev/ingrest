package stacks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/ingrest-dev/ingrest/internal/compose"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	SyncEvery = 5 * time.Minute
	diskActor = "disk"
)

type Hasher func(ctx context.Context, inv compose.Invocation) (map[string]string, error)

type appliedCheck struct {
	key    string
	ok     bool
	failed time.Time
}

func (s *Service) Sync(ctx context.Context, _ bool) error {
	rows, err := s.deps.Store.Q.ListStacks(ctx, store.LocalNode)
	if err != nil {
		return fmt.Errorf("list stacks: %w", err)
	}
	prs, err := s.projects(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, row := range rows {
		s.mu.Lock()
		fresh, err := s.row(ctx, row.ID)
		if err == nil {
			err = s.syncLocked(ctx, fresh, prs)
		} else if errors.Is(err, ErrNotFound) {
			err = nil
		}
		s.mu.Unlock()
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", row.Name, err))
		}
	}
	for _, row := range rows {
		s.recoverInterrupted(ctx, row.ID, prs)
	}
	return errors.Join(errs...)
}

func (s *Service) recoverInterrupted(ctx context.Context, id string, prs projectSet) {
	if s.runner != nil {
		release, ok := s.runner.TryHold("stack:" + id)
		if !ok {
			return
		}
		defer release()
	}
	row, err := s.row(ctx, id)
	if err != nil {
		return
	}
	if _, joint := s.jointIn(ctx, row, prs, nil); joint {
		return
	}
	rt, err := s.runtime(ctx, row.Runtime)
	if err != nil {
		return
	}
	var out strings.Builder
	compose.CleanInterrupted(ctx, &out, rt, projectOf(row), row.Dir, s.stopGraces(ctx, row))
	if out.Len() > 0 {
		slog.Warn("stack left by an interrupted apply", "stack", row.Name, "log", strings.TrimSpace(out.String()))
	}
}

func (s *Service) syncOne(ctx context.Context, id string) {
	prs, err := s.projects(ctx)
	if err != nil {
		return
	}
	s.syncWith(ctx, id, prs)
}

func (s *Service) syncWith(ctx context.Context, id string, prs projectSet) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, err := s.row(ctx, id)
	if err != nil {
		return
	}
	if err := s.syncLocked(ctx, row, prs); err != nil {
		slog.Warn("stack sync", "stack", row.Name, "err", err)
	}
}

func (s *Service) syncLocked(ctx context.Context, row db.Stack, prs projectSet) error {
	pr := prs.forRow(row)
	row, err := s.adoptSetup(ctx, row, pr)
	if err != nil {
		return err
	}
	p, b, ok := s.validOnDisk(ctx, row)
	if !ok {
		return nil
	}
	last, err := s.lastVersion(ctx, row.ID)
	if err != nil {
		return err
	}
	switch {
	case last == nil || last.hash() != b.hash():
		status := "saved"
		if s.applied(ctx, row, pr, b, p) {
			status = "applied"
		}
		return s.deps.Store.Tx(ctx, func(q *db.Queries) error {
			switch {
			case last != nil && last.Actor == diskActor && last.Status == "saved":
				if err := q.DeleteStackVersion(ctx, db.DeleteStackVersionParams{ID: last.ID, StackID: row.ID}); err != nil {
					return err
				}
			case last != nil && last.Status == "pending":
				if err := q.SetStackVersionStatus(ctx, db.SetStackVersionStatusParams{Status: "saved", ID: last.ID}); err != nil {
					return err
				}
			}
			_, err := s.record(ctx, q, row.ID, b, diskActor, "", status)
			return err
		})
	case last.Status != "applied" && s.applied(ctx, row, pr, b, p):
		return s.setStatus(last.ID, "applied")
	}
	return nil
}

func (s *Service) adoptSetup(ctx context.Context, row db.Stack, pr *project) (db.Stack, error) {
	if pr == nil || pr.dir != row.Dir {
		return row, nil
	}
	st, err := pr.setup()
	if errors.Is(err, ErrInvalid) {
		return row, nil
	} else if err != nil {
		return row, err
	}
	cur := setupOf(row)
	st.Profiles = cur.Profiles
	next := row
	next.Files, next.EnvFiles, next.Profiles = encodeSetup(st)
	b, rerr := s.readBundle(next)
	if rerr != nil {
		slog.Warn("stack setup on disk is unreadable", "stack", row.Name, "files", st.Files, "err", rerr)
		return row, nil
	}
	if active, err := activeProfiles(ctx, next, st, b, pr); err == nil {
		st.Profiles = slices.Sorted(maps.Keys(setOf(append(slices.Clone(cur.Profiles), active...))))
	}
	if st.equal(cur) {
		return row, nil
	}
	next.Files, next.EnvFiles, next.Profiles = encodeSetup(st)
	next.UpdatedAt = store.Now()
	if err := s.deps.Store.Q.SetStackSetup(ctx, db.SetStackSetupParams{Files: next.Files, EnvFiles: next.EnvFiles, Profiles: next.Profiles, UpdatedAt: next.UpdatedAt, ID: row.ID}); err != nil {
		return row, err
	}
	slog.Info("stack setup changed on disk", "stack", row.Name, "files", st.Files, "env_files", st.EnvFiles, "profiles", st.Profiles)
	return next, nil
}

func (s *Service) validOnDisk(ctx context.Context, row db.Stack) (*types.Project, StackBundle, bool) {
	b, err := s.readBundle(row)
	if err != nil {
		return nil, b, false
	}
	p, err := loadBundle(ctx, projectOf(row), row.Dir, setupOf(row), b)
	return p, b, err == nil
}

func idleServices(p *types.Project) map[string]bool {
	out := map[string]bool{}
	for name, svc := range p.Services {
		if svc.GetScale() == 0 {
			out[name] = true
		}
	}
	return out
}

func setOf(v []string) map[string]bool {
	m := make(map[string]bool, len(v))
	for _, x := range v {
		m[x] = true
	}
	return m
}

func (s *Service) applied(ctx context.Context, row db.Stack, pr *project, b StackBundle, p *types.Project) bool {
	if pr == nil || len(pr.hashes) == 0 {
		return false
	}
	parts := []string{b.hash(), row.Files, row.EnvFiles, row.Profiles}
	for _, svc := range slices.Sorted(maps.Keys(pr.hashes)) {
		parts = append(parts, svc+"="+strings.Join(pr.hashes[svc], ","))
	}
	key := strings.Join(parts, "|")
	if c, ok := s.checks[row.ID]; ok && c.key == key && (c.failed.IsZero() || time.Since(c.failed) < SyncEvery/2) {
		return c.ok
	}
	if s.checks == nil {
		s.checks = map[string]appliedCheck{}
	}
	want, err := s.hashes(ctx, row)
	if err != nil {
		slog.Warn("stack config hashes", "stack", row.Name, "err", err)
		s.checks[row.ID] = appliedCheck{key: key, failed: time.Now()}
		return false
	}
	ok := hashesMatch(want, pr.hashes, idleServices(p))
	s.checks[row.ID] = appliedCheck{key: key, ok: ok}
	return ok
}

func hashesMatch(want map[string]string, have map[string][]string, idle map[string]bool) bool {
	for svc := range want {
		if len(have[svc]) == 0 && !idle[svc] {
			return false
		}
	}
	for svc, hs := range have {
		h, ok := want[svc]
		if !ok {
			return false
		}
		for _, x := range hs {
			if x != h {
				return false
			}
		}
	}
	return len(have) > 0
}

func (s *Service) hashes(ctx context.Context, row db.Stack) (map[string]string, error) {
	rt, err := s.runtime(ctx, row.Runtime)
	if err != nil {
		return nil, err
	}
	cred, err := compose.Cred(row.Runtime)
	if err != nil {
		return nil, err
	}
	inv := s.invocation(row, rt.Socket(), nil, cred, nil, nil)
	if s.deps.Hasher != nil {
		return s.deps.Hasher(ctx, inv)
	}
	if s.deps.Tool == nil {
		return nil, errors.New("docker compose is not available")
	}
	return s.deps.Tool.Hashes(ctx, inv)
}
