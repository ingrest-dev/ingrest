package relchan

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type flakyServer struct {
	t       *testing.T
	payload []byte
	cuts    int
	ranges  bool
	status  []int
	mu      sync.Mutex
	seen    []string
}

func (s *flakyServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.seen = append(s.seen, r.Header.Get("Range"))
	n := len(s.seen)
	s.mu.Unlock()
	if n <= len(s.status) {
		w.WriteHeader(s.status[n-1])
		return
	}
	body, start := s.payload, 0
	if rg := r.Header.Get("Range"); rg != "" && s.ranges {
		start, _ = strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-"))
		body = s.payload[start:]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(s.payload)-1, len(s.payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
	}
	if n-len(s.status) > s.cuts {
		_, _ = w.Write(body)
		return
	}
	_, _ = w.Write(body[:len(body)/3])
	w.(http.Flusher).Flush()
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		s.t.Error(err)
		return
	}
	_ = conn.Close()
}

func download(t *testing.T, srv *flakyServer) ([]byte, []string, []string, error) {
	t.Helper()
	RetryDelay = 0
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	f, err := os.Create(filepath.Join(t.TempDir(), "bin"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	var logs []string
	n, err := DownloadFile(t.Context(), ts.Client(), ts.URL+"/bin", 1<<20, f, func(format string, a ...any) {
		logs = append(logs, fmt.Sprintf(format, a...))
	})
	data, rerr := os.ReadFile(f.Name())
	if rerr != nil {
		t.Fatal(rerr)
	}
	if err == nil && int(n) != len(data) {
		t.Fatalf("returned %d bytes, file has %d", n, len(data))
	}
	return data, srv.seen, logs, err
}

func payload() []byte { return bytes.Repeat([]byte("0123456789abcdef"), 16<<10) }

func TestDownloadResumesWithRange(t *testing.T) {
	srv := &flakyServer{t: t, payload: payload(), cuts: 2, ranges: true}
	data, seen, logs, err := download(t, srv)
	if err != nil || !bytes.Equal(data, srv.payload) {
		t.Fatalf("err %v, %d of %d bytes", err, len(data), len(srv.payload))
	}
	at := func(rg string) int {
		v, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-"))
		return v
	}
	if len(seen) != 3 || seen[0] != "" || at(seen[1]) != len(srv.payload)/3 || at(seen[2]) <= at(seen[1]) {
		t.Fatalf("ranges asked: %q", seen)
	}
	if len(logs) != 2 || !strings.Contains(logs[0], "attempt 2 of 3") {
		t.Fatalf("logs %q", logs)
	}
}

func TestDownloadRestartsWithoutRange(t *testing.T) {
	srv := &flakyServer{t: t, payload: payload(), cuts: 1}
	data, seen, _, err := download(t, srv)
	if err != nil || !bytes.Equal(data, srv.payload) || len(seen) != 2 || seen[1] == "" {
		t.Fatalf("err %v, %d of %d bytes, ranges %q", err, len(data), len(srv.payload), seen)
	}
}

func TestDownloadGivesUp(t *testing.T) {
	srv := &flakyServer{t: t, payload: payload(), cuts: 10, ranges: true}
	_, seen, _, err := download(t, srv)
	if err == nil || len(seen) != downloadAttempts {
		t.Fatalf("err %v after %d requests", err, len(seen))
	}
}

func TestDownloadRetriesServerErrorsOnly(t *testing.T) {
	srv := &flakyServer{t: t, payload: payload(), status: []int{http.StatusBadGateway}}
	if data, seen, _, err := download(t, srv); err != nil || !bytes.Equal(data, srv.payload) || len(seen) != 2 {
		t.Fatalf("502 then ok: err %v, requests %d", err, len(seen))
	}
	srv = &flakyServer{t: t, payload: payload(), status: []int{http.StatusNotFound}}
	if _, seen, _, err := download(t, srv); err == nil || !strings.Contains(err.Error(), "404") || len(seen) != 1 {
		t.Fatalf("404 must not retry: err %v, requests %d", err, len(seen))
	}
}

func TestDownloadResumesOverHTTP2(t *testing.T) {
	RetryDelay = 0
	data := payload()
	var mu sync.Mutex
	var seen []string
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Proto+" "+r.Header.Get("Range"))
		first := len(seen) == 1
		mu.Unlock()
		body := data
		if rg := r.Header.Get("Range"); rg != "" {
			start, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-"))
			body = data[start:]
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(data)-1, len(data)))
			w.WriteHeader(http.StatusPartialContent)
		}
		if first {
			_, _ = w.Write(body[:len(body)/3])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write(body)
	}))
	ts.EnableHTTP2 = true
	ts.StartTLS()
	t.Cleanup(ts.Close)
	f, err := os.Create(filepath.Join(t.TempDir(), "bin"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if _, err := DownloadFile(t.Context(), ts.Client(), ts.URL+"/bin", 1<<20, f, func(string, ...any) {}); err != nil {
		t.Fatalf("a reset h2 stream must resume: %v (requests %q)", err, seen)
	}
	got, _ := os.ReadFile(f.Name())
	if !bytes.Equal(got, data) || len(seen) != 2 || !strings.HasPrefix(seen[0], "HTTP/2") || !strings.Contains(seen[1], "bytes=") {
		t.Fatalf("%d of %d bytes, requests %q", len(got), len(data), seen)
	}
}
