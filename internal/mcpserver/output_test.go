package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func fullPrincipal() *auth.Principal {
	return &auth.Principal{Source: auth.SourceToken, Actor: "tester", TokenID: "t1", Scopes: []string{"*", auth.ScopeSudo}}
}

func fileDoc(t *testing.T, content string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"path": "/srv/a.py", "content": content, "size": len(content), "binary": false})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestOutputCapAroundTheEdge(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := fullPrincipal()
	units := []string{"\n", "\"", "\t", "\x01", "<", "я", "ab\n", "  x = \"value\"\n", " "}
	for _, unit := range units {
		for size := 20 << 10; size <= 80<<10; size += 512 {
			content := strings.Repeat(unit, size/len(unit))
			exec.reply = fileDoc(t, content)
			out, isErr := call(t, s, p, "getThing", map[string]any{"id": "a"})
			if isErr {
				t.Fatalf("unit %q size %d: %s", unit, size, out)
			}
			if len(out) > maxOutput {
				t.Fatalf("unit %q size %d: %d bytes over the cap", unit, size, len(out))
			}
			if len(exec.reply) <= maxOutput {
				continue
			}
			var doc map[string]any
			if err := json.Unmarshal([]byte(out), &doc); err != nil {
				if !strings.Contains(out, "[truncated") {
					t.Fatalf("unit %q size %d: no marker", unit, size)
				}
				continue
			}
			if doc["truncated"] == nil || !strings.HasSuffix(content, doc["content"].(string)) {
				t.Fatalf("unit %q size %d: the end of the text must stay", unit, size)
			}
		}
	}
}

func TestOutputCap46KB(t *testing.T) {
	s, exec, _ := newTestServer(t)
	content := strings.Repeat("    print(\"hello\", name)\n", 1880)
	exec.reply = fileDoc(t, content)
	if len(content) > 47<<10 || len(exec.reply) <= maxOutput {
		t.Fatalf("not the broken window: %d text, %d json", len(content), len(exec.reply))
	}
	out, isErr := call(t, s, fullPrincipal(), "getThing", map[string]any{"id": "a"})
	if isErr || len(out) > maxOutput || !strings.Contains(out, "truncated") {
		t.Fatalf("error %v, %d bytes", isErr, len(out))
	}
}

func TestOutputCapKeepsNestedResult(t *testing.T) {
	s, exec, _ := newTestServer(t)
	rows := make([]any, 200)
	for i := range rows {
		rows[i] = []any{strings.Repeat("x", 1024)}
	}
	raw, _ := json.Marshal(map[string]any{"results": []any{map[string]any{"tag": "UPDATE 7", "columns": []string{"a"}, "rows": rows}}})
	exec.reply = string(raw)
	out, _ := call(t, s, fullPrincipal(), "getThing", map[string]any{"id": "a"})
	if !strings.Contains(out, "UPDATE 7") || len(out) > maxOutput {
		t.Fatalf("%d bytes: %.200s", len(out), out)
	}
}

type panicExec struct{}

func (panicExec) Execute(context.Context, *auth.Principal, api.Call) (int, []byte, error) {
	panic("boom")
}

func TestPanicBecomesToolError(t *testing.T) {
	s, _, _ := newTestServer(t)
	s.exec = panicExec{}
	out, isErr := call(t, s, fullPrincipal(), "getThing", map[string]any{"id": "a"})
	if !isErr || !strings.Contains(out, "failed") {
		t.Fatalf("error %v: %s", isErr, out)
	}
	h := s.HTTPHandler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), fullPrincipal())))
	}))
	defer ts.Close()
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"getThing","arguments":{"id":"a"}}}`
	for range 2 {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"?profile=full", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var msg struct {
			Result struct {
				IsError bool `json:"isError"`
			} `json:"result"`
		}
		if err := json.NewDecoder(res.Body).Decode(&msg); err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if !msg.Result.IsError {
			t.Fatal("the panic must come back as a tool error")
		}
	}
}

type errExec struct{ err error }

func (e errExec) Execute(context.Context, *auth.Principal, api.Call) (int, []byte, error) {
	return 0, nil, e.err
}

func TestRefusedBeforeSendingIsNotUnknown(t *testing.T) {
	s, _, _ := newTestServer(t)
	if err := s.deps.Store.Q.InsertNode(t.Context(), db.InsertNodeParams{ID: "vm237", Name: "vm237", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		err     error
		want    string
		unknown bool
	}{
		{&api.NotRunError{Reason: "no node with id vm237; take the id from nodes_list"}, "nodes_list", false},
		{fmt.Errorf("wrapped: %w", &api.NotRunError{Reason: "this operation runs only on the controller"}), "only on the controller", false},
		{errors.New("connection reset"), "connection reset", true},
	} {
		s.exec = errExec{c.err}
		out, isErr := call(t, s, fullPrincipal(), "getThing", map[string]any{"id": "a", "node": "vm237"})
		if !isErr || !strings.Contains(out, c.want) || strings.Contains(out, "unknown") != c.unknown {
			t.Fatalf("%v: %v %s", c.err, isErr, out)
		}
	}
}

func TestShortHistoryPage(t *testing.T) {
	tl := &tool{op: &api.Op{ID: "listJobs", Method: http.MethodGet}}
	items := make([]any, 50)
	for i := range items {
		items[i] = map[string]any{"id": fmt.Sprintf("j%d", 50-i)}
	}
	raw, _ := json.Marshal(map[string]any{"items": items})
	var doc struct {
		Items     []map[string]any `json:"items"`
		Truncated map[string]any   `json:"truncated"`
	}
	if err := json.Unmarshal(tl.shortPage(raw, map[string]any{}), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Items) != 20 || doc.Items[0]["id"] != "j50" || doc.Truncated["fetched"] != float64(50) || !strings.Contains(doc.Truncated["hint"].(string), "limit") {
		t.Fatalf("short page %+v", doc)
	}
	if out := tl.shortPage(raw, map[string]any{"limit": json.Number("50")}); string(out) != string(raw) {
		t.Fatal("an explicit limit gets every item")
	}
	few, _ := json.Marshal(map[string]any{"items": items[:20]})
	if out := tl.shortPage(few, map[string]any{}); string(out) != string(few) {
		t.Fatal("a page within the default stays")
	}
	other := &tool{op: &api.Op{ID: "listSites", Method: http.MethodGet}}
	if out := other.shortPage(raw, map[string]any{}); string(out) != string(raw) {
		t.Fatal("other lists keep their paging")
	}
}
