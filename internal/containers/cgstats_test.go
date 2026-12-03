package containers

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

type cgTree struct {
	t    *testing.T
	sys  string
	proc string
}

var (
	idA = hexID("a")
	idB = hexID("b")
	idC = hexID("c")
	idD = hexID("d")
)

func (c cgTree) write(path, body string) {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

func (c cgTree) container(dir, pid, netns string, usage uint64, mem, inactive int, max string) {
	c.write(filepath.Join(dir, "cpu.stat"), "usage_usec "+strconv.FormatUint(usage, 10)+"\nuser_usec 1\n")
	c.write(filepath.Join(dir, "memory.current"), strconv.Itoa(mem)+"\n")
	c.write(filepath.Join(dir, "memory.stat"), "anon 1\ninactive_file "+strconv.Itoa(inactive)+"\nactive_file 2\n")
	c.write(filepath.Join(dir, "memory.max"), max+"\n")
	c.write(filepath.Join(dir, "pids.current"), "3\n")
	c.write(filepath.Join(dir, "io.stat"), "254:0 rbytes=100 wbytes=200 rios=1 wios=2\n8:0 rbytes=1 wbytes=2\n")
	c.write(filepath.Join(dir, "cgroup.procs"), pid+"\n")
	c.link(pid, netns)
	c.write(filepath.Join(c.proc, pid, "net", "dev"), "Inter-|   Receive                                                |  Transmit\n face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n    lo: 999 1 0 0 0 0 0 0 999 1 0 0 0 0 0 0\n  eth0: 1000 1 0 0 0 0 0 0 2000 1 0 0 0 0 0 0\n  eth1: 10 1 0 0 0 0 0 0 20 1 0 0 0 0 0 0\n")
}

func (c cgTree) link(pid, netns string) {
	c.t.Helper()
	dir := filepath.Join(c.proc, pid, "ns")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		c.t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(dir, "net"))
	if err := os.Symlink(netns, filepath.Join(dir, "net")); err != nil {
		c.t.Fatal(err)
	}
}

func TestCgroupStatsSequence(t *testing.T) {
	root := t.TempDir()
	tr := cgTree{t: t, sys: filepath.Join(root, "sys"), proc: filepath.Join(root, "proc")}
	tr.link("1", "net:[1]")
	r := newCgroupReader()
	r.sys, r.proc = tr.sys, tr.proc
	r.uidOf = func(runtime string) (uint32, bool) {
		if runtime == "docker@rl1" {
			return 1000, true
		}
		return 0, false
	}
	const host = 8 << 30
	a := filepath.Join(tr.sys, "system.slice", "docker-"+idA+".scope")
	b := filepath.Join(tr.sys, "user.slice", "user-1000.slice", "user@1000.service", "user.slice", "docker-"+idB+".scope")
	c := filepath.Join(tr.sys, "docker", idC)
	tr.container(a, "10", "net:[2]", 1_000_000, 300<<20, 100<<20, strconv.Itoa(1<<30))
	tr.container(b, "20", "net:[3]", 5_000_000, 50<<20, 1<<20, "max")
	tr.container(c, "30", "net:[1]", 0, 10<<20, 0, "max")
	t0 := time.Unix(1_000_000, 0)

	type want struct {
		ok  bool
		cpu float64
	}
	check := func(step, runtime, id string, now time.Time, w want) ContainerStatsItem {
		t.Helper()
		item, ok := r.read(runtime, id, now, host)
		if ok != w.ok {
			t.Fatalf("%s %s: ok %v", step, id, ok)
		}
		if !ok {
			return item
		}
		if item.ID != id || item.CPU != w.cpu || item.CPU < 0 {
			t.Fatalf("%s %s: cpu %v want %v", step, id, item.CPU, w.cpu)
		}
		if item.Memory <= 0 || item.MemoryLimit <= 0 || item.MemoryLimit > host || item.Memory > item.MemoryLimit && item.MemoryLimit != host {
			t.Fatalf("%s %s: memory %+v", step, id, item)
		}
		if item.Pids != 3 || item.BlockRead != 101 || item.BlockWrite != 202 {
			t.Fatalf("%s %s: counters %+v", step, id, item)
		}
		return item
	}

	ia := check("first", "docker", idA, t0, want{ok: true})
	if ia.Memory != 200<<20 || ia.MemoryLimit != 1<<30 || ia.NetRx != 1010 || ia.NetTx != 2020 {
		t.Fatalf("first aaa %+v", ia)
	}
	ib := check("first", "docker@rl1", idB, t0, want{ok: true})
	if ib.MemoryLimit != host || ib.Memory != 49<<20 {
		t.Fatalf("first bbb %+v", ib)
	}
	if ic := check("first", "docker", idC, t0, want{ok: true}); ic.NetRx != 0 || ic.NetTx != 0 {
		t.Fatalf("host network "+idC+" %+v", ic)
	}
	check("first", "docker", idD, t0, want{ok: false})
	tr.container(filepath.Join(tr.sys, "system.slice", "docker-"+idD+".scope"), "40", "net:[5]", 0, 1<<20, 0, "max")
	check("miss is cached", "docker", idD, t0.Add(30*time.Second), want{ok: false})
	check("miss retried", "docker", idD, t0.Add(cgroupRetry), want{ok: true})
	if _, ok := r.misses["ddd"]; ok {
		t.Fatal("found dir keeps its miss")
	}

	t1 := t0.Add(2 * time.Second)
	tr.container(a, "10", "net:[2]", 2_000_000, 300<<20, 100<<20, strconv.Itoa(1<<30))
	tr.container(b, "20", "net:[3]", 9_000_000, 50<<20, 1<<20, "max")
	check("steady", "docker", idA, t1, want{ok: true, cpu: 50})
	check("steady", "docker@rl1", idB, t1, want{ok: true, cpu: 200})

	t2 := t1.Add(2 * time.Second)
	tr.container(a, "11", "net:[4]", 10_000, 300<<20, 100<<20, strconv.Itoa(1<<30))
	check("restart", "docker", idA, t2, want{ok: true, cpu: 0})
	t3 := t2.Add(time.Second)
	tr.container(a, "11", "net:[4]", 260_000, 300<<20, 100<<20, strconv.Itoa(1<<30))
	check("after restart", "docker", idA, t3, want{ok: true, cpu: 25})
	check("same instant", "docker", idA, t3, want{ok: true, cpu: 0})

	if err := os.RemoveAll(c); err != nil {
		t.Fatal(err)
	}
	check("removed", "docker", idC, t3, want{ok: false})
	if _, ok := r.dirs[idC]; ok {
		t.Fatal("removed dir stays cached")
	}

	r.misses["eee"] = t3
	r.keep(map[string]bool{idA: true})
	if _, ok := r.misses["eee"]; ok {
		t.Fatal("gone container keeps its miss")
	}
	if _, ok := r.samples[idB]; ok {
		t.Fatal("gone container keeps its sample")
	}
	if _, ok := r.dirs[idA]; !ok {
		t.Fatal("running container lost its dir")
	}
	check("back", "docker@rl1", idB, t3.Add(time.Second), want{ok: true, cpu: 0})
}

func TestFirstPidNested(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "init.scope")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "cgroup.procs"), []byte("42\n43\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if pid := firstPid(dir); pid != "42" {
		t.Fatalf("pid %q", pid)
	}
}
