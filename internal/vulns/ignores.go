package vulns

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type VulnIgnore struct {
	ID        string     `json:"id"`
	VulnID    string     `json:"vuln_id"`
	Pkg       string     `json:"pkg,omitempty" doc:"Empty means every package"`
	TargetID  string     `json:"target_id,omitempty" doc:"Empty means every target"`
	Reason    string     `json:"reason"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Actor     string     `json:"actor,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

type VulnIgnoreInput struct {
	VulnID    string     `json:"vuln_id" minLength:"1" maxLength:"100"`
	Pkg       string     `json:"pkg,omitempty" maxLength:"200"`
	TargetID  string     `json:"target_id,omitempty" maxLength:"40"`
	Reason    string     `json:"reason" minLength:"1" maxLength:"500"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

func ignoreFromRow(r db.VulnIgnore) VulnIgnore {
	v := VulnIgnore{ID: r.ID, VulnID: r.VulnID, Pkg: r.Pkg, TargetID: r.TargetID, Reason: r.Reason, Actor: r.Actor, CreatedAt: r.CreatedAt.UTC()}
	if r.ExpiresAt.Valid {
		t := r.ExpiresAt.Time.UTC()
		v.ExpiresAt = &t
	}
	return v
}

func (s *Service) Ignores(ctx context.Context) ([]VulnIgnore, error) {
	rows, err := s.d.Store.Q.ListVulnIgnores(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := make([]VulnIgnore, 0, len(rows))
	for _, r := range rows {
		out = append(out, ignoreFromRow(r))
	}
	return out, nil
}

func (s *Service) AddIgnore(ctx context.Context, in VulnIgnoreInput, actor string) (VulnIgnore, error) {
	in.VulnID, in.Pkg, in.Reason = strings.TrimSpace(in.VulnID), strings.TrimSpace(in.Pkg), strings.TrimSpace(in.Reason)
	if in.VulnID == "" || len(in.VulnID) > 100 {
		return VulnIgnore{}, invalid("vuln_id", "1 to 100 characters")
	}
	if in.Reason == "" || utf8.RuneCountInString(in.Reason) > 500 {
		return VulnIgnore{}, invalid("reason", "1 to 500 characters")
	}
	if len(in.Pkg) > 200 {
		return VulnIgnore{}, invalid("pkg", "at most 200 characters")
	}
	if in.ExpiresAt != nil && !in.ExpiresAt.After(s.d.Now()) {
		return VulnIgnore{}, invalid("expires_at", "must be in the future")
	}
	if in.TargetID != "" {
		row, err := s.d.Store.Q.GetVulnTarget(ctx, in.TargetID)
		if errors.Is(err, sql.ErrNoRows) || err == nil && row.NodeID != store.LocalNode {
			return VulnIgnore{}, invalid("target_id", "unknown target")
		}
		if err != nil {
			return VulnIgnore{}, err
		}
	}
	r := db.VulnIgnore{
		ID: uuid.Must(uuid.NewV7()).String(), NodeID: store.LocalNode, VulnID: in.VulnID, Pkg: in.Pkg, TargetID: in.TargetID, Reason: in.Reason,
		ExpiresAt: nullTime(in.ExpiresAt), Actor: actor, CreatedAt: store.Now(),
	}
	err := s.d.Store.Q.InsertVulnIgnore(ctx, db.InsertVulnIgnoreParams(r))
	if err != nil {
		return VulnIgnore{}, err
	}
	if err := s.applyIgnores(ctx); err != nil {
		return VulnIgnore{}, err
	}
	s.changed("createVulnIgnore", r.ID)
	s.kick()
	return ignoreFromRow(r), nil
}

func (s *Service) DeleteIgnore(ctx context.Context, id string) error {
	r, err := s.d.Store.Q.GetVulnIgnore(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && r.NodeID != store.LocalNode {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := s.d.Store.Q.DeleteVulnIgnore(ctx, id); err != nil {
		return err
	}
	if err := s.applyIgnores(ctx); err != nil {
		return err
	}
	s.changed("deleteVulnIgnore", id)
	s.kick()
	return nil
}

func ignoreCovers(r db.VulnIgnore, id, pkg, target string, now time.Time) bool {
	return r.VulnID == id && (r.Pkg == "" || r.Pkg == pkg) && (r.TargetID == "" || r.TargetID == target) && (!r.ExpiresAt.Valid || r.ExpiresAt.Time.After(now))
}

func (s *Service) applyIgnores(ctx context.Context) error {
	now := s.d.Now()
	if err := s.d.Store.Q.PruneVulnIgnores(ctx, db.PruneVulnIgnoresParams{NodeID: store.LocalNode, ExpiresAt: sql.NullTime{Time: now, Valid: true}}); err != nil {
		return err
	}
	ignores, err := s.d.Store.Q.ListVulnIgnores(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	rows, err := s.d.Store.Q.ListVulnFindings(ctx, db.ListVulnFindingsParams{NodeID: store.LocalNode, Statuses: []string{StatusOpen, StatusIgnored}})
	if err != nil {
		return err
	}
	var hide, show []string
	for _, f := range rows {
		match := slices.ContainsFunc(ignores, func(ig db.VulnIgnore) bool { return ignoreCovers(ig, f.VulnID, f.Pkg, f.TargetID, now) })
		switch {
		case match && f.Status == StatusOpen:
			hide = append(hide, f.ID)
		case !match && f.Status == StatusIgnored:
			show = append(show, f.ID)
		}
	}
	return s.d.Store.Tx(ctx, func(q *db.Queries) error {
		for status, ids := range map[string][]string{StatusIgnored: hide, StatusOpen: show} {
			for part := range slices.Chunk(ids, findingBatch) {
				if err := q.SetVulnFindingsIgnored(ctx, db.SetVulnFindingsIgnoredParams{Status: status, NodeID: store.LocalNode, Ids: part}); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
