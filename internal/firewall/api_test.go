package firewall

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/go-chi/chi/v5"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/httpx"
)

type fwAPI struct {
	t      *testing.T
	api    humatest.TestAPI
	s      *Service
	nft    *fakeNFT
	remote bool
}

const callerAddr = "198.51.100.20"

func newFirewallAPI(t *testing.T) *fwAPI {
	t.Helper()
	nft := &fakeNFT{}
	s := newService(t, nft)
	f := &fwAPI{t: t, s: s, nft: nft}
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := &auth.Principal{Source: auth.SourceToken, Actor: "token:t", TokenID: "t", Scopes: []string{"*", auth.ScopeSudo}, IP: netip.MustParseAddr(callerAddr)}
			ctx := r.Context()
			if f.remote {
				p = &auth.Principal{Source: auth.SourceToken, Actor: "token:t", TokenID: "t", Scopes: []string{"*", auth.ScopeSudo}, Remote: true}
				ctx = httpx.WithAgentPeer(ctx, netip.MustParseAddr("192.0.2.50"))
			}
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(ctx, p)))
		})
	})
	f.api = humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	Register(api.NewRegistry(f.api, audit.NewRecorder(s.st)), s)
	return f
}

func (f *fwAPI) call(name string, want int, wantIn, method, path string, body any) map[string]any {
	f.t.Helper()
	var args []any
	if body != nil {
		args = append(args, body)
	}
	resp := f.api.Do(method, path, args...)
	var out map[string]any
	_ = json.Unmarshal(resp.Body.Bytes(), &out)
	if resp.Code != want || wantIn != "" && !strings.Contains(resp.Body.String(), wantIn) {
		f.t.Fatalf("%s: %s %s answered %d %s, want %d with %q", name, method, path, resp.Code, resp.Body.String(), want, wantIn)
	}
	return out
}

type fwModel struct {
	enabled bool
	rules   int
	pending bool
	allow   map[string]string
	block   map[string]string
}

func (f *fwAPI) check(step string, m fwModel) {
	f.t.Helper()
	st := f.call(step+": state", 200, "", "GET", "/firewall", nil)
	cfg := st["config"].(map[string]any)
	rules, _ := cfg["rules"].([]any)
	if cfg["enabled"] != m.enabled || len(rules) != m.rules || (st["pending"] != nil) != m.pending {
		f.t.Fatalf("%s: enabled %v rules %d pending %v, want %v %d %v", step, cfg["enabled"], len(rules), st["pending"] != nil, m.enabled, m.rules, m.pending)
	}
	for _, key := range []string{"essentials", "system"} {
		if _, ok := st[key].([]any); !ok {
			f.t.Fatalf("%s: %s is %v, want a list", step, key, st[key])
		}
	}
	if system := st["system"].([]any); (len(system) > 0) != (m.enabled || m.pending) {
		f.t.Fatalf("%s: %d system rules with enabled %v pending %v", step, len(system), m.enabled, m.pending)
	}
	for set, want := range map[string]map[string]string{SetAllow: m.allow, SetBlock: m.block} {
		items := f.call(step+": "+set, 200, "", "GET", "/firewall/sets/"+set+"/entries", nil)["items"].([]any)
		got := map[string]string{}
		for _, it := range items {
			e := it.(map[string]any)
			got[e["cidr"].(string)] = e["comment"].(string)
		}
		if len(got) != len(want) {
			f.t.Fatalf("%s: %s %v, want %v", step, set, got, want)
		}
		for cidr, comment := range want {
			if c, ok := got[cidr]; !ok || c != comment {
				f.t.Fatalf("%s: %s %v, want %v", step, set, got, want)
			}
		}
		if f.s.liveLocked(context.Background()) {
			script := f.nft.script()
			for cidr := range want {
				if !strings.Contains(script, cidr) {
					f.t.Fatalf("%s: %s entry %s missing from the loaded ruleset", step, set, cidr)
				}
			}
		}
	}
}

func fwRule(action, ports string) Rule {
	return Rule{Action: action, Protocol: "tcp", Ports: ports}
}

func fwConfig(t *testing.T, edit func(*Config), rules ...Rule) map[string]any {
	t.Helper()
	c := DefaultConfig()
	c.Enabled = true
	c.Rules = rules
	if edit != nil {
		edit(&c)
	}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestFirewallAPISequence(t *testing.T) {
	f := newFirewallAPI(t)
	m := fwModel{allow: map[string]string{}, block: map[string]string{}}
	f.check("fresh", m)

	open := fwConfig(t, nil, fwRule("accept", "80,443"))
	dry := f.call("dry run", 200, "", "PUT", "/firewall?dry_run=true", open)
	if dry["dry_run"] != true || dry["changed"] != true || dry["diff"] == "" || dry["deadline"] != nil {
		t.Fatalf("dry run: %v", dry)
	}
	if f.nft.script() != "" {
		t.Fatal("a dry run loaded rules")
	}
	f.check("after dry run", m)

	f.call("bad policy", 422, "body.policy", "PUT", "/firewall", fwConfig(t, func(c *Config) { c.Policy = "deny" }))
	f.check("after refusals", m)
	lock := f.call("self lockout warns", 200, `"field":"rules[0]"`, "PUT", "/firewall?dry_run=true", fwConfig(t, nil, fwRule("drop", "20000-30000")))
	if locks, _ := lock["lockouts"].([]any); len(locks) != 1 || lock["dry_run"] != true {
		t.Fatalf("self lockout: %v", lock)
	}
	f.check("after a dry run with a lockout", m)
	f.call("confirm without a change", 409, "no_pending_change", "POST", "/firewall/confirm", nil)
	f.call("revert without a change", 409, "no_pending_change", "POST", "/firewall/revert", nil)

	ch := f.call("apply", 200, "", "PUT", "/firewall", open)
	if ch["deadline"] == nil {
		t.Fatalf("apply has no deadline: %v", ch)
	}
	m.pending = true
	f.check("applied", m)
	f.call("confirm", 200, "", "POST", "/firewall/confirm", nil)
	m.enabled, m.rules, m.pending = true, 1, false
	f.check("confirmed", m)

	f.call("bad cidr", 422, "body.cidr", "POST", "/firewall/sets/allowlist/entries", map[string]any{"cidr": "example.com"})
	f.call("block self", 422, "your own address", "POST", "/firewall/sets/blocklist/entries", map[string]any{"cidr": "198.51.100.0/24"})
	f.call("unknown set", 422, "", "POST", "/firewall/sets/greylist/entries", map[string]any{"cidr": "192.0.2.1"})
	office := f.call("allow office", 201, "", "POST", "/firewall/sets/allowlist/entries", map[string]any{"cidr": "203.0.113.0/28", "comment": "office"})
	m.allow["203.0.113.0/28"] = "office"
	f.call("allow it twice", 422, "body.cidr", "POST", "/firewall/sets/allowlist/entries", map[string]any{"cidr": "203.0.113.0/28"})
	bad := f.call("block a scanner", 201, "", "POST", "/firewall/sets/blocklist/entries", map[string]any{"cidr": "192.0.2.66", "ttl": 3600})
	m.block["192.0.2.66"] = ""
	f.check("entries", m)

	f.call("comment", 200, "", "PATCH", "/firewall/sets/allowlist/entries/"+office["id"].(string), map[string]any{"comment": "\t main\x1boffice\u202e "})
	m.allow["203.0.113.0/28"] = "main office"
	f.call("long comment in letters", 200, "", "PATCH", "/firewall/sets/allowlist/entries/"+office["id"].(string), map[string]any{"comment": strings.Repeat("ш", 127) + "\n"})
	m.allow["203.0.113.0/28"] = strings.Repeat("ш", 127)
	f.call("comment too long", 422, "comment", "PATCH", "/firewall/sets/allowlist/entries/"+office["id"].(string), map[string]any{"comment": strings.Repeat("ш", 129)})
	f.call("patch in the wrong set", 404, "", "PATCH", "/firewall/sets/blocklist/entries/"+office["id"].(string), map[string]any{"comment": "x"})
	f.call("patch unknown", 404, "", "PATCH", "/firewall/sets/allowlist/entries/01a16e00-0000-7000-8000-0000000000c1", map[string]any{"comment": "x"})
	f.call("delete unknown", 404, "", "DELETE", "/firewall/sets/blocklist/entries/01a16e00-0000-7000-8000-0000000000c2", nil)
	f.call("unblock", 204, "", "DELETE", "/firewall/sets/blocklist/entries/"+bad["id"].(string), nil)
	delete(m.block, "192.0.2.66")
	f.check("edited", m)

	me := f.call("allow me", 201, "", "POST", "/firewall/sets/allowlist/entries", map[string]any{"cidr": callerAddr})
	m.allow[callerAddr] = ""
	tight := fwConfig(t, nil, fwRule("accept", "80,443"), fwRule("drop", "20000-30000"))
	f.call("tight rules with me allowlisted", 200, "", "PUT", "/firewall", tight)
	f.call("confirm tight rules", 200, "", "POST", "/firewall/confirm", nil)
	m.rules = 2
	f.check("tight rules", m)
	f.call("drop my allowlist entry", 422, "your own address", "DELETE", "/firewall/sets/allowlist/entries/"+me["id"].(string), nil)
	f.call("let my allowlist entry expire", 422, "your own address", "PATCH", "/firewall/sets/allowlist/entries/"+me["id"].(string), map[string]any{"ttl": 60})
	f.check("my entry kept", m)

	f.call("loose rules", 200, "", "PUT", "/firewall", open)
	m.pending = true
	f.check("loose pending", m)
	f.call("revert", 200, "", "POST", "/firewall/revert", nil)
	m.pending = false
	f.check("reverted", m)

	f.call("loose rules again", 200, "", "PUT", "/firewall", open)
	now := f.s.now
	f.s.now = func() time.Time { return now().Add(time.Hour) }
	f.call("confirm too late", 409, "expired", "POST", "/firewall/confirm", nil)
	f.s.now = now
	f.check("expired change reverted", m)

	f.nft.checkFn = func(script string) ([]byte, error) {
		if strings.Contains(script, "8443") {
			return []byte("Error: syntax error near 8443"), errors.New("exit status 1")
		}
		return nil, nil
	}
	f.call("nft refuses", 422, "nft_check_failed", "PUT", "/firewall", fwConfig(t, nil, fwRule("accept", "8443"), fwRule("drop", "20000-30000")))
	f.nft.checkFn = nil
	f.check("after an nft refusal", m)

	f.call("free my entry", 200, "", "PUT", "/firewall", open)
	f.call("confirm free", 200, "", "POST", "/firewall/confirm", nil)
	m.rules = 1
	f.call("tight rules pending", 200, "", "PUT", "/firewall", tight)
	m.pending = true
	f.call("drop my allowlist entry a pending change needs", 422, "your own address", "DELETE", "/firewall/sets/allowlist/entries/"+me["id"].(string), nil)
	f.check("entry kept for the pending change", m)
	f.call("revert tight", 200, "", "POST", "/firewall/revert", nil)
	m.pending = false
	f.call("drop my allowlist entry once nothing needs it", 204, "", "DELETE", "/firewall/sets/allowlist/entries/"+me["id"].(string), nil)
	delete(m.allow, callerAddr)
	f.check("done", m)

	f.remote = true
	f.call("block the controller", 422, "your own address", "POST", "/firewall/sets/blocklist/entries", map[string]any{"cidr": "192.0.2.50"})
	f.remote = false
}
