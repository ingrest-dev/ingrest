package mcpserver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/auth"
)

func TestBatchSize(t *testing.T) {
	s, exec, _ := newTestServer(t)
	h := s.HTTPHandler()
	send := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), destroyer()), http.MethodPost, "https://panel.test/mcp", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	batch := func(n int) string {
		calls := make([]string, n)
		for i := range calls {
			calls[i] = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"ingrest_read","arguments":{"tool":"getThing","arguments":{"id":"x"}}}}`, i+1)
		}
		return " \n[" + strings.Join(calls, ",") + "]"
	}
	if w := send(batch(maxBatch + 1)); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "batch_too_large") || len(exec.calls) != 0 {
		t.Fatalf("large batch: %d %d calls %s", w.Code, len(exec.calls), w.Body)
	}
	if w := send(batch(maxBatch)); w.Code != http.StatusOK || strings.Count(w.Body.String(), `"jsonrpc"`) != maxBatch {
		t.Fatalf("batch: %d %s", w.Code, w.Body)
	}
	if w := send(strings.Trim(batch(1), " \n[]")); w.Code != http.StatusOK {
		t.Fatalf("one message: %d %s", w.Code, w.Body)
	}
}
