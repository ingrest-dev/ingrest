package logs

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

const testProbeUA = "Ingrest-Probe"

func probeAccess(t time.Time, remote, ua string, status int, uri string) string {
	return fmt.Sprintf(`{"time":"%s","remote_addr":"%s","host":"shop.test","method":"GET","uri":"%s","protocol":"HTTP/1.1","status":%d,"bytes":1,"request_time":0.001,"user_agent":"%s","site":"shop"}`+"\n", t.Format(time.RFC3339), remote, uri, status, ua)
}

func TestShipDropsProbes(t *testing.T) {
	s, f, base := newShipTest(t)
	s.d.ProbeUA = testProbeUA
	now := time.Now().UTC().Truncate(time.Second)
	path := s.d.AccessLog
	sh := &shipper{s: s, c: &vlClient{base: base, http: http.DefaultClient}, sources: set(Sources), stats: map[string]*LogShipper{SourceWeb: {Source: SourceWeb}}, st: shipState{Since: now.Add(-backfill)}}
	ctx := context.Background()
	var want []string
	dropping := true
	appendLines := func(lines ...string) {
		fh, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = fh.Close() }()
		for _, l := range lines {
			if _, err := fh.WriteString(l); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(step string) {
		t.Helper()
		for {
			n, err := sh.fileStep(ctx, SourceWeb, path, sh.s.shipAccess)
			if err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			if n == 0 {
				break
			}
		}
		var got []string
		for _, r := range f.records {
			if dropping && r["ua"] == testProbeUA && r["level"] == LevelInfo && (r["remote_addr"] == "127.0.0.1" || r["remote_addr"] == "::1") {
				t.Fatalf("%s: probe shipped %v", step, r)
			}
			got = append(got, r["path"])
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s: shipped %v, want %v", step, got, want)
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if off := sh.st.Files[path].Offset; off != fi.Size() {
			t.Fatalf("%s: cursor %d, file %d", step, off, fi.Size())
		}
		if sh.stats[SourceWeb].Shipped != int64(len(want)) {
			t.Fatalf("%s: shipped count %d, want %d", step, sh.stats[SourceWeb].Shipped, len(want))
		}
	}

	appendLines(probeAccess(now, "127.0.0.1", testProbeUA, 200, "/p1"), probeAccess(now, "::1", testProbeUA, 301, "/p2"))
	check("only probes")

	appendLines(probeAccess(now, "203.0.113.4", "curl/8", 200, "/a"), probeAccess(now, "127.0.0.1", testProbeUA, 200, "/p3"))
	want = append(want, "/a")
	check("visitor and probe")

	appendLines(
		probeAccess(now, "127.0.0.1", testProbeUA, 502, "/down"),
		probeAccess(now, "127.0.0.1", testProbeUA, 404, "/missing"),
		probeAccess(now, "203.0.113.9", testProbeUA, 200, "/spoof"),
		probeAccess(now, "127.0.0.1", "curl/8", 200, "/local"),
		probeAccess(now, "127.0.0.1", "ingrest-probe", 200, "/case"),
	)
	want = append(want, "/down", "/missing", "/spoof", "/local", "/case")
	check("kept lookalikes")

	appendLines(probeAccess(now, "127.0.0.1", testProbeUA, 200, "/p4"))
	check("probe after kept lines")

	s.d.ProbeUA, dropping = "", false
	appendLines(probeAccess(now, "127.0.0.1", testProbeUA, 200, "/p5"))
	want = append(want, "/p5")
	check("no probe agent configured")
}

func TestProbeStillInLocalLogs(t *testing.T) {
	raw := strings.TrimSpace(probeAccess(time.Now().UTC(), "127.0.0.1", testProbeUA, 200, "/"))
	if _, ok := parseAccess([]byte(raw)); !ok {
		t.Fatal("local parser drops probes")
	}
	s := NewService(Deps{ProbeUA: testProbeUA})
	if _, ok := s.shipAccess([]byte(raw)); ok {
		t.Fatal("shipping keeps probes")
	}
}
