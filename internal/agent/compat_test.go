package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestControllerSendsItsLevel(t *testing.T) {
	var seen http.Header
	p := newPair(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		w.WriteHeader(http.StatusNoContent)
	}))
	if rec := p.do(t, http.MethodPost, "/api/v1/sites"); rec.Code != http.StatusNoContent {
		t.Fatalf("forwarded change: %d %s", rec.Code, rec.Body)
	}
	if seen.Get(HeaderAPILevel) != strconv.Itoa(APILevel) || seen.Get(HeaderVersion) != "ctl" {
		t.Fatalf("node saw level %q version %q", seen.Get(HeaderAPILevel), seen.Get(HeaderVersion))
	}
	st, err := p.ag.Status(t.Context())
	if err != nil || len(st.Controllers) != 1 {
		t.Fatalf("status %+v %v", st, err)
	}
	if c := st.Controllers[0]; c.Version != "ctl" || c.APILevel == nil || *c.APILevel != APILevel || c.Outdated {
		t.Fatalf("controller as the node sees it: %+v", c)
	}
	if rs, ok := p.ctl.Status(p.node); !ok || rs.APILevel != APILevel {
		t.Fatalf("node as the controller sees it: %+v", rs)
	}
}

func TestOlderControllerChangesAreRefused(t *testing.T) {
	st := openStore(t)
	ctx := t.Context()
	row := db.AgentController{ID: "01a16e00-0000-7000-8000-00000000c001", Name: "main", Fingerprint: strings.Repeat("cd", 32)}
	if err := st.Q.InsertAgentController(ctx, db.InsertAgentControllerParams{ID: row.ID, Name: row.Name, Fingerprint: row.Fingerprint, CreatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	reached := map[string]int{}
	newAgent := func() *Agent {
		ag, err := NewAgent(AgentDeps{Store: st, Dir: t.TempDir(), Version: "0.3.0", Audit: audit.NewRecorder(st), Inner: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reached[r.Method+" "+r.URL.Path]++
			w.WriteHeader(http.StatusNoContent)
		})})
		if err != nil {
			t.Fatal(err)
		}
		return ag
	}
	ag := newAgent()
	send := func(method, path string, hdr map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, method, path, nil)
		req.Header.Set(HeaderPrincipal, encodePrincipal(&auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s1"}))
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		ag.handler(row, netip.MustParseAddr("192.0.2.1")).ServeHTTP(rec, req)
		return rec
	}
	type want struct {
		change   int
		outdated bool
		level    int
		version  string
		held     map[string]bool
	}
	steps := []struct {
		name string
		hdr  map[string]string
		want want
	}{
		{"a release before levels", nil, want{http.StatusConflict, true, 0, "", map[string]bool{"0.2.0": true, "0.3.0": true}}},
		{"updated to this release", map[string]string{HeaderAPILevel: "1", HeaderVersion: "0.3.0"}, want{http.StatusNoContent, false, 1, "0.3.0", map[string]bool{"0.3.0": false, "0.2.9": false, "0.3.1": true}}},
		{"garbage level reads as the oldest", map[string]string{HeaderAPILevel: "x", HeaderVersion: "0.3.0"}, want{http.StatusConflict, true, 0, "0.3.0", map[string]bool{"0.3.0": true}}},
		{"negative level", map[string]string{HeaderAPILevel: "-4", HeaderVersion: "0.3.0"}, want{http.StatusConflict, true, 0, "0.3.0", map[string]bool{"0.3.0": true}}},
		{"newer controller", map[string]string{HeaderAPILevel: "2", HeaderVersion: "0.4.0"}, want{http.StatusNoContent, false, 2, "0.4.0", map[string]bool{"0.4.0": false, "0.4.1": true}}},
		{"long version is clipped", map[string]string{HeaderAPILevel: "1", HeaderVersion: strings.Repeat("9", 200)}, want{http.StatusNoContent, false, 1, strings.Repeat("9", maxVersion) + "…", nil}},
		{"back to the old controller", nil, want{http.StatusConflict, true, 0, "", map[string]bool{"0.3.0": true}}},
	}
	for _, s := range steps {
		clear(reached)
		health := send(http.MethodGet, healthPath, s.hdr)
		var h healthResponse
		if err := json.Unmarshal(health.Body.Bytes(), &h); err != nil || health.Code != http.StatusOK || h.APILevel != APILevel || h.Version != "0.3.0" {
			t.Fatalf("%s: health %d %s", s.name, health.Code, health.Body)
		}
		rec := send(http.MethodPost, "/api/v1/sites", s.hdr)
		if rec.Code != s.want.change {
			t.Fatalf("%s: change answered %d %s", s.name, rec.Code, rec.Body)
		}
		if s.want.outdated {
			var p struct{ Code, Detail string }
			_ = json.Unmarshal(rec.Body.Bytes(), &p)
			if p.Code != "controller_outdated" || !strings.Contains(p.Detail, "update the controller") || !strings.Contains(p.Detail, "0.3.0") || reached["POST /api/v1/sites"] != 0 {
				t.Fatalf("%s: refusal %s, reached %v", s.name, rec.Body, reached)
			}
		}
		for _, c := range []struct{ method, path string }{{http.MethodGet, "/api/v1/sites"}, {http.MethodPost, "/hooks/git/abc"}, {http.MethodHead, "/api/v1/sites"}} {
			if rec := send(c.method, c.path, s.hdr); rec.Code != http.StatusNoContent || reached[c.method+" "+c.path] != 1 {
				t.Fatalf("%s: %s %s answered %d %s", s.name, c.method, c.path, rec.Code, rec.Body)
			}
		}
		for _, a := range []*Agent{ag, newAgent()} {
			st, err := a.Status(ctx)
			if err != nil || len(st.Controllers) != 1 {
				t.Fatalf("%s: status %+v %v", s.name, st, err)
			}
			c := st.Controllers[0]
			if c.Outdated != s.want.outdated || c.APILevel == nil || *c.APILevel != s.want.level || c.Version != s.want.version {
				t.Fatalf("%s: controller %+v level %v", s.name, c, c.APILevel)
			}
			out, err := a.Outdated(ctx)
			if err != nil || len(out) != map[bool]int{true: 1}[s.want.outdated] {
				t.Fatalf("%s: outdated %+v %v", s.name, out, err)
			}
			for candidate, held := range s.want.held {
				if by, err := a.HeldBy(ctx, candidate); err != nil || (by != nil) != held {
					t.Fatalf("%s: update to %s held by %+v %v, want %v", s.name, candidate, by, err, held)
				}
			}
		}
	}
	if _, err := ag.Revoke(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	if peers := newAgent().peerSnapshot(ctx); len(peers) != 0 {
		t.Fatalf("a revoked controller is still remembered: %v", peers)
	}
}

func TestCompatOfLevels(t *testing.T) {
	for level, want := range map[int]Compat{APILevel + 1: CompatAhead, APILevel + 5: CompatAhead, APILevel: CompatCurrent, APILevel - 1: CompatBehind, APILevel - 2: CompatUnsupported, APILevel - 9: CompatUnsupported} {
		if got := CompatOf(level); got != want {
			t.Errorf("level %d: %s, want %s", level, got, want)
		}
	}
}
