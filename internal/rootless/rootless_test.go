package rootless

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/go-chi/chi/v5"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func newRootless(t *testing.T) *Rootless {
	t.Helper()
	st := storetest.Open(t)
	r := New(st, nil, nil)
	r.lingers = t.TempDir()
	return r
}

func TestRollbackKeepsDaemonItDidNotInstall(t *testing.T) {
	r := newRootless(t)
	calls := 0
	r.stop = func(context.Context, *Account) error { calls++; return nil }
	acc := &Account{Name: "app", UID: 4242, GID: 4242, Home: t.TempDir()}
	for _, step := range []struct {
		st   rollbackState
		want int
	}{
		{rollbackState{}, 0},
		{rollbackState{daemon: true}, 1},
		{rollbackState{}, 1},
	} {
		r.rollback(t.Context(), acc, step.st, io.Discard)
		if calls != step.want {
			t.Fatalf("%+v: uninstall ran %d times", step.st, calls)
		}
	}
}

func TestSetPortStartIsAllOrNothing(t *testing.T) {
	dir := t.TempDir()
	r := newRootless(t)
	r.portLive, r.portConf = filepath.Join(dir, "live"), filepath.Join(dir, "conf")
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			return ""
		}
		return string(b)
	}
	if err := os.WriteFile(r.portLive, []byte("1024\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	assert := func(step, live, conf string) {
		t.Helper()
		if got := read(r.portLive); got != live {
			t.Fatalf("%s: live %q", step, got)
		}
		if got := read(r.portConf); got != conf {
			t.Fatalf("%s: conf %q", step, got)
		}
	}
	if err := r.SetPortStart(80); err != nil {
		t.Fatal(err)
	}
	conf80 := "net.ipv4.ip_unprivileged_port_start = 80\n"
	assert("set", "80\n", conf80)

	good := r.portConf
	r.portConf = filepath.Join(dir, "missing", "conf")
	if err := r.SetPortStart(443); err == nil {
		t.Fatal("a failed file write must be reported")
	}
	r.portConf = good
	assert("file write failed", "80\n", conf80)

	live := r.portLive
	r.portLive = filepath.Join(dir, "missing", "live")
	if err := r.SetPortStart(443); err == nil {
		t.Fatal("a failed live write must be reported")
	}
	r.portLive = live
	assert("live write failed", "80\n", conf80)

	if err := r.SetPortStart(1024); err != nil {
		t.Fatal(err)
	}
	assert("reset", "1024\n", "")
	r.portLive = filepath.Join(dir, "missing", "live")
	if err := r.SetPortStart(443); err == nil {
		t.Fatal("a failed live write must be reported")
	}
	r.portLive = live
	assert("first value failed", "1024\n", "")
}

func TestDisableOutlivesTheAgentTimeout(t *testing.T) {
	st := newRootless(t).st
	runner := jobs.NewRunner(st, events.NewBroker(), 1)
	reg := api.NewRegistry(humatest.Wrap(t, humachi.New(chi.NewMux(), huma.DefaultConfig("t", "1"))), audit.NewRecorder(st))
	Register(reg, New(st, nil, nil), runner)
	if got := reg.ProxyTimeout(http.MethodDelete, "/rootless/users/abc"); got <= disableLimit {
		t.Fatalf("proxy timeout %s", got)
	}
}

func TestCheckRejectsBeforeAnyChange(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, setupTool), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	r := newRootless(t)
	for _, in := range []RootlessInput{{Name: "root"}, {Name: "no-such-user-here"}, {Name: "Bad Name"}} {
		var fe *fielderr.Error
		if err := r.Check(t.Context(), in); !errors.As(err, &fe) || fe.Field != "name" {
			t.Errorf("%+v: %v", in, err)
		}
	}
	if err := r.Check(t.Context(), RootlessInput{Name: "no-such-user-here", Create: true}); err != nil {
		t.Errorf("create: %v", err)
	}
}

func TestLockHonoursContext(t *testing.T) {
	r := newRootless(t)
	if err := r.lock(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := r.lock(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
	r.unlock()
	if err := r.lock(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestWaitForTimeoutIsUserFacing(t *testing.T) {
	var ce *CmdError
	if err := waitFor(t.Context(), func() bool { return false }, "socket", time.Millisecond); !errors.As(err, &ce) {
		t.Fatalf("got %T %v", err, err)
	}
}

func TestSubIDs(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/subuid"
	if err := os.WriteFile(path, []byte("git:100000:65536\nbackup:165536:65536\n1005:300000:1000\nbad line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	list := readSubIDs(path)
	if len(list) != 3 || !hasSubID(list, "git", 1000) || hasSubID(list, "alice", 1001) || hasSubID(list, "x", 1005) {
		t.Fatalf("%+v", list)
	}
	if n := nextSubID(list, nil); n != 301000 {
		t.Error(n)
	}
	if n := nextSubID(nil); n != subIDFloor {
		t.Error(n)
	}
	r := &Rootless{etc: dir}
	if err := os.WriteFile(dir+"/passwd", []byte("root:x:0:0:root:/root:/bin/bash\nnobody:x:65534:65534::/nonexistent:/usr/sbin/nologin\nalice:x:1001:1001::/home/alice:/bin/bash\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := r.accounts(); len(c) != 1 || c[0].Name != "alice" || c[0].Home != "/home/alice" {
		t.Fatalf("%+v", c)
	}
}

func TestLastLine(t *testing.T) {
	fallback := errors.New("exit status 1")
	if got := lastLine("\x1b[104m[INFO]\x1b[49m ok\n\x1b[101m[ERROR]\x1b[49m no uidmap\n\n", fallback); got != "[ERROR] no uidmap" {
		t.Error(got)
	}
	if got := lastLine("  \n", fallback); got != "exit status 1" {
		t.Error(got)
	}
}

func TestAccountEnvironment(t *testing.T) {
	a := &Account{Name: "alice", UID: 1001, GID: 1001, Home: "/home/alice"}
	cmd := a.command(t.Context(), "true")
	if cmd.Dir != "/home/alice" || cmd.SysProcAttr.Credential.Uid != 1001 {
		t.Fatalf("%+v", cmd)
	}
	want := map[string]bool{"XDG_RUNTIME_DIR=/run/user/1001": false, "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1001/bus": false}
	for _, e := range cmd.Env {
		if _, ok := want[e]; ok {
			want[e] = true
		}
	}
	for k, seen := range want {
		if !seen {
			t.Error(k)
		}
	}
}

func TestStoppedDaemonStaysDownUntilStartedOrReboot(t *testing.T) {
	r := newRootless(t)
	ctx := t.Context()
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := strconv.ParseInt(me.Uid, 10, 64)
	if err := r.st.Q.InsertRootlessUser(ctx, db.InsertRootlessUserParams{ID: "u1", NodeID: store.LocalNode, Username: me.Username, Uid: uid, CreatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	var calls []string
	r.daemon = func(_ context.Context, _ *Account, action string) error {
		calls = append(calls, action)
		return nil
	}
	boot := "boot-1"
	r.boot = func() string { return boot }

	for _, step := range []struct {
		action string
		kept   bool
	}{{"stop", true}, {"restart", false}, {"stop", true}, {"stop", true}, {"start", false}} {
		if err := r.Control(ctx, me.Username, step.action); err != nil {
			t.Fatal(err)
		}
		if got := r.keptStopped(ctx, me.Username); got != step.kept {
			t.Fatalf("after %s: kept %v", step.action, got)
		}
	}
	if len(calls) != 5 {
		t.Fatalf("daemon calls: %v", calls)
	}
	if err := r.Control(ctx, me.Username, "stop"); err != nil {
		t.Fatal(err)
	}
	boot = "boot-2"
	if r.keptStopped(ctx, me.Username) {
		t.Fatal("a reboot must end the hold: units stay enabled")
	}
	if err := r.Control(ctx, "nobody-here", "stop"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown user: %v", err)
	}
}

func TestWriteDropInIsWorldReadable(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	p := filepath.Join(t.TempDir(), "user@1000.service.d", "50-ingrest.conf")
	mode := func() os.FileMode {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return st.Mode().Perm()
	}
	steps := []struct {
		name    string
		prepare func()
		conf    string
		changed bool
	}{
		{"fresh", func() {}, managerConf, true},
		{"same again", func() {}, managerConf, false},
		{"old private file", func() {
			if err := os.Chmod(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(p, 0o600); err != nil {
				t.Fatal(err)
			}
		}, managerConf, false},
		{"new content", func() {}, managerConf + "# x\n", true},
	}
	for _, s := range steps {
		s.prepare()
		changed, err := writeDropIn(p, s.conf)
		if err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		dirSt, err := os.Stat(filepath.Dir(p))
		if err != nil {
			t.Fatal(err)
		}
		if dirSt.Mode().Perm() != 0o755 {
			t.Fatalf("%s: dir mode %v", s.name, dirSt.Mode().Perm())
		}
		if changed != s.changed || mode() != 0o644 {
			t.Fatalf("%s: changed %v, mode %v", s.name, changed, mode())
		}
		if got, _ := os.ReadFile(p); string(got) != s.conf {
			t.Fatalf("%s: content %q", s.name, got)
		}
	}
}
