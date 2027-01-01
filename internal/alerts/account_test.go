package alerts

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestAccountChangesSequence(t *testing.T) {
	h := &hook{}
	srv := httptest.NewServer(h)
	defer srv.Close()
	s := newTestService(t, Deps{})
	ctx := t.Context()
	ch, _ := s.CreateChannel(ctx, hookInput(srv.URL))
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindAccount, Severity: SeverityWarning, Channels: []string{ch.ID}}); err != nil {
		t.Fatal(err)
	}
	rec := audit.NewRecorder(s.deps.Store)
	op := func(name string, status int, details map[string]any) {
		rec.Record(ctx, audit.Entry{Source: "ui", Actor: "admin", IP: "203.0.113.7", Operation: name, Target: "panel-mcp", Status: status, Details: details})
	}
	seen := []string{}
	step := func(name string, want ...string) {
		t.Helper()
		s.accountChanges(ctx)
		_, resolved, _ := s.Incidents(ctx, 100)
		got := []string{}
		for _, i := range resolved {
			got = append(got, i.Title)
		}
		seen = append(seen, want...)
		slices.Sort(got)
		if !slices.Equal(got, slices.Sorted(slices.Values(seen))) {
			t.Fatalf("%s: incidents %q, want %q", name, got, seen)
		}
		if len(h.events()) != len(seen) {
			t.Fatalf("%s: sent %d, want %d", name, len(h.events()), len(seen))
		}
	}

	op("changePassword", 200, nil)
	op("disableTOTP", 200, nil)
	step("history before the first poll is not replayed")
	step("an empty pass")

	op("changePassword", 200, map[string]any{"revoke_api": true})
	step("password changed", "The administrator password was changed")
	_, resolved, _ := s.Incidents(ctx, 1)
	if r := resolved[0]; r.Detail != "API tokens and MCP connections were revoked. Done by admin from 203.0.113.7. If it was not you, change the password and revoke the sessions and tokens you do not know." || r.Link != "/settings#security" {
		t.Fatalf("password incident %+v", r)
	}

	op("disableTOTP", 403, nil)
	op("getAccount", 200, nil)
	op("changeUsername", 200, nil)
	step("a refused change and other ops stay quiet")

	op("disableTOTP", 200, nil)
	op("finishTOTPReplace", 200, map[string]any{"replaced": false})
	op("finishTOTPReplace", 200, map[string]any{"replaced": true})
	op("finishPasskeyRegistration", 200, map[string]any{"name": "laptop"})
	op("deletePasskey", 200, nil)
	op("regenerateRecoveryCodes", 200, nil)
	step("second factor changes",
		"Two-factor authentication was turned off", "Two-factor authentication was turned on", "The TOTP authenticator was replaced",
		`Passkey "laptop" was added`, "A passkey was deleted", "Recovery codes were replaced")

	op("createToken", 201, map[string]any{"name": "ci", "scopes": []string{"sites:write"}})
	op("updateToken", 200, map[string]any{"name": "ci", "scopes": []string{"sites:read", "*:read"}, "added": []string{"*:read"}})
	op("approveOAuthRequest", 200, map[string]any{"scopes": []string{"*:read"}})
	op("updateToken", 200, map[string]any{"name": "root", "scopes": []string{"*", "sudo"}, "added": []string{}})
	op("updateToken", 200, map[string]any{"name": "root", "scopes": []string{"*", "sudo", "sites:read"}, "added": []string{"sites:read"}})
	op("updateToken", 200, map[string]any{"name": "old", "scopes": []string{"*"}})
	op("pairApp", 201, map[string]any{"name": "laptop", "scopes": []string{"nodes:read", "alerts:read"}})
	op("pairApp", 410, map[string]any{"name": "laptop", "scopes": []string{"nodes:read", "backups:device"}})
	step("tokens without new wide scopes stay quiet")
	op("createBackupDevice", 409, map[string]any{"name": "PC"})
	op("createBackupDevice", 201, map[string]any{"name": "PC", "sources": 3})
	step("a computer that keeps backups", `The computer "PC" now keeps backups of this server`)

	op("createToken", 201, map[string]any{"name": "ops", "scopes": []string{"*", "sudo"}})
	op("updateToken", 200, map[string]any{"name": "ci", "scopes": []string{"sites:write", "*", "mcp:destructive"}, "added": []string{"sites:write", "mcp:destructive"}})
	op("approveOAuthRequest", 200, map[string]any{"scopes": []string{"*"}})
	op("createToken", 201, map[string]any{"name": "deploy", "scopes": []string{"*:write"}})
	op("pairApp", 201, map[string]any{"name": "laptop", "scopes": []string{"nodes:read", "backups:device"}})
	op("updateToken", 200, map[string]any{"name": "desk", "scopes": []string{"nodes:read", "backups:device"}, "added": []string{"backups:device"}})
	step("wide scopes alert", `The app on "laptop" was connected and may keep backups of this server`, `API token "desk" was given backups:device`,
		`API token "ops" was created with * sudo`, `API token "ci" was given mcp:destructive`,
		`MCP client "panel-mcp" was allowed with *`, `API token "deploy" was created with *:write`)
	_, resolved, _ = s.Incidents(ctx, 100)
	for _, r := range resolved {
		if strings.HasPrefix(r.Title, "The computer") {
			if r.Link != "/backups" {
				t.Fatalf("%q links to %q", r.Title, r.Link)
			}
			continue
		}
		if want := map[bool]string{true: "/tokens", false: "/settings#security"}[r.Title[:3] == "API" || r.Title[:3] == "MCP" || r.Title[:3] == "The" && r.Title[4:7] == "app"]; r.Link != want {
			t.Fatalf("%q links to %q", r.Title, r.Link)
		}
	}

	op("finishPasskeyLogin", 200, nil)
	op("finishPasskeySudo", 200, map[string]any{"clone_warning": false})
	op("finishPasskeyLogin", 401, map[string]any{"clone_warning": true})
	step("passkey use without a clone warning stays quiet")
	op("finishPasskeyLogin", 200, map[string]any{"clone_warning": true})
	step("clone warning at login", "A passkey may be cloned")
	op("finishPasskeySudo", 200, map[string]any{"clone_warning": true})
	step("clone warning at sudo", "A passkey may be cloned")

	restarted := NewService(s.deps)
	restarted.accountChanges(ctx)
	if _, resolved, _ := s.Incidents(ctx, 100); len(resolved) != len(seen) {
		t.Fatalf("a restart replayed changes: %d incidents", len(resolved))
	}
	op("disableTOTP", 200, nil)
	step("after a restart", "Two-factor authentication was turned off")

	rec.Record(ctx, audit.Entry{Source: "cli", Actor: "root", Operation: "console.reset2FA", Status: 200})
	s.consoleResets(ctx)
	s.accountChanges(ctx)
	if n := len(h.events()); n != len(seen) {
		t.Fatalf("a console reset went to the account rule: %d sent", n)
	}

	title, detail, _, ok := accountText("ru", auditRow("finishTOTPReplace", `{"replaced":true}`))
	if !ok || title != "Приложение TOTP заменено" || detail != "Сделал admin с адреса 203.0.113.7. Если это были не вы, смените пароль и отзовите незнакомые сессии и токены." {
		t.Fatalf("ru %q %q", title, detail)
	}
}

func auditRow(op, details string) db.AuditLog {
	return db.AuditLog{Operation: op, Details: details, Actor: "admin", IP: "203.0.113.7"}
}
