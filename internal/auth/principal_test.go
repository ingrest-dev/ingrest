package auth

import (
	"context"
	"testing"
	"time"
)

func TestScopeGrants(t *testing.T) {
	cases := []struct {
		granted, need string
		want          bool
	}{
		{"*", "sites:write", true},
		{"sites:write", "sites:read", true},
		{"sites:read", "sites:write", false},
		{"sites:read", "certs:read", false},
		{"*:read", "certs:read", true},
		{"*:read", "certs:write", false},
		{"*:write", "certs:read", true},
		{"*:write", "mcp:destructive", false},
		{"mcp:destructive", "mcp:destructive", true},
		{"bogus", "sites:read", false},
		{"*", "mcp:destructive", false},
		{"*", ScopeBackupsDevice, false},
		{"*:write", ScopeBackupsDevice, false},
		{"backups:write", ScopeBackupsDevice, false},
		{ScopeBackupsDevice, ScopeBackupsDevice, true},
		{ScopeBackupsDevice, "backups:read", false},
	}
	for _, c := range cases {
		if got := ScopeGrants(c.granted, c.need); got != c.want {
			t.Errorf("ScopeGrants(%q, %q) = %v, want %v", c.granted, c.need, got, c.want)
		}
	}
}

func TestActorAndElevatedFromContext(t *testing.T) {
	bg := context.Background()
	if ActorOf(bg) != "" || Elevated(bg) {
		t.Fatal("a context without a principal has an actor or sudo")
	}
	for _, c := range []struct {
		name string
		p    *Principal
		want bool
	}{
		{"session in sudo", &Principal{Actor: "admin", SessionID: "s", SudoUntil: time.Now().Add(time.Minute)}, true},
		{"session after sudo", &Principal{Actor: "admin", SessionID: "s", SudoUntil: time.Now().Add(-time.Minute)}, false},
		{"token with sudo", &Principal{Actor: "token:ci", TokenID: "t", Scopes: []string{"*", ScopeSudo}}, true},
		{"token without sudo", &Principal{Actor: "token:ci", TokenID: "t", Scopes: []string{"*"}}, false},
	} {
		ctx := WithPrincipal(bg, c.p)
		if ActorOf(ctx) != c.p.Actor || Elevated(ctx) != c.want {
			t.Errorf("%s: actor %q, elevated %v", c.name, ActorOf(ctx), Elevated(ctx))
		}
	}
}

func TestSessionsSeeComputerBackupsButDoNotRunThem(t *testing.T) {
	ui := &Principal{Source: SourceUI, SessionID: "s", SudoUntil: time.Now().Add(time.Minute)}
	app := &Principal{Source: SourceToken, TokenID: "t", Scopes: []string{ScopeBackupsDevice}}
	all := &Principal{Source: SourceToken, TokenID: "t", Scopes: []string{"*", ScopeSudo}}
	for _, c := range []struct {
		name     string
		p        *Principal
		see, run bool
	}{{"session", ui, true, false}, {"app", app, true, true}, {"full token", all, false, false}} {
		if c.p.Allows(ScopeBackupsDevice) != c.see || c.p.MayRun(ScopeBackupsDevice) != c.run {
			t.Errorf("%s: sees %v, runs %v", c.name, c.p.Allows(ScopeBackupsDevice), c.p.MayRun(ScopeBackupsDevice))
		}
	}
	if !ui.MayRun("sites:write") {
		t.Error("a session lost its other rights")
	}
}
