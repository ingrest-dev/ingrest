package terminal

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var (
	procRoot = "/proc"
	kill     = func(pid int, sig syscall.Signal) error { return syscall.Kill(pid, sig) }
)

type procStat struct {
	pid, ppid, session int
	start              string
}

func readStat(pid string) (procStat, bool) {
	b, err := os.ReadFile(filepath.Join(procRoot, pid, "stat"))
	if err != nil {
		return procStat{}, false
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return procStat{}, false
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 20 {
		return procStat{}, false
	}
	id, err1 := strconv.Atoi(pid)
	ppid, err2 := strconv.Atoi(f[1])
	sid, err3 := strconv.Atoi(f[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return procStat{}, false
	}
	return procStat{pid: id, ppid: ppid, session: sid, start: f[19]}, true
}

func procs() []procStat {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil
	}
	out := make([]procStat, 0, len(entries))
	for _, e := range entries {
		if st, ok := readStat(e.Name()); ok {
			out = append(out, st)
		}
	}
	return out
}

func sessionMembers(sid int) []int {
	var out []int
	for _, p := range procs() {
		if p.session == sid {
			out = append(out, p.pid)
		}
	}
	return out
}

func signalSession(sid int, sig syscall.Signal) {
	for _, pid := range sessionMembers(sid) {
		_ = kill(pid, sig)
		if sig == syscall.SIGHUP {
			_ = kill(pid, syscall.SIGCONT)
		}
	}
}

func endSession(sid int, wait time.Duration) {
	signalSession(sid, syscall.SIGHUP)
	reapSession(sid, time.Now().Add(wait))
}

func reapSession(sid int, deadline time.Time) {
	for time.Now().Before(deadline) {
		if len(sessionMembers(sid)) == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	signalSession(sid, syscall.SIGKILL)
}

func (m *Manager) SetRunDir(dir string) { m.runDir = dir }

func (m *Manager) record(pid int) {
	if m.runDir == "" {
		return
	}
	st, ok := readStat(strconv.Itoa(pid))
	if !ok {
		return
	}
	if err := os.MkdirAll(m.runDir, 0o700); err != nil {
		slog.Warn("terminal session record", "err", err)
		return
	}
	if err := os.WriteFile(filepath.Join(m.runDir, strconv.Itoa(pid)), []byte(st.start), 0o600); err != nil {
		slog.Warn("terminal session record", "err", err)
	}
}

func (m *Manager) forget(pid int) {
	if m.runDir != "" {
		_ = os.Remove(filepath.Join(m.runDir, strconv.Itoa(pid)))
	}
}

func (m *Manager) SweepOrphans() int {
	if m.runDir == "" {
		return 0
	}
	entries, err := os.ReadDir(m.runDir)
	if err != nil {
		return 0
	}
	self := os.Getpid()
	var wg sync.WaitGroup
	n := 0
	for _, e := range entries {
		path := filepath.Join(m.runDir, e.Name())
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			_ = os.Remove(path)
			continue
		}
		want, err := os.ReadFile(path)
		st, ok := readStat(e.Name())
		switch {
		case err != nil || !ok || st.start != strings.TrimSpace(string(want)) || st.session != pid:
			_ = os.Remove(path)
		case st.ppid == self:
		default:
			n++
			wg.Go(func() {
				endSession(pid, killAfter)
				_ = os.Remove(path)
			})
		}
	}
	wg.Wait()
	if n > 0 {
		slog.Info("ended orphaned terminal sessions", "count", n)
	}
	return n
}
