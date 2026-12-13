package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestRetryPull(t *testing.T) {
	prev := pullBackoff
	pullBackoff = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { pullBackoff = prev })
	timeout := errors.New(`Get "https://ghcr.io/v2/": net/http: request canceled while waiting for connection (Client.Timeout exceeded while awaiting headers)`)
	unavailable := errors.New("received unexpected HTTP status: 503 Service Unavailable")
	cases := []struct {
		name  string
		errs  []error
		calls int
		fails bool
	}{
		{"ok at once", []error{nil}, 1, false},
		{"timeout then ok", []error{timeout, nil}, 2, false},
		{"503 twice then ok", []error{unavailable, unavailable, nil}, 3, false},
		{"gives up after three", []error{timeout, timeout, timeout, nil}, 3, true},
		{"not found once", []error{errors.New("manifest unknown: manifest unknown"), nil}, 1, true},
		{"denied once", []error{errors.New("pull access denied for x, repository does not exist"), nil}, 1, true},
		{"rate limit once", []error{errors.New("toomanyrequests: You have reached your pull rate limit"), nil}, 1, true},
		{"daemon deadline then ok", []error{errors.New(`Error response from daemon: Get "https://registry-1.docker.io/v2/": context deadline exceeded`), nil}, 2, false},
		{"proxy 504 then ok", []error{errors.New("unexpected status from GET request to https://registry.example/v2/: 504 Gateway Time-out"), nil}, 2, false},
		{"tls handshake timeout then ok", []error{errors.New("net/http: TLS handshake timeout"), nil}, 2, false},
		{"tag named timeout once", []error{errors.New("manifest for example/app:timeout-fix not found: manifest unknown"), nil}, 1, true},
		{"canceled once", []error{fmt.Errorf("pull: %w", context.Canceled), nil}, 1, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			calls := 0
			var logged []string
			err := RetryPull(t.Context(), func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }, func() error {
				calls++
				return c.errs[calls-1]
			})
			if calls != c.calls || (err != nil) != c.fails {
				t.Fatalf("calls %d err %v, want %d calls fails=%v", calls, err, c.calls, c.fails)
			}
			if len(logged) != calls-1 {
				t.Fatalf("logged %q after %d calls", logged, calls)
			}
		})
	}
}

func TestRetryPullStopsWithContext(t *testing.T) {
	prev := pullBackoff
	pullBackoff = []time.Duration{time.Hour}
	t.Cleanup(func() { pullBackoff = prev })
	ctx, cancel := context.WithCancel(t.Context())
	calls := 0
	done := make(chan error, 1)
	go func() {
		done <- RetryPull(ctx, func(string, ...any) { cancel() }, func() error {
			calls++
			return errors.New("i/o timeout")
		})
	}()
	select {
	case err := <-done:
		if err == nil || calls != 1 {
			t.Fatalf("err %v after %d calls", err, calls)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waited out the backoff after the context ended")
	}
}
