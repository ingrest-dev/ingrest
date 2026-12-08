package alerts

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestSSHExceptNormalize(t *testing.T) {
	for in, want := range map[string]string{
		" deploy ":           "deploy",
		"10.0.0.7":           "10.0.0.7",
		"10.1.2.3/8":         "10.0.0.0/8",
		"::ffff:192.0.2.1":   "192.0.2.1",
		"2001:db8::1/32":     "2001:db8::/32",
		"ci@192.0.2.0/24":    "ci@192.0.2.0/24",
		"ci@192.0.2.9":       "ci@192.0.2.9",
		"svc$":               "svc$",
		"deploy-bot.prod_01": "deploy-bot.prod_01",
	} {
		if got, err := normalizeExcept(in, sshUserName); err != nil || got != want {
			t.Fatalf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"", "@10.0.0.0/8", "ci@", "ci@nothost", "bad user", "10.0.0.0/33", "a@b@c", "fe80::1%eth0"} {
		if got, err := normalizeExcept(in, sshUserName); err == nil {
			t.Fatalf("%q accepted as %q", in, got)
		}
	}
}

func TestSSHLoginSequence(t *testing.T) {
	h := &hook{}
	srv := httptest.NewServer(h)
	defer srv.Close()
	keys := map[string]string{"SHA256:lap": "laptop", "SHA256:anon": ""}
	s := newTestService(t, Deps{SSHKeyName: func(user, fp string) (string, bool) {
		name, ok := keys[fp]
		return name, ok && user == "root"
	}})
	s.seededOnce.Do(func() { close(s.seeded) })
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	ctx := t.Context()
	ch, _ := s.CreateChannel(ctx, hookInput(srv.URL))
	rule, err := s.CreateRule(ctx, AlertRuleInput{
		Kind: KindSSHLogin, Severity: SeverityWarning, Channels: []string{ch.ID},
		Params: AlertRuleParams{Target: "x", Except: []string{"deploy", "10.9.0.0/16", "ci@192.0.2.0/24", "deploy"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rule.Params.Mode != SSHNewIP || !slices.Equal(rule.Params.Except, []string{"deploy", "10.9.0.0/16", "ci@192.0.2.0/24"}) || rule.Params.Target != "" ||
		rule.Expression != "ssh.login.new_ip unless deploy, 10.9.0.0/16, ci@192.0.2.0/24" {
		t.Fatalf("rule %+v", rule)
	}
	var seen []string
	login := func(name string, l SSHLogin, want ...string) {
		t.Helper()
		now = now.Add(time.Minute)
		l.At = now
		if err := s.SSHLogin(ctx, l); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_, resolved, _ := s.Incidents(ctx, 200)
		got := []string{}
		for _, i := range resolved {
			got = append(got, i.Title+" | "+i.Detail)
		}
		seen = append(seen, want...)
		slices.Sort(got)
		if !slices.Equal(got, slices.Sorted(slices.Values(seen))) {
			t.Fatalf("%s: incidents\n%q\nwant\n%q", name, got, seen)
		}
		if len(h.events()) != len(seen) {
			t.Fatalf("%s: sent %d, want %d", name, len(h.events()), len(seen))
		}
	}
	key := func(fp string) SSHLogin {
		return SSHLogin{User: "root", IP: "198.51.100.1", Method: "publickey", KeyType: "ED25519", Fingerprint: fp}
	}
	tail := " If it was not you, remove the key or change the password and check the users and keys on the SSH page."

	primed := key("SHA256:lap")
	primed.Prime, primed.IP = true, "198.51.100.9"
	login("a primed login only learns the address", primed)
	login("a known address from priming stays quiet", SSHLogin{User: "root", IP: "198.51.100.9", Method: "publickey", Fingerprint: "SHA256:lap"})
	login("first login from an address", key("SHA256:lap"),
		"SSH login: root from 198.51.100.1 | Key laptop (ED25519). The first login of this user from this address."+tail)
	login("the same address again", key("SHA256:anon"))
	other := key("SHA256:anon")
	other.User = "admin"
	login("the same address, another user", other,
		"SSH login: admin from 198.51.100.1 | A key not in authorized_keys (ED25519 SHA256:anon). The first login of this user from this address."+tail)
	login("an excepted user", SSHLogin{User: "deploy", IP: "203.0.113.5", Method: "publickey", Fingerprint: "SHA256:x"})
	login("an excepted network", SSHLogin{User: "root", IP: "10.9.4.4", Method: "password"})
	login("an excepted user@CIDR", SSHLogin{User: "ci", IP: "192.0.2.77", Method: "publickey"})
	login("user@CIDR does not cover other users", SSHLogin{User: "root", IP: "192.0.2.77", Method: "password"},
		"SSH login: root from 192.0.2.77 | By password. The first login of this user from this address."+tail)
	login("user@CIDR does not cover other networks", SSHLogin{User: "ci", IP: "203.0.113.8", Method: "keyboard-interactive/pam"},
		"SSH login: ci from 203.0.113.8 | Method keyboard-interactive/pam. The first login of this user from this address."+tail)

	every, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindSSHLogin, Severity: SeverityCrit, Channels: []string{ch.ID}, Params: AlertRuleParams{Mode: SSHEvery, Except: []string{"ci"}}})
	if err != nil {
		t.Fatal(err)
	}
	login("a known address alerts only the every rule", key("SHA256:anon"),
		"SSH login: root from 198.51.100.1 | A key without a name (ED25519 SHA256:anon)."+tail)
	login("an address excepted by the every rule only", SSHLogin{User: "deploy", IP: "203.0.113.5", Method: "publickey"},
		"SSH login: deploy from 203.0.113.5 | Method publickey."+tail)
	login("a new address alerts both rules", SSHLogin{User: "root", IP: "2001:db8::5", Method: "password"},
		"SSH login: root from 2001:db8::5 | By password. The first login of this user from this address."+tail,
		"SSH login: root from 2001:db8::5 | By password. The first login of this user from this address."+tail)
	login("a console login alerts in both modes", SSHLogin{User: "root", Method: "console", TTY: "tty1"},
		"Console login: root on tty1 | Someone signed in at the server console or the hosting provider's web console.",
		"Console login: root on tty1 | Someone signed in at the server console or the hosting provider's web console.")
	login("a console login of an excepted user", SSHLogin{User: "deploy", Method: "console", TTY: "tty2"},
		"Console login: deploy on tty2 | Someone signed in at the server console or the hosting provider's web console.")

	if _, err := s.UpdateRule(ctx, every.ID, AlertRuleInput{Kind: KindSSHLogin, Severity: SeverityCrit, Channels: []string{ch.ID}, Params: AlertRuleParams{Mode: SSHEvery}, Enabled: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateRule(ctx, rule.ID, AlertRuleInput{Kind: KindSSHLogin, Severity: SeverityWarning, Channels: []string{ch.ID}, Enabled: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	login("with the rules off an address is still learned", SSHLogin{User: "root", IP: "198.51.100.50", Method: "password"})
	if _, err := s.UpdateRule(ctx, rule.ID, AlertRuleInput{Kind: KindSSHLogin, Severity: SeverityWarning, Channels: []string{ch.ID}, Enabled: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	login("the address learned while off stays quiet", SSHLogin{User: "root", IP: "198.51.100.50", Method: "password"})

	_, resolved, _ := s.Incidents(ctx, 1)
	if !strings.HasPrefix(resolved[0].Link, "/logs?q=") {
		t.Fatalf("link %q", resolved[0].Link)
	}
	for _, bad := range []AlertRuleParams{{Mode: "sometimes"}, {Except: []string{"ci@"}}, {Except: make([]string, 51)}} {
		if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindSSHLogin, Severity: SeverityInfo, Params: bad}); err == nil {
			t.Fatalf("params %+v accepted", bad)
		}
	}
}

func TestSSHKnownTouchKeepsRecentPairs(t *testing.T) {
	s := newTestService(t, Deps{})
	ctx := t.Context()
	q := s.deps.Store.Q
	first := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := q.InsertSSHKnown(ctx, db.InsertSSHKnownParams{Username: "root", IP: "198.51.100.1", At: first}); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{first.Add(300 * 24 * time.Hour), first.Add(10 * 24 * time.Hour)} {
		if n, err := q.TouchSSHKnown(ctx, db.TouchSSHKnownParams{At: at, Username: "root", IP: "198.51.100.1"}); err != nil || n != 1 {
			t.Fatalf("touch %v: %d %v", at, n, err)
		}
	}
	if err := q.PruneSSHKnown(ctx, first.Add(200*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n, _ := q.TouchSSHKnown(ctx, db.TouchSSHKnownParams{At: first, Username: "root", IP: "198.51.100.1"}); n != 1 {
		t.Fatal("a pair seen 100 days before the cutoff was pruned")
	}
	if err := q.PruneSSHKnown(ctx, first.Add(299*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n, _ := q.TouchSSHKnown(ctx, db.TouchSSHKnownParams{At: first, Username: "root", IP: "198.51.100.1"}); n != 1 {
		t.Fatal("a later touch moved last_seen_at back")
	}
}

func TestTokenExceptNames(t *testing.T) {
	long := "oauth-claude-code-for-my-long-workspace-name"
	list, err := normalizeExceptList([]string{" GitHub Actions@192.0.2.9/24 ", long, "me@work", "ops@home@2001:db8::1/48"}, tokenName)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"GitHub Actions@192.0.2.0/24", long, "me@work", "ops@home@2001:db8::/48"}
	if !slices.Equal(list, want) {
		t.Fatalf("normalized %q", list)
	}
	for _, c := range []struct {
		name, ip string
		want     bool
	}{
		{"GitHub Actions", "192.0.2.77", true},
		{"GitHub Actions", "198.51.100.1", false},
		{long, "198.51.100.1", true},
		{"me@work", "198.51.100.1", true},
		{"me", "198.51.100.1", false},
		{"ops@home", "2001:db8::5", true},
		{"ops", "2001:db8::5", false},
	} {
		if got := excepted(list, c.name, c.ip); got != c.want {
			t.Errorf("%q from %s: excepted %v", c.name, c.ip, got)
		}
	}
	for _, in := range []string{"", "@192.0.2.0/24", strings.Repeat("x", 65), " "} {
		if got, err := normalizeExceptList([]string{in}, tokenName); err == nil {
			t.Errorf("%q accepted as %q", in, got)
		}
	}
	if _, err := normalizeExceptList([]string{"GitHub Actions"}, sshUserName); err == nil {
		t.Error("an ssh rule takes a token name with a space")
	}
}
