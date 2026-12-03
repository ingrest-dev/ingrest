package cron

import (
	"context"
	"errors"
	"io"
	"os/user"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/envvars"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func TestRebootJobSequence(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	var mu sync.Mutex
	var runs []RebootRun
	var finishedFirst []bool
	var active []string
	fail := error(nil)
	release := make(chan struct{})
	after := make(chan struct{}, 2)
	s.deps.Reboot = func(ctx context.Context, run RebootRun, out io.Writer) (func(ok bool), error) {
		_, _ = io.WriteString(out, "rebooting\n")
		mu.Lock()
		runs = append(runs, run)
		active = s.Active(run.RunID)
		err := fail
		mu.Unlock()
		<-release
		if err != nil {
			return nil, err
		}
		return func(ok bool) {
			r, _, err := s.RunDetail(context.Background(), run.RunID)
			mu.Lock()
			finishedFirst = append(finishedFirst, ok && err == nil && r.Status == "succeeded")
			mu.Unlock()
			after <- struct{}{}
		}, nil
	}

	j, err := s.Create(ctx, CronInput{Name: "reboot", Spec: CronSpec{Kind: "reboot", Schedule: "30 4 * * 0", Command: "rm -rf /", Timeout: 60, Overlap: "parallel"}, Env: []envvars.EnvVarInput{{Key: "A", Value: ptr("1")}}})
	if err != nil {
		t.Fatal(err)
	}
	if sp := j.Spec; sp.Lead != DefaultLead || sp.Command != "" || sp.Overlap != "skip" || sp.Timeout != DefaultLead*60+rebootMargin || len(j.Env) != 0 {
		t.Fatalf("normalized %+v env %+v", sp, j.Env)
	}
	if _, err := s.Create(ctx, CronInput{Name: "reboot 2", Spec: CronSpec{Kind: "reboot", Schedule: "@weekly"}}); !errors.Is(err, ErrReboot) {
		t.Fatalf("second reboot job: %v", err)
	}
	other, err := s.Create(ctx, CronInput{Name: "hello", Spec: CronSpec{Kind: "shell", Schedule: "@daily", Command: "true", Required: true, Lead: 5}})
	if err != nil || other.Spec.Lead != 0 || other.Spec.Required {
		t.Fatalf("shell job keeps reboot fields: %+v %v", other.Spec, err)
	}
	if _, err := s.Update(ctx, other.ID, CronInput{Name: "hello", Spec: CronSpec{Kind: "reboot", Schedule: "@daily"}}); !errors.Is(err, ErrReboot) {
		t.Fatalf("turning another job into a reboot: %v", err)
	}
	j, err = s.Update(ctx, j.ID, CronInput{Name: "reboot", Spec: CronSpec{Kind: "reboot", Schedule: "30 4 * * 0", Lead: 30, Required: true}})
	if err != nil || j.Spec.Lead != 30 || !j.Spec.Required || j.Spec.Timeout != 30*60+rebootMargin {
		t.Fatalf("update: %+v %v", j, err)
	}
	if _, err := s.Update(ctx, j.ID, CronInput{Name: "reboot", Spec: CronSpec{Kind: "reboot", Schedule: "@daily", Lead: 121}}); fieldOf(err) != "spec.lead" {
		t.Fatalf("lead 121: %v", err)
	}
	for _, sched := range []string{"*/5 * * * *", "@hourly", "0 4,10 * * *", "0,30 4 * * 0"} {
		if _, err := s.Update(ctx, j.ID, CronInput{Name: "reboot", Spec: CronSpec{Kind: "reboot", Schedule: sched}}); fieldOf(err) != "spec.schedule" {
			t.Fatalf("reboot every few hours %q: %v", sched, err)
		}
	}
	for _, sched := range []string{"0 4 * * *", "0 4,16 * * *", "@weekly", "0 4 1 1 *"} {
		if _, err := s.Update(ctx, j.ID, CronInput{Name: "reboot", Spec: CronSpec{Kind: "reboot", Schedule: sched, Lead: 30, Required: true}}); err != nil {
			t.Fatalf("reboot %q: %v", sched, err)
		}
	}
	if _, err := s.Trial(ctx, CronTrialInput{CronInput: CronInput{Name: "try", Spec: CronSpec{Kind: "reboot", Schedule: "@daily"}}}); fieldOf(err) != "spec.kind" {
		t.Fatalf("trial of a reboot: %v", err)
	}

	sh, _, err := s.Trigger(ctx, other.ID, "admin")
	if err != nil {
		t.Fatal(err)
	}
	wait(t, s, sh)
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	long, err := s.Create(ctx, CronInput{Name: "long", Spec: CronSpec{Kind: "shell", Schedule: "@daily", Command: "sleep 300", User: me.Username}})
	if err != nil {
		t.Fatal(err)
	}
	longRun, _, err := s.Trigger(ctx, long.ID, "admin")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; !slices.Contains(s.Active(""), "cron job long"); i++ {
		if i == 500 {
			t.Fatal("the long job did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	id, _, err := s.Trigger(ctx, j.ID, "admin")
	if err != nil {
		t.Fatal(err)
	}
	for range 200 {
		mu.Lock()
		n := len(runs)
		mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, _, err := s.Trigger(ctx, j.ID, "admin"); !errors.Is(err, ErrRunning) {
		t.Fatalf("second manual run: %v", err)
	}
	release <- struct{}{}
	if r := wait(t, s, id); r.Status != "succeeded" || r.ExitCode != nil || !strings.Contains(*r.Output, "rebooting") {
		t.Fatalf("run %+v", r)
	}
	_, _ = s.Cancel(ctx, longRun)
	wait(t, s, longRun)
	select {
	case <-after:
	case <-time.After(5 * time.Second):
		t.Fatal("the reboot step did not run after a succeeded run")
	}
	mu.Lock()
	if runs[0] != (RebootRun{RunID: id, JobID: j.ID, Required: true, Lead: 30}) || !slices.Equal(active, []string{"cron job long"}) || !slices.Equal(finishedFirst, []bool{true}) {
		t.Fatalf("runs %+v active %v after %v", runs, active, finishedFirst)
	}
	fail = errors.New("still running after 10m0s: backup daily")
	mu.Unlock()

	id, _, err = s.Trigger(ctx, j.ID, "admin")
	if err != nil {
		t.Fatal(err)
	}
	release <- struct{}{}
	if r := wait(t, s, id); r.Status != "failed" || !strings.Contains(r.Error, "backup daily") {
		t.Fatalf("skipped reboot %+v", r)
	}
	s.wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(finishedFirst) != 1 {
		t.Fatalf("reboot called after a failed run: %v", finishedFirst)
	}
}

func fieldOf(err error) string {
	var fe *fielderr.Error
	if errors.As(err, &fe) {
		return fe.Field
	}
	return ""
}
