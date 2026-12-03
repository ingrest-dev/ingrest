package httpx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func stallingServer(t *testing.T) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		<-release
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})
	return srv
}

func TestDownloadStopsOnStall(t *testing.T) {
	old := stallLimit
	stallLimit = 100 * time.Millisecond
	t.Cleanup(func() { stallLimit = old })
	srv := stallingServer(t)
	done := make(chan error, 1)
	go func() {
		_, _, err := Download(t.Context(), srv.Client(), srv.URL, t.TempDir(), "x-*", 1<<20)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrStalled) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("download hangs on a silent server")
	}
}

func TestStallGuardKeepsSlowTransfer(t *testing.T) {
	ctx, g, stop := WatchStall(t.Context(), 150*time.Millisecond)
	defer stop()
	r := g.Reader(iotest.OneByteReader(strings.NewReader("abcdef")))
	buf := make([]byte, 1)
	for range 6 {
		time.Sleep(50 * time.Millisecond)
		if _, err := r.Read(buf); err != nil {
			t.Fatal(err)
		}
	}
	if ctx.Err() != nil {
		t.Fatal("a moving transfer was stopped")
	}
}

func TestStallErrorKeepsOtherErrors(t *testing.T) {
	ctx, _, stop := WatchStall(context.Background(), time.Hour)
	defer stop()
	if err := StallError(ctx, os.ErrClosed); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
	if err := StallError(ctx, nil); err != nil {
		t.Fatal(err)
	}
}
