package sshd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func TestReloadFailureRestores(t *testing.T) {
	s, h, _ := setup(t)
	ctx := t.Context()
	var ports [][]int
	s.OnChange(func(ctx context.Context) error {
		p, _ := s.Ports(ctx)
		ports = append(ports, p)
		return nil
	})
	h.reloadErr = errors.New("unit failed")
	if _, err := s.Update(ctx, Settings{Port: 2222, PasswordAuth: true, PermitRootLogin: "yes"}); err == nil {
		t.Fatal("reload failure ignored")
	}
	if _, err := os.Stat(s.paths.DropIn); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("drop-in left behind after a failed reload")
	}
	if len(ports) != 2 || len(ports[1]) != 1 || ports[1][0] != 22 {
		t.Fatalf("firewall not refreshed back to the old port: %v", ports)
	}
	if st, _ := s.Status(ctx); st.Pending != nil {
		t.Fatal("pending change after failure")
	}
}

func TestPortChangeRevertsAndRecovers(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	if _, err := s.Update(ctx, Settings{Port: 2222, PasswordAuth: true, PermitRootLogin: "yes"}); err != nil {
		t.Fatal(err)
	}
	if st, err := s.Revert(ctx); err != nil || st.Pending != nil || st.Ports[0] != 22 || st.Managed {
		t.Fatalf("revert %+v %v", st, err)
	}

	s.window = 20 * time.Millisecond
	if _, err := s.Update(ctx, Settings{Port: 2222, PasswordAuth: true, PermitRootLogin: "yes"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		st, _ := s.Status(ctx)
		if st.Pending == nil && len(st.Ports) == 1 && st.Ports[0] == 22 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout did not revert: %+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}

	if err := os.WriteFile(s.paths.DropIn, dropIn(Settings{Port: 2222, AddressFamily: FamilyAny, PasswordAuth: true, PermitRootLogin: "yes"}, &listen{Ports: []int{2200}, Family: FamilyAny}, false), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := NewService(s.paths, s.run)
	if err := fresh.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(s.paths.DropIn)
	if strings.Contains(string(data), "2222") || !strings.HasPrefix(string(data), "Port 2200\n") {
		t.Fatalf("recover kept the unconfirmed port:\n%s", data)
	}

	legacy := legacyMarker + "2200\nPort 2200\nPort 2222\nPasswordAuthentication no\nKbdInteractiveAuthentication no\nPermitRootLogin yes\n"
	if err := os.WriteFile(s.paths.DropIn, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := NewService(s.paths, s.run).Recover(ctx); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(s.paths.DropIn)
	if strings.Contains(string(data), "2222") || !strings.HasPrefix(string(data), "Port 2200\n") || !strings.Contains(string(data), "PasswordAuthentication no\n") {
		t.Fatalf("recover ignored the legacy marker:\n%s", data)
	}
}

func TestLoginKeyGuard(t *testing.T) {
	s, h, home := setup(t)
	ctx := t.Context()
	dir := filepath.Dir(filepath.Dir(home))
	gitHome := filepath.Join(dir, "home", "git")
	if err := os.MkdirAll(gitHome, 0o755); err != nil {
		t.Fatal(err)
	}
	passwd, _ := os.ReadFile(s.paths.Passwd)
	passwd = append(passwd, []byte("git:x:"+strconv.Itoa(os.Getuid())+":"+strconv.Itoa(os.Getgid())+"::"+gitHome+":/usr/bin/git-shell\n")...)
	if err := os.WriteFile(s.paths.Passwd, passwd, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddKey("git", newKey("deploy")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddKey("alice", `command="/usr/bin/backup" `+keyA); err != nil {
		t.Fatal(err)
	}
	var fe *fielderr.Error
	if _, err := s.Update(ctx, Settings{Port: 22, PermitRootLogin: "no"}); !errors.As(err, &fe) {
		t.Fatalf("git-shell and forced-command keys counted as logins: %v", err)
	}
	if _, err := s.AddKey("alice", keyB); err != nil {
		t.Fatal(err)
	}
	h.extra = "allowusers bob\n"
	if _, err := s.Update(ctx, Settings{Port: 22, PermitRootLogin: "no"}); !errors.As(err, &fe) {
		t.Fatalf("AllowUsers ignored: %v", err)
	}
	h.extra = ""
	if _, err := s.Update(ctx, Settings{Port: 22, PermitRootLogin: "no"}); err != nil {
		t.Fatal(err)
	}
	keys, _ := s.Keys("alice")
	if err := s.DeleteKey(ctx, "alice", keys[0].ID); err != nil {
		t.Fatalf("deleting a forced-command key must be allowed: %v", err)
	}
	keys, _ = s.Keys("alice")
	if err := s.DeleteKey(ctx, "alice", keys[0].ID); !errors.As(err, &fe) {
		t.Fatalf("last login key deleted: %v", err)
	}
}

func TestPrivsepDirCreated(t *testing.T) {
	dir := t.TempDir()
	privsep := filepath.Join(dir, "sshd")
	calls := 0
	s := NewService(Paths{Privsep: privsep}, func(_ context.Context, _ string, _ ...string) ([]byte, error) {
		calls++
		if _, err := os.Stat(privsep); err != nil {
			return nil, errors.New("sshd -T: exit status 255: Missing privilege separation directory: /run/sshd")
		}
		return []byte("port 2222\n"), nil
	})
	ports, err := s.Ports(t.Context())
	if err != nil || len(ports) != 1 || ports[0] != 2222 || calls != 2 {
		t.Fatalf("%v %v %d", ports, err, calls)
	}
}

func TestFailedRevertRetries(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	s, _, _ := setup(t)
	ctx := t.Context()
	s.window, s.retry = 20*time.Millisecond, 20*time.Millisecond
	if _, err := s.Update(ctx, Settings{Port: 2222, PasswordAuth: true, PermitRootLogin: "yes"}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(s.paths.DropIn)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	time.Sleep(100 * time.Millisecond)
	if st, _ := s.Status(ctx); st.Pending == nil {
		t.Fatal("pending cleared although the drop-in could not be restored")
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		st, _ := s.Status(ctx)
		if st.Pending == nil && len(st.Ports) == 1 && st.Ports[0] == 22 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("a failed revert was never retried: %+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestFailedReloadAfterRevertRetries(t *testing.T) {
	s, h, _ := setup(t)
	ctx := t.Context()
	s.window, s.retry = 200*time.Millisecond, 20*time.Millisecond
	if _, err := s.Update(ctx, Settings{Port: 2222, PasswordAuth: true, PermitRootLogin: "yes"}); err != nil {
		t.Fatal(err)
	}
	calls := func() int { return strings.Count(h.log(), "systemctl reload ssh.service") }
	start := calls()
	h.setReloadErr(errors.New("unit failed"))
	waitFor(t, "drop-in restored and the reload retried", func() bool {
		st, _ := s.Status(ctx)
		return st != nil && st.Pending == nil && len(st.Ports) > 0 && st.Ports[0] == 22 && calls() >= start+3
	})
	expectRetriedReload(t, h)
}

func TestFailedReloadAfterManualRevertRetries(t *testing.T) {
	s, h, _ := setup(t)
	ctx := t.Context()
	s.window, s.retry = time.Hour, 20*time.Millisecond
	if _, err := s.Update(ctx, Settings{Port: 2222, PasswordAuth: true, PermitRootLogin: "yes"}); err != nil {
		t.Fatal(err)
	}
	h.setReloadErr(errors.New("unit failed"))
	if _, err := s.Revert(ctx); err == nil {
		t.Fatal("a failed reload after a revert was not reported")
	}
	if st, _ := s.Status(ctx); st.Pending != nil || st.Ports[0] != 22 {
		t.Fatalf("drop-in not restored: %+v", st)
	}
	expectRetriedReload(t, h)
}

func expectRetriedReload(t *testing.T, h *fakeHost) {
	t.Helper()
	ok := h.setReloadErr(nil)
	waitFor(t, "a failed reload after the revert retried", func() bool { return h.reloads() > ok })
	settled := h.log()
	time.Sleep(100 * time.Millisecond)
	if h.log() != settled {
		t.Fatal("retries continue after a successful reload")
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
