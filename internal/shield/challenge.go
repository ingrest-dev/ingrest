package shield

import (
	"fmt"
	"slices"
	"time"

	"github.com/ingrest-dev/ingrest/internal/sites"
)

const (
	PowPath      = "/.ingrest/pow"
	challengeURI = "/.ingrest/challenge"
	challengeID  = "challenge"
)

func (g *Guard) attack() bool {
	return g.cfg.Attack != nil && g.env.Now.Before(*g.cfg.Attack)
}

func (g *Guard) mode(s sites.Site) string {
	if g.attack() {
		return ModeChallenge
	}
	return g.cfg.Mode(s.ID)
}

func (g *Guard) challengeSite(s sites.Site) bool {
	if !g.active(s) || g.env.PowKey == "" {
		return false
	}
	switch g.mode(s) {
	case ModeChallenge:
		return true
	case ModeLog:
		return false
	}
	return slices.ContainsFunc(g.rulesFor(s), func(i int) bool { return g.cfg.Rules[i].Action == ActionChallenge })
}

func (g *Guard) challengeUsed(list []sites.Site) bool {
	return slices.ContainsFunc(list, g.challengeSite)
}

func (g *Guard) challengeHTTP(line func(int, string, ...any)) {
	line(0, "geo $sh_pow_key { default %s; }", quote(g.env.PowKey))
	line(0, "geo $sh_pow_bits { default %d; }", g.cfg.Challenge.Bits)
	line(0, "geo $sh_pow_ttl { default %d; }", g.cfg.Challenge.TTL)
	line(0, "map $uri $sh_exempt_path {")
	line(1, "default 0;")
	line(1, "~^/\\.well-known/acme-challenge/ 1;")
	line(1, "%s 1;", PowPath)
	line(1, "\"~*(?:\\.webmanifest|/manifest\\.json)$\" manifest;")
	line(0, "}")
	line(0, "map \"$sh_exempt_path:$request_method:$http_sec_fetch_dest\" $sh_exempt {")
	line(1, "default 0;")
	line(1, "~^1: 1;")
	line(1, "manifest:GET:manifest 1;")
	line(0, "}")
	line(0, "map \"$shield:$sh_exempt\" $sh_challenge {")
	line(1, "default 0;")
	line(1, "\"~:(challenge|pow):0$\" 1;")
	line(0, "}")
}

func (g *Guard) challengeServer() []string {
	return []string{
		`set_by_lua_block $sh_need { return require("ingrest.pow").need() }`,
		fmt.Sprintf("if ($sh_need) { rewrite ^ %s last; }", challengeURI),
		fmt.Sprintf(`location = %s { internal; set $ingrest_csp ""; set $ingrest_csp_ro ""; content_by_lua_block { require("ingrest.pow").challenge() } }`, challengeURI),
		fmt.Sprintf(`location = %s { content_by_lua_block { require("ingrest.pow").verify() } }`, PowPath),
	}
}

func (g *Guard) AttackUntil() *time.Time {
	if !g.attack() {
		return nil
	}
	return g.cfg.Attack
}
