package report

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/ingrest-dev/ingrest/internal/logs"
)

type ReportLogSource struct {
	Source   string `json:"source"`
	Errors   int    `json:"errors,omitempty"`
	Warnings int    `json:"warnings,omitempty"`
}

type ReportLogs struct {
	ReportFrame
	Errors   int               `json:"errors,omitempty" doc:"Error lines in the window, Shield events and the audit trail left out"`
	Warnings int               `json:"warnings,omitempty"`
	Sources  []ReportLogSource `json:"sources,omitempty" doc:"Per source, most errors first"`
}

func (s *Sources) logs(ctx context.Context, w Window, r *ReportLogs) error {
	counts, keptFrom, err := s.LogCounts(ctx, w.From, w.To)
	if errors.Is(err, logs.ErrNoCounts) {
		r.Skipped = "off"
		return nil
	}
	if err != nil {
		return err
	}
	kept := w.Span()
	if keptFrom.After(w.From) {
		kept = w.To.Sub(keptFrom)
	}
	r.window(w, kept, 0)
	for _, c := range counts {
		if c.Error == 0 && c.Warn == 0 {
			continue
		}
		r.Errors += c.Error
		r.Warnings += c.Warn
		r.Sources = append(r.Sources, ReportLogSource{Source: clipName(c.Source), Errors: c.Error, Warnings: c.Warn})
	}
	slices.SortStableFunc(r.Sources, func(a, b ReportLogSource) int {
		return cmp.Or(cmp.Compare(b.Errors, a.Errors), cmp.Compare(b.Warnings, a.Warnings), cmp.Compare(a.Source, b.Source))
	})
	r.Sources = top(r.Sources, topN)
	if len(r.Sources) > 0 && float64(r.Errors) >= logErrorsPerDay*max(kept, day).Hours()/24 {
		r.flag("info", "logs", "logs_search", "%d error lines in the logs, most from %s", r.Errors, r.Sources[0].Source)
	}
	return nil
}
