package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestCallJournalSequence(t *testing.T) {
	s, exec, _ := newTestServer(t)
	s.deps.Remotes = func(context.Context) bool { return true }
	nodeID := uuid.Must(uuid.NewV7()).String()
	if err := s.deps.Store.Q.InsertNode(t.Context(), db.InsertNodeParams{ID: nodeID, Name: "edge2", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	p := destroyer()
	sess := session(t, s, p, compact)
	fullSess := session(t, s, p, full)
	size := func(v any) int64 {
		raw, _ := json.Marshal(v)
		return int64(len(raw))
	}
	seen := 0
	for _, step := range []struct {
		name     string
		run      func() (string, bool)
		reqBytes int64
		tool     string
		status   int
		failed   bool
		node     string
	}{
		{"search", func() (string, bool) { return callTool(t, sess, searchTool, map[string]any{"query": "thing"}) }, size(map[string]any{"query": "thing"}), searchTool, 0, false, ""},
		{"read", func() (string, bool) { return meta(t, sess, KindRead, "getThing", map[string]any{"id": "x1"}) }, size(map[string]any{"id": "x1"}), "getThing", http.StatusOK, false, ""},
		{"read refused by the panel", func() (string, bool) {
			exec.status = http.StatusNotFound
			defer func() { exec.status = 0 }()
			return meta(t, sess, KindRead, "getThing", map[string]any{"id": "x2"})
		}, size(map[string]any{"id": "x2"}), "getThing", http.StatusNotFound, true, ""},
		{"unknown tool", func() (string, bool) { return meta(t, sess, KindRead, "nope", map[string]any{}) }, size(map[string]any{"tool": "nope", "arguments": map[string]any{}}), "nope", 0, true, ""},
		{"no tool name", func() (string, bool) {
			return callTool(t, sess, metaPrefix+KindRead, map[string]any{"arguments": map[string]any{}})
		}, size(map[string]any{"arguments": map[string]any{}}), metaPrefix + KindRead, 0, true, ""},
		{"node by name", func() (string, bool) {
			return meta(t, sess, KindRead, "getThing", map[string]any{"id": "x3", "node": "edge2"})
		}, size(map[string]any{"id": "x3", "node": "edge2"}), "getThing", http.StatusOK, false, nodeID},
		{"full profile", func() (string, bool) { return callTool(t, fullSess, "getThing", map[string]any{"id": "x4"}) }, size(map[string]any{"id": "x4"}), "getThing", http.StatusOK, false, ""},
		{"search again", func() (string, bool) { return callTool(t, sess, searchTool, map[string]any{"tool": "getThing"}) }, size(map[string]any{"tool": "getThing"}), searchTool, 0, false, ""},
	} {
		text, isErr := step.run()
		if isErr != step.failed {
			t.Fatalf("%s: error %v: %s", step.name, isErr, text)
		}
		calls, err := s.listCalls(t.Context(), mcpCallsIn{Limit: 200})
		if err != nil {
			t.Fatal(err)
		}
		seen++
		if len(calls) != seen {
			t.Fatalf("%s: %d calls in the journal, want %d", step.name, len(calls), seen)
		}
		c := calls[0]
		if c.Tool != step.tool || c.Status != step.status || c.Failed != step.failed || c.Node != step.node || c.Actor != p.Actor {
			t.Fatalf("%s: %+v", step.name, c)
		}
		if c.RequestBytes != step.reqBytes || c.ResponseBytes != int64(len(text)) {
			t.Fatalf("%s: sizes %d/%d, want %d/%d", step.name, c.RequestBytes, c.ResponseBytes, step.reqBytes, len(text))
		}
		if step.node != "" && c.NodeName != "edge2" {
			t.Fatalf("%s: node name %q", step.name, c.NodeName)
		}
	}
	page, err := s.listCalls(t.Context(), mcpCallsIn{Limit: 3})
	if err != nil || len(page) != 3 {
		t.Fatalf("page: %v %d", err, len(page))
	}
	next, err := s.listCalls(t.Context(), mcpCallsIn{Limit: 200, Before: page[2].ID})
	if err != nil || len(next) != seen-3 || next[0].ID >= page[2].ID {
		t.Fatalf("next page: %v %+v", err, next)
	}
	only, err := s.listCalls(t.Context(), mcpCallsIn{Limit: 200, Tool: searchTool})
	if err != nil || len(only) != 2 {
		t.Fatalf("tool filter: %v %+v", err, only)
	}
}

func TestPruneCalls(t *testing.T) {
	s, _, _ := newTestServer(t)
	old := callsMaxRows
	callsMaxRows = 3
	t.Cleanup(func() { callsMaxRows = old })
	q := s.deps.Store.Q
	now := time.Now().UTC()
	var ids []string
	for i, at := range []time.Time{now.Add(-31 * 24 * time.Hour), now.Add(-5 * time.Hour), now.Add(-4 * time.Hour), now.Add(-3 * time.Hour), now.Add(-2 * time.Hour), now.Add(-time.Hour)} {
		id := uuid.Must(uuid.NewV7()).String()
		ids = append(ids, id)
		if err := q.InsertMCPCall(t.Context(), db.InsertMCPCallParams{ID: id, CreatedAt: at, Actor: "token:a", Tool: "t" + string(rune('a'+i))}); err != nil {
			t.Fatal(err)
		}
	}
	for round := range 2 {
		if err := s.PruneCalls(t.Context()); err != nil {
			t.Fatal(err)
		}
		left, err := s.listCalls(t.Context(), mcpCallsIn{Limit: 200})
		if err != nil {
			t.Fatal(err)
		}
		if len(left) != 3 || left[0].ID != ids[5] || left[2].ID != ids[3] {
			t.Fatalf("round %d: %+v", round, left)
		}
	}
	callsMaxRows = 50
	if err := s.PruneCalls(t.Context()); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.listCalls(t.Context(), mcpCallsIn{Limit: 200}); len(left) != 3 {
		t.Fatalf("under the cap: %d", len(left))
	}
}
