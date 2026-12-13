package reboot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/alerts"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	pendingKey  = "reboot.pending"
	DefaultLead = 15
	MaxLead     = 120
	BusyWait    = 10 * time.Minute
	ReturnWait  = 5 * time.Minute
	FailAfter   = 10 * time.Minute
	silenceFor  = 30 * time.Minute
	pollEvery   = 15 * time.Second
	settleEvery = 10 * time.Second
	rebootDelay = 2 * time.Second
	reportSlack = 10 * time.Minute
)

type Deps struct {
	Store      *store.Store
	Required   func(ctx context.Context) bool
	Busy       func(ctx context.Context, runID string) ([]string, error)
	Containers func(ctx context.Context) ([]string, error)
	Unsafe     func(ctx context.Context) []string
	Recovered  func(ctx context.Context, since time.Time) []string
	Notify     func(ctx context.Context, n alerts.RebootNotice)
	Silence    func(ctx context.Context, until time.Time) error
	Unsilence  func(ctx context.Context) error
	Reboot     func() error
	BootID     func() string
	Kernel     func() string
}

type Params struct {
	RunID        string
	JobID        string
	OnlyRequired bool
	Lead         int
}

type pending struct {
	RunID      string    `json:"run_id"`
	JobID      string    `json:"job_id"`
	Boot       string    `json:"boot_id"`
	At         time.Time `json:"at"`
	Containers []string  `json:"containers"`
}

type Service struct {
	d     Deps
	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) error
	after func(d time.Duration, f func())
	mu    sync.Mutex
	unit  time.Duration
	back  time.Duration
}

func New(d Deps) *Service {
	if d.Kernel == nil {
		d.Kernel = kernel
	}
	return &Service{d: d, now: time.Now, sleep: sleep, after: func(d time.Duration, f func()) { time.AfterFunc(d, f) }, unit: time.Minute, back: ReturnWait}
}

func (s *Service) SetWaits(leadUnit, returnWait time.Duration) {
	if leadUnit > 0 {
		s.unit = leadUnit
	}
	if returnWait > 0 {
		s.back = returnWait
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func kernel() string {
	raw, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(raw))
}

func (s *Service) reportBy(lead int) time.Duration {
	return time.Duration(lead)*s.unit + BusyWait + s.back + reportSlack
}

func (s *Service) notify(ctx context.Context, n alerts.RebootNotice) {
	if s.d.Notify != nil {
		s.d.Notify(context.WithoutCancel(ctx), n)
	}
}

func (s *Service) Run(ctx context.Context, p Params, out io.Writer) (func(ok bool), error) {
	if p.OnlyRequired && !s.d.Required(ctx) {
		fmt.Fprintln(out, "No reboot is required: nothing to do.")
		return nil, nil
	}
	start := s.now()
	at := start.Add(time.Duration(p.Lead) * s.unit)
	var unsafe []string
	if s.d.Unsafe != nil {
		unsafe = s.d.Unsafe(ctx)
	}
	s.notify(ctx, alerts.RebootNotice{Stage: alerts.RebootPlan, RunID: p.RunID, JobID: p.JobID, At: at, ReportBy: start.Add(s.reportBy(p.Lead)), Unsafe: unsafe})
	if len(unsafe) > 0 {
		fmt.Fprintf(out, "PostgreSQL with fsync or full_page_writes off: %s\n", strings.Join(unsafe, ", "))
	}
	if p.Lead > 0 {
		fmt.Fprintf(out, "The server reboots at %s. Cancel this run to keep it running.\n", at.Format(time.RFC3339))
		if err := s.sleep(ctx, at.Sub(start)); err != nil {
			fmt.Fprintln(out, "Canceled: no reboot.")
			return nil, err
		}
	}
	if reason := s.waitIdle(ctx, p.RunID, out); reason != "" {
		if ctx.Err() != nil {
			fmt.Fprintln(out, "Canceled: no reboot.")
			return nil, ctx.Err()
		}
		s.notify(ctx, alerts.RebootNotice{Stage: alerts.RebootSkip, RunID: p.RunID, JobID: p.JobID, Reason: reason})
		return nil, errors.New(reason)
	}
	list, err := s.d.Containers(ctx)
	if err != nil {
		fmt.Fprintf(out, "Running containers are unknown (%v): the report will not list missing ones.\n", err)
	}
	rec := pending{RunID: p.RunID, JobID: p.JobID, Boot: s.d.BootID(), At: s.now().UTC(), Containers: list}
	if err := s.save(ctx, rec); err != nil {
		return nil, fmt.Errorf("save the reboot record: %w", err)
	}
	if s.d.Silence != nil {
		if err := s.d.Silence(ctx, rec.At.Add(silenceFor)); err != nil {
			slog.Warn("silence alerts for the reboot", "err", err)
		}
	}
	fmt.Fprintf(out, "Rebooting now. %d containers were running.\n", len(list))
	return func(ok bool) {
		if !ok {
			s.fail(context.Background(), rec, "the run did not finish as succeeded")
			return
		}
		s.reboot(rec)
	}, nil
}

func (s *Service) waitIdle(ctx context.Context, runID string, out io.Writer) string {
	deadline := s.now().Add(BusyWait)
	shown := ""
	for {
		work, err := s.d.Busy(ctx, runID)
		if err != nil {
			return "running work is unknown: " + err.Error()
		}
		if len(work) == 0 {
			return ""
		}
		line := strings.Join(work, ", ")
		if line != shown {
			fmt.Fprintf(out, "Waiting for: %s\n", line)
			shown = line
		}
		if !s.now().Before(deadline) {
			return "still running after " + BusyWait.String() + ": " + line
		}
		if err := s.sleep(ctx, pollEvery); err != nil {
			return err.Error()
		}
	}
}

func (s *Service) reboot(rec pending) {
	s.after(rebootDelay, func() {
		ctx := context.Background()
		if err := s.d.Reboot(); err != nil {
			s.fail(ctx, rec, "systemctl reboot: "+err.Error())
			return
		}
		s.after(FailAfter, func() { s.Resume(context.Background()) })
	})
}

func (s *Service) Resume(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.load(ctx)
	if !ok {
		return
	}
	if rec.Boot == s.d.BootID() {
		if left := FailAfter - s.now().Sub(rec.At); left > 0 {
			s.after(left, func() { s.Resume(context.Background()) })
			return
		}
		s.failLocked(ctx, rec, "the server did not reboot within "+FailAfter.String())
		return
	}
	back := s.now()
	missing := s.settle(ctx, rec.Containers)
	var recovered []string
	if s.d.Recovered != nil {
		recovered = s.d.Recovered(ctx, rec.At)
	}
	n := alerts.RebootNotice{Stage: alerts.RebootReport, RunID: rec.RunID, JobID: rec.JobID, Downtime: back.Sub(rec.At), Kernel: s.d.Kernel(), Missing: missing, Recovered: recovered}
	s.finish(ctx, rec, n, report(n))
}

func (s *Service) settle(ctx context.Context, want []string) []string {
	deadline := s.now().Add(s.back)
	for {
		have, err := s.d.Containers(ctx)
		var missing []string
		for _, c := range want {
			if err != nil || !slices.Contains(have, c) {
				missing = append(missing, c)
			}
		}
		if len(missing) == 0 || !s.now().Before(deadline) {
			return missing
		}
		if s.sleep(ctx, settleEvery) != nil {
			return missing
		}
	}
}

func (s *Service) fail(ctx context.Context, rec pending, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.load(ctx); !ok || cur.RunID != rec.RunID {
		return
	}
	s.failLocked(ctx, rec, reason)
}

func (s *Service) failLocked(ctx context.Context, rec pending, reason string) {
	n := alerts.RebootNotice{Stage: alerts.RebootFailed, RunID: rec.RunID, JobID: rec.JobID, Reason: reason}
	s.finish(ctx, rec, n, "\nNo reboot: "+reason+"\n")
}

func (s *Service) finish(ctx context.Context, rec pending, n alerts.RebootNotice, text string) {
	if err := s.d.Store.Q.DeleteSetting(ctx, pendingKey); err != nil {
		slog.Warn("clear the reboot record", "err", err)
		return
	}
	store.LogErr("append the reboot report", s.d.Store.Q.AppendCronRunOutput(ctx, db.AppendCronRunOutputParams{Output: text, ID: rec.RunID}))
	if s.d.Unsilence != nil {
		if err := s.d.Unsilence(ctx); err != nil {
			slog.Warn("end the reboot silence", "err", err)
		}
	}
	s.notify(ctx, n)
}

func report(n alerts.RebootNotice) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\nBack after %s, kernel %s.\n", n.Downtime.Round(time.Second), n.Kernel)
	if len(n.Missing) > 0 {
		fmt.Fprintf(&b, "Not running: %s\n", strings.Join(n.Missing, ", "))
	} else {
		b.WriteString("All containers that ran before the reboot are running.\n")
	}
	if len(n.Recovered) > 0 {
		fmt.Fprintf(&b, "PostgreSQL went through crash recovery: %s\n", strings.Join(n.Recovered, ", "))
	}
	return b.String()
}

func (s *Service) save(ctx context.Context, rec pending) error {
	return store.SaveJSON(ctx, s.d.Store.Q, pendingKey, rec)
}

func (s *Service) load(ctx context.Context) (pending, bool) {
	var rec pending
	ok, err := store.LoadJSON(ctx, s.d.Store.Q, pendingKey, &rec)
	if err != nil {
		slog.Warn("read the reboot record", "err", err)
		if errors.Is(err, store.ErrDamaged) {
			_ = s.d.Store.Q.DeleteSetting(ctx, pendingKey)
		}
		return rec, false
	}
	return rec, ok
}
