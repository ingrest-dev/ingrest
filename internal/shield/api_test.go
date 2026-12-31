package shield

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/go-chi/chi/v5"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/waf"
)

const siteA = "01a19000-0000-7000-8000-0000000000a1"

type shAPI struct {
	t   *testing.T
	api humatest.TestAPI
	s   *Service
	reg *api.Registry
	as  *auth.Principal
}

func newShieldAPI(t *testing.T, s *Service) *shAPI {
	t.Helper()
	mux := chi.NewMux()
	h := &shAPI{t: t, s: s, as: &auth.Principal{Source: auth.SourceToken, Actor: "token:t", TokenID: "t", Scopes: []string{"*", auth.ScopeSudo}, IP: netip.MustParseAddr("198.51.100.20")}}
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), h.as)))
		})
	})
	h.api = humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	h.reg = api.NewRegistry(h.api, audit.NewRecorder(s.st))
	Register(h.reg, s)
	return h
}

func (h *shAPI) call(name string, want int, wantIn, method, path string, body any) map[string]any {
	h.t.Helper()
	args := []any{"X-CSRF-Token: " + h.as.CSRFToken}
	if body != nil {
		args = append(args, body)
	}
	resp := h.api.Do(method, path, args...)
	var out map[string]any
	_ = json.Unmarshal(resp.Body.Bytes(), &out)
	if resp.Code != want || wantIn != "" && !strings.Contains(resp.Body.String(), wantIn) {
		h.t.Fatalf("%s: %s %s answered %d %s, want %d with %q", name, method, path, resp.Code, resp.Body.String(), want, wantIn)
	}
	return out
}

func (h *shAPI) lastAudit(op string) map[string]any {
	h.t.Helper()
	rows, err := h.s.st.Q.ListAuditChain(h.t.Context(), db.ListAuditChainParams{AfterID: "", Lim: 10000})
	if err != nil {
		h.t.Fatal(err)
	}
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Operation == op {
			var d map[string]any
			_ = json.Unmarshal([]byte(rows[i].Details), &d)
			if d == nil {
				d = map[string]any{}
			}
			d["_target"] = rows[i].Target
			return d
		}
	}
	h.t.Fatalf("no audit entry for %s", op)
	return nil
}

func TestBotsUpdateReportsAFailedRender(t *testing.T) {
	feed, _ := serveBotFeed(t, map[string][]string{"google": {"google-crawler"}})
	s, fs := newService(t, site("s1", "shop"))
	feed.publish(s.deps.Now(), map[string][]string{"google-crawler": {"66.249.64.0/27"}})
	s.deps.BotsFile = filepath.Join(t.TempDir(), "bots.json")
	rule := ShieldRule{Name: "fake", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "bot", Op: "in", Values: []string{BotFake}}}}
	if _, err := s.CreateRule(t.Context(), Options{Actor: "test"}, rule); err != nil {
		t.Fatal(err)
	}
	h := newShieldAPI(t, s)
	h.call("first download", 200, `"prefixes":1`, "POST", "/shield/bots/update", nil)
	fs.refreshErr = errors.New("nginx -t failed")
	feed.publish(s.deps.Now(), map[string][]string{"google-crawler": {"66.249.64.0/27", "66.249.65.0/27"}})
	if resp := h.api.Do("POST", "/shield/bots/update"); resp.Code == http.StatusOK {
		t.Fatalf("a failed render answered 200: %s", resp.Body.String())
	}
	fs.refreshErr = nil
	h.call("retry", 200, `"prefixes":2`, "POST", "/shield/bots/update", nil)
}

func TestCRSDownloadFailuresAreBadGateway(t *testing.T) {
	s, _ := newService(t, site(siteA, "shop"))
	crs := &fakeCRS{version: waf.DefaultCRS, fetchErr: errors.New("github.com: connection timed out")}
	s.deps.CRS, s.deps.WAFModule = crs, func(context.Context) bool { return true }
	h := newShieldAPI(t, s)
	profile := map[string]any{"mode": WAFDetect, "paranoia": 1, "inbound": 5, "outbound": 4}
	h.call("site WAF", http.StatusBadGateway, "connection timed out", "PUT", "/shield/waf/sites/"+siteA, map[string]any{"profile": profile, "exclusions": []any{}})
	h.call("WAF", http.StatusBadGateway, "connection timed out", "PUT", "/shield/waf", map[string]any{"sites": map[string]any{siteA: profile}, "exclusions": []any{}})
	h.call("latest CRS", http.StatusBadGateway, "connection timed out", "POST", "/shield/waf/crs", map[string]any{})
	crs.fetchErr = nil
	h.call("unknown version", http.StatusUnprocessableEntity, "", "POST", "/shield/waf/crs", map[string]any{"version": "nope"})
}

func TestWAFFieldErrorsNameTheRequestBody(t *testing.T) {
	s, _ := newService(t, site(siteA, "shop"))
	s.deps.CRS, s.deps.WAFModule = &fakeCRS{version: waf.DefaultCRS, installed: true}, func(context.Context) bool { return true }
	h := newShieldAPI(t, s)
	h.call("site exclusion", 422, `"location":"body.exclusions[0].path"`, "PUT", "/shield/waf/sites/"+siteA, map[string]any{"exclusions": []any{map[string]any{"rule": 1, "path": "admin"}}})
	gone := "01a19000-0000-7000-8000-0000000000ff"
	h.call("exclusion after a stale one", 422, `"location":"body.exclusions[1].path"`, "PUT", "/shield/waf", map[string]any{"sites": map[string]any{}, "exclusions": []any{
		map[string]any{"rule": 1, "sites": []string{gone}},
		map[string]any{"rule": 1, "path": "admin"},
	}})
}

func TestShieldAuditNamesWhatChanged(t *testing.T) {
	s, _ := newService(t, site(siteA, "shop"))
	s.deps.CRS, s.deps.WAFModule = &fakeCRS{version: waf.DefaultCRS, installed: true}, func(context.Context) bool { return true }
	h := newShieldAPI(t, s)
	want := func(op string, kv map[string]any) {
		t.Helper()
		d := h.lastAudit(op)
		for k, v := range kv {
			if fmt.Sprint(d[k]) != fmt.Sprint(v) {
				t.Fatalf("%s audit %s = %v, want %v (%v)", op, k, d[k], v, d)
			}
		}
	}
	rule := map[string]any{"name": "admin", "action": "block", "conditions": []any{map[string]any{"field": "path", "op": "starts", "values": []string{"/admin"}}}}
	h.call("dry create", 201, "", "POST", "/shield/rules?dry_run=true", rule)
	want("createShieldRule", map[string]any{"dry_run": true, "name": "admin"})
	created := h.call("create", 201, "", "POST", "/shield/rules", rule)
	id := created["rule"].(map[string]any)["id"].(string)
	want("createShieldRule", map[string]any{"dry_run": nil, "name": "admin"})
	h.call("bad create", 422, "", "POST", "/shield/rules", map[string]any{"name": "bad", "action": "block", "conditions": []any{map[string]any{"field": "path", "op": "starts", "values": []string{"admin"}}}})
	want("createShieldRule", map[string]any{"name": "bad"})
	h.call("disable", 200, "", "PUT", "/shield/rules/"+id+"/enabled", map[string]any{"enabled": false})
	want("setShieldRuleEnabled", map[string]any{"enabled": false})
	h.call("preset", 200, "", "PUT", "/shield/presets/generic", map[string]any{"enabled": true, "all": true})
	want("setShieldPreset", map[string]any{"enabled": true, "all": true})
	h.call("challenge", 200, "", "PUT", "/shield/challenge", map[string]any{"bits": 18, "ttl": 3600})
	want("setShieldChallenge", map[string]any{"bits": 18, "ttl": 3600})
	h.call("site WAF", 200, "", "PUT", "/shield/waf/sites/"+siteA, map[string]any{"profile": map[string]any{"mode": WAFBlock, "paranoia": 1, "inbound": 5, "outbound": 4}, "exclusions": []any{}})
	want("setShieldSiteWAF", map[string]any{"mode": WAFBlock})
	h.call("delete", 200, "", "DELETE", "/shield/rules/"+id, nil)
	want("deleteShieldRule", map[string]any{"name": "admin"})
}

func TestOutageOpsAreDestructive(t *testing.T) {
	s, _ := newService(t)
	h := newShieldAPI(t, s)
	want := map[string]bool{"setShieldAttack": true, "setShieldChallenge": true}
	for _, op := range h.reg.Ops() {
		if want[op.ID] {
			if !op.Destructive {
				t.Errorf("%s cuts off non-browser clients but is not destructive", op.ID)
			}
			delete(want, op.ID)
		}
	}
	if len(want) != 0 {
		t.Fatalf("not registered: %v", want)
	}
}

func TestPreviewTakesACreateBody(t *testing.T) {
	s, _ := newService(t, site(siteA, "shop"))
	h := newShieldAPI(t, s)
	conds := []map[string]any{{"field": "path", "op": "starts", "values": []string{"/wp-login.php"}}}
	bare := h.api.Do("POST", "/shield/rules/preview", map[string]any{"conditions": conds})
	full := h.api.Do("POST", "/shield/rules/preview", map[string]any{
		"name": "login flood", "sites": []string{}, "conditions": conds, "action": "limit", "ban": true, "log_only": true, "disabled": false,
		"limit": map[string]any{"requests": 10, "per": "minute"},
	})
	if full.Code == http.StatusUnprocessableEntity || full.Code != bare.Code || full.Body.String() != bare.Body.String() {
		t.Fatalf("rule fields changed the preview: %d %s / %d %s", bare.Code, bare.Body, full.Code, full.Body)
	}
	h.call("still validated", 422, "action", "POST", "/shield/rules/preview", map[string]any{"conditions": conds, "action": "explode"})
}
