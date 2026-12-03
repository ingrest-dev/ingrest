package logs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/go-chi/chi/v5"

	ingrestapi "github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type fakeContainers struct {
	list     []containers.ContainerSummary
	lines    []containers.ContainerLogLine
	readErr  error
	calls    []string
	cutAfter bool
}

func (f *fakeContainers) List(context.Context) ([]containers.ContainerSummary, error) {
	return f.list, nil
}

func (f *fakeContainers) ReadLines(_ context.Context, id string, since, until time.Time, tail int, emit func(containers.ContainerLogLine)) error {
	f.calls = append(f.calls, id)
	if f.readErr != nil {
		return f.readErr
	}
	lines := f.lines
	if len(lines) > tail {
		lines = lines[len(lines)-tail:]
	}
	for _, l := range lines {
		if !since.IsZero() && l.Time.Before(since) {
			continue
		}
		if !until.IsZero() && l.Time.After(until) {
			continue
		}
		emit(l)
	}
	if f.cutAfter {
		return containers.ErrLogsCut
	}
	return nil
}

func (f *fakeContainers) Follow(ctx context.Context, _ string, fo containers.FollowOptions, emit func([]containers.ContainerLogLine) error) error {
	lines := f.lines
	if len(lines) > fo.Tail {
		lines = lines[len(lines)-fo.Tail:]
	}
	if err := emit(lines); err != nil {
		return err
	}
	return ctx.Err()
}

func source(r Result, name string) LogSourceCount {
	for _, c := range r.Sources {
		if c.Source == name {
			return c
		}
	}
	return LogSourceCount{}
}

func window(t *testing.T, s *Service, now time.Time) Params {
	t.Helper()
	s.journal = ""
	return Params{From: now.Add(-time.Hour), To: now, Limit: 100, Sources: []string{SourceWeb}, Only: true}
}

func TestCancelStopsScanEarly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.log")
	if err := os.WriteFile(path, bytes.Repeat([]byte("{}\n"), 2_000_000), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewService(Deps{})
	a := &agg{counts: map[string]*LogSourceCount{SourceWeb: {Source: SourceWeb}}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	seen := 0
	err := s.scanFile(ctx, a, SourceWeb, path, func([]byte) (LogEntry, bool) {
		if seen++; seen == 5 {
			cancel()
		}
		return LogEntry{}, false
	})
	if !errors.Is(err, context.Canceled) || seen > chunkSize {
		t.Fatalf("err %v after %d lines", err, seen)
	}
}

func TestSearchesAreLimited(t *testing.T) {
	s := NewService(Deps{})
	p := window(t, s, time.Now())
	for range maxSearches {
		s.searches <- struct{}{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if !s.Search(ctx, p).Busy {
		t.Fatal("a search past the limit must not run")
	}
	<-s.searches
	if s.Search(context.Background(), p).Busy {
		t.Fatal("a free slot must be used")
	}
	if len(s.searches) != maxSearches-1 {
		t.Fatalf("the slot leaked: %d", len(s.searches))
	}
}

func TestSearchDeadlineMarksPartial(t *testing.T) {
	now := time.Now().UTC()
	f := &blockingContainers{fakeContainers{list: []containers.ContainerSummary{{ID: "a", Name: "a", State: "running"}}}}
	s := NewService(Deps{Containers: f, Now: func() time.Time { return now }})
	s.runFor = 20 * time.Millisecond
	p := window(t, s, now)
	p.Sources = []string{SourceContainer}
	got := source(s.Search(context.Background(), p), SourceContainer)
	if !got.Truncated || got.Error == "" {
		t.Fatalf("%+v", got)
	}
}

type blockingContainers struct{ fakeContainers }

func (f *blockingContainers) ReadLines(ctx context.Context, _ string, _, _ time.Time, _ int, _ func(containers.ContainerLogLine)) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestByteBudget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.log")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(1 << 30); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	now := time.Now().UTC()
	s := NewService(Deps{AccessLog: path, Now: func() time.Time { return now }})
	s.scanBytes = 1 << 20
	start := time.Now()
	res := s.Search(context.Background(), window(t, s, now))
	if !source(res, SourceWeb).Truncated {
		t.Fatalf("%+v", res.Sources)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("the budget did not stop the scan")
	}
}

func TestLongLinesKeepWorking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.log")
	long := strings.Repeat("x", 3*chunkSize)
	mid := strings.Repeat("y", chunkSize+100)
	if err := os.WriteFile(path, []byte("first\n"+long+"\n"+mid+"\nlast\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	budget := int64(1 << 20)
	if _, err := scanBack(context.Background(), path, nil, &budget, func(l []byte) bool { got = append(got, string(l)); return true }); err != nil {
		t.Fatal(err)
	}
	if got[0] != "last" || got[1] != mid || got[len(got)-1] != "first" {
		t.Fatalf("%d lines", len(got))
	}
}

func TestOlderFilesAreFlagged(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "access.log")
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	if err := os.WriteFile(path, []byte(access(now.Add(-time.Minute), "/new")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".1", []byte(access(now.Add(-10*time.Minute), "/old")), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewService(Deps{AccessLog: path, Now: func() time.Time { return now }})
	p := window(t, s, now)
	res := s.Search(context.Background(), p)
	if res.Matched != 2 || source(res, SourceWeb).Truncated {
		t.Fatalf("nothing older exists: %+v", res.Sources)
	}
	if err := os.WriteFile(path+".2.gz", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !source(s.Search(context.Background(), p), SourceWeb).Truncated {
		t.Fatal("the window reaches a file that is not read")
	}
	p.From = now.Add(-5 * time.Minute)
	if err := os.WriteFile(path+".1", []byte(access(now.Add(-2*time.Hour), "/older")), 0o600); err != nil {
		t.Fatal(err)
	}
	if source(s.Search(context.Background(), p), SourceWeb).Truncated {
		t.Fatal("the scan reached the start of the window")
	}
}

func TestRotationDuringScan(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.log")
	if err := os.WriteFile(path, []byte("a\nb\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	budget := int64(1 << 20)
	err := scanFiles(context.Background(), path, &budget, func(l []byte) bool {
		if len(got) == 0 {
			if err := os.Rename(path, path+".1"); err != nil {
				t.Fatal(err)
			}
		}
		got = append(got, string(l))
		return true
	})
	if err != nil || strings.Join(got, ",") != "b,a" {
		t.Fatalf("%v %q", err, got)
	}
}

func TestFilterReplay(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	var acc strings.Builder
	for i := range 10 {
		acc.WriteString(access(now.Add(-time.Duration(i)*time.Minute), fmt.Sprintf("/p%d", i)))
	}
	errs := now.Add(-time.Minute).Format("2006/01/02 15:04:05") + " [warn] 1#1: slow, client: 1.1.1.1, server: a.test\n"
	if err := os.WriteFile(filepath.Join(dir, "access.log"), []byte(acc.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "error.log"), []byte(errs), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewService(Deps{AccessLog: filepath.Join(dir, "access.log"), ErrorLog: filepath.Join(dir, "error.log"), Now: func() time.Time { return now }})
	s.journal = ""
	full := func(sources ...string) Result {
		return s.Search(context.Background(), Params{From: now.Add(-time.Hour), To: now, Limit: 100, Sources: sources})
	}
	only := func(sources ...string) Result {
		return s.Search(context.Background(), Params{From: now.Add(-time.Hour), To: now, Limit: 100, Sources: sources, Only: true})
	}
	base := full()
	web, werr := source(base, SourceWeb).Count, source(base, SourceWebError).Count
	if web != 10 || werr != 1 {
		t.Fatalf("%d %d", web, werr)
	}
	for _, step := range [][]string{{SourceWeb}, {SourceWeb, SourceWebError}, {SourceWebError}, {}} {
		f, o := full(step...), only(step...)
		if f.Matched != o.Matched || len(f.Lines) != len(o.Lines) {
			t.Fatalf("%v: only changes the lines: %d %d", step, f.Matched, o.Matched)
		}
		if source(f, SourceWeb).Count != web || source(f, SourceWebError).Count != werr {
			t.Fatalf("%v: counts moved: %+v", step, f.Sources)
		}
		want := 0
		for _, c := range base.Sources {
			if len(step) == 0 || slices.Contains(step, c.Source) {
				want += c.Count
			}
		}
		if f.Matched != want {
			t.Fatalf("%v: matched %d, want %d", step, f.Matched, want)
		}
		if len(s.searches) != 0 {
			t.Fatal("a slot leaked")
		}
	}
}

func fakeJournal(t *testing.T, body string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "journalctl")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return script
}

func TestJournalLongEntryIsSkipped(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	if err := os.WriteFile(out, []byte(`{"MESSAGE":"`+strings.Repeat("x", 2<<20)+`"}`+"\n"+`{"MESSAGE":"after"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var got []string
	err := runJournal(ctx, fakeJournal(t, "cat "+out), nil, func(e journalEntry) bool {
		got = append(got, e.str("MESSAGE"))
		return true
	})
	if err != nil || len(got) != 1 || got[0] != "after" {
		t.Fatalf("%v %d", err, len(got))
	}
}

func TestJournalExitCodes(t *testing.T) {
	ok := func(journalEntry) bool { return true }
	ctx := context.Background()
	if err := runJournal(ctx, fakeJournal(t, "echo '-- No entries --' >&2; exit 1"), nil, ok); err != nil {
		t.Fatal(err)
	}
	if err := runJournal(ctx, fakeJournal(t, "exit 1"), nil, ok); err != nil {
		t.Fatal(err)
	}
	err := runJournal(ctx, fakeJournal(t, "echo 'Failed to get journal: corrupt' >&2; exit 1"), nil, ok)
	if err == nil || !strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("%v", err)
	}
	if err := runJournal(ctx, fakeJournal(t, "echo boom >&2; exit 2"), nil, ok); err == nil {
		t.Fatal("exit 2 must fail")
	}
}

func TestPanelLinesDoNotUseSystemBudget(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	ts := fmt.Sprint(now.Add(-time.Minute).UnixMicro())
	var b strings.Builder
	for range maxJournalLines + 10 {
		fmt.Fprintf(&b, `{"__REALTIME_TIMESTAMP":"%s","_SYSTEMD_UNIT":"ingrest.service","MESSAGE":"panel"}`+"\n", ts)
	}
	fmt.Fprintf(&b, `{"__REALTIME_TIMESTAMP":"%s","_SYSTEMD_UNIT":"cron.service","MESSAGE":"job"}`+"\n", ts)
	out := filepath.Join(t.TempDir(), "out")
	if err := os.WriteFile(out, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewService(Deps{Now: func() time.Time { return now }})
	p := window(t, s, now)
	s.journal = fakeJournal(t, "cat "+out)
	p.Sources = []string{SourceSystem}
	res := s.Search(context.Background(), p)
	got := source(res, SourceSystem)
	if got.Count != 1 || got.Truncated || got.Error != "" {
		t.Fatalf("%+v", got)
	}
}

func TestPastWindowOnChattyContainer(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	f := &fakeContainers{list: []containers.ContainerSummary{{ID: "a", Name: "web", State: "running"}}}
	for i := range maxContainerTail {
		f.lines = append(f.lines, containers.ContainerLogLine{Time: now.Add(-time.Duration(maxContainerTail-i) * time.Second), Text: "new"})
	}
	s := NewService(Deps{Containers: f, Now: func() time.Time { return now }})
	s.journal = ""
	past := Params{From: now.Add(-6 * time.Hour), To: now.Add(-5 * time.Hour), Limit: 10, Sources: []string{SourceContainer}, Only: true}
	got := source(s.Search(context.Background(), past), SourceContainer)
	if got.Count != 0 || !got.Truncated {
		t.Fatalf("the tail ends before the window: %+v", got)
	}
	covered := past
	covered.From, covered.To = now.Add(-30*time.Minute), now.Add(-20*time.Minute)
	got = source(s.Search(context.Background(), covered), SourceContainer)
	if got.Count == 0 || got.Truncated {
		t.Fatalf("the tail reaches the window: %+v", got)
	}
	f.lines = f.lines[:10]
	got = source(s.Search(context.Background(), past), SourceContainer)
	if got.Truncated {
		t.Fatalf("a quiet container has all its lines: %+v", got)
	}
}

func containerShipper(t *testing.T, f *fakeContainers) (*shipper, *fakeVL) {
	t.Helper()
	s, vl, base := newShipTest(t)
	s.d.Containers = f
	return &shipper{s: s, c: &vlClient{base: base, http: http.DefaultClient}, sources: set(Sources), stats: map[string]*LogShipper{SourceContainer: {Source: SourceContainer}}, st: shipState{Since: time.Now().Add(-time.Hour)}}, vl
}

func noop(containers.ContainerSummary, time.Time) {}

func TestFinishedContainerSurvivesOutage(t *testing.T) {
	done := time.Now().Add(-time.Minute).UTC()
	f := &fakeContainers{list: []containers.ContainerSummary{{ID: "a", Name: "web", State: "exited", FinishedAt: &done}}, lines: []containers.ContainerLogLine{{Time: done.Add(-time.Second), Text: "last words"}}}
	sh, vl := containerShipper(t, f)
	ctx := context.Background()
	vl.fail = true
	for range 3 {
		if err := sh.syncContainers(ctx, map[string]bool{}, retries{}, noop); err == nil {
			t.Fatal("the outage must be reported")
		}
		if _, moved := sh.st.Containers["a"]; moved {
			t.Fatal("the cursor moved while nothing was shipped")
		}
	}
	vl.fail = false
	if err := sh.syncContainers(ctx, map[string]bool{}, retries{}, noop); err != nil {
		t.Fatal(err)
	}
	if len(vl.records) != 1 || vl.records[0]["_msg"] != "last words" {
		t.Fatalf("%v", vl.records)
	}
	if !sh.st.Containers["a"].After(done.Add(-time.Second)) {
		t.Fatal("the cursor must move after shipping")
	}
	calls := len(f.calls)
	if err := sh.syncContainers(ctx, map[string]bool{}, retries{}, noop); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != calls {
		t.Fatal("a shipped container must not be read again")
	}
}

func TestLostContainerLogsAreSkipped(t *testing.T) {
	done := time.Now().Add(-time.Minute).UTC()
	f := &fakeContainers{list: []containers.ContainerSummary{{ID: "a", Name: "web", State: "exited", FinishedAt: &done}}, lines: []containers.ContainerLogLine{{Time: done.Add(-time.Second), Text: "last words"}}}
	sh, vl := containerShipper(t, f)
	sh.stats = map[string]*LogShipper{SourceContainer: {Source: SourceContainer}}
	sync := func(name string, readErr error, moved bool, gaps int64) {
		t.Helper()
		f.readErr = readErr
		if err := sh.syncContainers(context.Background(), map[string]bool{}, retries{}, noop); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, ok := sh.st.Containers["a"]; ok != moved || sh.stats[SourceContainer].Gaps != gaps {
			t.Fatalf("%s: cursors %v, stats %+v", name, sh.st.Containers, sh.stats[SourceContainer])
		}
	}
	sync("docker too slow", fmt.Errorf("docker did not answer in time: %w", context.DeadlineExceeded), false, 0)
	sync("runtime restarting", &containers.RuntimeError{Err: errors.New("a runtime fails")}, false, 0)
	sync("readable again", nil, true, 0)
	delete(sh.st.Containers, "a")
	broken := errors.New("corrupt log file")
	sync("broken log, first try", broken, false, 0)
	sync("broken log, second try", broken, false, 0)
	sync("broken log, given up", broken, true, 1)
	delete(sh.st.Containers, "a")
	sh.stats[SourceContainer].Gaps = 0
	sync("a new failure starts counting again", broken, false, 0)
	sync("readable after one failure", nil, true, 0)
	if len(vl.records) != 2 {
		t.Fatalf("%d records", len(vl.records))
	}
	delete(sh.st.Containers, "a")
	sync("no log driver", cerrdefs.ErrNotImplemented, true, 0)
	delete(sh.st.Containers, "a")
	sync("removed before the read", containers.ErrNotFound, true, 1)
	if !sh.st.Containers["a"].Equal(done) {
		t.Fatalf("%v", sh.st.Containers)
	}
}

func TestContainerTailReportsGap(t *testing.T) {
	done := time.Now().Add(-time.Minute).UTC()
	c := containers.ContainerSummary{ID: "a", Name: "web", State: "exited", FinishedAt: &done}
	f := &fakeContainers{list: []containers.ContainerSummary{c}}
	for i := range containerTail - 1 {
		f.lines = append(f.lines, containers.ContainerLogLine{Time: done.Add(-time.Duration(containerTail-i) * time.Millisecond), Text: "x"})
	}
	sh, _ := containerShipper(t, f)
	ctx := context.Background()
	from := done.Add(-time.Hour)
	if err := sh.catchUp(ctx, c, from); err != nil {
		t.Fatal(err)
	}
	if got := sh.stats[SourceContainer].Gaps; got != 0 {
		t.Fatalf("all lines fit: %d", got)
	}
	f.lines = append(f.lines, containers.ContainerLogLine{Time: done, Text: "x"})
	if err := sh.catchUp(ctx, c, from); err != nil {
		t.Fatal(err)
	}
	if got := sh.stats[SourceContainer].Gaps; got != 1 {
		t.Fatalf("catch up: %d", got)
	}
	if err := sh.followContainer(ctx, c, from); err != nil {
		t.Fatal(err)
	}
	if got := sh.stats[SourceContainer].Gaps; got != 2 {
		t.Fatalf("follow: %d", got)
	}
}

func TestVictoriaResultOverLimit(t *testing.T) {
	line, _ := json.Marshal(map[string]string{"_time": "2026-10-23T10:00:01Z", "_msg": "m", "source": "web", "level": "info"})
	line = append(line, '\n')
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for range 100 {
			_, _ = w.Write(line)
		}
	}))
	defer srv.Close()
	from := time.Date(2026, 10, 23, 10, 0, 0, 0, time.UTC)
	big := &vlClient{base: srv.URL, http: srv.Client()}
	lines, cut, err := big.query(context.Background(), "*", from, from.Add(time.Hour), 1000)
	if err != nil || cut || len(lines) != 100 {
		t.Fatalf("%d %v %v", len(lines), cut, err)
	}
	exact := &vlClient{base: srv.URL, http: srv.Client(), limit: int64(100 * len(line))}
	if lines, cut, err = exact.query(context.Background(), "*", from, from.Add(time.Hour), 1000); err != nil || cut || len(lines) != 100 {
		t.Fatalf("exact fit: %d %v %v", len(lines), cut, err)
	}
	small := &vlClient{base: srv.URL, http: srv.Client(), limit: int64(10 * len(line))}
	if lines, cut, err = small.query(context.Background(), "*", from, from.Add(time.Hour), 1000); err != nil || !cut || len(lines) != 10 {
		t.Fatalf("over the limit: %d %v %v", len(lines), cut, err)
	}
}

func storedExternal(t *testing.T, s *Service, url string) {
	t.Helper()
	if _, err := s.SetStorage(context.Background(), LogStorageInput{Mode: ModeExternal, URL: url}); err != nil {
		t.Fatal(err)
	}
}

func TestDeadVictoriaIsSkipped(t *testing.T) {
	s, vl, base := newShipTest(t)
	now := time.Now().UTC()
	s.d.Now = func() time.Time { return now }
	storedExternal(t, s, base)
	p := window(t, s, now)
	ctx := context.Background()
	if _, backend, msg := s.Query(ctx, p, false); backend != "victorialogs" || msg != "" {
		t.Fatalf("%s %s", backend, msg)
	}
	asked := func() int {
		vl.mu.Lock()
		defer vl.mu.Unlock()
		return len(vl.queries)
	}
	vl.fail = true
	if _, backend, msg := s.Query(ctx, p, false); backend != "local" || msg == "" {
		t.Fatalf("%s %s", backend, msg)
	}
	vl.fail = false
	before := asked()
	_, backend, msg := s.Query(ctx, p, false)
	if backend != "local" || msg == "" || asked() != before {
		t.Fatalf("the backend was asked again: %s %s %d", backend, msg, asked()-before)
	}
	now = now.Add(vlPause + time.Second)
	if _, backend, msg := s.Query(ctx, p, false); backend != "victorialogs" || msg != "" {
		t.Fatalf("no recovery: %s %s", backend, msg)
	}
}

func TestRejectedQueryIsNotAnOutage(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" || r.ContentLength == int64(len("query=%2A+%7C+limit+1")) {
			return
		}
		n.Add(1)
		http.Error(w, "bad query", http.StatusBadRequest)
	}))
	defer srv.Close()
	s, _, _ := newShipTest(t)
	storedExternal(t, s, srv.URL)
	p := window(t, s, time.Now().UTC())
	s.Query(context.Background(), p, false)
	first := n.Load()
	s.Query(context.Background(), p, false)
	if first == 0 || n.Load() == first {
		t.Fatal("one bad query must not switch the backend off")
	}
}

func TestQueryValidation(t *testing.T) {
	for q, bad := range map[string]bool{
		"status:>=500":     false,
		"request_time:<.5": false,
		"status:>":         false,
		"status:>abc":      true,
		"-status:<=x":      true,
		"key:>NaN":         true,
		"key:<Inf":         true,
		"key:>=-Inf":       true,
		"site:=abc":        false,
		"site:abc":         false,
		"http://a:>b":      false,
	} {
		if err := ParseQuery(q).Err(); (err != nil) != bad {
			t.Errorf("%q: %v", q, err)
		}
	}
}

func TestShippingStartsAfterFailedStart(t *testing.T) {
	s, _, base := newShipTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	calls := 0
	s.d.LibraryURL = func(context.Context, string) (string, error) {
		if calls++; calls <= 2 {
			return "", errors.New("app is starting")
		}
		return base, nil
	}
	s.runCtx = ctx
	st := storedStorage{Mode: ModeLibrary, InstallID: "x"}
	raw, _ := json.Marshal(st)
	if err := s.d.Store.Q.SetSetting(ctx, settingParams(storageKey, raw)); err != nil {
		t.Fatal(err)
	}
	s.ensureShipper(ctx)
	if s.currentShipper() != nil || s.shipFailure() == nil {
		t.Fatal("the failure must be kept for a retry")
	}
	got, err := s.Storage(ctx)
	if err != nil || got.Healthy || !strings.Contains(got.Error, "not running") && !strings.Contains(got.Error, "starting") {
		t.Fatalf("%+v %v", got, err)
	}
	s.ensureShipper(ctx)
	sh := s.currentShipper()
	if sh == nil || s.shipFailure() != nil {
		t.Fatal("a later try must start shipping")
	}
	s.ensureShipper(ctx)
	if s.currentShipper() != sh {
		t.Fatal("a running shipper must be left alone")
	}
	if err := s.restartShipper(ctx, storedStorage{Mode: ModeOff}); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadFile(t *testing.T) {
	line := LogEntry{Time: time.Date(2026, 10, 23, 10, 0, 0, 0, time.UTC), Source: SourceWeb, Who: "a", Level: LevelInfo, Message: "m"}
	notes := partialNotes(Result{Lines: []LogEntry{line}, Matched: 3, Sources: []LogSourceCount{{Source: SourceWeb, Truncated: true}, {Source: SourceSystem, Error: "boom"}, {Source: SourcePanel}}}, "down")
	if len(notes) != 4 {
		t.Fatalf("%q", notes)
	}
	var text, nd bytes.Buffer
	writeDownload(&text, []LogEntry{line}, "text", notes)
	if !strings.HasPrefix(text.String(), "# partial result: victorialogs: down; web:") || strings.Count(text.String(), "\n") != 2 {
		t.Fatal(text.String())
	}
	writeDownload(&nd, []LogEntry{line}, "ndjson", notes)
	first, _, _ := strings.Cut(nd.String(), "\n")
	var head struct {
		Partial []string `json:"partial"`
	}
	if err := json.Unmarshal([]byte(first), &head); err != nil || len(head.Partial) != 4 {
		t.Fatalf("%v %s", err, first)
	}
	var clean bytes.Buffer
	if writeDownload(&clean, []LogEntry{line}, "text", partialNotes(Result{Lines: []LogEntry{line}, Matched: 1}, "")); strings.Contains(clean.String(), "#") {
		t.Fatal(clean.String())
	}
}

func rotate(t *testing.T, path string, keep int, content string) {
	t.Helper()
	for i := keep; i > 0; i-- {
		src := path
		if i > 1 {
			src = fmt.Sprintf("%s.%d", path, i-1)
		}
		if _, err := os.Stat(src); err == nil {
			if err := os.Rename(src, fmt.Sprintf("%s.%d", path, i)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fileShipper(t *testing.T) (*shipper, *fakeVL, string) {
	t.Helper()
	s, vl, base := newShipTest(t)
	sh := &shipper{s: s, c: &vlClient{base: base, http: http.DefaultClient}, sources: set(Sources), stats: map[string]*LogShipper{SourceWeb: {Source: SourceWeb}}, st: shipState{Since: time.Now().Add(-time.Hour)}}
	return sh, vl, s.d.AccessLog
}

func drainFile(t *testing.T, sh *shipper, path string) {
	t.Helper()
	for range 20 {
		n, err := sh.fileStep(context.Background(), SourceWeb, path, parseAccess)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
	t.Fatal("shipping does not settle")
}

func shipped(vl *fakeVL) string {
	var out []string
	for _, r := range vl.records {
		out = append(out, r["path"])
	}
	return strings.Join(out, ",")
}

func TestCursorAcrossRotations(t *testing.T) {
	sh, vl, path := fileShipper(t)
	now := time.Now().UTC()
	rotate(t, path, 0, access(now, "/a"))
	drainFile(t, sh, path)
	appendTo := func(s string) {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
	}
	appendTo(access(now, "/b"))
	rotate(t, path, 5, access(now, "/c"))
	rotate(t, path, 5, access(now, "/d"))
	rotate(t, path, 5, access(now, "/e"))
	drainFile(t, sh, path)
	if got := shipped(vl); got != "/a,/b,/c,/d,/e" {
		t.Fatalf("%s", got)
	}
	if got := sh.stats[SourceWeb].Gaps; got != 0 {
		t.Fatalf("no line was lost: %d", got)
	}
	drainFile(t, sh, path)
	if got := shipped(vl); got != "/a,/b,/c,/d,/e" {
		t.Fatalf("shipped twice: %s", got)
	}
}

func TestCompressedRotationReportsGap(t *testing.T) {
	sh, vl, path := fileShipper(t)
	now := time.Now().UTC()
	rotate(t, path, 0, access(now, "/a"))
	drainFile(t, sh, path)
	rotate(t, path, 5, access(now, "/b"))
	rotate(t, path, 5, access(now, "/c"))
	if err := os.Remove(path + ".2"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".2.gz", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	drainFile(t, sh, path)
	if got := shipped(vl); got != "/a,/b,/c" {
		t.Fatalf("newer files must still ship: %s", got)
	}
	if got := sh.stats[SourceWeb].Gaps; got != 1 {
		t.Fatalf("gaps %d", got)
	}
}

func settingParams(key string, raw []byte) db.SetSettingParams {
	return db.SetSettingParams{Key: key, Value: string(raw), UpdatedAt: store.Now()}
}

func TestDownloadGuards(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	s, _, _ := newShipTest(t)
	s.d.Now = func() time.Time { return now }
	s.journal = ""
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := &auth.Principal{Source: auth.SourceCLI, Actor: "t", Scopes: []string{"*"}}
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
		})
	})
	api := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	Register(ingrestapi.NewRegistry(api, audit.NewRecorder(s.d.Store)), s)
	for name, path := range map[string]string{
		"reversed": "/logs/download?from=2026-10-23T11:00:00Z&to=2026-10-23T10:00:00Z",
		"query":    "/logs/download?q=status:%3Eabc",
		"search":   "/logs?q=key:%3ENaN",
	} {
		if res := api.Get(path); res.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", name, res.Code, res.Body)
		}
	}
	for range maxDownloads {
		s.downloads <- struct{}{}
	}
	if res := api.Get("/logs/download"); res.Code != http.StatusTooManyRequests {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	<-s.downloads
	res := api.Get("/logs/download?sources=web")
	if res.Code != http.StatusOK || res.Header().Get("X-Ingrest-Partial") != "" {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	if len(s.downloads) != maxDownloads-1 {
		t.Fatalf("the slot leaked: %d", len(s.downloads))
	}
}

func TestVictoriaSearchesAreLimited(t *testing.T) {
	s, vl, base := newShipTest(t)
	if _, err := s.SetStorage(context.Background(), LogStorageInput{Mode: ModeExternal, URL: base}); err != nil {
		t.Fatal(err)
	}
	p := window(t, s, time.Now())
	for range maxSearches {
		s.searches <- struct{}{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	vl.mu.Lock()
	vl.queries = nil
	vl.mu.Unlock()
	if res, _, _ := s.Query(ctx, p, false); !res.Busy {
		t.Fatal("a VictoriaLogs search past the limit must not run")
	}
	vl.mu.Lock()
	ran := len(vl.queries)
	vl.mu.Unlock()
	if ran != 0 {
		t.Fatalf("%d queries ran past the limit", ran)
	}
	<-s.searches
	if res, backend, _ := s.Query(context.Background(), p, false); res.Busy || backend != "victorialogs" {
		t.Fatalf("a free slot must be used: %v %s", res.Busy, backend)
	}
	if len(s.searches) != maxSearches-1 {
		t.Fatalf("the slot leaked: %d", len(s.searches))
	}
}

func TestContainerCursorsSurviveARuntimeOutage(t *testing.T) {
	done := time.Now().Add(-time.Minute).UTC()
	a := containers.ContainerSummary{ID: "a", Name: "web", State: "exited", FinishedAt: &done}
	f := &fakeContainers{list: []containers.ContainerSummary{a}, lines: []containers.ContainerLogLine{{Time: done.Add(-time.Second), Text: "last words"}}}
	sh, vl := containerShipper(t, f)
	ctx := context.Background()
	sync := func(name string) {
		t.Helper()
		if err := sh.syncContainers(ctx, map[string]bool{}, retries{}, noop); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	sync("first")
	f.list = nil
	sync("runtime down")
	if _, ok := sh.st.Containers["a"]; !ok {
		t.Fatal("the cursor of a container of a runtime that did not answer was dropped")
	}
	f.list = []containers.ContainerSummary{a}
	calls := len(f.calls)
	sync("runtime back")
	if len(f.calls) != calls || len(vl.records) != 1 {
		t.Fatalf("shipped again: %d reads, %d records", len(f.calls)-calls, len(vl.records))
	}
	sh.st.Containers["a"] = time.Now().Add(-containerForget - time.Hour)
	f.list = nil
	sync("quiet container, runtime down")
	if _, ok := sh.st.Containers["a"]; !ok {
		t.Fatal("the cursor of a quiet container was dropped at the first outage")
	}
	sh.st.Gone["a"] = time.Now().Add(-containerForget - time.Hour)
	sync("gone for long")
	if _, ok := sh.st.Containers["a"]; ok {
		t.Fatal("an old cursor of a removed container stays forever")
	}
}

func TestLongLinesAreClippedInResults(t *testing.T) {
	s, _, _ := newShipTest(t)
	now := time.Now().UTC()
	long := "/" + strings.Repeat("a", 60<<10)
	if err := os.WriteFile(s.d.AccessLog, []byte(access(now.Add(-time.Minute), long)), 0o600); err != nil {
		t.Fatal(err)
	}
	res := s.Search(context.Background(), window(t, s, now))
	if len(res.Lines) != 1 {
		t.Fatalf("%d lines", len(res.Lines))
	}
	l := res.Lines[0]
	if len(l.Message) > maxEntryText+4 || len(l.Fields["path"]) > maxFieldText+4 || !strings.HasPrefix(l.Fields["path"], "/aaa") {
		t.Fatalf("message %d, path %d", len(l.Message), len(l.Fields["path"]))
	}
	back, ok := vlEntry(map[string]string{"_time": "2026-10-23T10:00:00Z", "source": "web", "_msg": strings.Repeat("m", 1<<20), "ua": strings.Repeat("u", 1<<20)})
	if !ok || len(back.Message) > maxEntryText+4 || len(back.Fields["ua"]) > maxFieldText+4 {
		t.Fatalf("victoria record kept %d, %d", len(back.Message), len(back.Fields["ua"]))
	}
}

func TestCutContainerLogsAreMarked(t *testing.T) {
	now := time.Now().UTC()
	done := now.Add(-time.Minute)
	f := &fakeContainers{list: []containers.ContainerSummary{{ID: "a", Name: "web", State: "exited", FinishedAt: &done}}, lines: []containers.ContainerLogLine{{Time: done.Add(-time.Second), Text: "first part"}}, cutAfter: true}
	s := NewService(Deps{Containers: f})
	p := window(t, s, now)
	p.Sources = []string{SourceContainer}
	res := s.Search(context.Background(), p)
	if c := source(res, SourceContainer); !c.Truncated || c.Error != "" || len(res.Lines) != 1 {
		t.Fatalf("search %+v, %d lines", c, len(res.Lines))
	}
	sh, vl := containerShipper(t, f)
	sh.stats = map[string]*LogShipper{SourceContainer: {Source: SourceContainer}}
	if err := sh.syncContainers(context.Background(), map[string]bool{}, retries{}, noop); err != nil {
		t.Fatal(err)
	}
	if len(vl.records) != 1 || sh.stats[SourceContainer].Gaps != 1 || !sh.st.Containers["a"].Equal(done) {
		t.Fatalf("%d records, stats %+v, cursors %v", len(vl.records), sh.stats[SourceContainer], sh.st.Containers)
	}
}
