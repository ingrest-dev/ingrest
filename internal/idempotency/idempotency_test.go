package idempotency

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestMiddleware(t *testing.T) {
	st := storetest.Open(t)
	box, err := secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s := New(st, box)
	var calls atomic.Int32
	block := make(chan struct{})
	h := s.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		if string(body) == "slow" {
			<-block
		}
		switch string(body) {
		case "boom":
			w.WriteHeader(http.StatusBadGateway)
			return
		case "denied":
			w.WriteHeader(http.StatusForbidden)
			return
		case "panic":
			panic("handler failed")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Location", "/things/1")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"n":%d}`, n)
	}))
	p := &auth.Principal{Source: auth.SourceToken, Actor: "token:ci", TokenID: "t1"}
	do := func(key, body string, who *auth.Principal) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), who), http.MethodPost, "/things", strings.NewReader(body))
		if key != "" {
			r.Header.Set(Header, key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	first := do("k1", "a", p)
	again := do("k1", "a", p)
	if first.Code != http.StatusCreated || again.Code != http.StatusCreated || again.Body.String() != first.Body.String() ||
		again.Header().Get(ReplayedHeader) != "true" || again.Header().Get("Location") != "/things/1" || calls.Load() != 1 {
		t.Fatalf("replay %d %s / %d %s calls %d", first.Code, first.Body, again.Code, again.Body, calls.Load())
	}
	if w := do("k1", "b", p); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("reuse %d", w.Code)
	}
	other := &auth.Principal{Source: auth.SourceToken, Actor: "token:x", TokenID: "t2"}
	if w := do("k1", "a", other); w.Code != http.StatusCreated || calls.Load() != 2 {
		t.Fatalf("other owner %d", w.Code)
	}
	if w := do("k2", "boom", p); w.Code != http.StatusBadGateway {
		t.Fatalf("5xx %d", w.Code)
	}
	if do("k2", "boom", p); calls.Load() != 4 {
		t.Fatalf("5xx stored, calls %d", calls.Load())
	}
	row, err := st.Q.GetIdempotencyKey(t.Context(), db.GetIdempotencyKeyParams{Owner: "token:t1", Key: "k1"})
	if err != nil || strings.Contains(string(row.Body), `"n"`) {
		t.Fatalf("stored body is not sealed: %q %v", row.Body, err)
	}
	before := calls.Load()
	do("k4", "denied", p)
	if w := do("k4", "denied", p); w.Code != http.StatusForbidden || w.Header().Get(ReplayedHeader) != "" || calls.Load() != before+2 {
		t.Fatalf("403 stored %d calls %d", w.Code, calls.Load())
	}
	for range 2 {
		func() {
			defer func() { _ = recover() }()
			do("k5", "panic", p)
		}()
	}
	if calls.Load() != before+4 {
		t.Fatalf("panic stored, calls %d", calls.Load())
	}
	calls.Store(4)
	if w := do("bad key", "a", p); w.Code != http.StatusBadRequest {
		t.Fatalf("bad key %d", w.Code)
	}
	if do("", "a", p); do("", "a", p).Code != http.StatusCreated || calls.Load() != 6 {
		t.Fatalf("no key calls %d", calls.Load())
	}

	done := make(chan int)
	go func() { done <- do("k3", "slow", p).Code }()
	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() != 7 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if w := do("k3", "slow", p); w.Code != http.StatusConflict {
		t.Fatalf("in flight %d", w.Code)
	}
	close(block)
	if code := <-done; code != http.StatusCreated {
		t.Fatalf("slow %d", code)
	}

	s.now = func() time.Time { return store.Now().Add(TTL + time.Minute) }
	if w := do("k1", "b", p); w.Code != http.StatusCreated || w.Header().Get(ReplayedHeader) != "" {
		t.Fatalf("expired key %d", w.Code)
	}
}
