package metrics

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func writeProc(t *testing.T, root string, pid int, stat, cmdline string) {
	t.Helper()
	dir := filepath.Join(root, strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(cmdline), 0o644); err != nil {
		t.Fatal(err)
	}
}

func statLine(pid int, name, state string, ppid int, utime, stime, start, rss uint64) string {
	return statLineFlags(pid, name, state, ppid, 0, utime, stime, start, rss)
}

func statLineFlags(pid int, name, state string, ppid int, flags, utime, stime, start, rss uint64) string {
	f := []string{strconv.Itoa(pid), "(" + name + ")", state, strconv.Itoa(ppid)}
	for i := 5; i <= 24; i++ {
		v := "0"
		switch i {
		case 9:
			v = strconv.FormatUint(flags, 10)
		case 14:
			v = strconv.FormatUint(utime, 10)
		case 15:
			v = strconv.FormatUint(stime, 10)
		case 22:
			v = strconv.FormatUint(start, 10)
		case 24:
			v = strconv.FormatUint(rss, 10)
		}
		f = append(f, v)
	}
	out := ""
	for i, v := range f {
		if i > 0 {
			out += " "
		}
		out += v
	}
	return out + " 0 0\n"
}

func TestProcReaderCPUAndFilters(t *testing.T) {
	root := t.TempDir()
	now := time.Unix(1000, 0)
	r := newProcReader(root, func() time.Time { return now })
	writeProc(t, root, 1, statLine(1, "systemd", "S", 0, 10, 10, 5, 100), "/sbin/init\x00splash\x00")
	writeProc(t, root, 2, statLineFlags(2, "kthreadd", "S", 0, pfKthread, 0, 0, 5, 0), "")
	writeProc(t, root, 3, statLineFlags(3, "kworker/0:1", "I", 2, pfKthread|0x40, 50, 50, 6, 0), "")
	writeProc(t, root, 40, statLine(40, "defunct", "Z", 1, 0, 0, 7, 0), "")
	writeProc(t, root, 50, statLine(50, "web (worker)", "S", 1, 100, 0, 8, 256), "nginx: worker process\x00")
	writeProc(t, root, 60, statLine(60, "sleep", "S", 1, 0, 0, 9, 10), "")

	first := r.read()
	if len(first) != 3 {
		t.Fatalf("first read: %+v", first)
	}
	for _, it := range first {
		if it.CPU != 0 {
			t.Fatalf("first read has CPU without a previous read: %+v", it)
		}
	}

	now = now.Add(10 * time.Second)
	writeProc(t, root, 50, statLine(50, "web (worker)", "S", 1, 400, 100, 8, 256), "nginx: worker process\x00")
	writeProc(t, root, 60, statLine(60, "sleep", "S", 1, 900, 0, 99, 10), "")
	got := r.read()
	if len(got) != 3 || got[0].PID != 50 || got[0].CPU != 40 {
		t.Fatalf("second read: %+v", got)
	}
	if got[0].Name != "web (worker)" || got[0].Cmd != "nginx: worker process" || got[0].Memory != 256*uint64(os.Getpagesize()) {
		t.Fatalf("parsed item: %+v", got[0])
	}
	byPID := map[int]MetricsProcess{}
	for _, it := range got {
		byPID[it.PID] = it
	}
	if byPID[60].CPU != 0 || byPID[60].Cmd != "sleep" {
		t.Fatalf("a reused pid counts the old process time: %+v", byPID[60])
	}
	if byPID[1].Cmd != "/sbin/init splash" || byPID[1].User == "" {
		t.Fatalf("init: %+v", byPID[1])
	}
}

func TestProcReaderInPIDNamespace(t *testing.T) {
	root := t.TempDir()
	r := newProcReader(root, time.Now)
	writeProc(t, root, 1, statLine(1, "init", "S", 0, 0, 0, 1, 1), "init\x00")
	writeProc(t, root, 2, statLine(2, "sshd", "S", 1, 0, 0, 2, 1), "sshd\x00")
	writeProc(t, root, 7, statLine(7, "bash", "S", 2, 0, 0, 3, 1), "bash\x00")
	writeProc(t, root, 8, statLine(8, "long", "S", 1, 0, 0, 4, 1), strings.Repeat("é", procsCmdLimit+5))
	got := r.read()
	if len(got) != 4 {
		t.Fatalf("container processes hidden as kernel threads: %+v", got)
	}
	for _, it := range got {
		if it.PID == 8 && (!utf8.ValidString(it.Cmd) || utf8.RuneCountInString(it.Cmd) != procsCmdLimit+1) {
			t.Fatalf("cut command line: %q", it.Cmd)
		}
	}
}

func TestProcFeedRunsOnlyWhileSubscribed(t *testing.T) {
	root := t.TempDir()
	writeProc(t, root, 1, statLine(1, "init", "S", 0, 0, 0, 1, 1), "init\x00")
	p := newProcFeed(root)
	if p.running() {
		t.Fatal("feed runs before anyone subscribes")
	}
	ctx, cancel := context.WithCancel(t.Context())
	ch := p.subscribe(ctx)
	select {
	case items := <-ch:
		if len(items) != 1 || items[0].PID != 1 {
			t.Fatalf("items: %+v", items)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no processes after the warmup")
	}
	if !p.running() {
		t.Fatal("feed stopped while subscribed")
	}
	cancel()
	deadline := time.Now().Add(2 * time.Second)
	for p.running() {
		if time.Now().After(deadline) {
			t.Fatal("feed keeps running after the last subscriber left")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestProcReaderReadsThisHost(t *testing.T) {
	r := newProcReader("/proc", time.Now)
	for _, it := range r.read() {
		if it.PID == os.Getpid() {
			if it.Name == "" || it.Cmd == "" || it.User == "" || it.Memory == 0 {
				t.Fatalf("own process: %+v", it)
			}
			return
		}
	}
	t.Fatal("own process missing")
}

func (p *procFeed) running() bool { return p.feed.Running() }
