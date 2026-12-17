package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTrafficReport(t *testing.T) {
	dir := t.TempDir()
	lanes := map[string]string{
		"a": `{"test":"TestSmall","host":"root@a","rx":2048,"tx":10}
not json
{"test":"TestBig","host":"root@a","rx":3221225472,"tx":1048576,"images":["postgres:18.7 108MB 28d7b78a","busybox:1.37.0 4MB 1111"],"disk_read":1048576,"disk_write":2097152}
`,
		"b": `{"test":"TestReboot","host":"root@b","rx":5242880,"tx":0,"reboot":true,"images":["postgres:18.7 108MB 28d7b78a"],"disk_read":4294967296,"disk_write":1073741824,"swap_in":4096,"swap_out":8192}
{"test":"TestAgain","host":"root@b","rx":0,"tx":0,"images":["postgres:18.7 108MB 28d7b78a"]}
`,
	}
	var runs []laneRun
	for name, body := range lanes {
		log := filepath.Join(dir, name+".log")
		if err := os.WriteFile(trafficLog(log), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, laneRun{lane: lane{Name: name}, Log: log})
	}
	runs = append(runs, laneRun{lane: lane{Name: "none"}, Log: filepath.Join(dir, "none.log")})
	recs := readTraffic(runs)
	if len(recs) != 4 {
		t.Fatalf("records: %d, want 4 (bad lines and missing files skipped)", len(recs))
	}
	var b strings.Builder
	writeTraffic(&b, recs)
	out := b.String()
	for _, want := range []string{
		"Received 3.0 GiB, sent 1.0 MiB",
		"| TestBig | root@a | 3.0 GiB | 1.0 MiB | 2 |",
		"| TestReboot | root@b | 5.0 MiB (reboot) | 0 B | 1 |",
		"| postgres:18.7 108MB 28d7b78a | TestBig | root@a |",
		"| postgres:18.7 108MB 28d7b78a | TestReboot | root@b |",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "TestBig") > strings.Index(out, "TestSmall") {
		t.Errorf("tests are not sorted by received bytes:\n%s", out)
	}
	if strings.Count(out, "postgres:18.7") != 2 {
		t.Errorf("an image is listed once per host:\n%s", out)
	}
	if strings.Contains(out, "| postgres:18.7 108MB 28d7b78a | TestAgain") {
		t.Errorf("the first test that brought an image is kept:\n%s", out)
	}

	var disk strings.Builder
	writeDisk(&disk, recs)
	dout := disk.String()
	for _, want := range []string{
		"Read 4.0 GiB, written 1.0 GiB, swapped in 4.0 KiB, out 8.0 KiB",
		"| TestReboot | root@b | 4.0 GiB (reboot) | 1.0 GiB | 4.0 KiB | 8.0 KiB |",
		"| TestBig | root@a | 1.0 MiB | 2.0 MiB | 0 B | 0 B |",
	} {
		if !strings.Contains(dout, want) {
			t.Errorf("disk report lacks %q:\n%s", want, dout)
		}
	}
	if strings.Index(dout, "TestReboot") > strings.Index(dout, "TestBig") {
		t.Errorf("tests are not sorted by disk bytes:\n%s", dout)
	}

	var empty strings.Builder
	writeTraffic(&empty, nil)
	writeDisk(&empty, recs[:0])
	writeDisk(&empty, []trafficRecord{{Test: "TestOld", RX: 1}})
	if empty.Len() != 0 {
		t.Errorf("no records or no disk counters must add nothing: %q", empty.String())
	}
}

func TestBytesText(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KiB", 1536: "1.5 KiB", 5 << 30: "5.0 GiB"} {
		if got := bytesText(n); got != want {
			t.Errorf("bytesText(%d) = %q, want %q", n, got, want)
		}
	}
}
