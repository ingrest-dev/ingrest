package alerts

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSilenceHoldsNewIncidents(t *testing.T) {
	var mu sync.Mutex
	targets := []ContainerTarget{{ID: "a", Name: "app1", State: "exited", OOMKilled: true, ExitCode: 137}}
	s := newTestService(t, Deps{Containers: func(context.Context) ([]ContainerTarget, error) {
		mu.Lock()
		defer mu.Unlock()
		return append([]ContainerTarget(nil), targets...), nil
	}})
	ctx := t.Context()
	now := time.Date(2026, 11, 3, 4, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindOOM, Severity: SeverityWarning}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindDisk, Severity: SeverityWarning, Params: AlertRuleParams{Threshold: 85}}); err != nil {
		t.Fatal(err)
	}
	set := func(v ...ContainerTarget) {
		mu.Lock()
		targets = v
		mu.Unlock()
	}
	firing := func(step string, want ...string) {
		t.Helper()
		s.Evaluate(ctx)
		list, _, err := s.Incidents(ctx, 50)
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, inc := range list {
			got = append(got, inc.Key)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s: firing %v, want %v", step, got, want)
		}
	}

	firing("before", "app1")
	if err := s.Silence(ctx, now.Add(30*time.Minute), "reboot"); err != nil {
		t.Fatal(err)
	}
	set(ContainerTarget{ID: "a", Name: "app1", State: "exited", OOMKilled: true, ExitCode: 137}, ContainerTarget{ID: "b", Name: "app2", State: "exited", OOMKilled: true, ExitCode: 137})
	firing("silenced", "app1")
	set(ContainerTarget{ID: "b", Name: "app2", State: "exited", OOMKilled: true, ExitCode: 137})
	firing("open incident resolves while silenced")
	now = now.Add(31 * time.Minute)
	firing("silence expired", "app2")

	set()
	firing("cleared")
	if err := s.Silence(ctx, now.Add(time.Hour), "reboot"); err != nil {
		t.Fatal(err)
	}
	set(ContainerTarget{ID: "c", Name: "app3", State: "exited", OOMKilled: true, ExitCode: 137})
	firing("silenced again")
	if err := s.Unsilence(ctx); err != nil {
		t.Fatal(err)
	}
	firing("unsilenced", "app3")
}

func TestRebootNotices(t *testing.T) {
	var mu sync.Mutex
	fail := 0
	var titles []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if fail > 0 {
			fail--
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		h := &hook{}
		h.ServeHTTP(w, r)
		titles = append(titles, h.msgs[0].Title+" | "+h.msgs[0].Text)
	}))
	defer srv.Close()
	s := newTestService(t, Deps{})
	s.retry = 5 * time.Millisecond
	ctx := t.Context()
	ch, err := s.CreateChannel(ctx, hookInput(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindReboot, Severity: SeverityCrit, Channels: []string{ch.ID}}); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 3, 4, 15, 0, 0, time.UTC)
	sent := func(step string, n int, want string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if len(titles) != n || (n > 0 && !strings.Contains(titles[n-1], want)) {
			t.Fatalf("%s: messages %q, want %d with %q", step, titles, n, want)
		}
	}

	s.Reboot(ctx, RebootNotice{Stage: RebootPlan, RunID: "r1", JobID: "j1", At: at, ReportBy: at.Add(20 * time.Minute), Unsafe: []string{"main"}})
	sent("planned", 1, "fsync or full_page_writes off: main")

	mu.Lock()
	fail = 1
	mu.Unlock()
	s.Reboot(ctx, RebootNotice{Stage: RebootSkip, RunID: "r1", Reason: "a backup is running"})
	sent("a failed skip notice is not retried", 1, "")

	mu.Lock()
	fail = 2
	mu.Unlock()
	s.Reboot(ctx, RebootNotice{Stage: RebootReport, RunID: "r2", JobID: "j1", Downtime: 95 * time.Second, Kernel: "6.12.0", Missing: []string{"kuma"}, Recovered: []string{"main"}})
	sent("report retried until delivered", 2, "Not running: kuma. PostgreSQL went through crash recovery: main.")

	_, resolved, err := s.Incidents(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	notified := 0
	for _, inc := range resolved {
		if inc.Link != "/cron?job=j1" && inc.Link != "/cron" {
			t.Fatalf("link %q", inc.Link)
		}
		if inc.NotifiedAt != nil {
			notified++
		}
	}
	if len(resolved) != 3 || notified != 2 {
		t.Fatalf("incidents %d notified %d", len(resolved), notified)
	}
}

func TestRebootTexts(t *testing.T) {
	title, detail := rebootText("ru", time.UTC, RebootNotice{Stage: RebootReport, Downtime: 2 * time.Minute, Kernel: "6.12"})
	if !strings.Contains(title, "простой") || !strings.Contains(detail, "Все контейнеры") {
		t.Fatalf("%q %q", title, detail)
	}
	title, _ = rebootText("en", time.UTC, RebootNotice{Stage: RebootReport, Missing: []string{"a", "b"}})
	if title != "The server is back after a reboot; containers that did not return: 2" {
		t.Fatal(title)
	}
	long := strings.Repeat("контейнер ", 100)
	s := newTestService(t, Deps{})
	if _, err := s.CreateRule(t.Context(), AlertRuleInput{Kind: KindReboot, Severity: SeverityInfo}); err != nil {
		t.Fatal(err)
	}
	s.Reboot(t.Context(), RebootNotice{Stage: RebootSkip, RunID: "x", Reason: long})
	_, resolved, _ := s.Incidents(t.Context(), 10)
	if len(resolved) != 1 || !strings.HasPrefix(long, resolved[0].Detail) || len([]rune(resolved[0].Detail)) != 600 {
		t.Fatalf("detail cut %d runes", len([]rune(resolved[0].Detail)))
	}
}
