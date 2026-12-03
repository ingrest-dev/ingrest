package logs

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"
)

func batchShipper(t *testing.T, every time.Duration) (*shipper, *fakeVL, context.CancelFunc) {
	t.Helper()
	s, vl, base := newShipTest(t)
	sh := &shipper{s: s, c: &vlClient{base: base, http: http.DefaultClient}, sources: set(Sources), queue: make(chan *pendingSend), every: every, stats: map[string]*LogShipper{SourceWeb: {Source: SourceWeb}, SourcePanel: {Source: SourcePanel}, SourceSecurity: {Source: SourceSecurity}}, st: shipState{Since: time.Now().Add(-time.Hour)}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { sh.flushLoop(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return sh, vl, cancel
}

func linesOf(src, tag string, n int) []LogEntry {
	out := make([]LogEntry, n)
	for i := range out {
		out[i] = LogEntry{Time: time.Now().UTC(), Source: src, Message: fmt.Sprintf("%s-%d", tag, i)}
	}
	return out
}

func TestShipBatchSequence(t *testing.T) {
	sh, vl, _ := batchShipper(t, 100*time.Millisecond)
	ctx := context.Background()
	type sent struct {
		lines  []LogEntry
		commit func(st *shipState)
	}
	sendAll := func(batch []sent) []error {
		errs := make([]error, len(batch))
		var wg sync.WaitGroup
		for i, b := range batch {
			wg.Go(func() { errs[i] = sh.send(ctx, b.lines, b.commit) })
		}
		wg.Wait()
		return errs
	}
	state := func() shipState {
		sh.mu.Lock()
		defer sh.mu.Unlock()
		return sh.st
	}
	counts := func() (int, map[string]int) {
		vl.mu.Lock()
		defer vl.mu.Unlock()
		seen := map[string]int{}
		for _, r := range vl.records {
			seen[r["_msg"]]++
		}
		return vl.inserts, seen
	}
	invariants := func(step string, wantInserts int, wantLines int) {
		t.Helper()
		inserts, seen := counts()
		if inserts != wantInserts || len(seen) != wantLines {
			t.Fatalf("%s: %d inserts, %d lines; want %d, %d", step, inserts, len(seen), wantInserts, wantLines)
		}
		for msg, n := range seen {
			if n != 1 {
				t.Fatalf("%s: %s shipped %d times", step, msg, n)
			}
		}
	}

	round := func(tag string) []sent {
		return []sent{
			{linesOf(SourceWeb, "web"+tag, 3), func(st *shipState) { st.setFile("/a", fileCursor{Inode: 1, Offset: 10}) }},
			{linesOf(SourcePanel, "audit"+tag, 2), func(st *shipState) { st.Audit = "a" + tag }},
			{linesOf(SourceSecurity, "shield"+tag, 1), func(st *shipState) { st.Shield = "s" + tag }},
		}
	}
	for _, err := range sendAll(round("1")) {
		if err != nil {
			t.Fatal(err)
		}
	}
	invariants("first window", 1, 6)
	if st := state(); st.Audit != "a1" || st.Shield != "s1" || st.Files["/a"].Offset != 10 || !sh.dirty {
		t.Fatalf("first window state %+v", st)
	}
	if sh.stats[SourceWeb].Shipped != 3 || sh.stats[SourcePanel].Shipped != 2 {
		t.Fatalf("stats %+v %+v", sh.stats[SourceWeb], sh.stats[SourcePanel])
	}

	vl.mu.Lock()
	vl.fail = true
	vl.mu.Unlock()
	for _, err := range sendAll(round("2")) {
		if err == nil {
			t.Fatal("failed insert reported as sent")
		}
	}
	invariants("outage", 1, 6)
	if st := state(); st.Audit != "a1" || st.Shield != "s1" || sh.stats[SourcePanel].Error == "" {
		t.Fatalf("outage committed cursors: %+v %+v", st, sh.stats[SourcePanel])
	}

	vl.mu.Lock()
	vl.fail = false
	vl.mu.Unlock()
	for _, err := range sendAll(round("2")) {
		if err != nil {
			t.Fatal(err)
		}
	}
	invariants("retry", 2, 12)
	if st := state(); st.Audit != "a2" || st.Shield != "s2" || sh.stats[SourcePanel].Error != "" {
		t.Fatalf("retry state %+v %+v", st, sh.stats[SourcePanel])
	}

	start := time.Now()
	if err := sh.send(ctx, nil, func(st *shipState) { st.Journal = "j1" }); err != nil || state().Journal != "j1" || time.Since(start) > 50*time.Millisecond {
		t.Fatalf("empty send: %v %q %v", err, state().Journal, time.Since(start))
	}
	invariants("cursor only", 2, 12)
}

func TestShipBatchFlushesOnSize(t *testing.T) {
	sh, vl, _ := batchShipper(t, time.Hour)
	done := make(chan error, 1)
	go func() {
		done <- sh.send(context.Background(), linesOf(SourceWeb, "big", shipBatch), func(st *shipState) { st.Audit = "big" })
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a full batch waits for the window")
	}
	if vl.inserts != 1 || len(vl.records) != shipBatch || sh.st.Audit != "big" {
		t.Fatalf("%d inserts, %d records, audit %q", vl.inserts, len(vl.records), sh.st.Audit)
	}
}

func TestShipBatchCancelKeepsCursor(t *testing.T) {
	sh, vl, cancel := batchShipper(t, time.Hour)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sh.send(ctx, linesOf(SourceWeb, "late", 2), func(st *shipState) { st.Audit = "late" }) }()
	time.Sleep(50 * time.Millisecond)
	stop()
	cancel()
	if err := <-done; err == nil {
		t.Fatal("canceled send reported as sent")
	}
	time.Sleep(50 * time.Millisecond)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if sh.st.Audit != "" || vl.inserts != 0 {
		t.Fatalf("canceled send shipped: audit %q, %d inserts", sh.st.Audit, vl.inserts)
	}
}

func TestShipBatchSkipsRejectedLines(t *testing.T) {
	sh, vl, _ := batchShipper(t, 100*time.Millisecond)
	vl.mu.Lock()
	vl.reject = "poison"
	vl.mu.Unlock()
	ctx := context.Background()
	errs := make([]error, 2)
	var wg sync.WaitGroup
	wg.Go(func() {
		errs[0] = sh.send(ctx, linesOf(SourceWeb, "poison", 2), func(st *shipState) { st.setFile("/a", fileCursor{Inode: 1, Offset: 5}) })
	})
	wg.Go(func() {
		errs[1] = sh.send(ctx, linesOf(SourcePanel, "audit", 3), func(st *shipState) { st.Audit = "ok" })
	})
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("errors %v", errs)
	}
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if sh.st.Audit != "ok" || sh.st.Files["/a"].Offset != 5 || sh.stats[SourceWeb].Gaps != 2 || sh.stats[SourceWeb].Error != "" || sh.stats[SourcePanel].Gaps != 0 {
		t.Fatalf("state %+v web %+v panel %+v", sh.st, sh.stats[SourceWeb], sh.stats[SourcePanel])
	}
	vl.mu.Lock()
	defer vl.mu.Unlock()
	if len(vl.records) != 3 {
		t.Fatalf("%d records", len(vl.records))
	}
}

func TestShipBatchAfterCancelSkipsInsert(t *testing.T) {
	s, vl, base := newShipTest(t)
	sh := &shipper{s: s, c: &vlClient{base: base, http: http.DefaultClient}, stats: map[string]*LogShipper{SourceWeb: {Source: SourceWeb}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := &pendingSend{lines: linesOf(SourceWeb, "late", 1), commit: func(st *shipState) { st.Audit = "late" }, done: make(chan error, 1)}
	sh.flush(ctx, []*pendingSend{p})
	if err := <-p.done; err == nil || vl.inserts != 0 || sh.stats[SourceWeb].Error != "" || sh.st.Audit != "" {
		t.Fatalf("err %v, %d inserts, stats %+v", err, vl.inserts, sh.stats[SourceWeb])
	}
}

func TestShipBatchSplitOnlyForBadLines(t *testing.T) {
	s, vl, base := newShipTest(t)
	sh := &shipper{s: s, c: &vlClient{base: base, http: http.DefaultClient}, stats: map[string]*LogShipper{SourceWeb: {Source: SourceWeb}, SourcePanel: {Source: SourcePanel}}}
	ctx := context.Background()
	batch := func(tags ...string) []*pendingSend {
		out := make([]*pendingSend, len(tags))
		for i, tag := range tags {
			out[i] = &pendingSend{lines: linesOf(SourceWeb, tag, 1), commit: func(*shipState) {}, done: make(chan error, 1)}
		}
		return out
	}
	step := func(name string, pending []*pendingSend, wantInserts, wantRecords int, wantErr []bool) {
		t.Helper()
		vl.mu.Lock()
		vl.inserts, vl.records = 0, nil
		vl.mu.Unlock()
		sh.flush(ctx, pending)
		for i, p := range pending {
			if err := <-p.done; (err != nil) != wantErr[i] {
				t.Fatalf("%s: send %d err %v", name, i, err)
			}
		}
		vl.mu.Lock()
		defer vl.mu.Unlock()
		if vl.inserts != wantInserts || len(vl.records) != wantRecords {
			t.Fatalf("%s: %d inserts, %d records", name, vl.inserts, len(vl.records))
		}
	}
	vl.mu.Lock()
	vl.reject, vl.code = "poison", http.StatusUnauthorized
	vl.mu.Unlock()
	step("auth error is not split", batch("poison", "ok"), 1, 0, []bool{true, true})
	vl.mu.Lock()
	vl.code = 0
	vl.mu.Unlock()
	step("bad line is split and skipped", batch("poison", "ok", "ok"), 5, 2, []bool{false, false, false})
	vl.mu.Lock()
	vl.downAt = 4
	vl.mu.Unlock()
	step("outage stops the split", batch("poison", "ok", "ok"), 4, 0, []bool{false, true, true})
	if sh.stats[SourceWeb].Gaps != 2 {
		t.Fatalf("gaps %+v", sh.stats[SourceWeb])
	}
}

func TestShipHalvesTooLargeSends(t *testing.T) {
	sh, vl, _ := batchShipper(t, 10*time.Millisecond)
	vl.mu.Lock()
	vl.maxLines = 3
	vl.mu.Unlock()
	if err := sh.send(context.Background(), linesOf(SourceWeb, "big", 8), func(st *shipState) { st.Audit = "ok" }); err != nil {
		t.Fatal(err)
	}
	vl.mu.Lock()
	defer vl.mu.Unlock()
	if len(vl.records) != 8 || sh.stats[SourceWeb].Gaps != 0 || sh.st.Audit != "ok" {
		t.Fatalf("%d records, stats %+v", len(vl.records), sh.stats[SourceWeb])
	}
	seen := map[string]bool{}
	for _, r := range vl.records {
		seen[r["_msg"]] = true
	}
	if len(seen) != 8 {
		t.Fatalf("records %v", vl.records)
	}
}

func TestShipKeepsLinesWhenEverythingIsRejected(t *testing.T) {
	sh, vl, _ := batchShipper(t, 10*time.Millisecond)
	ctx := context.Background()
	for _, step := range []struct {
		name string
		fail bool
		err  bool
	}{{"proxy answers 400 to all", true, true}, {"storage back", false, false}, {"proxy again", true, true}} {
		vl.mu.Lock()
		vl.fail, vl.downAs = step.fail, http.StatusBadRequest
		vl.mu.Unlock()
		err := sh.send(ctx, linesOf(SourceWeb, step.name, 4), func(st *shipState) { st.Audit = step.name })
		if (err != nil) != step.err {
			t.Fatalf("%s: err %v", step.name, err)
		}
		sh.mu.Lock()
		gaps, audit := sh.stats[SourceWeb].Gaps, sh.st.Audit
		sh.mu.Unlock()
		if gaps != 0 || audit != "storage back" && audit != "" {
			t.Fatalf("%s: gaps %d, cursor %q", step.name, gaps, audit)
		}
	}
	vl.mu.Lock()
	defer vl.mu.Unlock()
	if len(vl.records) != 4 {
		t.Fatalf("%d records", len(vl.records))
	}
}

func TestShipKeepsLinesWhenOnlyInsertsAreRefused(t *testing.T) {
	sh, vl, _ := batchShipper(t, 10*time.Millisecond)
	ctx := context.Background()
	for _, code := range []int{http.StatusBadRequest, http.StatusRequestEntityTooLarge} {
		vl.mu.Lock()
		vl.refuse = code
		vl.mu.Unlock()
		for _, n := range []int{1, 4} {
			if err := sh.send(ctx, linesOf(SourceWeb, "kept", n), func(st *shipState) { st.Audit = "moved" }); err == nil {
				t.Fatalf("%d, %d lines: refused inserts reported as shipped", code, n)
			}
		}
	}
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if sh.stats[SourceWeb].Gaps != 0 || sh.st.Audit != "" {
		t.Fatalf("gaps %d, cursor %q", sh.stats[SourceWeb].Gaps, sh.st.Audit)
	}
}
