package logs

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
)

var ErrNoCounts = errors.New("log counts need the local VictoriaLogs")

type LevelCount struct {
	Source string
	Error  int
	Warn   int
}

func (s *Service) LevelCounts(ctx context.Context, from, to time.Time) ([]LevelCount, time.Time, error) {
	st, err := s.loadStorage(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	if st.Mode != ModeLibrary {
		return nil, time.Time{}, ErrNoCounts
	}
	if msg, down := s.vlDown(); down {
		return nil, time.Time{}, errors.New(msg)
	}
	c, err := s.newClient(ctx, st)
	if err != nil {
		return nil, time.Time{}, err
	}
	kept, err := s.keptFrom(ctx, st, to)
	if err != nil {
		return nil, time.Time{}, err
	}
	out, err := s.levelCounts(ctx, c, from, to)
	return out, kept, err
}

func (s *Service) keptFrom(ctx context.Context, st storedStorage, to time.Time) (time.Time, error) {
	var since time.Time
	if sh := s.currentShipper(); sh != nil {
		since, _ = sh.snapshot()
	} else {
		var state shipState
		found, err := store.LoadJSON(ctx, s.d.Store.Q, shipKey, &state)
		if errors.Is(err, store.ErrDamaged) {
			slog.Warn("log shipping state", "err", err)
		} else if err != nil {
			return time.Time{}, err
		}
		if found && state.Target == st.target() {
			since = state.Since
		}
	}
	if s.d.LibraryParam == nil {
		return since, nil
	}
	raw, err := s.d.LibraryParam(ctx, st.InstallID, "RETENTION")
	if err != nil {
		return time.Time{}, err
	}
	if keep, ok := retention(raw); ok && to.Add(-keep).After(since) {
		since = to.Add(-keep)
	}
	return since, nil
}

const maxRetention = 100 * 365 * 24 * time.Hour

var retentionUnits = map[byte]time.Duration{'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour, 'y': 365 * 24 * time.Hour}

func retention(raw string) (time.Duration, bool) {
	if len(raw) < 2 {
		return 0, false
	}
	unit, ok := retentionUnits[raw[len(raw)-1]]
	n, err := strconv.Atoi(raw[:len(raw)-1])
	if !ok || err != nil || n <= 0 {
		return 0, false
	}
	if n > int(maxRetention/unit) {
		return maxRetention, true
	}
	return time.Duration(n) * unit, true
}

func (s *Service) levelCounts(ctx context.Context, c *vlClient, from, to time.Time) ([]LevelCount, error) {
	p := Params{NoSecurity: true, NoAudit: true}
	bySource := map[string]*LevelCount{}
	var order []string
	for _, level := range []string{"error", "warn"} {
		h, err := c.hits(ctx, restrict(inList("level", []string{level}), p, s.d.Node()), from, to, max(to.Sub(from)/histogramBuckets, time.Millisecond), "source")
		if err != nil {
			return nil, err
		}
		for _, hit := range h.Hits {
			src := hit.Fields["source"]
			lc := bySource[src]
			if lc == nil {
				lc = &LevelCount{Source: src}
				bySource[src] = lc
				order = append(order, src)
			}
			if level == "error" {
				lc.Error += hit.Total
			} else {
				lc.Warn += hit.Total
			}
		}
	}
	out := make([]LevelCount, 0, len(order))
	for _, src := range order {
		out = append(out, *bySource[src])
	}
	return out, nil
}
