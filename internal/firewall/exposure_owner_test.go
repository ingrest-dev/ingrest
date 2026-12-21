package firewall

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"
)

func fakeProc(t *testing.T, pid, comm, cgroup string, inodes ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "proc")
	return addProc(t, dir, pid, comm, cgroup, inodes...)
}

func addProc(t *testing.T, proc, pid, comm, cgroup string, inodes ...string) string {
	t.Helper()
	dir := filepath.Join(proc, pid)
	if err := os.MkdirAll(filepath.Join(dir, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i, n := range inodes {
		if err := os.Symlink("socket:["+n+"]", filepath.Join(dir, "fd", string(rune('3'+i)))); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Symlink("/dev/null", filepath.Join(dir, "fd", "0"))
	for name, body := range map[string]string{"comm": comm + "\n", "cgroup": cgroup} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return proc
}

func TestSocketOwnersNameUnit(t *testing.T) {
	proc := fakeProc(t, "10", "python3", "0::/system.slice/debug-share.service\n", "111")
	addProc(t, proc, "9", "python3", "0::/system.slice/debug-share.service\n", "111", "222")
	addProc(t, proc, "20", "nc", "0::/user.slice/user-0.slice/session-3.scope\n", "333")
	addProc(t, proc, "30", "worker", "0::/system.slice/app.service/payload.scope\n", "444")
	addProc(t, proc, "40", "lost", "", "555")
	addProc(t, proc, "1", "systemd", "0::/init.scope\n", "666", "777")
	addProc(t, proc, "700", "sshd", "0::/system.slice/ssh.service\n", "666")
	owners := socketOwners(proc)
	want := map[string]sockOwner{
		"111": {"python3", 9, "debug-share.service"},
		"222": {"python3", 9, "debug-share.service"},
		"333": {"nc", 20, "session-3.scope"},
		"444": {"worker", 30, "app.service"},
		"555": {"lost", 40, ""},
		"666": {"sshd", 700, "ssh.service"},
		"777": {"systemd", 1, "init.scope"},
	}
	for inode, w := range want {
		if got := owners[inode]; got != w {
			t.Errorf("inode %s: %+v, want %+v", inode, got, w)
		}
	}
	socks := []socket{
		{proto: "tcp", addr: netip.MustParseAddr("0.0.0.0"), port: 8080, inode: "111"},
		{proto: "tcp", addr: netip.MustParseAddr("::"), port: 8080, inode: "333"},
	}
	got := buildExposure(Config{}, nil, socks, owners, nil, false, nil, nil)
	if len(got) != 1 || got[0].Process != "python3" || got[0].PID != 9 || got[0].Unit != "debug-share.service" {
		t.Fatalf("exposure %+v", got)
	}
	got = buildExposure(Config{}, nil, []socket{socks[1], socks[0]}, owners, nil, false, nil, nil)
	if len(got) != 1 || got[0].PID != 9 || got[0].Unit != "debug-share.service" {
		t.Fatalf("lowest pid wins whatever the socket order: %+v", got)
	}
	ssh := []socket{
		{proto: "tcp", addr: netip.MustParseAddr("0.0.0.0"), port: 22, inode: "777"},
		{proto: "tcp", addr: netip.MustParseAddr("::"), port: 22, inode: "666"},
	}
	for _, order := range [][]socket{ssh, {ssh[1], ssh[0]}} {
		got = buildExposure(Config{}, nil, order, owners, nil, false, nil, nil)
		if len(got) != 1 || got[0].Process != "sshd" || got[0].PID != 700 || got[0].Unit != "ssh.service" {
			t.Fatalf("socket activation names the service, not systemd: %+v", got)
		}
	}
}
