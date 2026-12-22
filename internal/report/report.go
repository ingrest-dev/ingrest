package report

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/crash"
)

var sectionTimeout = 5 * time.Second

const (
	topN          = 5
	maxText       = 160
	maxError      = 100
	maxName       = 64
	maxHighlights = 10
)

var windows = map[string]time.Duration{
	"60s": time.Minute,
	"1h":  time.Hour,
	"1d":  24 * time.Hour,
	"7d":  7 * 24 * time.Hour,
	"30d": 30 * 24 * time.Hour,
	"1y":  365 * 24 * time.Hour,
}

var ErrWindow = errors.New("since must be one of 60s, 1h, 1d, 7d, 30d, 1y")

type Window struct {
	Since string
	From  time.Time
	To    time.Time
}

func NewWindow(since string, now time.Time) (Window, error) {
	if since == "" {
		since = "1d"
	}
	d, ok := windows[since]
	if !ok {
		return Window{}, ErrWindow
	}
	now = now.UTC().Truncate(time.Second)
	return Window{Since: since, From: now.Add(-d), To: now}, nil
}

func (w Window) Span() time.Duration { return w.To.Sub(w.From) }

func (w Window) Hours() int { return max(1, int((w.Span()+time.Hour-1)/time.Hour)) }

type ReportFrame struct {
	From       *time.Time        `json:"from,omitempty" doc:"Start of the data in this section: later than the report start when the data is kept for less time, earlier when it is counted in hourly or coarser buckets"`
	AsOf       *time.Time        `json:"as_of,omitempty" doc:"The section is the current state at this time, not a window"`
	Partial    bool              `json:"partial,omitempty" doc:"The data is kept for less time than the requested window"`
	Skipped    string            `json:"skipped,omitempty" enum:"scope,off" doc:"scope: the caller lacks the scope of this section; off: not available or not set up on this server"`
	Error      string            `json:"error,omitempty"`
	highlights []ReportHighlight `json:"-"`
}

func (f *ReportFrame) frame() *ReportFrame { return f }

func (f *ReportFrame) window(w Window, kept, bucket time.Duration) {
	from := w.From
	if k := w.To.Add(-kept); kept > 0 && k.After(from) {
		from, f.Partial = k, true
	}
	from = from.Truncate(max(bucket, time.Second)).UTC()
	f.From = &from
}

func (f *ReportFrame) asOf(t time.Time) {
	t = t.UTC()
	f.AsOf = &t
}

func (f *ReportFrame) flag(severity, section, tool, format string, args ...any) {
	for i, a := range args {
		if s, ok := a.(string); ok {
			args[i] = clipName(s)
		}
	}
	f.highlights = append(f.highlights, ReportHighlight{Severity: severity, Section: section, Text: clip(fmt.Sprintf(format, args...)), Tool: tool})
}

type ReportHighlight struct {
	Severity string `json:"severity" enum:"critical,warning,info"`
	Section  string `json:"section"`
	Text     string `json:"text"`
	Tool     string `json:"tool,omitempty" doc:"MCP tool to look closer"`
}

type ServerReport struct {
	Since      string            `json:"since" enum:"60s,1h,1d,7d,30d,1y"`
	From       time.Time         `json:"from"`
	To         time.Time         `json:"to"`
	Node       string            `json:"node,omitempty"`
	Highlights []ReportHighlight `json:"highlights"`
	Sections   ReportSections    `json:"sections"`
}

type framed interface{ frame() *ReportFrame }

type job struct {
	name, scope string
	on          bool
	run         func(ctx context.Context) framed
	skip        func(reason string) framed
}

func section[T any, P interface {
	*T
	framed
}](name, scope string, on bool, dst **T, fn func(context.Context, P) error) job {
	j := job{name: name, scope: scope, on: on}
	j.skip = func(reason string) framed {
		v := P(new(T))
		v.frame().Skipped = reason
		*dst = v
		return v
	}
	j.run = func(ctx context.Context) framed {
		ctx, cancel := context.WithTimeout(ctx, sectionTimeout)
		defer cancel()
		done := make(chan P, 1)
		fail := make(chan error, 1)
		go func() {
			defer crash.Recover("report "+name, func(r any) { fail <- fmt.Errorf("panic: %v", r) })
			v := P(new(T))
			if err := fn(ctx, v); err != nil {
				fail <- err
				return
			}
			done <- v
		}()
		var out P
		select {
		case out = <-done:
		case err := <-fail:
			out = P(new(T))
			out.frame().Error = clipErr(err.Error())
		case <-ctx.Done():
			out = P(new(T))
			out.frame().Error = fmt.Sprintf("no answer within %s", sectionTimeout)
		}
		*dst = out
		return out
	}
	return j
}

func run(ctx context.Context, jobs []job) []ReportHighlight {
	p := auth.PrincipalFrom(ctx)
	results := make([]framed, len(jobs))
	var wg sync.WaitGroup
	for i, j := range jobs {
		switch {
		case p == nil || !p.Allows(j.scope):
			results[i] = j.skip("scope")
		case !j.on:
			results[i] = j.skip("off")
		default:
			wg.Go(func() { results[i] = j.run(ctx) })
		}
	}
	wg.Wait()
	var hl []ReportHighlight
	for _, r := range results {
		hl = append(hl, r.frame().highlights...)
	}
	return rank(hl)
}

var severityRank = map[string]int{"critical": 0, "warning": 1, "info": 2}

func rank(hl []ReportHighlight) []ReportHighlight {
	slices.SortStableFunc(hl, func(a, b ReportHighlight) int { return cmp.Compare(severityRank[a.Severity], severityRank[b.Severity]) })
	if hl == nil {
		hl = []ReportHighlight{}
	}
	return hl[:min(len(hl), maxHighlights)]
}

func clip(s string) string { return clipTo(s, maxText) }

func clipErr(s string) string { return clipTo(s, maxError) }

func clipName(s string) string { return clipTo(s, maxName) }

func clipTo(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func top[T any](list []T, n int) []T {
	if list == nil {
		return []T{}
	}
	return list[:min(len(list), n)]
}
