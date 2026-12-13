package logs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/events"
)

func TestJournalFollow(t *testing.T) {
	s, f, base := newShipTest(t)
	now := time.Now().UTC()
	entry := func(cursor, unit, ident, msg string) string {
		b, _ := json.Marshal(map[string]string{
			"__CURSOR": cursor, "__REALTIME_TIMESTAMP": jsonMicros(now), "_SYSTEMD_UNIT": unit,
			"SYSLOG_IDENTIFIER": ident, "_UID": "0", "_COMM": ident, "MESSAGE": msg, "PRIORITY": "6",
		})
		return string(b)
	}
	out := filepath.Join(t.TempDir(), "out.json")
	lines := entry("c1", "cron.service", "CRON", "job ran") + "\n" +
		entry("c3", "ingrest.service", "ingrest", `{"level":"INFO","msg":"started","port":1}`) + "\n"
	if err := os.WriteFile(out, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	args := filepath.Join(t.TempDir(), "args")
	script := filepath.Join(t.TempDir(), "journalctl")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho \"$@\" > "+args+"\ncat "+out+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	s.journal = script
	sh := &shipper{s: s, c: &vlClient{base: base, http: http.DefaultClient}, sources: set(Sources), stats: map[string]*LogShipper{}, st: shipState{Since: now.Add(-time.Hour)}}
	if err := sh.journalSession(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.records) != 2 || f.records[0]["_msg"] != "job ran" || f.records[1]["source"] != SourcePanel || f.records[1]["_msg"] != "started" {
		t.Fatalf("records %v", f.records)
	}
	if sh.st.Journal != "c3" || !sh.dirty {
		t.Fatalf("cursor %q dirty %v", sh.st.Journal, sh.dirty)
	}
	if err := sh.journalSession(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(args)
	if want := "--follow --lines=all --output=json --no-pager --after-cursor=c3\n"; string(got) != want {
		t.Fatalf("args %q", got)
	}
	sh.save(context.Background())
	if loaded, err := s.loadShipState(context.Background(), ""); err != nil || loaded.Journal != "c3" || sh.dirty {
		t.Fatalf("saved state %+v", loaded)
	}
}

func jsonMicros(t time.Time) string {
	b, _ := json.Marshal(t.UnixMicro())
	return string(b)
}

func TestSettle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b := events.NewBroker()
	wake := settle(ctx, b.Subscribe(ctx, "shield"), 50*time.Millisecond)
	for range 5 {
		b.Publish("shield", "event", nil)
	}
	select {
	case <-wake:
	case <-time.After(2 * time.Second):
		t.Fatal("no wake")
	}
	select {
	case <-wake:
		t.Fatal("events not coalesced")
	case <-time.After(150 * time.Millisecond):
	}
}

func TestWakesShipper(t *testing.T) {
	for a, want := range map[string]bool{"start": true, "restart": true, "destroy": true, "die": false, "exec_start: sh": false, "health_status: healthy": false} {
		if wakesShipper(a) != want {
			t.Errorf("%s", a)
		}
	}
}

func TestContainerRetriesBackOffAndFollowRestarts(t *testing.T) {
	started := time.Now().Add(-time.Hour)
	c := containers.ContainerSummary{ID: "a", Name: "web", State: "running", StartedAt: &started}
	f := &fakeContainers{list: []containers.ContainerSummary{c}}
	sh, _ := containerShipper(t, f)
	backoff := retries{}
	var starts int
	sync := func(name string, want int) {
		t.Helper()
		starts = 0
		if err := sh.syncContainers(context.Background(), map[string]bool{}, backoff, func(containers.ContainerSummary, time.Time) { starts++ }); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if starts != want {
			t.Fatalf("%s: %d starts, want %d", name, starts, want)
		}
	}
	now := time.Now()
	sync("first follow", 1)
	backoff.ended(followEnd{id: "a", err: errors.New("stream broke")}, now)
	if d := backoff["a"].delay; d != containerRetryMin {
		t.Fatalf("first delay %v", d)
	}
	if next := backoff.next(now, containerResync); next != containerRetryMin {
		t.Fatalf("resync in %v", next)
	}
	sync("waits after a failure", 0)
	for range 20 {
		backoff.ended(followEnd{id: "a", quick: true}, now)
	}
	if d := backoff["a"].delay; d != containerRetry {
		t.Fatalf("delay grew to %v", d)
	}
	restarted := time.Now().Add(time.Second)
	f.list[0].StartedAt = &restarted
	sync("a restart is followed at once", 1)
	backoff.ended(followEnd{id: "a"}, now)
	if _, ok := backoff["a"]; ok {
		t.Fatal("a long follow keeps the backoff")
	}
	backoff.ended(followEnd{id: "a", quick: true}, now)
	backoff.prune(now.Add(containerRetryMin + containerRetry + time.Second))
	if _, ok := backoff["a"]; ok {
		t.Fatal("an old backoff is never dropped")
	}
}
