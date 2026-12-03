package agent

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/go-chi/chi/v5"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

type nodesAPI struct {
	t   *testing.T
	api humatest.TestAPI
}

func newNodesAPI(t *testing.T, ag *Agent, ctl *Controller) *nodesAPI {
	t.Helper()
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := &auth.Principal{Source: auth.SourceCLI, Actor: "root", Scopes: []string{"*", auth.ScopeSudo}}
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
		})
	})
	tapi := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	Register(api.NewRegistry(tapi, audit.NewRecorder(ctl.deps.Store)), ag, ctl)
	return &nodesAPI{t: t, api: tapi}
}

func (n *nodesAPI) call(name string, want int, wantField, method, path string, body any) map[string]any {
	n.t.Helper()
	var args []any
	if body != nil {
		args = append(args, body)
	}
	resp := n.api.Do(method, path, args...)
	var out map[string]any
	_ = json.Unmarshal(resp.Body.Bytes(), &out)
	if resp.Code != want {
		n.t.Fatalf("%s: %s %s answered %d %s, want %d", name, method, path, resp.Code, resp.Body.String(), want)
	}
	if wantField != "" && !strings.Contains(resp.Body.String(), wantField) {
		n.t.Fatalf("%s: answer %s does not name %q", name, resp.Body.String(), wantField)
	}
	return out
}

func TestNodesAPISequence(t *testing.T) {
	ctlDB, agentDB := openStore(t), openStore(t)
	ctl, port := startController(t, ctlDB)
	ag := startAgent(t, agentDB, t.TempDir(), echoInner())
	n := newNodesAPI(t, ag, ctl)
	ctx := t.Context()

	if ep := n.call("endpoint", 200, "", "GET", "/nodes/endpoint", nil); ep["enabled"] != true || ep["listening"] != true {
		t.Fatalf("endpoint: %v", ep)
	}
	for _, bad := range []struct {
		body  map[string]any
		field string
	}{
		{map[string]any{"enabled": true, "port": 80, "host": "127.0.0.1"}, "body.port"},
		{map[string]any{"enabled": true, "port": port, "host": "panel.example.com:443"}, "body.host"},
		{map[string]any{"enabled": true, "port": port, "host": "-panel.example.com"}, "body.host"},
		{map[string]any{"enabled": true, "port": port, "host": "panel-.example.com"}, "body.host"},
		{map[string]any{"enabled": true, "port": port, "host": "panel.-example.com"}, "body.host"},
		{map[string]any{"enabled": true, "port": port, "host": "pa_nel.example.com"}, "body.host"},
		{map[string]any{"enabled": true, "port": port, "host": "panel..example.com"}, "body.host"},
		{map[string]any{"enabled": true, "port": port, "host": "[::1]"}, "body.host"},
		{map[string]any{"enabled": true, "port": port, "host": strings.Repeat("a", 64) + ".example.com"}, "body.host"},
	} {
		n.call("endpoint "+bad.field, 422, bad.field, "PUT", "/nodes/endpoint", bad.body)
	}
	for _, good := range []string{"panel.example.com", "xn--e1afmkfd.example", "a-b.c-d.example", "2001:db8::1", "10.0.0.1", "127.0.0.1"} {
		if ep := n.call("endpoint host "+good, 200, "", "PUT", "/nodes/endpoint", map[string]any{"enabled": true, "port": port, "host": good}); ep["host"] != good {
			t.Fatalf("host %s stored as %v", good, ep["host"])
		}
	}
	if ep := n.call("endpoint after refusals", 200, "", "GET", "/nodes/endpoint", nil); ep["port"] != float64(port) || ep["host"] != "127.0.0.1" {
		t.Fatalf("a refused update changed the endpoint: %v", ep)
	}

	for _, bad := range []struct{ name, field string }{
		{"", "body.name"},
		{"   ", "body.name"},
		{"local", "body.name"},
		{"edge\nfake line", "body.name"},
		{"edge\x1b[31m", "body.name"},
		{"edge\u200b", "body.name"},
	} {
		n.call("join code named "+bad.name, 422, bad.field, "POST", "/nodes/join-codes", map[string]any{"name": bad.name})
	}
	n.call("join code for an unknown node", 404, "", "POST", "/nodes/join-codes", map[string]any{"node_id": "01a16e00-0000-7000-8000-000000000003"})
	n.call("join code for the local node", 404, "", "POST", "/nodes/join-codes", map[string]any{"node_id": "local"})

	jc := n.call("join code", 200, "", "POST", "/nodes/join-codes", map[string]any{"name": "  Edge Berlin  "})
	if jc["name"] != "Edge Berlin" || !strings.HasPrefix(jc["code"].(string), "igj_") {
		t.Fatalf("join code: %v", jc)
	}
	n.call("join with garbage", 400, `"code":"invalid"`, "POST", "/agent/controllers", map[string]any{"code": "igj_not-a-code"})
	joined := n.call("join", 200, "", "POST", "/agent/controllers", map[string]any{"code": jc["code"]})
	if joined["name"] != "main" || joined["fingerprint"] != ctl.id.Fingerprint {
		t.Fatalf("joined controller: %v", joined)
	}
	n.call("join with a used code", 400, `"code":"invalid"`, "POST", "/agent/controllers", map[string]any{"code": jc["code"]})
	row, err := ctlDB.Q.GetNodeByFingerprint(ctx, ag.Fingerprint())
	if err != nil || row.Name != "Edge Berlin" {
		t.Fatalf("node row %+v %v", row, err)
	}
	waitFor(t, "node online", online(ctl, row.ID))
	if st := n.call("agent", 200, "", "GET", "/agent", nil); len(st["controllers"].([]any)) != 1 {
		t.Fatalf("agent status: %v", st)
	}
	n.call("join code with a taken name", 422, "body.name", "POST", "/nodes/join-codes", map[string]any{"name": "Edge Berlin"})

	n.call("remove local", 409, `"code":"local_node"`, "DELETE", "/nodes/local", nil)
	n.call("remove unknown", 404, "", "DELETE", "/nodes/01a16e00-0000-7000-8000-000000000004", nil)
	n.call("revoke unknown controller", 404, "", "DELETE", "/agent/controllers/01a16e00-0000-7000-8000-000000000005", nil)
	if out := n.call("remove", 200, "", "DELETE", "/nodes/"+row.ID, nil); out["left"] != true {
		t.Fatalf("remove: %v", out)
	}
	waitFor(t, "agent forgot the controller", func() bool {
		st, err := ag.Status(ctx)
		return err == nil && len(st.Controllers) == 0
	})
	n.call("remove twice", 404, "", "DELETE", "/nodes/"+row.ID, nil)
	n.call("reconnect a removed node", 404, "", "POST", "/nodes/join-codes", map[string]any{"node_id": row.ID})

	pending := n.call("join code before turning off", 200, "", "POST", "/nodes/join-codes", map[string]any{"name": "edge-2"})
	if ep := n.call("turn off", 200, "", "PUT", "/nodes/endpoint", map[string]any{"enabled": false, "port": port, "host": "127.0.0.1"}); ep["enabled"] != false {
		t.Fatalf("endpoint after off: %v", ep)
	}
	n.call("join code while off", 409, `"code":"endpoint_off"`, "POST", "/nodes/join-codes", map[string]any{"name": "edge-3"})
	n.call("turn on", 200, "", "PUT", "/nodes/endpoint", map[string]any{"enabled": true, "port": port, "host": "127.0.0.1"})
	waitFor(t, "endpoint", func() bool { return ctl.EndpointStatus(ctx).Listening })
	n.call("join with a code from before off", 400, `"code":"invalid"`, "POST", "/agent/controllers", map[string]any{"code": pending["code"]})
	if _, err := ctlDB.Q.GetNodeByFingerprint(ctx, ag.Fingerprint()); err == nil {
		t.Fatal("a code dropped by turning the endpoint off enrolled the agent")
	}
}
