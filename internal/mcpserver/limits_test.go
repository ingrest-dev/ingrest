package mcpserver

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestSearchTextIsBounded(t *testing.T) {
	s, _, _ := newTestServer(t)
	sess := session(t, s, destroyer(), compact)
	var b strings.Builder
	for i := range 40_000 {
		fmt.Fprintf(&b, "%05x ", i)
	}
	start := time.Now()
	text, _ := callTool(t, sess, searchTool, map[string]any{"query": b.String()})
	if d := time.Since(start); d > 2*time.Second || len(text) > 8<<10 {
		t.Fatalf("%v, %d bytes", d, len(text))
	}
	text, _ = callTool(t, sess, searchTool, map[string]any{"query": "wipe thing"})
	if !strings.Contains(text, "wipeThing") {
		t.Fatalf("short search %s", text)
	}
}

func TestStoredTextIsBounded(t *testing.T) {
	s, _, _ := newTestServer(t)
	ctx := t.Context()
	p := destroyer()
	sess := session(t, s, p, compact)
	long := strings.Repeat("a", 1<<20)
	meta(t, sess, KindRead, long, map[string]any{})
	meta(t, sess, KindRead, "getThing", map[string]any{"id": "x", "node": long})
	var n int
	if err := s.deps.Store.DB.QueryRowContext(ctx, "SELECT max(max(length(tool), length(node))) FROM mcp_calls").Scan(&n); err != nil || n > maxCallName+4 {
		t.Fatalf("journal keeps %d characters, %v", n, err)
	}

	for _, args := range []map[string]any{
		{"id": long, "body": map[string]any{"password": "x"}},
		{"id": "x", "body": map[string]any{"password": long + long}},
	} {
		if out, isErr := call(t, s, p, "wipeThing", args); !isErr || !strings.Contains(out, "no plan was made") {
			t.Fatalf("long arguments: %.200s", out)
		}
	}

	small := map[string]any{"id": "x", "body": map[string]any{"password": "x"}}
	if out, isErr := call(t, s, p, "wipeThing", small); isErr {
		t.Fatal(out)
	}
	now := time.Now().UTC()
	add := func(at time.Time) {
		if err := s.deps.Store.Q.CreateMCPPlan(ctx, db.CreateMCPPlanParams{
			ID: uuid.Must(uuid.NewV7()).String(), Owner: principalKey(p), Actor: p.Actor, Tool: "wipeThing", Args: bytes.Repeat([]byte("a"), planBudget),
			ArgsHash: "h", Status: statusDone, CreatedAt: at, ExpiresAt: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	add(now.Add(-25 * time.Hour))
	if out, isErr := call(t, s, p, "wipeThing", small); isErr {
		t.Fatalf("yesterday's plans count: %s", out)
	}
	add(now)
	if out, isErr := call(t, s, p, "wipeThing", small); !isErr || !strings.Contains(out, "last 24 hours") {
		t.Fatalf("no daily limit: %s", out)
	}
	other := &auth.Principal{Source: auth.SourceToken, Actor: "token:other", TokenID: "other", Scopes: p.Scopes}
	if out, isErr := call(t, s, other, "wipeThing", small); isErr {
		t.Fatalf("another token is limited too: %s", out)
	}
}
