package guard

import (
	"context"
	"slices"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	groupMax     = 500
	severityRows = 50000
	otherTargets = "*"
)

type group struct{ rule, workload string }

type groupLimit struct {
	hour time.Time
	seen map[group]map[string]struct{}
}

func (l *groupLimit) admit(g group, fp string, now time.Time) bool {
	if hour := now.Truncate(time.Hour); l.seen == nil || !l.hour.Equal(hour) {
		l.hour, l.seen = hour, map[group]map[string]struct{}{}
	}
	known := l.seen[g]
	if _, ok := known[fp]; ok {
		return true
	}
	if len(known) >= groupMax {
		return false
	}
	if known == nil {
		known = map[string]struct{}{}
		l.seen[g] = known
	}
	known[fp] = struct{}{}
	return true
}

func addRecent(list []Recent, r Recent) []Recent {
	list = slices.DeleteFunc(list, func(x Recent) bool { return x.fp == r.fp })
	list = append(list, r)
	if len(list) <= recentMax {
		return list
	}
	lowest := slices.Index(severityLevels, slices.MinFunc(list, bySeverity).Severity)
	sizes := map[group]int{}
	for _, x := range list {
		if slices.Index(severityLevels, x.Severity) == lowest {
			sizes[group{x.Rule, x.Workload}]++
		}
	}
	largest := 0
	for _, n := range sizes {
		largest = max(largest, n)
	}
	i := slices.IndexFunc(list, func(x Recent) bool {
		return slices.Index(severityLevels, x.Severity) == lowest && sizes[group{x.Rule, x.Workload}] == largest
	})
	return slices.Delete(list, i, i+1)
}

func bySeverity(a, b Recent) int {
	return slices.Index(severityLevels, a.Severity) - slices.Index(severityLevels, b.Severity)
}

func (s *Service) trim(ctx context.Context, keep int64) error {
	for _, severity := range severityLevels {
		if err := s.d.Store.Q.TrimGuardFindings(ctx, db.TrimGuardFindingsParams{NodeID: store.LocalNode, Severity: severity, Keep: keep}); err != nil {
			return err
		}
	}
	return nil
}
