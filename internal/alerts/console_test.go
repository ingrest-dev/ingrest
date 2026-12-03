package alerts

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestConsoleResetsSequence(t *testing.T) {
	h := &hook{}
	srv := httptest.NewServer(h)
	defer srv.Close()
	s := newTestService(t, Deps{})
	ctx := t.Context()
	ch, _ := s.CreateChannel(ctx, hookInput(srv.URL))
	rule, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindConsole, Severity: SeverityCrit, Channels: []string{ch.ID}})
	if err != nil {
		t.Fatal(err)
	}
	rec := audit.NewRecorder(s.deps.Store)
	titles := func() []string {
		_, resolved, _ := s.Incidents(ctx, 50)
		out := []string{}
		for _, i := range resolved {
			out = append(out, i.Title+" | "+i.Detail)
		}
		return out
	}

	s.consoleResets(ctx)
	if got := titles(); len(got) != 0 {
		t.Fatalf("empty audit fired %v", got)
	}

	rec.Record(ctx, audit.Entry{Source: "cli", Actor: "root", Operation: "getSites", Status: 200})
	rec.Record(ctx, audit.Entry{Source: "ui", Actor: "admin", Operation: "console.resetPassword", Status: 200})
	s.consoleResets(ctx)
	if got := titles(); len(got) != 0 {
		t.Fatalf("local socket call or ui entry fired %v", got)
	}

	rec.Record(ctx, audit.Entry{Source: "cli", Actor: "alice", IP: "198.51.100.4", Operation: "console.resetPassword", Status: 200})
	s.consoleResets(ctx)
	got := titles()
	if len(got) != 1 || got[0] != "The administrator password was reset from the server console | Run by alice from 198.51.100.4. If it was not you, the server is compromised: someone has root on it." {
		t.Fatalf("reset password %v", got)
	}
	if len(h.events()) != 1 {
		t.Fatalf("sent %v", h.events())
	}

	s.consoleResets(ctx)
	if got := titles(); len(got) != 1 || len(h.events()) != 1 {
		t.Fatalf("second pass fired again %v %v", got, h.events())
	}

	rec.Record(ctx, audit.Entry{Source: "cli", Actor: "root", Operation: "console.reset2FA", Status: 200})
	rec.Record(ctx, audit.Entry{Source: "cli", Actor: "root", Operation: "console.firewallReset", Status: 200})
	s.consoleResets(ctx)
	if got := titles(); len(got) != 3 || len(h.events()) != 3 {
		t.Fatalf("two more resets %v %v", got, h.events())
	}

	if _, err := s.UpdateRule(ctx, rule.ID, AlertRuleInput{Kind: KindConsole, Severity: SeverityCrit, Channels: []string{ch.ID}, Enabled: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	rec.Record(ctx, audit.Entry{Source: "cli", Actor: "root", Operation: "console.panelListenReset", Status: 200})
	s.consoleResets(ctx)
	if got := titles(); len(got) != 3 {
		t.Fatalf("disabled rule fired %v", got)
	}
	if _, err := s.UpdateRule(ctx, rule.ID, AlertRuleInput{Kind: KindConsole, Severity: SeverityCrit, Channels: []string{ch.ID}, Enabled: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	s.consoleResets(ctx)
	if got := titles(); len(got) != 3 {
		t.Fatalf("re-enabled rule replayed an old reset %v", got)
	}

	if _, err := s.deps.Store.DB.ExecContext(ctx, "ALTER TABLE alert_incidents RENAME TO alert_incidents_away"); err != nil {
		t.Fatal(err)
	}
	rec.Record(ctx, audit.Entry{Source: "cli", Actor: "root", Operation: "console.reset2FA", Status: 200})
	s.consoleResets(ctx)
	if _, err := s.deps.Store.DB.ExecContext(ctx, "ALTER TABLE alert_incidents_away RENAME TO alert_incidents"); err != nil {
		t.Fatal(err)
	}
	if got := titles(); len(got) != 3 {
		t.Fatalf("failed write %v", got)
	}
	s.consoleResets(ctx)
	if got := titles(); len(got) != 4 || len(h.events()) != 4 {
		t.Fatalf("reset lost after a failed incident write %v %v", got, h.events())
	}

	second, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindConsole, Severity: SeverityWarning, Channels: []string{ch.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.deps.Store.DB.ExecContext(ctx, "CREATE TRIGGER fail_second BEFORE INSERT ON alert_incidents WHEN NEW.rule_id = '"+second.ID+"' BEGIN SELECT RAISE(ABORT, 'boom'); END"); err != nil {
		t.Fatal(err)
	}
	rec.Record(ctx, audit.Entry{Source: "cli", Actor: "root", Operation: "console.firewallReset", Status: 200})
	s.consoleResets(ctx)
	if got := titles(); len(got) != 4 || len(h.events()) != 4 {
		t.Fatalf("one rule failed, the other still fired %v %v", got, h.events())
	}
	if _, err := s.deps.Store.DB.ExecContext(ctx, "DROP TRIGGER fail_second"); err != nil {
		t.Fatal(err)
	}
	s.consoleResets(ctx)
	if got := titles(); len(got) != 6 || len(h.events()) != 6 {
		t.Fatalf("retry after a partial failure %v %v", got, h.events())
	}
	s.consoleResets(ctx)
	if got := titles(); len(got) != 6 || len(h.events()) != 6 {
		t.Fatalf("pass after the retry fired again %v %v", got, h.events())
	}

	title, detail := consoleText("ru", db.AuditLog{Operation: "console.panelListenReset", Actor: "root"})
	if title != "Настройки адресов панели сброшены из консоли сервера" || !strings.HasPrefix(detail, "Запустил root. ") {
		t.Fatalf("ru %q %q", title, detail)
	}
	if title, _ := consoleText("en", db.AuditLog{Operation: "console.somethingNew"}); title != "Server console: somethingNew" {
		t.Fatalf("unknown op %q", title)
	}
}
