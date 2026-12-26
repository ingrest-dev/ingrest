package cron

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os/user"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/envvars"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func newTestService(t *testing.T) *Service {
	t.Helper()
	st := storetest.Open(t)
	box, err := secrets.New(make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(Deps{Store: st, Box: box})
	t.Cleanup(s.wg.Wait)
	return s
}

func me(t *testing.T) string {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	return u.Username
}

func ptr[T any](v T) *T { return &v }

func wait(t *testing.T, s *Service, id string) *CronRun {
	t.Helper()
	for range 200 {
		r, _, err := s.RunDetail(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		active := s.runs[id] != nil
		s.mu.Unlock()
		if r.Status != "running" && !active {
			return r
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("run did not finish")
	return nil
}

func TestNormalize(t *testing.T) {
	bad := []CronInput{
		{Name: "a", Spec: CronSpec{Kind: "shell", Schedule: "* * *", Command: "true"}},
		{Name: "a", Spec: CronSpec{Kind: "shell", Schedule: "@every 1m", Command: "true"}},
		{Name: "a", Spec: CronSpec{Kind: "shell", Schedule: "@daily"}},
		{Name: "a", Spec: CronSpec{Kind: "http", Schedule: "@daily", URL: "ftp://x"}},
		{Name: "a", Spec: CronSpec{Kind: "container", Schedule: "@daily", Command: "true"}},
		{Name: "", Spec: CronSpec{Kind: "shell", Schedule: "@daily", Command: "true"}},
		{Name: "a", Spec: CronSpec{Kind: "shell", Schedule: "@daily", Command: "true"}, Env: []envvars.EnvVarInput{{Key: "A", Value: ptr("1")}, {Key: "A", Value: ptr("2")}}},
		{Name: "a", Spec: CronSpec{Kind: "backup", Schedule: "@daily", BackupSet: "main"}},
		{Name: "a", Spec: CronSpec{Kind: "cleanup", Schedule: "@daily"}},
		{Name: "a", Spec: CronSpec{Kind: "cleanup", Schedule: "@daily", Tasks: []string{"everything"}}},
	}
	for i, in := range bad {
		if err := normalize(&in); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
	ok := CronInput{Name: "backup", Spec: CronSpec{Kind: "http", Schedule: " 0  3 * * 1-5 ", URL: "https://example.com/hook", Command: "x"}}
	if err := normalize(&ok); err != nil {
		t.Fatal(err)
	}
	if ok.Spec.Schedule != "0 3 * * 1-5" || ok.Spec.Method != http.MethodGet || ok.Spec.Timeout != DefaultTimeout || ok.Spec.Overlap != "skip" || ok.Spec.Command != "" {
		t.Fatalf("%+v", ok.Spec)
	}
	cl := CronInput{Name: "clean", Spec: CronSpec{Kind: "cleanup", Schedule: "@weekly", Tasks: []string{"journal", "dangling"}, Command: "x", URL: "http://x"}}
	if err := normalize(&cl); err != nil || cl.Spec.Command != "" || cl.Spec.URL != "" {
		t.Fatalf("%+v %v", cl.Spec, err)
	}
	next, err := NextRuns("0 3 * * *", time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local), 2)
	if err != nil || len(next) != 2 || next[0].Day() != 2 || next[0].Hour() != 3 {
		t.Fatal(next, err)
	}
}

func TestEnvSecrets(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	j, err := s.Create(ctx, CronInput{Name: "job", Spec: CronSpec{Kind: "shell", Schedule: "@daily", Command: "true", User: me(t)}, Env: []envvars.EnvVarInput{{Key: "PLAIN", Value: ptr("v")}, {Key: "TOKEN", Value: ptr("s3cret"), Secret: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if j.Env[0].Value != "v" || j.Env[1].Value != "" || !j.Env[1].Secret || j.NextRun == nil || !j.Enabled {
		t.Fatalf("%+v", j)
	}
	if _, err := s.Create(ctx, CronInput{Name: "job", Spec: CronSpec{Kind: "shell", Schedule: "@daily", Command: "true"}}); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("duplicate name: %v", err)
	}
	if _, err := s.Update(ctx, j.ID, CronInput{Name: "job", Spec: j.Spec, Env: []envvars.EnvVarInput{{Key: "NEW"}}}); err == nil {
		t.Fatal("new variable without value accepted")
	}
	if _, err := s.Update(ctx, j.ID, CronInput{Name: "job2", Spec: j.Spec, Env: []envvars.EnvVarInput{{Key: "TOKEN", Secret: true}}}); err != nil {
		t.Fatal(err)
	}
	r, _ := s.row(ctx, j.ID)
	env, _ := s.env(r)
	if len(env) != 1 || env[0].Value != "s3cret" {
		t.Fatalf("%+v", env)
	}
	j, _ = s.SetEnabled(ctx, j.ID, false)
	if j.Enabled || j.NextRun != nil || j.Name != "job2" {
		t.Fatalf("%+v", j)
	}
}

func TestEnvEditSequence(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	in := CronInput{Name: "job", Spec: CronSpec{Kind: "shell", Schedule: "@daily", Command: "true", User: me(t)}}
	in.Env = []envvars.EnvVarInput{{Key: "TOKEN", Value: ptr("s3cret"), Secret: true}, {Key: "PLAIN", Value: ptr("v")}}
	j, err := s.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	check := func(token, plain string, secret bool) {
		t.Helper()
		r, err := s.row(ctx, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		env, err := s.env(r)
		if err != nil {
			t.Fatal(err)
		}
		if env[0].Value != token || env[0].Secret != secret || env[1].Value != plain {
			t.Fatalf("%+v", env)
		}
	}
	save := func(token, plain envvars.EnvVarInput) error {
		in.Env = []envvars.EnvVarInput{token, plain}
		_, err := s.Update(ctx, j.ID, in)
		return err
	}
	if err := save(envvars.EnvVarInput{Key: "TOKEN"}, envvars.EnvVarInput{Key: "PLAIN", Value: ptr("v")}); err == nil {
		t.Fatal("secret turned plain without a new value")
	}
	check("s3cret", "v", true)
	if err := save(envvars.EnvVarInput{Key: "TOKEN", Secret: true}, envvars.EnvVarInput{Key: "PLAIN", Value: ptr("")}); err != nil {
		t.Fatal(err)
	}
	check("s3cret", "", true)
	if err := save(envvars.EnvVarInput{Key: "TOKEN", Value: ptr("open")}, envvars.EnvVarInput{Key: "PLAIN", Value: ptr("line1\nline2")}); err != nil {
		t.Fatal(err)
	}
	check("open", "line1\nline2", false)
}

func TestShellRuns(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	u := me(t)
	j, err := s.Create(ctx, CronInput{Name: "echo", Spec: CronSpec{Kind: "shell", Schedule: "@daily", Command: `echo "token=$TOKEN"; pwd; exit 3`, User: u, Dir: "/tmp"}, Env: []envvars.EnvVarInput{{Key: "TOKEN", Value: ptr("s3cret"), Secret: true}}})
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := s.Trigger(ctx, j.ID, "admin")
	if err != nil {
		t.Fatal(err)
	}
	r := wait(t, s, id)
	if r.Status != "failed" || r.ExitCode == nil || *r.ExitCode != 3 || r.Actor != "admin" {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(*r.Output, "token=••••") || strings.Contains(*r.Output, "s3cret") || !strings.Contains(*r.Output, "/tmp") {
		t.Fatalf("output %q", *r.Output)
	}

	slow, err := s.Create(ctx, CronInput{Name: "slow", Spec: CronSpec{Kind: "shell", Schedule: "@daily", Command: "echo start; sleep 30", User: u, Timeout: 1}})
	if err != nil {
		t.Fatal(err)
	}
	id, _, _ = s.Trigger(ctx, slow.ID, "")
	if _, _, err := s.Trigger(ctx, slow.ID, ""); !errors.Is(err, ErrRunning) {
		t.Fatalf("overlap: %v", err)
	}
	if got, _ := s.Get(ctx, slow.ID); got.Running != 1 {
		t.Fatalf("running %d", got.Running)
	}
	if r := wait(t, s, id); r.Status != "timeout" || r.Duration > 10 || r.Duration < 0.9 {
		t.Fatalf("%+v", r)
	}

	id, _, _ = s.Trigger(ctx, slow.ID, "")
	time.Sleep(100 * time.Millisecond)
	if live, _, _ := s.RunDetail(ctx, id); !strings.Contains(*live.Output, "start") {
		t.Fatalf("live output %q", *live.Output)
	}
	if _, err := s.Cancel(ctx, id); err != nil {
		t.Fatal(err)
	}
	if r := wait(t, s, id); r.Status != "canceled" {
		t.Fatalf("%+v", r)
	}
	if _, err := s.Cancel(ctx, id); !errors.Is(err, ErrFinished) {
		t.Fatalf("cancel finished: %v", err)
	}
	runs, err := s.Runs(ctx, slow.ID, 10)
	if err != nil || len(runs) != 2 || runs[0].ID != id {
		t.Fatalf("%v %+v", err, runs)
	}
	got, _ := s.Get(ctx, slow.ID)
	if len(got.Recent) != 2 || got.Recent[1] != "canceled" || got.LastRun.ID != id {
		t.Fatalf("%+v", got)
	}
}

func TestHTTPRun(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if r.URL.Path == "/fail" {
			http.Error(w, "nope", http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte("pong"))
	}))
	defer srv.Close()
	s := newTestService(t)
	ctx := t.Context()
	j, err := s.Create(ctx, CronInput{Name: "ping", Spec: CronSpec{Kind: "http", Schedule: "@hourly", Method: "POST", URL: srv.URL + "/ok", Headers: []CronHeader{{Name: "Authorization", Value: "Bearer ${KEY}"}}}, Env: []envvars.EnvVarInput{{Key: "KEY", Value: ptr("abc123"), Secret: true}}})
	if err != nil {
		t.Fatal(err)
	}
	id, _, _ := s.Trigger(ctx, j.ID, "")
	r := wait(t, s, id)
	if r.Status != "succeeded" || auth != "Bearer abc123" || !strings.Contains(*r.Output, "200 OK") || !strings.Contains(*r.Output, "pong") {
		t.Fatalf("%+v %q", r, *r.Output)
	}
	j.Spec.URL = srv.URL + "/fail"
	if _, err := s.Update(ctx, j.ID, CronInput{Name: j.Name, Spec: j.Spec, Env: []envvars.EnvVarInput{{Key: "KEY", Secret: true}}}); err != nil {
		t.Fatal(err)
	}
	id, _, _ = s.Trigger(ctx, j.ID, "")
	if r := wait(t, s, id); r.Status != "failed" || !strings.Contains(r.Error, "502") {
		t.Fatalf("%+v", r)
	}
}

func TestMissedAndSchedule(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	j, err := s.Create(ctx, CronInput{Name: "hourly", Spec: CronSpec{Kind: "shell", Schedule: "@hourly", Command: "true", User: me(t)}})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Now().Add(3 * time.Hour) }
	s.missed(ctx)
	s.missed(ctx)
	runs, _ := s.Runs(ctx, j.ID, 10)
	if len(runs) != 1 || runs[0].Status != "missed" || runs[0].ScheduledAt == nil {
		t.Fatalf("%+v", runs)
	}
	if _, err := s.Delete(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, j.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestMissedFollowsTheHostZone(t *testing.T) {
	old := time.Local
	t.Cleanup(func() { time.Local = old })
	for _, hours := range []int{-7, 0, 1, 3} {
		time.Local = time.FixedZone("test", hours*3600)
		s := newTestService(t)
		ctx := t.Context()
		created := time.Now().In(time.Local)
		j, err := s.Create(ctx, CronInput{Name: "daily", Spec: CronSpec{Kind: "shell", Schedule: "0 4 * * *", Command: "true", User: me(t)}})
		if err != nil {
			t.Fatal(err)
		}
		at := time.Date(created.Year(), created.Month(), created.Day()+2, 4, 0, 0, 0, time.Local)
		ran := db.InsertFinishedCronRunParams{ID: "0192d5c4-7a50-7000-8000-0000000000aa", JobID: j.ID, Trigger: "schedule", Status: "succeeded", ScheduledAt: sql.NullTime{Time: at.UTC(), Valid: true}, StartedAt: at.UTC(), FinishedAt: sql.NullTime{Time: at.UTC(), Valid: true}}
		if err := s.deps.Store.Q.InsertFinishedCronRun(ctx, ran); err != nil {
			t.Fatal(err)
		}
		for _, step := range []struct {
			after time.Duration
			want  int
		}{{time.Hour, 1}, {8 * time.Hour, 1}, {23 * time.Hour, 1}, {24*time.Hour + 5*time.Minute, 2}} {
			s.now = func() time.Time { return at.Add(step.after) }
			s.missed(ctx)
			runs, err := s.Runs(ctx, j.ID, 10)
			if err != nil || len(runs) != step.want {
				t.Fatalf("UTC%+d, %s after the run: %d runs, want %d (%v)", hours, step.after, len(runs), step.want, err)
			}
		}
		runs, _ := s.Runs(ctx, j.ID, 10)
		if !slices.ContainsFunc(runs, func(r CronRun) bool {
			return r.Status == "missed" && r.ScheduledAt != nil && r.ScheduledAt.Equal(at.AddDate(0, 0, 1))
		}) {
			t.Fatalf("UTC%+d: the missed run is not at 04:00 local: %+v", hours, runs)
		}
	}
}

type fakeBackups struct{ ran, held string }

func (f *fakeBackups) SetName(_ context.Context, id string) (string, error) {
	if id != "0192d5c4-7a50-7000-8000-000000000001" {
		return "", errors.New("not found")
	}
	return "Main", nil
}

func (f *fakeBackups) ScheduleHeld(context.Context) string { return f.held }

func (f *fakeBackups) RunAndWait(_ context.Context, id, _ string, out io.Writer) error {
	f.ran = id
	_, _ = io.WriteString(out, "snapshot saved\n")
	return nil
}

func TestBackupAndCleanupKinds(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	fb := &fakeBackups{}
	var tasks []string
	s.deps.Backups = fb
	s.deps.Cleanup = func(_ context.Context, ts []string, out io.Writer) error {
		tasks = ts
		_, _ = io.WriteString(out, "freed 1 MiB\n")
		return errors.New("journal: failed")
	}
	if _, err := s.Create(ctx, CronInput{Name: "bad", Spec: CronSpec{Kind: "backup", Schedule: "@daily", BackupSet: "0192d5c4-7a50-7000-8000-000000000002"}}); err == nil {
		t.Fatal("unknown backup set accepted")
	}
	b, err := s.Create(ctx, CronInput{Name: "backup", Spec: CronSpec{Kind: "backup", Schedule: "@daily", BackupSet: "0192d5c4-7a50-7000-8000-000000000001"}})
	if err != nil {
		t.Fatal(err)
	}
	fb.held = "paused since the restore"
	row, err := s.deps.Store.Q.GetCronJob(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	id, err := s.start(ctx, row, "schedule", "", &at)
	if err != nil {
		t.Fatal(err)
	}
	if r := wait(t, s, id); r.Status != "skipped" || r.Error != fb.held || fb.ran != "" {
		t.Fatalf("scheduled backup under the hold %+v, ran %q", r, fb.ran)
	}
	id, _, err = s.Trigger(ctx, b.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if r := wait(t, s, id); r.Status != "succeeded" || !strings.Contains(*r.Output, "snapshot saved") || fb.ran == "" {
		t.Fatalf("%+v", r)
	}
	c, err := s.Create(ctx, CronInput{Name: "clean", Spec: CronSpec{Kind: "cleanup", Schedule: "@daily", Tasks: []string{"journal"}}})
	if err != nil {
		t.Fatal(err)
	}
	id, _, _ = s.Trigger(ctx, c.ID, "")
	if r := wait(t, s, id); r.Status != "failed" || !strings.Contains(r.Error, "journal: failed") || len(tasks) != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestTrial(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	u := me(t)
	j, err := s.Create(ctx, CronInput{Name: "stored", Spec: CronSpec{Kind: "shell", Schedule: "@daily", Command: "true", User: u}, Env: []envvars.EnvVarInput{{Key: "TOKEN", Value: ptr("s3cret"), Secret: true}}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Trial(ctx, CronTrialInput{ID: j.ID, CronInput: CronInput{Name: "stored", Spec: CronSpec{Kind: "shell", Schedule: "@daily", Command: `echo "token=$TOKEN"; exit 2`, User: u}, Env: []envvars.EnvVarInput{{Key: "TOKEN", Secret: true}}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode == nil || *res.ExitCode != 2 || res.Output != "token=••••\n" {
		t.Fatalf("%+v", res)
	}
	slow, err := s.Trial(ctx, CronTrialInput{CronInput: CronInput{Name: "slow", Spec: CronSpec{Kind: "shell", Schedule: "@daily", Command: "sleep 5", User: u, Timeout: 1}}})
	if err != nil || slow.Error == "" || slow.ExitCode != nil {
		t.Fatalf("%+v %v", slow, err)
	}
	if _, err := s.Trial(ctx, CronTrialInput{CronInput: CronInput{Name: "c", Spec: CronSpec{Kind: "cleanup", Schedule: "@daily", Tasks: []string{"journal"}}}}); err == nil {
		t.Fatal("cleanup trial accepted")
	}
	runs, _ := s.Runs(ctx, j.ID, 10)
	if len(runs) != 0 {
		t.Fatalf("trial stored runs %d", len(runs))
	}
}

func TestHTTPRedirectDropsSecrets(t *testing.T) {
	var got string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Api-Key")
	}))
	defer other.Close()
	code := http.StatusFound
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, code)
	}))
	defer first.Close()
	env := []envvars.Entry{{Key: "KEY", Value: "s3cret", Secret: true}}
	sp := CronSpec{Kind: "http", Method: "GET", URL: first.URL, Headers: []CronHeader{{Name: "X-Api-Key", Value: "${KEY}"}}}
	if _, err := runHTTP(context.Background(), sp, env, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatalf("header forwarded to another host: %q", got)
	}
	code = http.StatusTemporaryRedirect
	sp.Method, sp.Body = "POST", "token=${KEY}"
	if _, err := runHTTP(context.Background(), sp, env, io.Discard); err == nil || !strings.Contains(err.Error(), "request body") {
		t.Fatalf("body resent to another host: %v", err)
	}
}

func TestCancelAgreesWithTheRecordedStatus(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	j, err := s.Create(ctx, CronInput{Name: "short", Spec: CronSpec{Kind: "shell", Schedule: "@daily", Command: "sleep 0.2", User: me(t), Timeout: 10}})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		id, _, err := s.Trigger(ctx, j.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		tx, err := s.deps.Store.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(600 * time.Millisecond)
		_, cancelErr := s.Cancel(ctx, id)
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		r := wait(t, s, id)
		switch {
		case cancelErr == nil && r.Status != "canceled":
			t.Fatalf("cancel accepted, run recorded as %s", r.Status)
		case errors.Is(cancelErr, ErrFinished) && r.Status != "succeeded":
			t.Fatalf("cancel refused, run recorded as %s", r.Status)
		case cancelErr != nil && !errors.Is(cancelErr, ErrFinished):
			t.Fatal(cancelErr)
		}
		if _, err := s.Cancel(ctx, id); !errors.Is(err, ErrFinished) {
			t.Fatalf("cancel after the end: %v", err)
		}
	}
}

func TestWorkThatEndsAtTheDeadlineKeepsItsResult(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	var result error
	s.deps.Cleanup = func(ctx context.Context, _ []string, out io.Writer) error {
		<-ctx.Done()
		_, _ = io.WriteString(out, "freed 1 MiB\n")
		return result
	}
	j, err := s.Create(ctx, CronInput{Name: "clean", Spec: CronSpec{Kind: "cleanup", Schedule: "@daily", Tasks: []string{"journal"}, Timeout: 1}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		result error
		status string
	}{{nil, "succeeded"}, {context.DeadlineExceeded, "timeout"}, {nil, "succeeded"}} {
		result = c.result
		id, _, err := s.Trigger(ctx, j.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		if r := wait(t, s, id); r.Status != c.status || !strings.Contains(*r.Output, "freed") {
			t.Fatalf("returned %v: %+v", c.result, r)
		}
	}
}

func TestRebootCutByAShutdownDoesNotReboot(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	base, shutdown := context.WithCancel(ctx)
	defer shutdown()
	s.mu.Lock()
	s.base = base
	s.mu.Unlock()
	decided := make(chan bool, 1)
	s.deps.Reboot = func(_ context.Context, _ RebootRun, out io.Writer) (func(ok bool), error) {
		_, _ = io.WriteString(out, "Rebooting now.\n")
		shutdown()
		return func(ok bool) { decided <- ok }, nil
	}
	j, err := s.Create(ctx, CronInput{Name: "reboot", Spec: CronSpec{Kind: "reboot", Schedule: "30 4 * * 0"}})
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := s.Trigger(ctx, j.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if r := wait(t, s, id); r.Status != "failed" || !strings.Contains(r.Error, "shutdown") {
		t.Fatalf("%+v", r)
	}
	if <-decided {
		t.Fatal("reboot went ahead during a shutdown")
	}
}
