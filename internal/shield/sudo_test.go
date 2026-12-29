package shield

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/waf"
)

const siteB = "01a19000-0000-7000-8000-0000000000b2"

var (
	asSession = &auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s1", CSRFToken: "c"}
	asSudo    = &auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s1", CSRFToken: "c", SudoUntil: time.Now().Add(time.Hour)}
	asAgent   = &auth.Principal{Source: auth.SourceMCP, Actor: "mcp:t", TokenID: "t", Scopes: []string{"shield:write", auth.ScopeMCPDestructive}}
	asToken   = &auth.Principal{Source: auth.SourceToken, Actor: "token:t", TokenID: "t", Scopes: []string{"shield:write"}}
)

func ruleBody(edits map[string]any) map[string]any {
	body := map[string]any{"name": "probes", "action": "block", "conditions": []any{map[string]any{"field": "path", "op": "starts", "values": []string{"/zz-b", "/zz-a"}}}}
	maps.Copy(body, edits)
	return body
}

func (h *shAPI) banning() string {
	h.t.Helper()
	cfg, err := h.s.Config(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	var out []string
	for _, r := range cfg.Rules {
		if r.bans() {
			out = append(out, r.Name+"@"+strings.Join(r.Sites, ","))
		}
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func TestRulesThatBanNeedSudo(t *testing.T) {
	for name, plain := range map[string]*auth.Principal{"session": asSession, "agent": asAgent} {
		t.Run(name, func(t *testing.T) {
			s, _ := newService(t, site(siteA, "shop"), site(siteB, "blog"))
			h := newShieldAPI(t, s)
			var id string
			banned := ""
			step := func(name string, needs bool, method, path string, body map[string]any, want string) {
				t.Helper()
				h.as = plain
				if needs {
					h.call(name+", preview without sudo", http.StatusForbidden, "sudo_required", method, path+"?dry_run=true", body)
					h.call(name+" without sudo", http.StatusForbidden, "sudo_required", method, path, body)
					if got := h.banning(); got != banned {
						t.Fatalf("%s: a refused edit changed the rules to %q", name, got)
					}
					h.as = asSudo
				}
				status := http.StatusOK
				if method == http.MethodPost {
					status = http.StatusCreated
				}
				out := h.call(name, status, "", method, path, body)
				if rule, ok := out["rule"].(map[string]any); ok && method == http.MethodPost {
					id = rule["id"].(string)
				}
				if banned = h.banning(); banned != want {
					t.Fatalf("%s: banning rules %q, want %q", name, banned, want)
				}
			}
			on, off := map[string]any{"enabled": true}, map[string]any{"enabled": false}
			ban := func(edits map[string]any) map[string]any {
				body := ruleBody(map[string]any{"ban": true, "sites": []string{siteA}})
				maps.Copy(body, edits)
				return body
			}
			everything := []any{map[string]any{"field": "path", "op": "starts", "values": []string{"/"}}}
			both := []string{siteB, siteA}

			step("limit rule", false, "POST", "/shield/rules", ruleBody(map[string]any{"name": "limit", "action": "limit", "ban": true, "limit": map[string]any{"requests": 5, "per": "minute"}}), "")
			step("block rule", false, "POST", "/shield/rules", ruleBody(nil), "")
			rule := "/shield/rules/" + id
			step("edit of a block rule", false, "PUT", rule, ruleBody(map[string]any{"sites": []string{siteA}}), "")
			step("ban that only logs", false, "PUT", rule, ban(map[string]any{"log_only": true}), "")
			step("ban starts to act", true, "PUT", rule, ban(nil), "probes@"+siteA)
			step("the same rule again", false, "PUT", rule, ban(nil), "probes@"+siteA)
			step("new name", false, "PUT", rule, ban(map[string]any{"name": "renamed"}), "renamed@"+siteA)
			step("all sites", true, "PUT", rule, ban(map[string]any{"sites": []string{}}), "probes@")
			step("one site of all", false, "PUT", rule, ban(map[string]any{"sites": []string{siteB}}), "probes@"+siteB)
			step("one more site", true, "PUT", rule, ban(map[string]any{"sites": both}), "probes@"+siteA+","+siteB)
			step("one site less", false, "PUT", rule, ban(nil), "probes@"+siteA)
			step("other conditions", true, "PUT", rule, ban(map[string]any{"conditions": everything}), "probes@"+siteA)
			step("rule off", false, "PUT", rule+"/enabled", off, "")
			step("rule on", true, "PUT", rule+"/enabled", on, "probes@"+siteA)
			step("site mode", false, "PUT", "/shield/sites/"+siteA, map[string]any{"mode": "on"}, "probes@"+siteA)
			step("rule without the ban", false, "PUT", rule, ruleBody(nil), "")
			step("new rule with a ban", true, "POST", "/shield/rules", ban(map[string]any{"name": "second"}), "second@"+siteA)
			step("delete", false, "DELETE", "/shield/rules/"+id, nil, "")

			step("rate limit preset", false, "PUT", "/shield/presets/api", map[string]any{"enabled": true, "all": true}, "")
			preset := "/shield/presets/wordpress-probes"
			step("preset with a ban", true, "PUT", preset, map[string]any{"enabled": true, "sites": []string{siteA}}, "WordPress probes@"+siteA)
			step("the same preset", false, "PUT", preset, map[string]any{"enabled": true, "sites": []string{siteA}}, "WordPress probes@"+siteA)
			step("preset on all sites", true, "PUT", preset, map[string]any{"enabled": true, "all": true}, "WordPress probes@")
			step("preset on one site", false, "PUT", preset, map[string]any{"enabled": true, "sites": []string{siteB}}, "WordPress probes@"+siteB)
			step("preset off", false, "PUT", preset, map[string]any{"enabled": false}, "")
		})
	}
}

func TestStoredBanRulesDoNotAskAgain(t *testing.T) {
	s, _ := newService(t, site(siteA, "shop"))
	stored := blockPath("old", "/zz-b", " /zz-a ", "/zz-b")
	stored.ID, stored.Ban, stored.Sites = NewID(), true, []string{siteA, siteB}
	if err := save(t.Context(), s.st.Q, Config{Rules: []ShieldRule{stored}, Sites: map[string]string{siteA: ModeOn}}); err != nil {
		t.Fatal(err)
	}
	h := newShieldAPI(t, s)
	h.as = asSession
	h.call("another rule", http.StatusCreated, "", "POST", "/shield/rules", ruleBody(map[string]any{"name": "other"}))
	h.call("browser check", http.StatusOK, "", "PUT", "/shield/challenge", map[string]any{"bits": 18, "ttl": 3600})
	if got := h.banning(); got != "old@"+siteA {
		t.Fatalf("banning rules %q", got)
	}
}

func TestAutobanEditsNeedSudo(t *testing.T) {
	s, _ := newService(t)
	m := newMonitor(t)
	h := newShieldAPI(t, s)
	RegisterMonitor(h.reg, m)
	cur := DefaultAutoban()
	step := func(name string, needs bool, edit func(*Autoban)) {
		t.Helper()
		next := cur
		edit(&next)
		if needs {
			for _, p := range []*auth.Principal{asSession, asAgent} {
				h.as = p
				h.call(name+" without sudo", http.StatusForbidden, "sudo_required", "PUT", "/shield/autoban", next)
				if got, err := m.Autoban(t.Context()); err != nil || got != cur {
					t.Fatalf("%s: a refused edit left %+v, %v", name, got, err)
				}
			}
			h.as = asSudo
		} else {
			h.as = asSession
		}
		h.call(name, http.StatusOK, "", "PUT", "/shield/autoban", next)
		got, err := m.Autoban(t.Context())
		if err != nil || got != next || m.settings != next {
			t.Fatalf("%s: stored %+v, in use %+v, want %+v, %v", name, got, m.settings, next, err)
		}
		cur = next
	}
	step("thresholds while off", false, func(a *Autoban) { a.Blocks, a.BanTTL = 20, 3600 })
	step("on", true, func(a *Autoban) { a.Enabled = true })
	step("no change", false, func(*Autoban) {})
	step("longer bans", true, func(a *Autoban) { a.BanTTL = 7200 })
	step("shorter bans", false, func(a *Autoban) { a.BanTTL = 600 })
	step("fewer blocks", true, func(a *Autoban) { a.Blocks = 1 })
	step("more blocks", false, func(a *Autoban) { a.Blocks = 50 })
	step("blocks do not count", false, func(a *Autoban) { a.Blocks = 0 })
	step("blocks count again", true, func(a *Autoban) { a.Blocks = 100 })
	step("fewer limited", true, func(a *Autoban) { a.Limited = 5 })
	step("fewer errors", true, func(a *Autoban) { a.Errors = 5 })
	step("wider window", true, func(a *Autoban) { a.Window = 3600 })
	step("narrower window", false, func(a *Autoban) { a.Window = 60 })
	step("no escalation", false, func(a *Autoban) { a.Escalate = false })
	step("escalation", true, func(a *Autoban) { a.Escalate = true })
	step("off with lower thresholds", false, func(a *Autoban) { a.Enabled, a.Errors = false, 1 })
	step("on again", true, func(a *Autoban) { a.Enabled = true })
}

func TestCRSReleaseNeedsSudo(t *testing.T) {
	s, _ := newService(t, site(siteA, "shop"))
	crs := &fakeCRS{version: waf.DefaultCRS, installed: true}
	s.deps.CRS, s.deps.WAFModule = crs, func(context.Context) bool { return true }
	h := newShieldAPI(t, s)
	body := map[string]any{"version": "v4.31.0"}
	for _, c := range []struct {
		as   *auth.Principal
		want string
	}{{asSession, "sudo_required"}, {asAgent, "scope"}, {asToken, "scope"}} {
		h.as = c.as
		h.call("release without sudo", http.StatusForbidden, c.want, "POST", "/shield/waf/crs", body)
		if crs.version != waf.DefaultCRS {
			t.Fatalf("%s switched the release to %s", c.as.Actor, crs.version)
		}
	}
	h.as = asSession
	h.call("WAF of a site", http.StatusOK, "", "PUT", "/shield/waf/sites/"+siteA, map[string]any{"profile": map[string]any{"mode": WAFDetect, "paranoia": 1, "inbound": 5, "outbound": 4}, "exclusions": []any{}})
	h.as = asSudo
	h.call("release", http.StatusOK, "", "POST", "/shield/waf/crs", body)
	if crs.version != "v4.31.0" {
		t.Fatalf("release %s", crs.version)
	}
}
