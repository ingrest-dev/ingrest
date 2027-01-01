package auth

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"time"
)

type Source string

const (
	SourceUI    Source = "ui"
	SourceToken Source = "token"
	SourceMCP   Source = "mcp"
	SourceCLI   Source = "cli"
)

const (
	ScopeMCPDestructive = "mcp:destructive"
	ScopeSudo           = "sudo"
	ScopeBackupsDevice  = "backups:device"
)

var exactScopes = []string{ScopeMCPDestructive, ScopeSudo, ScopeBackupsDevice}

type Principal struct {
	Source    Source
	Actor     string
	SessionID string
	TokenID   string
	TokenName string
	Grant     string
	TokenEnds time.Time
	CSRFToken string
	SudoUntil time.Time
	Scopes    []string
	IP        netip.Addr
	Remote    bool
	NewAddr   bool
	Touched   bool
}

func (p *Principal) IsSession() bool { return p.SessionID != "" }

func (p *Principal) InSudo(now time.Time) bool { return p.IsSession() && now.Before(p.SudoUntil) }

func (p *Principal) Elevated(now time.Time) bool {
	if p.IsSession() {
		return p.InSudo(now)
	}
	return p.Allows(ScopeSudo)
}

func (p *Principal) Allows(scope string) bool {
	if p.IsSession() {
		return true
	}
	for _, s := range p.Scopes {
		if ScopeGrants(s, scope) {
			return true
		}
	}
	return false
}

func (p *Principal) MayRun(scope string) bool {
	return p.Allows(scope) && (scope != ScopeBackupsDevice || !p.IsSession())
}

func ScopeGrants(granted, need string) bool {
	if granted == need {
		return true
	}
	if slices.Contains(exactScopes, need) {
		return false
	}
	if granted == "*" {
		return true
	}
	gArea, gLevel, ok1 := strings.Cut(granted, ":")
	nArea, nLevel, ok2 := strings.Cut(need, ":")
	if !ok1 || !ok2 {
		return false
	}
	if gArea != "*" && gArea != nArea {
		return false
	}
	return gLevel == nLevel || (gLevel == "write" && nLevel == "read")
}

type principalKey struct{}

func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

func PrincipalFrom(ctx context.Context) *Principal {
	p, _ := ctx.Value(principalKey{}).(*Principal)
	return p
}

func ActorOf(ctx context.Context) string {
	if p := PrincipalFrom(ctx); p != nil {
		return p.Actor
	}
	return ""
}

func Elevated(ctx context.Context) bool {
	p := PrincipalFrom(ctx)
	return p != nil && p.Elevated(time.Now())
}
