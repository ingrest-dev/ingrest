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
	"time"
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
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	node := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/sites", "/api/v1/sites/s1":
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/api/v1/sites" {
				_, _ = io.WriteString(w, `{"items":[{"id":"s1","node_id":"local","name":"blog"}]}`)
				return
			}
			_, _ = io.WriteString(w, `{"id":"s1","node_id":"local","name":"blog"}`)
		case "/api/v1/jobs/j1/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: status\ndata: {\"node_id\":\"local\",\"id\":\"j1\",\"kind\":\"sites.apply\"}\n\n")
			w.(http.Flusher).Flush()
			<-release
		case "/api/v1/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, eventsFrames)
			w.(http.Flusher).Flush()
			<-release
		case "/api/v1/containers/c1/env":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"env":{"node_id":"local"}}`)
		case "/api/v1/audit/export":
			w.Header().Set("Content-Type", "application/jsonl")
			_, _ = io.WriteString(w, `{"id":"a1","node_id":"local"}`)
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
	get := func(path string) io.ReadCloser {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res.Body
	}
	for _, c := range []struct{ path, want string }{
		{"/api/v1/sites", `{"items":[{"id":"s1","node_id":"` + id + `","name":"blog"}]}`},
		{"/api/v1/sites/s1", `{"id":"s1","node_id":"` + id + `","name":"blog"}`},
		{"/api/v1/containers/c1/env", `{"env":{"node_id":"local"}}`},
		{"/api/v1/audit/export", `{"id":"a1","node_id":"local"}`},
		{"/api/v1/file", `"node_id":"local"`},
	} {
		rc := get(c.path)
		body, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		if string(body) != c.want {
			t.Fatalf("%s: %s, want %s", c.path, body, c.want)
		}
	}
	body := get("/api/v1/jobs/j1/events")
	defer func() { _ = body.Close() }()
	want := "event: status\ndata: {\"node_id\":\"" + id + "\",\"id\":\"j1\",\"kind\":\"sites.apply\"}\n\n"
	got := make(chan string, 1)
	go func() {
		buf := make([]byte, len(want))
		n, _ := io.ReadFull(body, buf)
		got <- string(buf[:n])
	}()
	select {
	case s := <-got:
		if s != want {
			t.Fatalf("event %q, want %q", s, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an event of an open stream is held back")
	}
	events := get("/api/v1/events")
	defer func() { _ = events.Close() }()
	want = strings.ReplaceAll(eventsFrames, `"status","at":"2026-12-07T00:00:00Z","data":{"id":"j1","node_id":"local"`, `"status","at":"2026-12-07T00:00:00Z","data":{"id":"j1","node_id":"`+id+`"`)
	want = strings.ReplaceAll(want, `"log","at":"2026-12-07T00:00:00Z","data":{"node_id":"local"`, `"log","at":"2026-12-07T00:00:00Z","data":{"node_id":"`+id+`"`)
	go func() {
		buf := make([]byte, len(want))
		n, _ := io.ReadFull(events, buf)
		got <- string(buf[:n])
	}()
	select {
	case s := <-got:
		if s != want {
			t.Fatalf("events\n%s\nwant\n%s", s, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("events of an open stream are held back")
	}
}

const eventsFrames = "event: event\ndata: {\"topic\":\"containers\",\"type\":\"event\",\"at\":\"2026-12-07T00:00:00Z\",\"data\":{\"labels\":{\"node_id\":\"local\"}}}\n\n" +
	"event: event\ndata: {\"topic\":\"jobs\",\"type\":\"status\",\"at\":\"2026-12-07T00:00:00Z\",\"data\":{\"id\":\"j1\",\"node_id\":\"local\"}}\n\n" +
	": ping\n\n" +
	"event: event\ndata: {\"topic\":\"job:j1\",\"type\":\"log\",\"at\":\"2026-12-07T00:00:00Z\",\"data\":{\"node_id\":\"local\",\"line\":\"x\"}}\n\n"

func TestJobFramesAcrossChunks(t *testing.T) {
	const id = "01a16e00-0000-7000-8000-0000000000f1"
	want := strings.ReplaceAll(eventsFrames, `"data":{"id":"j1","node_id":"local"`, `"data":{"id":"j1","node_id":"`+id+`"`)
	want = strings.ReplaceAll(want, `"data":{"node_id":"local","line"`, `"data":{"node_id":"`+id+`","line"`)
	for seed := range uint64(200) {
		body := &nodeIDRewriter{src: io.NopCloser(&chunked{data: []byte(eventsFrames), rnd: rand.New(rand.NewPCG(seed, 2))}), with: []byte(`"node_id":"` + id + `"`), frames: true}
		out, err := io.ReadAll(body)
		if err != nil {
			t.Fatal(err)
		}
		if string(out) != want {
			t.Fatalf("seed %d:\n%s\nwant\n%s", seed, out, want)
		}
	}
}

type endless struct{ sent int }

func (e *endless) Read(p []byte) (int, error) {
	if e.sent > 8*maxFrame {
		return 0, io.EOF
	}
	for i := range p {
		p[i] = 'x'
	}
	e.sent += len(p)
	return len(p), nil
}

func TestEventsWithoutFrameEndStayBounded(t *testing.T) {
	src := &endless{}
	body := &nodeIDRewriter{src: io.NopCloser(src), with: []byte(`"node_id":"n"`), frames: true}
	buf := make([]byte, 64<<10)
	if _, err := io.ReadFull(body, buf); err != nil {
		t.Fatal(err)
	}
	if src.sent > 2*maxFrame || len(body.raw) > maxFrame+len(body.buf) {
		t.Fatalf("read %d bytes and holds %d before passing anything on", src.sent, len(body.raw))
	}
}
