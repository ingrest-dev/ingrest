package postgres

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

const fakeWalg = `#!/bin/sh
store="$FAKE_STORE"
case "$1" in
wal-push)
	cp "$2" "$store/$(basename "$2")" ;;
wal-fetch)
	if [ -f "$store/$2" ]; then cp "$store/$2" "$3"; else echo "ERROR: 2026/10/23 19:17:34.073225 Archive '$2' does not exist." >&2; exit 1; fi ;;
*)
	exit 3 ;;
esac
`

func TestWalRPC(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "wal-g")
	store := filepath.Join(dir, "store")
	if err := os.WriteFile(bin, []byte(fakeWalg), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.Mkdir(store, 0o700)
	s := newPitrService(t, dir)
	id := "inst"
	pitr, err := s.ensurePitrDir(id)
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "walg.sh")
	body := strings.ReplaceAll(rpcScript, pitrMount+"/"+queueDir, filepath.Join(pitr, queueDir))
	if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &walg{bin: bin, env: []string{"PATH=" + os.Getenv("PATH"), "FAKE_STORE=" + store}}
	stop := s.serveFetch(id, w)
	defer stop()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			s.pollQueues(ctx, map[string]bool{id: true})
			time.Sleep(20 * time.Millisecond)
		}
	}()
	run := func(args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "sh", append([]string{script}, args...)...).CombinedOutput()
		return string(out), err
	}
	wal := filepath.Join(dir, "000000010000000000000003")
	if err := os.WriteFile(wal, []byte("segment"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, ferr := run("fetch", filepath.Join(dir, "got"), "000000010000000000000003")
	var exit *exec.ExitError
	if !errors.As(ferr, &exit) || exit.ExitCode() != 1 || !strings.Contains(out, "does not exist") {
		t.Fatalf("missing segment: %v %q", ferr, out)
	}
	stop()
	if out, err := run("push", wal, "000000010000000000000003"); err == nil || !strings.Contains(out, "not found") {
		t.Fatalf("push without config: %v %q", err, out)
	}
	defer s.serveFetch(id, w)()
	if err := os.WriteFile(filepath.Join(store, "000000010000000000000003"), []byte("segment"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := run("fetch", filepath.Join(dir, "got"), "000000010000000000000003"); err != nil {
		t.Fatalf("fetch: %v %q", err, out)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "got")); string(b) != "segment" {
		t.Fatalf("fetched %q", b)
	}
	if out, err := run("fetch", filepath.Join(dir, "x"), "../etc"); err == nil {
		t.Fatalf("bad name accepted: %q", out)
	}
	if left, _ := os.ReadDir(filepath.Join(pitr, queueDir)); len(left) != 0 {
		t.Fatalf("queue not empty: %v", left)
	}
}

func newPitrService(t *testing.T, dir string) *Service {
	t.Helper()
	st := storetest.OpenAt(t, filepath.Join(dir, "db"))
	s := NewService(Deps{Store: st, Data: filepath.Join(dir, "data")})
	s.chownDir = func(string, int, int) error { return nil }
	s.chownFile = func(*os.File, int, int) error { return nil }
	return s
}

func TestPushQueue(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "wal-g")
	store := filepath.Join(dir, "store")
	_ = os.WriteFile(bin, []byte(fakeWalg), 0o700)
	_ = os.Mkdir(store, 0o700)
	s := newPitrService(t, dir)
	pitr, _ := s.ensurePitrDir("a")
	q := filepath.Join(pitr, queueDir)
	_ = os.WriteFile(filepath.Join(q, "000000010000000000000004"), []byte("wal"), 0o600)
	_ = os.WriteFile(filepath.Join(q, "000000010000000000000004.push"), nil, 0o600)
	_ = os.WriteFile(filepath.Join(q, "bogus.push"), nil, 0o600)
	w := &walg{bin: bin, env: []string{"PATH=" + os.Getenv("PATH"), "FAKE_STORE=" + store}}
	s.serveQueue(context.Background(), "a", w, s.pendingRequests("a"))
	if _, err := os.Stat(filepath.Join(q, "bogus.err")); err != nil {
		t.Error("bogus request not refused")
	}
	if _, err := os.Stat(filepath.Join(q, "000000010000000000000004.err")); err != nil {
		t.Error("push without config should fail")
	}
}

func TestChooseBackup(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 10, 23, 10, m, 0, 0, time.UTC) }
	list := []walgBackup{{Name: "a", Finish: at(0)}, {Name: "b", Finish: at(30)}}
	if b, _ := chooseBackup(list, nil); b.Name != "b" {
		t.Error(b)
	}
	t1 := at(20)
	if b, _ := chooseBackup(list, &t1); b.Name != "a" {
		t.Error(b)
	}
	t2 := at(30)
	if b, _ := chooseBackup(list, &t2); b.Name != "b" {
		t.Error(b)
	}
	early := at(0).Add(-time.Second)
	if _, err := chooseBackup(list, &early); err == nil {
		t.Error("time before the first backup accepted")
	}
	if _, err := chooseBackup(nil, nil); err == nil {
		t.Error("empty list accepted")
	}
}

func TestRecoveryConf(t *testing.T) {
	at := time.Date(2026, 10, 23, 12, 0, 1, 500000000, time.FixedZone("x", 3*3600))
	c := recoveryConf(&at, 3, true)
	for _, want := range []string{"restore_command = 'sh /pitr/walg fetch %p %f'", "recovery_target_time = '2026-10-23 09:00:01.5+00'", "recovery_target_action = 'promote'", "recovery_target_timeline = '3'", "archive_mode = 'off'"} {
		if !strings.Contains(c, want) {
			t.Errorf("missing %q in %s", want, c)
		}
	}
	if c := recoveryConf(nil, 0, false); strings.Contains(c, "recovery_target_time =") || strings.Contains(c, "archive_mode") || !strings.Contains(c, "recovery_target_timeline = 'latest'") {
		t.Error(c)
	}
	if pgdataRel(17) != "" || pgdataRel(18) != "18/docker" {
		t.Error("pgdata")
	}
}

func TestWalgError(t *testing.T) {
	out := "INFO: 2026/10/23 19:15:35.787801 Backup will be pushed\nERROR: 2026/10/23 19:15:35.801840 Data directory mismatch\n"
	if got := walgError(out); got != "Data directory mismatch" {
		t.Error(got)
	}
	if !walNameRe.MatchString("00000002.history") || !walNameRe.MatchString("000000010000000000000002.00000028.backup") || walNameRe.MatchString("../x") {
		t.Error("wal names")
	}
}

func TestQueueSymlinks(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "wal-g")
	store := filepath.Join(dir, "store")
	_ = os.WriteFile(bin, []byte(fakeWalg), 0o700)
	_ = os.Mkdir(store, 0o700)
	secret := filepath.Join(dir, "secret")
	_ = os.WriteFile(secret, []byte("host secret"), 0o600)
	s := newPitrService(t, dir)
	pitr, _ := s.ensurePitrDir("a")
	q := filepath.Join(pitr, queueDir)
	wal := "000000010000000000000005"
	_ = os.Symlink(secret, filepath.Join(q, wal))
	_ = os.WriteFile(filepath.Join(q, wal+".push"), nil, 0o600)
	_ = os.Symlink(secret, filepath.Join(q, wal+".err.tmp"))
	w := &walg{bin: bin, env: []string{"PATH=" + os.Getenv("PATH"), "FAKE_STORE=" + store}}
	s.serveQueue(context.Background(), "a", w, []rpcRequest{{name: wal, op: "push"}})
	if _, err := os.Stat(filepath.Join(store, wal)); err == nil {
		t.Fatal("a symlink outside the queue was pushed")
	}
	if b, _ := os.ReadFile(secret); string(b) != "host secret" {
		t.Fatalf("host file changed: %q", b)
	}
	if _, err := os.Stat(filepath.Join(q, wal+".err")); err != nil {
		t.Fatal("no error reply")
	}
	_ = os.RemoveAll(q)
	_ = os.Symlink(dir, q)
	_ = os.Remove(filepath.Join(pitr, walgScript))
	_ = os.Symlink(secret, filepath.Join(pitr, walgScript))
	if _, err := s.ensurePitrDir("a"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(secret); string(b) != "host secret" {
		t.Fatalf("host file changed: %q", b)
	}
	if fi, err := os.Lstat(q); err != nil || !fi.IsDir() {
		t.Fatal("queue is not a directory")
	}
}
