package alerts

import (
	"context"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	silenceKey   = "alerts.silence"
	retryWait    = 30 * time.Second
	retryRounds  = 10
	RebootPlan   = "planned"
	RebootSkip   = "skipped"
	RebootReport = "report"
	RebootFailed = "failed"
)

var silencedKinds = []string{KindSiteDown, KindRestarts, KindUnhealthy, KindOOM, KindUpstream}

type RebootNotice struct {
	Stage     string
	RunID     string
	JobID     string
	At        time.Time
	ReportBy  time.Time
	Reason    string
	Unsafe    []string
	Downtime  time.Duration
	Kernel    string
	Missing   []string
	Recovered []string
}

type silence struct {
	Until  time.Time `json:"until"`
	Reason string    `json:"reason"`
}

func (s *Service) Silence(ctx context.Context, until time.Time, reason string) error {
	return store.SaveJSON(ctx, s.deps.Store.Q, silenceKey, silence{Until: until.UTC(), Reason: reason})
}

func (s *Service) Unsilence(ctx context.Context) error {
	err := s.deps.Store.Q.DeleteSetting(ctx, silenceKey)
	s.poke()
	return err
}

func (s *Service) silenced(ctx context.Context, now time.Time) bool {
	var v silence
	if _, err := store.LoadJSON(ctx, s.deps.Store.Q, silenceKey, &v); err != nil {
		return false
	}
	return now.Before(v.Until)
}

func keepOpen(found []finding, open map[string]db.AlertIncident) []finding {
	out := found[:0]
	for _, f := range found {
		if _, ok := open[f.Key]; ok {
			out = append(out, f)
		}
	}
	return out
}

func (s *Service) Reboot(ctx context.Context, n RebootNotice) {
	link := "/cron"
	if n.JobID != "" {
		link += "?job=" + n.JobID
	}
	left := s.event(ctx, KindReboot, n.RunID+":"+n.Stage, link, func(lang string) (string, string) {
		return rebootText(lang, s.location(), n)
	})
	s.changed("rebootAlert", n.Stage)
	if n.Stage == RebootReport || n.Stage == RebootFailed {
		s.resend(ctx, left)
	}
}

type CrashNotice struct {
	ID      string
	Kind    string
	Source  string
	Message string
}

func (s *Service) Crash(ctx context.Context, n CrashNotice) {
	select {
	case <-s.seeded:
	case <-ctx.Done():
		return
	}
	left := s.event(ctx, KindPanelCrash, n.ID, "/settings#crashes", func(lang string) (string, string) {
		title := tr(lang, "crash.recovered", n.Source)
		switch n.Kind {
		case "fatal":
			title = tr(lang, "crash.fatal")
		case "ui":
			title = tr(lang, "crash.ui", strings.TrimPrefix(n.Source, "ui:"))
		}
		return title, n.Message
	})
	s.changed("crashAlert", n.ID)
	s.resend(ctx, left)
}

func (s *Service) resend(ctx context.Context, list []unsent) {
	for i := 0; len(list) > 0 && i < retryRounds; i++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.retry):
		}
		s.mu.Lock()
		settings, _ := s.Settings(ctx)
		ec := s.newEvalCtx(ctx, settings)
		next := list[:0]
		for _, u := range list {
			if s.notify(ctx, u.rule, u.inc, "firing", ec) {
				continue
			}
			if ec.chanErr == nil && len(targets(u.rule, u.inc.Severity, ec.channels)) == 0 {
				continue
			}
			next = append(next, u)
		}
		s.mu.Unlock()
		list = next
	}
}

func rebootText(lang string, loc *time.Location, n RebootNotice) (string, string) {
	clock := func(t time.Time) string { return t.In(loc).Format("15:04") }
	list := func(v []string) string { return strings.Join(v, ", ") }
	switch n.Stage {
	case RebootPlan:
		detail := tr(lang, "reboot.expect", clock(n.ReportBy))
		if len(n.Unsafe) > 0 {
			detail += " " + tr(lang, "reboot.unsafe", list(n.Unsafe))
		}
		return tr(lang, "reboot.planned", clock(n.At)), detail
	case RebootSkip:
		return tr(lang, "reboot.skipped"), n.Reason
	case RebootFailed:
		return tr(lang, "reboot.failed"), n.Reason
	}
	parts := []string{tr(lang, "reboot.kernel", n.Kernel)}
	if len(n.Missing) > 0 {
		parts = append(parts, tr(lang, "reboot.missing", list(n.Missing)))
	} else {
		parts = append(parts, tr(lang, "reboot.all"))
	}
	if len(n.Recovered) > 0 {
		parts = append(parts, tr(lang, "reboot.recovered", list(n.Recovered)))
	}
	title := tr(lang, "reboot.back", human(lang, n.Downtime))
	if len(n.Missing) > 0 {
		title = tr(lang, "reboot.back_missing", len(n.Missing))
	}
	return title, strings.Join(parts, " ")
}
