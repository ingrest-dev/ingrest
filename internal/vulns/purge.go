package vulns

import (
	"context"
	"fmt"
	"os"
	"slices"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type VulnPurgeKept struct {
	Kind string `json:"kind" enum:"quarantine,stop"`
	Name string `json:"name" doc:"Site or container"`
}

type VulnPurge struct {
	DryRun    bool            `json:"dry_run"`
	Targets   int64           `json:"targets"`
	Findings  int64           `json:"findings"`
	Ignores   int64           `json:"ignores"`
	Responses int64           `json:"responses"`
	DiskBytes int64           `json:"disk_bytes" doc:"Vulnerability database, reports, KEV and EPSS files"`
	Images    []string        `json:"images" doc:"Trivy images removed, or to be removed on a dry run"`
	Kept      []VulnPurgeKept `json:"kept" doc:"Sites in maintenance and stopped containers that stay as they are"`
	Errors    []string        `json:"errors,omitempty" doc:"Images that could not be removed"`
}

func trivyRefs() []string {
	return slices.Compact(slices.Sorted(slices.Values([]string{TrivyImage, CurrentTrivy()})))
}

func (s *Service) PurgeData(ctx context.Context, dry bool) (*VulnPurge, error) {
	s.mu.Lock()
	busy := s.running || s.jobID != ""
	s.mu.Unlock()
	if busy || !s.scanMu.TryLock() {
		return nil, ErrBusy
	}
	out, err := s.purge(ctx, dry)
	s.unlockScan(ctx)
	if err != nil || dry {
		return out, err
	}
	if s.d.DropImage != nil {
		removed := []string{}
		for _, ref := range out.Images {
			ok, err := s.d.DropImage(ctx, ref)
			if err != nil {
				out.Errors = append(out.Errors, fmt.Sprintf("%s: %v", ref, err))
			}
			if ok {
				removed = append(removed, ref)
			}
		}
		out.Images = removed
	}
	s.changed("clearVulnData", "")
	return out, nil
}

func (s *Service) purge(ctx context.Context, dry bool) (*VulnPurge, error) {
	if !dry {
		s.respondMu.Lock()
		defer s.respondMu.Unlock()
		s.dbMu.Lock()
		defer s.dbMu.Unlock()
		s.srcMu.Lock()
		defer s.srcMu.Unlock()
		s.stateMu.Lock()
		defer s.stateMu.Unlock()
		s.checksMu.Lock()
		defer s.checksMu.Unlock()
	}
	n, err := s.d.Store.Q.CountVulnData(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	live, err := s.d.Store.Q.ListVulnResponses(ctx, db.ListVulnResponsesParams{NodeID: store.LocalNode, States: []string{StateActive, StateKept}})
	if err != nil {
		return nil, err
	}
	out := &VulnPurge{DryRun: dry, Targets: n.Targets, Findings: n.Findings, Ignores: n.Ignores, Responses: n.Responses, DiskBytes: fsutil.DirSize(s.dir()), Images: []string{}, Kept: []VulnPurgeKept{}}
	for _, r := range live {
		if r.Kind == ActionQuarantine || r.Kind == ActionStop {
			out.Kept = append(out.Kept, VulnPurgeKept{Kind: r.Kind, Name: r.SubjectName})
		}
	}
	if s.d.DropImage != nil {
		out.Images = trivyRefs()
	}
	if dry {
		return out, nil
	}
	src, err := s.storedSources(ctx)
	if err != nil {
		return nil, err
	}
	src.Engine, src.Disabled = "", false
	err = s.d.Store.Tx(ctx, func(q *db.Queries) error {
		for _, del := range []func(context.Context, string) error{q.DeleteVulnFindingsOfNode, q.DeleteVulnTargetsOfNode, q.DeleteVulnIgnoresOfNode, q.DeleteVulnResponsesOfNode} {
			if err := del(ctx, store.LocalNode); err != nil {
				return err
			}
		}
		for _, key := range []string{stateKey, checksKey} {
			if err := q.DeleteSetting(ctx, key); err != nil {
				return err
			}
		}
		return store.SaveJSON(ctx, q, sourcesKey, src)
	})
	if err != nil {
		return nil, err
	}
	if err := os.RemoveAll(s.dir()); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.osvCache = map[string]osvCached{}
	s.mu.Unlock()
	if err := s.intel.load(); err != nil {
		return nil, err
	}
	return out, nil
}
