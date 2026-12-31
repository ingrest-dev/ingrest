package shield

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/sites"
)

func TestExposingVisitorsToBansNeedsSudo(t *testing.T) {
	for name, plain := range map[string]*auth.Principal{"session": asSession, "agent": asAgent} {
		t.Run(name, func(t *testing.T) {
			s, _ := newService(t, site(siteA, "shop"), site(siteB, "blog"))
			h := newShieldAPI(t, s)
			state := func() Config {
				t.Helper()
				cfg, err := s.Config(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				return cfg
			}
			step := func(name string, needs bool, method, path string, body map[string]any) string {
				t.Helper()
				h.as = plain
				if needs {
					before, _ := clone(state())
					h.call(name+" without sudo", http.StatusForbidden, "sudo_required", method, path, body)
					if after := state(); !sameConfig(before, after) {
						t.Fatalf("%s: a refused edit left %+v, want %+v", name, after, before)
					}
					h.as = asSudo
				}
				status := http.StatusOK
				if method == http.MethodPost {
					status = http.StatusCreated
				}
				out := h.call(name, status, "", method, path, body)
				if rule, ok := out["rule"].(map[string]any); ok {
					return rule["id"].(string)
				}
				return ""
			}
			mode := func(m string) map[string]any { return map[string]any{"mode": m} }
			allow := func(edits map[string]any, ips ...string) map[string]any {
				body := ruleBody(map[string]any{"name": "office", "action": "allow", "conditions": []any{map[string]any{"field": "ip", "op": "in", "values": ips}}})
				for k, v := range edits {
					body[k] = v
				}
				return body
			}
			order := func(ids ...string) map[string]any { return map[string]any{"ids": ids} }
			shop, blog, attack := "/shield/sites/"+siteA, "/shield/sites/"+siteB, "/shield/attack"
			on, off := map[string]any{"enabled": true}, map[string]any{"enabled": false}

			office := step("allow rule", false, "POST", "/shield/rules", allow(nil, "192.0.2.1"))
			step("mode without bans", false, "PUT", shop, mode("on"))
			step("attack without bans", false, "PUT", attack, map[string]any{"minutes": 5})
			step("attack off", false, "PUT", attack, map[string]any{"minutes": 0})
			step("allow rule off without bans", false, "PUT", "/shield/rules/"+office+"/enabled", off)
			step("allow rule on", false, "PUT", "/shield/rules/"+office+"/enabled", on)

			ban := step("ban on one site", true, "POST", "/shield/rules", ruleBody(map[string]any{"ban": true, "sites": []string{siteA}}))
			step("mode of a site without bans", false, "PUT", blog, mode("on"))
			step("browser check", false, "PUT", shop, mode("challenge"))
			step("log only", false, "PUT", shop, mode("log"))
			step("on after log only", true, "PUT", shop, mode("on"))
			step("off", false, "PUT", shop, mode("off"))
			step("log only after off", false, "PUT", shop, mode("log"))
			step("attack over log only", true, "PUT", attack, map[string]any{"minutes": 5})
			step("longer attack", true, "PUT", attack, map[string]any{"minutes": 50})
			step("mode during an attack", true, "PUT", shop, mode("on"))
			step("shorter attack", false, "PUT", attack, map[string]any{"minutes": 5})
			step("attack ends", false, "PUT", attack, map[string]any{"minutes": 0})
			step("attack again", false, "PUT", attack, map[string]any{"minutes": 5})
			step("attack ends again", false, "PUT", attack, map[string]any{"minutes": 0})

			rule := "/shield/rules/" + office
			step("one more address", false, "PUT", rule, allow(nil, "192.0.2.1", "192.0.2.2"))
			step("one address less", true, "PUT", rule, allow(nil, "192.0.2.2"))
			step("new name", false, "PUT", rule, allow(map[string]any{"name": "hq"}, "192.0.2.2"))
			step("only the other site", true, "PUT", rule, allow(map[string]any{"sites": []string{siteB}}, "192.0.2.2"))
			step("all sites", false, "PUT", rule, allow(nil, "192.0.2.2"))
			step("only the site with bans", false, "PUT", rule, allow(map[string]any{"sites": []string{siteA}}, "192.0.2.2"))
			step("allow becomes block", false, "PUT", rule, allow(map[string]any{"action": "block"}, "192.0.2.2"))
			step("allow again", false, "PUT", rule, allow(nil, "192.0.2.2"))
			step("ban above allow", true, "PUT", "/shield/rules/order", order(ban, office))
			step("allow rule below off", false, "PUT", rule+"/enabled", off)
			step("allow rule below on", false, "PUT", rule+"/enabled", on)
			step("allow above ban", false, "PUT", "/shield/rules/order", order(office, ban))
			step("same order", false, "PUT", "/shield/rules/order", order(office, ban))
			step("allow off", true, "PUT", rule+"/enabled", off)
			step("allow on", false, "PUT", rule+"/enabled", on)
			step("delete allow", true, "DELETE", rule, nil)

			slow := step("limit rule", false, "POST", "/shield/rules", ruleBody(map[string]any{"name": "limit", "action": "limit", "limit": map[string]any{"requests": 5, "per": "minute"}}))
			step("limit above ban", false, "PUT", "/shield/rules/order", order(slow, ban))
			step("limit that only logs", false, "PUT", "/shield/rules/"+slow, ruleBody(map[string]any{"name": "limit", "action": "limit", "log_only": true, "limit": map[string]any{"requests": 5, "per": "minute"}}))
			step("limit off", true, "PUT", "/shield/rules/"+slow+"/enabled", off)
			step("limit on", false, "PUT", "/shield/rules/"+slow+"/enabled", on)
			step("delete limit", true, "DELETE", "/shield/rules/"+slow, nil)

			office = step("allow at the end", false, "POST", "/shield/rules", allow(nil, "192.0.2.1"))
			step("allow to the top", false, "PUT", "/shield/rules/order", order(office, ban))
			preset := "/shield/presets/wordpress-probes"
			scope := map[string]any{"enabled": true, "sites": []string{siteA}}
			step("preset with a ban", true, "PUT", preset, scope)
			step("the same preset", false, "PUT", preset, scope)
			ids := []string{office}
			for _, r := range state().Rules {
				if r.ID != office {
					ids = append(ids, r.ID)
				}
			}
			step("allow above the preset", false, "PUT", "/shield/rules/order", order(ids...))
			step("the preset again on top", true, "PUT", preset, scope)
			step("preset off", false, "PUT", preset, off)
			prints := "/shield/fingerprints"
			tls := func(edits map[string]any) map[string]any {
				body := ruleBody(map[string]any{"name": "tls", "conditions": []any{map[string]any{"field": "tls", "op": "in", "values": []string{"python"}}}})
				maps.Copy(body, edits)
				return body
			}
			step("fingerprints without such rules", false, "PUT", prints, on)
			step("fingerprints off", false, "PUT", prints, off)
			step("ban without fingerprints", false, "POST", "/shield/rules", tls(map[string]any{"ban": true, "sites": []string{siteA}}))
			step("fingerprints start the ban", true, "PUT", prints, on)
			step("fingerprints stop the ban", false, "PUT", prints, off)
			partner := step("allow by fingerprint", false, "POST", "/shield/rules", tls(map[string]any{"name": "partner", "action": "allow"}))
			for _, r := range state().Rules {
				if r.Name == "tls" {
					step("no ban by fingerprint", false, "DELETE", "/shield/rules/"+r.ID, nil)
				}
			}
			step("fingerprints for the allow rule", false, "PUT", prints, on)
			step("allow by fingerprint on top", false, "PUT", "/shield/rules/order", order(partner, office, ban))
			step("fingerprints off drop the allow rule", true, "PUT", prints, off)

			step("ban off", false, "PUT", "/shield/rules/"+ban+"/enabled", off)
			step("delete allow without bans", false, "DELETE", "/shield/rules/"+office, nil)
		})
	}
}

func sameConfig(a, b Config) bool {
	ids := func(c Config) (out []string) {
		for _, r := range c.Rules {
			out = append(out, r.ID+r.Name+r.Action)
		}
		return out
	}
	return slices.Equal(ids(a), ids(b)) && a.Sites[siteA] == b.Sites[siteA] && a.Sites[siteB] == b.Sites[siteB] && a.Fingerprints == b.Fingerprints && (a.Attack == nil) == (b.Attack == nil)
}

func TestExpiredAttackEndsWithoutSudo(t *testing.T) {
	s, _ := newService(t, site(siteA, "shop"))
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s.deps.Now = func() time.Time { return now }
	r := blockPath("probes", "/zz-a")
	r.Ban = true
	if _, err := s.CreateRule(t.Context(), Options{Sudo: true}, r); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetAttack(t.Context(), Options{Sudo: true}, 5); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if err := s.expireAttack(t.Context()); err != nil {
		t.Fatal(err)
	}
	cfg, err := s.Config(t.Context())
	if err != nil || cfg.Attack != nil {
		t.Fatalf("attack %v, %v", cfg.Attack, err)
	}
	if _, err := s.SetAttack(t.Context(), Options{}, 5); !errors.Is(err, ErrBanSudo) {
		t.Fatalf("a new attack after an expired one: %v", err)
	}
}

func TestNoBanReachesNewVisitorsUnasked(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	methods, countries := []string{"GET", "POST", "PUT"}, []string{"XA", "XB", "XC"}
	list := []sites.Site{site(siteA, "shop"), site(siteB, "blog")}
	stacks := []string{"python", "go"}
	matches := func(r ShieldRule, method, country, tls string) bool {
		return !slices.ContainsFunc(r.Conditions, func(c ShieldCondition) bool {
			v := method
			if c.Field == "country" {
				v = country
			}
			if c.Field == "tls" {
				v = tls
			}
			return slices.Contains(c.Values, v) == c.negated()
		})
	}
	decide := func(c Config, at time.Time, site, method, country, tls string) string {
		if !c.actsOn(site, at) {
			return ""
		}
		for _, r := range c.Rules {
			if slices.ContainsFunc(r.Conditions, func(c ShieldCondition) bool { return c.Field == "tls" }) && !c.Fingerprints {
				continue
			}
			if !r.Disabled && r.covers(site) && matches(r, method, country, tls) {
				if r.bans() {
					return "ban"
				}
				return r.Action
			}
		}
		return ""
	}
	conditions := rapid.Custom(func(t *rapid.T) []ShieldCondition {
		var out []ShieldCondition
		for _, f := range rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"method", "country", "tls"}), 1, 2, rapid.ID[string]).Draw(t, "fields") {
			pool := methods
			if f == "country" {
				pool = countries
			}
			if f == "tls" {
				pool = stacks
			}
			out = append(out, ShieldCondition{Field: f, Op: rapid.SampledFrom([]string{"in", "not_in"}).Draw(t, "op"), Values: rapid.SliceOfNDistinct(rapid.SampledFrom(pool), 1, len(pool), rapid.ID[string]).Draw(t, "values")})
		}
		return out
	})
	scope := rapid.SampledFrom([][]string{nil, {siteA}, {siteB}, {siteA, siteB}})
	ends := rapid.Custom(func(t *rapid.T) *time.Time {
		n := rapid.IntRange(-1, 3).Draw(t, "attack minutes")
		if n == 0 {
			return nil
		}
		end := now.Add(time.Duration(n) * time.Minute)
		return &end
	})
	modes := rapid.SampledFrom([]string{ModeOff, ModeLog, ModeOn, ModeChallenge})
	asked, quiet := 0, 0
	rapid.Check(t, func(t *rapid.T) {
		cur := Config{Sites: map[string]string{siteA: modes.Draw(t, "mode"), siteB: modes.Draw(t, "mode")}, Attack: ends.Draw(t, "attack"), Fingerprints: rapid.Bool().Draw(t, "fingerprints")}
		for range rapid.IntRange(1, 4).Draw(t, "rules") {
			r := ShieldRule{ID: NewID(), Action: rapid.SampledFrom([]string{ActionAllow, ActionLimit, ActionChallenge, ActionBlock, ActionBlock}).Draw(t, "action"), Sites: scope.Draw(t, "sites"), Conditions: conditions.Draw(t, "conditions"), Disabled: rapid.IntRange(0, 5).Draw(t, "disabled") == 0}
			r.Ban = r.Action == ActionBlock && rapid.IntRange(0, 3).Draw(t, "plain") > 0
			r.LogOnly = rapid.IntRange(0, 5).Draw(t, "log only") == 0
			cur.Rules = append(cur.Rules, r)
		}
		next, err := clone(cur)
		if err != nil {
			t.Fatal(err)
		}
		for range rapid.IntRange(1, 2).Draw(t, "edits") {
			if len(next.Rules) == 0 {
				break
			}
			i := rapid.IntRange(0, len(next.Rules)-1).Draw(t, "rule")
			r := &next.Rules[i]
			switch rapid.SampledFrom([]string{"mode", "attack", "delete", "toggle", "sites", "conditions", "order", "fingerprints"}).Draw(t, "edit") {
			case "mode":
				next.Sites[rapid.SampledFrom([]string{siteA, siteB}).Draw(t, "site")] = modes.Draw(t, "mode")
			case "fingerprints":
				next.Fingerprints = !next.Fingerprints
			case "attack":
				next.Attack = ends.Draw(t, "attack")
			case "delete":
				next.Rules = slices.Delete(next.Rules, i, i+1)
			case "toggle":
				r.Disabled = !r.Disabled
			case "sites":
				r.Sites = scope.Draw(t, "sites")
			case "conditions":
				r.Conditions = conditions.Draw(t, "conditions")
			case "order":
				j := rapid.IntRange(0, len(next.Rules)-1).Draw(t, "to")
				next.Rules[i], next.Rules[j] = next.Rules[j], next.Rules[i]
			}
		}
		was, will := cur.rendered(), next.rendered()
		ask := addsBans(was, will) || exposesToBans(was, will, list, now)
		if ask {
			asked++
			return
		}
		quiet++
		for _, site := range []string{siteA, siteB} {
			for _, m := range methods {
				for _, c := range countries {
					for min := range 5 {
						at := now.Add(time.Duration(min) * time.Minute)
						for _, tls := range stacks {
							if decide(cur, at, site, m, c, tls) != "ban" && decide(next, at, site, m, c, tls) == "ban" {
								t.Fatalf("%s %s %s on %s gets banned unasked after %d min\nbefore %+v\nafter %+v", m, c, tls, site, min, cur, next)
							}
						}
					}
				}
			}
		}
	})
	if asked == 0 || quiet == 0 {
		t.Fatalf("asked %d, quiet %d", asked, quiet)
	}
}
