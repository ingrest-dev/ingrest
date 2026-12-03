package containers

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/distribution/reference"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const securityRecheck = 24 * time.Hour

type securityJob struct {
	h       handle
	ref     reference.NamedTagged
	imageID string
}

func (s *Service) checkSecurity(ctx context.Context, run *jobs.Run, list []securityJob) {
	if s.deps.Fixable == nil || s.deps.Store == nil || len(list) == 0 {
		return
	}
	rows, err := s.deps.Store.Q.ListImageChecks(ctx, store.LocalNode)
	if err != nil {
		run.Logf("security check: %v", err)
		return
	}
	checks := map[string]db.ImageCheck{}
	for _, r := range rows {
		checks[checkKey(r.Runtime, r.Image)] = r
	}
	skips, err := s.skips(ctx)
	if err != nil {
		run.Logf("security check: %v", err)
		return
	}
	for _, j := range list {
		if ctx.Err() != nil {
			return
		}
		kind := j.h.rt.Name()
		chk, ok := checks[checkKey(kind, j.ref.String())]
		if !ok || chk.Error != "" {
			continue
		}
		skipped := skips[checkKey(kind, j.ref.Name())]
		cand := pickTags(j.ref.Tag(), newerTags(chk), func(t string) bool { return slices.Contains(skipped, t) }).Minor
		fresh := chk.SecurityCheckedAt.Valid && s.now().Sub(chk.SecurityCheckedAt.Time) < securityRecheck
		if cand == chk.SecurityCandidate && chk.SecurityImage == j.imageID && (cand == "" || fresh) {
			continue
		}
		res := db.SetImageSecurityParams{NodeID: store.LocalNode, Runtime: kind, Image: j.ref.String(), SecurityCandidate: cand, SecurityImage: j.imageID, SecurityCheckedAt: sql.NullTime{Time: store.Now(), Valid: true}}
		if cand != "" {
			res.SecurityTag, res.SecurityFixes, res.SecurityError = s.compareSecurity(ctx, run, j, cand)
		}
		if ctx.Err() != nil {
			return
		}
		if err := s.deps.Store.Q.SetImageSecurity(context.WithoutCancel(ctx), res); err != nil {
			run.Logf("save the security check of %s: %v", reference.FamiliarString(j.ref), err)
		}
	}
}

func (s *Service) compareSecurity(ctx context.Context, run *jobs.Run, j securityJob, cand string) (string, int64, string) {
	kind, name := j.h.rt.Name(), reference.FamiliarString(j.ref)
	cur, err := s.deps.Fixable(ctx, run.Logf, kind, j.imageID)
	if err != nil {
		run.Logf("%s: security scan: %v", name, err)
		return "", 0, err.Error()
	}
	if len(cur) == 0 {
		run.Logf("%s: no fixable vulnerabilities", name)
		return "", 0, ""
	}
	target, err := reference.WithTag(j.ref, cand)
	if err != nil {
		return "", 0, err.Error()
	}
	previous, settle, err := s.markTag(ctx, j.h, target.String())
	if err != nil {
		return "", 0, err.Error()
	}
	defer settle()
	defer s.putCandidateBack(ctx, run, j.h, target.String(), previous)
	defer s.hold(kind, target.String())()
	run.Logf("%s: %d fixable vulnerabilities, scanning %s", name, len(cur), cand)
	if _, err := s.Pull(ctx, run, PullParams{Image: target.String(), Runtime: kind}); err != nil {
		return "", 0, err.Error()
	}
	next, err := s.deps.Fixable(ctx, run.Logf, kind, target.String())
	if err != nil {
		run.Logf("%s: security scan of %s: %v", name, cand, err)
		return "", 0, err.Error()
	}
	var fixes, added int64
	for k := range cur {
		if !next[k] {
			fixes++
		}
	}
	for k := range next {
		if !cur[k] {
			added++
		}
	}
	run.Logf("%s: %s fixes %d and adds %d fixable vulnerabilities", name, cand, fixes, added)
	if fixes == 0 || added >= fixes {
		return "", 0, ""
	}
	return cand, fixes, ""
}

func (s *Service) putCandidateBack(ctx context.Context, run *jobs.Run, h handle, ref, previous string) {
	if previous == "" {
		s.dropUnused(ctx, run, h, ref)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupLimit)
	defer cancel()
	if err := s.putBack(ctx, h, pendingTag{Runtime: h.rt.Name(), Image: ref, Previous: previous}); err != nil && !errors.Is(err, errHeld) {
		run.Logf("Warning: the tag %s still points to the scanned image: %v", ref, err)
	}
}

func (s *Service) hold(kind, ref string) func() {
	key := checkKey(kind, ref)
	s.heldMu.Lock()
	s.held[key]++
	s.heldMu.Unlock()
	return func() {
		s.heldMu.Lock()
		if s.held[key]--; s.held[key] <= 0 {
			delete(s.held, key)
		}
		s.heldMu.Unlock()
	}
}

func (s *Service) isHeld(kind, ref string) bool {
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	return s.held[checkKey(kind, ref)] > 0
}

func (s *Service) dropUnused(ctx context.Context, run *jobs.Run, h handle, ref string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupLimit)
	defer cancel()
	if s.isHeld(h.rt.Name(), ref) {
		return
	}
	im, err := h.cli.ImageInspect(ctx, ref)
	if err != nil {
		return
	}
	if used, err := imageInUse(ctx, h, im.ID); err != nil || used {
		return
	}
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	if s.held[checkKey(h.rt.Name(), ref)] > 0 {
		return
	}
	if _, err := h.cli.ImageRemove(ctx, ref, client.ImageRemoveOptions{}); err != nil {
		run.Logf("Warning: the scanned image %s was not removed: %v", ref, err)
	}
}
