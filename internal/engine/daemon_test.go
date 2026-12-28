package engine

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestDaemonCacheSequence(t *testing.T) {
	proc := t.TempDir()
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := func(pid, target string) {
		t.Helper()
		dir := filepath.Join(proc, pid, "ns")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(filepath.Join(dir, "mnt"))
		if err := os.Symlink(target, filepath.Join(dir, "mnt")); err != nil {
			t.Fatal(err)
		}
	}
	uid := strconv.Itoa(os.Getuid())
	uids := func(pid, real, effective string) {
		write(filepath.Join(proc, pid, "status"), "Name:\tx\nUid:\t"+real+"\t"+effective+"\t"+effective+"\t"+effective+"\nGid:\t0\t0\t0\t0\n")
	}
	proc1 := func(pid, name, start, mnt string, args ...string) {
		write(filepath.Join(proc, pid, "comm"), name+"\n")
		write(filepath.Join(proc, pid, "stat"), pid+" ("+name+") S 1 1 1 0 -1 4194560 1 0 0 0 0 0 0 0 20 0 10 0 "+start+" 1 1\n")
		write(filepath.Join(proc, pid, "cmdline"), strings.Join(append([]string{name}, args...), "\x00")+"\x00")
		uids(pid, uid, uid)
		link(pid, mnt)
	}
	link("self", "mnt:[1]")
	proc1("100", "bash", "10", "mnt:[1]")
	proc1("150", "dockerd", "20", "mnt:[9]", "-H", "unix:///other.sock")
	proc1("160", "dockerd", "25", "mnt:[1]", "--validate", "--config-file", "/etc/docker/.daemon.json.ingrest-check")
	proc1("200", "dockerd", "5000", "mnt:[1]", "-H", "unix:///run/a.sock")
	proc1("1999", "dockerd", "30", "mnt:[1]", "--config-file=/dev/zero")
	uids("1999", uid+"1", uid)
	c := &daemonCache{proc: proc, uid: uint32(os.Getuid())}

	step := func(name string, wantOK bool, wantPID int, wantHosts ...string) {
		t.Helper()
		d, ok := c.find()
		if ok != wantOK || d.PID != wantPID || !slices.Equal(d.Hosts, wantHosts) {
			t.Fatalf("%s: %v %+v; want %v pid %d hosts %v", name, ok, d, wantOK, wantPID, wantHosts)
		}
		if ok && (c.last.PID != d.PID || c.start == "") {
			t.Fatalf("%s: cache %+v %q", name, c.last, c.start)
		}
		if !ok && c.last.PID != 0 {
			t.Fatalf("%s: stale cache %+v", name, c.last)
		}
	}
	step("first scan skips other namespace and a setuid program", true, 200, "unix:///run/a.sock")
	if err := os.RemoveAll(filepath.Join(proc, "1999")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(proc, "200", "cmdline"), "dockerd\x00-H\x00unix:///run/b.sock\x00")
	step("same process is not rescanned", true, 200, "unix:///run/a.sock")
	proc1("200", "dockerd", "6000", "mnt:[1]", "-H", "unix:///run/b.sock")
	step("pid reused after restart", true, 200, "unix:///run/b.sock")
	if err := os.RemoveAll(filepath.Join(proc, "200")); err != nil {
		t.Fatal(err)
	}
	proc1("300", "dockerd", "7000", "mnt:[1]", "--config-file", "d.json")
	write(filepath.Join(proc, "300", "comm"), "dockerd\n")
	step("new pid", true, 300)
	if c.last.ConfigFile != "d.json" {
		t.Fatalf("config file %q", c.last.ConfigFile)
	}
	write(filepath.Join(proc, "300", "comm"), "sleep\n")
	step("process is no longer dockerd", false, 0)
	write(filepath.Join(proc, "300", "comm"), "dockerd\n")
	c.uid = c.uid + 1
	step("other owner", false, 0)
}
