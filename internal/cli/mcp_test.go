package cli

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/server"
)

func socketServer(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s.sock")
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return path
}

func TestBridgeForwardsToPanel(t *testing.T) {
	var (
		mu      sync.Mutex
		seen    []http.Header
		version []string
	)
	path := socketServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, r.Header.Clone())
		version = append(version, r.Header.Get("MCP-Protocol-Version"))
		mu.Unlock()
		switch {
		case r.URL.Path != "/mcp":
			w.WriteHeader(http.StatusNotFound)
		case bytes.Contains(body, []byte("notifications/")):
			w.WriteHeader(http.StatusAccepted)
		case bytes.Contains(body, []byte(`"initialize"`)):
			_, _ = w.Write([]byte("{\n \"jsonrpc\":\"2.0\",\"id\":1,\n \"result\":{\"protocolVersion\":\"2025-11-25\"}}\n"))
		case bytes.Contains(body, []byte("disabled_tool")):
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"detail":"MCP is turned off in the panel"}`))
		default:
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{}}`))
		}
	})
	b := &mcpBridge{client: socketClient(path), destructive: true}
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		``,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
	}, "\n") + "\n"
	var out bytes.Buffer
	if err := b.run(context.Background(), strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(out.String()), "\n"); len(lines) != 1 || !strings.Contains(lines[0], `"protocolVersion":"2025-11-25"`) {
		t.Fatalf("output %q", out.String())
	}
	out.Reset()
	call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"sites_list"}}` + "\n"
	if err := b.run(context.Background(), strings.NewReader(call), &out); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	last := seen[len(seen)-1]
	mu.Unlock()
	if last.Get(server.HeaderDestructive) != "1" || last.Get("Mcp-Method") != "tools/call" || last.Get("Mcp-Name") != "sites_list" || last.Get("MCP-Protocol-Version") != "2025-11-25" {
		t.Fatalf("headers %v", last)
	}

	out.Reset()
	refused := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"disabled_tool"}}` + "\n"
	if err := b.run(context.Background(), strings.NewReader(refused), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"id":7`) || !strings.Contains(out.String(), "turned off") {
		t.Fatalf("refusal %q", out.String())
	}
}

func TestBridgeReportsStoppedPanel(t *testing.T) {
	b := &mcpBridge{client: socketClient(filepath.Join(t.TempDir(), "none.sock"))}
	err := b.run(context.Background(), strings.NewReader(""), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("err %v", err)
	}
}

func TestBridgeForwardsProfile(t *testing.T) {
	var (
		mu      sync.Mutex
		queries []string
	)
	path := socketServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.RawQuery)
		mu.Unlock()
		if r.URL.Query().Get("toolsets") == "nope" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"detail":"unknown toolset \"nope\""}`))
			return
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	})
	line := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n"
	for _, c := range []struct {
		profile, toolsets, want string
	}{
		{"", "", ""},
		{"full", "", "profile=full"},
		{"compact", "sites,containers", "profile=compact&toolsets=sites%2Ccontainers"},
	} {
		q, err := bridgeQuery(c.profile, c.toolsets)
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		queries = nil
		mu.Unlock()
		b := &mcpBridge{client: socketClient(path), query: q}
		if err := b.run(context.Background(), strings.NewReader(line+line), io.Discard); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		got := append([]string(nil), queries...)
		mu.Unlock()
		if len(got) != 3 {
			t.Fatalf("%+v: %d requests", c, len(got))
		}
		for _, g := range got {
			if g != c.want {
				t.Fatalf("%+v: query %q", c, g)
			}
		}
	}
	if _, err := bridgeQuery("bogus", ""); err == nil {
		t.Fatal("bad profile accepted")
	}
	q, _ := bridgeQuery("", "nope")
	b := &mcpBridge{client: socketClient(path), query: q}
	if err := b.run(context.Background(), strings.NewReader(line), io.Discard); err == nil || !strings.Contains(err.Error(), "unknown toolset") {
		t.Fatalf("panel refusal at start: %v", err)
	}
}
