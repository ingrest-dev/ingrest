package terminal

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestCloseEndsTheWholeSession(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	old := killAfter
	killAfter = 300 * time.Millisecond
	t.Cleanup(func() { killAfter = old })
	spec := hostSpec("test", "/bin/sh", "u", "/", []string{"PATH=/usr/bin:/bin"}, "/bin/sh", "-mc", `trap "" HUP; sleep 300 & echo "bg $!"; wait`)
	proc, err := spec.Open(t.Context(), 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(proc).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	var bg int
	if _, err := fmt.Sscanf(strings.TrimSpace(line), "bg %d", &bg); err != nil {
		t.Fatalf("no background pid in %q", line)
	}
	leader := proc.(*hostProc).cmd.Process.Pid
	if st, ok := readStat(fmt.Sprint(bg)); !ok || st.session != leader {
		t.Fatalf("the background job runs in the terminal session: %+v", st)
	}
	if err := proc.Close(); err != nil && !strings.Contains(err.Error(), "closed") {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(sessionMembers(leader)) > 0 {
		if time.Now().After(deadline) {
			t.Fatalf("processes outlived the terminal: %v", sessionMembers(leader))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func fakeProc(t *testing.T, root string, pid, ppid, sid int, start string) {
	t.Helper()
	dir := filepath.Join(root, fmt.Sprint(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	stat := fmt.Sprintf("%d (some (odd) name) S %d %d %d 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 %s 0 0", pid, ppid, sid, sid, start)
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSweepOrphansEndsOnlyRecordedSessions(t *testing.T) {
	root, run := t.TempDir(), filepath.Join(t.TempDir(), "terminal")
	oldRoot, oldKill, oldAfter := procRoot, kill, killAfter
	t.Cleanup(func() { procRoot, kill, killAfter = oldRoot, oldKill, oldAfter })
	procRoot, killAfter = root, 100*time.Millisecond
	self := os.Getpid()
	fakeProc(t, root, 100, 1, 100, "5000")
	fakeProc(t, root, 101, 100, 100, "5001")
	fakeProc(t, root, 102, 101, 100, "5002")
	fakeProc(t, root, 200, 1, 200, "6000")
	fakeProc(t, root, 300, self, 300, "7000")
	fakeProc(t, root, 400, 1, 400, "8001")
	fakeProc(t, root, 500, 1, 501, "9000")
	fakeProc(t, root, self, 1, self, "1")
	m := NewManager("", nil, nil)
	m.SetRunDir(run)
	for _, pid := range []int{100, 300, 400, 500} {
		m.record(pid)
	}
	if err := os.WriteFile(filepath.Join(run, "400"), []byte("8000"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.record(600)
	if err := os.WriteFile(filepath.Join(run, "600"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	got := map[int][]syscall.Signal{}
	kill = func(pid int, sig syscall.Signal) error {
		mu.Lock()
		defer mu.Unlock()
		got[pid] = append(got[pid], sig)
		if pid == 102 && sig == syscall.SIGHUP {
			_ = os.RemoveAll(filepath.Join(root, "102"))
		}
		if sig == syscall.SIGKILL {
			_ = os.RemoveAll(filepath.Join(root, fmt.Sprint(pid)))
		}
		return nil
	}
	if n := m.SweepOrphans(); n != 1 {
		t.Fatalf("one orphaned terminal session: %d", n)
	}
	want := map[int][]syscall.Signal{
		100: {syscall.SIGHUP, syscall.SIGCONT, syscall.SIGKILL},
		101: {syscall.SIGHUP, syscall.SIGCONT, syscall.SIGKILL},
		102: {syscall.SIGHUP, syscall.SIGCONT},
	}
	if len(got) != len(want) {
		t.Fatalf("signalled %v", got)
	}
	for pid, sigs := range got {
		if !slices.Equal(sigs, want[pid]) {
			t.Fatalf("pid %d got %v, want %v", pid, sigs, want[pid])
		}
	}
	left, _ := os.ReadDir(run)
	if len(left) != 1 || left[0].Name() != "300" {
		t.Fatalf("only the live session of this panel stays recorded: %v", left)
	}
	m.forget(300)
	if n := m.SweepOrphans(); n != 0 {
		t.Fatalf("a second sweep finds nothing: %d", n)
	}
}

func TestDaemonsStartedFromATerminalAreNotOrphans(t *testing.T) {
	root := t.TempDir()
	oldRoot := procRoot
	t.Cleanup(func() { procRoot = oldRoot })
	procRoot = root
	fakeProc(t, root, 700, 1, 700, "100")
	m := NewManager("", nil, nil)
	m.SetRunDir(filepath.Join(t.TempDir(), "terminal"))
	called := false
	oldKill := kill
	t.Cleanup(func() { kill = oldKill })
	kill = func(int, syscall.Signal) error { called = true; return nil }
	if n := m.SweepOrphans(); n != 0 || called {
		t.Fatal("a daemon that left its terminal session is never touched")
	}
}

type closer struct {
	io.ReadWriter
	mu     sync.Mutex
	closed int
}

func (c *closer) Resize(uint16, uint16) error       { return nil }
func (c *closer) Wait(context.Context) (int, error) { return 0, nil }
func (c *closer) Close() error                      { c.mu.Lock(); c.closed++; c.mu.Unlock(); return nil }

func (c *closer) count() int { c.mu.Lock(); defer c.mu.Unlock(); return c.closed }

func TestManagerCloseEndsLiveTerminals(t *testing.T) {
	m := NewManager("", nil, nil)
	a, b := &closer{}, &closer{}
	if !m.track(a) || !m.track(b) {
		t.Fatal("track before close")
	}
	m.untrack(b)
	m.Close()
	if a.count() != 1 || b.count() != 0 {
		t.Fatalf("closed a=%d b=%d", a.count(), b.count())
	}
	if m.track(&closer{}) {
		t.Fatal("no new terminals while the panel stops")
	}
}
