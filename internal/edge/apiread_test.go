package edge

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type edgeAPIFunc func(*http.Request) *http.Response

func (f edgeAPIFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

func TestEdgeAPIReads(t *testing.T) {
	answers := map[string]struct {
		status int
		body   string
	}{}
	m := &Manager{api: &http.Client{Transport: edgeAPIFunc(func(r *http.Request) *http.Response {
		a, ok := answers[r.URL.Path]
		if !ok {
			a.status = http.StatusNotFound
		}
		return &http.Response{StatusCode: a.status, Body: io.NopCloser(strings.NewReader(a.body)), Request: r}
	})}}
	ctx := t.Context()
	set := func(path string, status int, body string) {
		answers[path] = struct {
			status int
			body   string
		}{status, body}
	}

	set("/health", http.StatusOK, "ok\n")
	if err := m.Healthy(ctx); err != nil {
		t.Fatal(err)
	}
	set("/health", http.StatusServiceUnavailable, "")
	if err := m.Healthy(ctx); err == nil || err.Error() != "health: status 503" {
		t.Fatalf("unhealthy: %v", err)
	}

	set("/version", http.StatusOK, " v42 \n")
	if v, err := m.LoadedVersion(ctx); err != nil || v != "v42" {
		t.Fatalf("version %q %v", v, err)
	}
	set("/version", http.StatusInternalServerError, "boom")
	if _, err := m.LoadedVersion(ctx); err == nil || err.Error() != "version: status 500" {
		t.Fatalf("failed version: %v", err)
	}

	set("/connections", http.StatusOK, "Active connections: 5 \nserver accepts handled requests\n 10 9 30 \nReading: 0 Writing: 1 Waiting: 2")
	c, err := m.connections(ctx)
	if err != nil || c.Accepted != 10 || c.Dropped != 1 || c.Active != 3 || c.Idle != 2 {
		t.Fatalf("connections %+v %v", c, err)
	}

	set("/stats", http.StatusOK, `{"zones":[{"name":"z","size":100,"free":40}]}`)
	var st Stats
	if err := m.apiGet(ctx, "stats", &st); err != nil || len(st.Zones) != 1 || st.Zones[0].Size-st.Zones[0].Free != 60 {
		t.Fatalf("stats %+v %v", st, err)
	}
	set("/stats", http.StatusOK, `{"zones":[`+strings.Repeat(`{"name":"z","size":1,"free":1},`, 400_000)+`{}]}`)
	if err := m.apiGet(ctx, "stats", &st); err == nil {
		t.Fatal("an oversized stats body was decoded")
	}
	if _, err := m.apiRead(ctx, "missing", 10); err == nil || err.Error() != "missing: status 404" {
		t.Fatalf("missing path: %v", err)
	}
}
