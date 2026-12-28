package agent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestNodeReportsItsPanelPolicy(t *testing.T) {
	nodeDB := openStore(t)
	row := db.AgentController{ID: "01a16e00-0000-7000-8000-00000000c002", Name: "main", Fingerprint: strings.Repeat("cd", 32)}
	if err := nodeDB.Q.InsertAgentController(t.Context(), db.InsertAgentControllerParams{ID: row.ID, Name: row.Name, Fingerprint: row.Fingerprint, CreatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	var policy atomic.Pointer[PanelPolicy]
	ag, err := NewAgent(AgentDeps{Store: nodeDB, Dir: t.TempDir(), Version: "0.3.0", Audit: audit.NewRecorder(nodeDB), Inner: http.NotFoundHandler(), Panel: func(context.Context) (PanelPolicy, error) {
		if p := policy.Load(); p != nil {
			return *p, nil
		}
		return PanelPolicy{}, errors.New("db busy")
	}})
	if err != nil {
		t.Fatal(err)
	}
	real := ag.handler(row, netip.MustParseAddr("192.0.2.1"))
	var raw atomic.Value
	raw.Store("")
	node := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch body := raw.Load().(string); body {
		case "":
			real.ServeHTTP(w, r)
		case "down":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			_, _ = io.WriteString(w, body)
		}
	})
	st := openStore(t)
	ctl, _ := startController(t, st)
	id := attachFake(t, ctl, st, node)
	window := PanelPolicy{When: "window", Pending: "0.3.1"}
	long := PanelPolicy{When: "now", Pending: strings.Repeat("9", maxVersion) + "…"}
	notify := PanelPolicy{When: "notify"}
	for _, s := range []struct {
		name   string
		policy *PanelPolicy
		raw    string
		online bool
		want   *PanelPolicy
	}{
		{"unreadable policy", nil, "", true, nil},
		{"in the window", &window, "", true, &window},
		{"changed on the node", &notify, "", true, &notify},
		{"older node", nil, `{"version":"0.2.8","api_level":1}`, true, nil},
		{"back to the window", &window, "", true, &window},
		{"null", nil, `{"version":"0.3.0","panel_update":null}`, true, nil},
		{"wrong type", nil, `{"version":"0.3.0","panel_update":[1]}`, true, nil},
		{"wrong field type", nil, `{"version":"0.3.0","panel_update":{"when":1}}`, true, nil},
		{"unknown when", nil, `{"version":"0.3.0","panel_update":{"when":"x","pending":"0.3.1"}}`, true, nil},
		{"long version", nil, `{"version":"0.3.0","panel_update":{"when":"now","pending":"` + strings.Repeat("9", 500) + `"}}`, true, &long},
		{"window again", &window, "", true, &window},
		{"offline", &window, "down", false, nil},
		{"online again", &window, "", true, &window},
	} {
		policy.Store(s.policy)
		raw.Store(s.raw)
		ctl.checkAll(t.Context())
		got, ok := ctl.Status(id)
		if !ok || got.Online != s.online {
			t.Fatalf("%s: online %v, error %q", s.name, got.Online, got.Error)
		}
		all := ctl.Statuses()
		if len(all) != 1 || all[0].Panel != got.Panel {
			t.Fatalf("%s: statuses %+v", s.name, all)
		}
		if (got.Panel == nil) != (s.want == nil) || got.Panel != nil && *got.Panel != *s.want {
			t.Fatalf("%s: policy %+v, want %+v", s.name, got.Panel, s.want)
		}
	}
}
