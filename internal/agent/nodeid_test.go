package agent

import (
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
)

type chunked struct {
	data []byte
	rnd  *rand.Rand
}

func (c *chunked) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	n := min(1+c.rnd.IntN(40), len(c.data), len(p))
	copy(p, c.data[:n])
	c.data = c.data[n:]
	return n, nil
}

func TestNodeIDRewriteAcrossChunks(t *testing.T) {
	const id = "01a16e00-0000-7000-8000-0000000000f1"
	items := []map[string]any{
		{"id": "a", "node_id": "local", "note": `"node_id":"local"`},
		{"id": "b", "node_id": "other"},
		{"id": "c", "node_id": "local", "spec": map[string]any{"node_id": "local"}},
	}
	raw, err := json.Marshal(map[string]any{"items": items, "pad": strings.Repeat("x", 3000)})
	if err != nil {
		t.Fatal(err)
	}
	for seed := range uint64(200) {
		body := &nodeIDRewriter{src: io.NopCloser(&chunked{data: raw, rnd: rand.New(rand.NewPCG(seed, 1))}), with: []byte(`"node_id":"` + id + `"`)}
		out, err := io.ReadAll(iotest.OneByteReader(body))
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Items []map[string]any `json:"items"`
		}
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatalf("seed %d: %v\n%s", seed, err, out)
		}
		spec := got.Items[2]["spec"].(map[string]any)
		if got.Items[0]["node_id"] != id || got.Items[1]["node_id"] != "other" || got.Items[2]["node_id"] != id || spec["node_id"] != id {
			t.Fatalf("seed %d: %v", seed, got.Items)
		}
		if got.Items[0]["note"] != `"node_id":"local"` {
			t.Fatalf("seed %d: a string value was rewritten: %q", seed, got.Items[0]["note"])
		}
	}
}

func TestNodeRepliesCarryTheNodeID(t *testing.T) {
	st := openStore(t)
	ctl, _ := startController(t, st)
	node := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/sites":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"items":[{"id":"s1","node_id":"local","name":"blog"}]}`)
		case "/api/v1/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"id\":\"j1\",\"node_id\":\"local\"}\n\n")
		default:
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, `"node_id":"local"`)
		}
	})
	id := attachFake(t, ctl, st, node)
	proxy, ok := ctl.Proxy(id)
	if !ok {
		t.Fatal("no proxy")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { proxy.ServeHTTP(w, asAdmin(r)) }))
	t.Cleanup(srv.Close)
	for path, want := range map[string]string{
		"/api/v1/sites":  `{"items":[{"id":"s1","node_id":"` + id + `","name":"blog"}]}`,
		"/api/v1/events": "data: {\"id\":\"j1\",\"node_id\":\"" + id + "\"}\n\n",
		"/api/v1/file":   `"node_id":"local"`,
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if string(body) != want {
			t.Fatalf("%s: %s, want %s", path, body, want)
		}
	}
}
