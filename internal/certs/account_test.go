package certs

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func fakeAccountCA(t *testing.T) (dir string, roots []byte, registrations *atomic.Int32) {
	t.Helper()
	registrations = &atomic.Int32{}
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Replay-Nonce", "nonce")
		switch r.URL.Path {
		case "/directory":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"newNonce": srv.URL + "/nonce", "newAccount": srv.URL + "/account", "newOrder": srv.URL + "/order",
				"revokeCert": srv.URL + "/revoke", "keyChange": srv.URL + "/key",
			})
		case "/nonce":
			w.WriteHeader(http.StatusOK)
		case "/account":
			n := registrations.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Location", srv.URL+"/acct/"+strconv.Itoa(int(n)))
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"status":"valid"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/directory", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), registrations
}

func TestParallelIssuesShareOneAccount(t *testing.T) {
	s := newService(t)
	ctx := t.Context()
	dir, roots, registrations := fakeAccountCA(t)
	st := Settings{Email: "admin@example.com", CARoots: string(roots)}
	sp := CertSpec{Domains: []string{"web.example.com"}, CA: CustomCA, DirectoryURL: dir}

	for round, workers := range []int{8, 4} {
		var wg sync.WaitGroup
		errs := make([]error, workers)
		for i := range workers {
			wg.Go(func() {
				_, errs[i] = s.account(ctx, sp, st, st.httpClient())
			})
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d worker %d: %v", round, i, err)
			}
		}
		if n := registrations.Load(); n != 1 {
			t.Fatalf("round %d: %d registrations, want 1", round, n)
		}
		row, err := s.st.Q.GetACMEAccount(ctx, db.GetACMEAccountParams{DirectoryUrl: dir, Email: st.Email})
		if err != nil || row.ID == "" {
			t.Fatalf("round %d: stored account: %v", round, err)
		}
	}
}

func TestAccountLockIsPerAccountAndCancelable(t *testing.T) {
	s := newService(t)
	release, err := s.lockAccount(t.Context(), "https://ca.example/dir", "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.lockAccount(t.Context(), "https://other.example/dir", "admin@example.com")
	if err != nil {
		t.Fatalf("another directory waits: %v", err)
	}
	other()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := s.lockAccount(ctx, "https://ca.example/dir", "admin@example.com"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("held account lock: %v", err)
	}
	release()
	again, err := s.lockAccount(t.Context(), "https://ca.example/dir", "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	again()
}
