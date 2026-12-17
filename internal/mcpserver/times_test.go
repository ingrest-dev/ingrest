package mcpserver

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestRelativeTime(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Duration{
		"1h": time.Hour, "30m": 30 * time.Minute, "2d": 48 * time.Hour, "1w": 7 * 24 * time.Hour,
		"90s": 90 * time.Second, "1h30m": 90 * time.Minute, "-15m": 15 * time.Minute, "2 days ago": 48 * time.Hour, " 3H ": 3 * time.Hour,
	} {
		at, ok := relativeTime(in, now)
		if !ok || now.Sub(at) != want {
			t.Fatalf("%q: %v %v", in, at, ok)
		}
	}
	for _, in := range []string{"", "2026-12-17T10:00:00Z", "yesterday", "1y", "h", "99999999999d"} {
		if at, ok := relativeTime(in, now); ok {
			t.Fatalf("%q parsed as %v", in, at)
		}
	}
}

func TestRelativeTimeArgs(t *testing.T) {
	st := storetest.Open(t)
	box, err := secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	reg := api.NewRegistry(humachi.New(chi.NewMux(), huma.DefaultConfig("t", "1")), audit.NewRecorder(st))
	api.Register(reg, api.Op{ID: "listThingEvents", Method: http.MethodGet, Path: "/things/{id}/events", Tag: "T", Scope: "things:read", ReadOnly: true, Summary: "Events"}, func(context.Context, *struct {
		ID    string    `path:"id"`
		Since time.Time `query:"since" doc:"Oldest event"`
		Until time.Time `query:"until"`
	},
	) (*struct{}, error) {
		return nil, nil
	})
	exec := &fakeExec{}
	s := New(reg, exec, Deps{Store: st, Box: box, Audit: audit.NewRecorder(st), NodeLocal: func(string) bool { return false }})
	tl := s.allTools()[0]
	since, _ := tl.props["since"].(map[string]any)
	if _, ok := since["format"]; ok || !strings.Contains(since["description"].(string), "Oldest event. "+relativeNote) {
		t.Fatalf("since schema %v", since)
	}
	before := time.Now()
	if out, isErr := call(t, s, destroyer(), tl.def.Name, map[string]any{"id": "a", "since": "1h", "until": "2026-12-17T10:00:00Z"}); isErr {
		t.Fatal(out)
	}
	u, err := url.Parse(strings.TrimPrefix(exec.calls[0], "GET "))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	at, err := time.Parse(time.RFC3339, q.Get("since"))
	if err != nil || before.Sub(at) < time.Hour-time.Second || before.Sub(at) > time.Hour+time.Minute {
		t.Fatalf("since %q", q.Get("since"))
	}
	if q.Get("until") != "2026-12-17T10:00:00Z" {
		t.Fatalf("until %q", q.Get("until"))
	}
}
