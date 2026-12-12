package sshd

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"golang.org/x/crypto/ssh"
)

func TestAccountsWatchSequence(t *testing.T) {
	s, h, home := setup(t)
	ctx := t.Context()
	st, err := store.OpenMigrated(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	board := drift.New()
	s.SetWatch(st, board)
	dir := filepath.Dir(filepath.Dir(home))
	passwd, err := os.ReadFile(s.paths.Passwd)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.TrimRight(string(passwd), "\n")
	writePasswd := func(extra ...string) {
		t.Helper()
		body := strings.Join(append([]string{lines}, extra...), "\n") + "\n"
		if err := os.WriteFile(s.paths.Passwd, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keysPath := filepath.Join(home, keysFile)
	if err := os.MkdirAll(filepath.Dir(keysPath), 0o700); err != nil {
		t.Fatal(err)
	}
	appendKey := func(path, line string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(line + "\n")
		_ = f.Close()
	}
	fp := func(line string) string {
		k, ok := parseKey(line)
		if !ok {
			t.Fatalf("bad key %q", line)
		}
		return k.Fingerprint
	}
	step := func(name string, want ...string) {
		t.Helper()
		if err := s.CheckAccounts(ctx, false); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := []string{}
		for _, it := range board.List() {
			got = append(got, it.Code+" "+strings.Join(it.Args, " "))
		}
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("%s: drift\n%q\nwant\n%q", name, got, want)
		}
	}

	appendKey(keysPath, keyA)
	writePasswd("toor:x:0:0::"+filepath.Join(dir, "toor")+":/bin/sh", "www-data:x:33:33::/var/www:/usr/sbin/nologin")
	step("the first run learns users and keys, but uid 0 accounts are listed at once", "host_uid0 toor")

	writePasswd("www-data:x:33:33::/var/www:/usr/sbin/nologin", "evil:x:0:0::"+filepath.Join(dir, "evil")+":/bin/bash")
	step("useradd -o -u 0: a second root account and a new login user",
		"host_uid0 evil", "host_user_new evil /bin/bash")
	writePasswd("www-data:x:33:33::/var/www:/usr/sbin/nologin")
	step("the uid 0 account is gone, the note stays for a day", "host_user_new evil /bin/bash")
	board = drift.New()
	s.SetWatch(st, board)
	step("a fresh board after a restart is quiet")

	writePasswd("www-data:x:33:33::/var/www:/bin/bash")
	step("a service account gets a shell", "host_user_shell www-data /bin/bash")
	writePasswd("www-data:x:33:33::/var/www:/usr/sbin/nologin")
	board = drift.New()
	s.SetWatch(st, board)
	step("the shell is taken back quietly")

	appendKey(keysPath, keyB)
	step("a key written by hand", "host_ssh_key alice "+fp(keyB))
	board = drift.New()
	s.SetWatch(st, board)
	key2 := filepath.Join(home, ".ssh", "authorized_keys2")
	keyC := newKey("c")
	appendKey(key2, keyC)
	step("authorized_keys2 counts too", "host_ssh_key alice "+fp(keyC))
	board = drift.New()
	s.SetWatch(st, board)

	keyD := newKey("d")
	if _, err := s.AddKey("alice", keyD); err != nil {
		t.Fatal(err)
	}
	step("a key added through the panel is quiet")
	keys, _ := s.Keys("alice")
	id := keys[slices.IndexFunc(keys, func(k Key) bool { return k.Fingerprint == fp(keyD) })].ID
	if err := s.DeleteKey(ctx, "alice", id); err != nil {
		t.Fatal(err)
	}
	step("a key deleted through the panel is quiet")
	appendKey(keysPath, keyD)
	step("the deleted key written back by hand alerts again", "host_ssh_key alice "+fp(keyD))
	board = drift.New()
	s.SetWatch(st, board)

	bobHome := filepath.Join(dir, "home", "bob")
	if err := os.MkdirAll(filepath.Join(bobHome, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	lines += "\nwww-data:x:33:33::/var/www:/usr/sbin/nologin"
	writePasswd("bob:x:1001:1001::" + bobHome + ":/bin/bash")
	appendKey(filepath.Join(bobHome, keysFile), keyB)
	if err := s.Adopt(ctx, "bob"); err != nil {
		t.Fatal(err)
	}
	step("a user created by the panel is adopted with its keys")
	if err := s.Adopt(ctx, "nobody-here"); err == nil {
		t.Fatal("adopted a missing user")
	}

	daveLine := "dave:x:1003:1003::" + filepath.Join(dir, "home", "dave") + ":/bin/bash"
	done := s.Expect("dave")
	writePasswd("bob:x:1001:1001::"+bobHome+":/bin/bash", daveLine)
	step("a check between the panel's useradd and Adopt is quiet")
	if err := s.Adopt(ctx, "dave"); err != nil {
		t.Fatal(err)
	}
	done()
	step("the adopted user stays quiet after the expectation ends")

	erinLine := "erin:x:1004:1004::" + filepath.Join(dir, "home", "erin") + ":/bin/bash"
	done = s.Expect("erin")
	writePasswd("bob:x:1001:1001::"+bobHome+":/bin/bash", daveLine, erinLine)
	step("a check during a create that will roll back is quiet")
	writePasswd("bob:x:1001:1001::"+bobHome+":/bin/bash", daveLine)
	if err := s.Forget(ctx, "erin"); err != nil {
		t.Fatal(err)
	}
	done()
	writePasswd("bob:x:1001:1001::"+bobHome+":/bin/bash", daveLine, erinLine)
	step("the rolled back name recreated by hand is new", "host_user_new erin /bin/bash")
	writePasswd("bob:x:1001:1001::"+bobHome+":/bin/bash", daveLine)
	board = drift.New()
	s.SetWatch(st, board)

	lines += "\nbob:x:1001:1001::" + bobHome + ":/bin/bash"
	writePasswd("carol:x:1002:1002::" + filepath.Join(dir, "home", "carol") + ":")
	step("an empty shell field is /bin/sh, a login shell", "host_user_new carol ")
	board = drift.New()
	s.SetWatch(st, board)

	keyG := newKey("g")
	appendKey(key2, keyG)
	step("a key in authorized_keys2", "host_ssh_key alice "+fp(keyG))
	board = drift.New()
	s.SetWatch(st, board)
	if _, err := s.AddKey("alice", keyG); err != nil {
		t.Fatal(err)
	}
	keys, _ = s.Keys("alice")
	id = keys[slices.IndexFunc(keys, func(k Key) bool { return k.Fingerprint == fp(keyG) })].ID
	if err := s.DeleteKey(ctx, "alice", id); err != nil {
		t.Fatal(err)
	}
	step("a panel delete of a key also in authorized_keys2 is quiet")

	svcHome := filepath.Join(dir, "srv", "svc")
	if err := os.MkdirAll(filepath.Join(svcHome, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	lines += "\ncarol:x:1002:1002::" + filepath.Join(dir, "home", "carol") + ":"
	writePasswd("svc:x:998:998::" + svcHome + ":/usr/sbin/nologin")
	step("a service account without a login shell is not news")
	keyH := newKey("h")
	appendKey(filepath.Join(svcHome, keysFile), keyH)
	step("a key on a nologin account still opens tunnels", "host_ssh_key svc "+fp(keyH))
	board = drift.New()
	s.SetWatch(st, board)
	appendKey(filepath.Join(svcHome, keysFile), `command="gitea serv key-7",no-port-forwarding,no-X11-forwarding,no-agent-forwarding,no-pty `+newKey("forge"))
	appendKey(filepath.Join(svcHome, keysFile), "restrict "+newKey("backup"))
	step("forced-command keys without forwarding stay quiet")

	outside := filepath.Join(dir, "var", "tmp", "k")
	if err := os.MkdirAll(filepath.Dir(outside), 0o755); err != nil {
		t.Fatal(err)
	}
	keyI := newKey("i")
	appendKey(outside, keyI)
	if err := os.Remove(key2); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, key2); err != nil {
		t.Fatal(err)
	}
	step("a key file linked outside the home is read", "host_ssh_key alice "+fp(keyI))
	board = drift.New()
	s.SetWatch(st, board)

	h.extra = "authorizedkeysfile .ssh/authorized_keys " + filepath.Join(dir, "keys", "%u") + "\n"
	if err := os.MkdirAll(filepath.Join(dir, "keys"), 0o755); err != nil {
		t.Fatal(err)
	}
	keyJ := newKey("j")
	appendKey(filepath.Join(dir, "keys", "alice"), keyJ)
	step("AuthorizedKeysFile from the sshd config is watched; authorized_keys2 is no longer used", "host_ssh_key alice "+fp(keyJ))
	board = drift.New()
	s.SetWatch(st, board)
	h.extra = ""
	step("keys of a file sshd uses again count as new", "host_ssh_key alice "+fp(keyI))
	board = drift.New()
	s.SetWatch(st, board)

	h.extra = "authorizedkeysfile .ssh/authorized_keys " + filepath.Join(dir, "keys", "%u") + "\n"
	step("the sshd key files are back", "host_ssh_key alice "+fp(keyJ))
	board = drift.New()
	s.SetWatch(st, board)
	h.configErr = errors.New("sshd -T timed out")
	step("a failed sshd -T keeps the key files it read last")
	h.configErr = nil
	h.extra = ""
	step("then the default files count again", "host_ssh_key alice "+fp(keyI))
	board = drift.New()
	s.SetWatch(st, board)

	keyK := newKey("k")
	appendKey(keysPath, "restrict "+keyK)
	keyL, keyM := newKey("l"), newKey("m")
	appendKey(filepath.Join(svcHome, keysFile), `command="/bin/true,no-port-forwarding,restrict" `+keyL)
	appendKey(filepath.Join(svcHome, keysFile), "restrict,port-forwarding "+keyM)
	step("restrict without a forced command, option text in a quoted command and forwarding turned back on are not confined",
		"host_ssh_key alice "+fp(keyK), "host_ssh_key svc "+fp(keyL), "host_ssh_key svc "+fp(keyM))
	board = drift.New()
	s.SetWatch(st, board)

	if err := os.Symlink("/dev/zero", filepath.Join(svcHome, ".ssh", "authorized_keys2")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "keys", "alice2"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.extra = "authorizedkeysfile .ssh/authorized_keys .ssh/authorized_keys2 " + filepath.Join(dir, "keys", "%u2") + "\n"
	step("a device or a fifo in place of a key file does not hang the check")
	h.extra = ""

	keyN, keyO := newKey("n"), newKey("o")
	appendKey(keysPath, strings.Repeat("#"+strings.Repeat("x", 1023)+"\n", 1536)+keyN)
	appendKey(keysPath, strings.Repeat("y", 2<<20)+"\n"+keyO)
	step("keys past a megabyte of padding or after an overlong line are read",
		"host_ssh_key alice "+fp(keyN), "host_ssh_key alice "+fp(keyO))
	board = drift.New()
	s.SetWatch(st, board)

	keyP := newKey("p")
	appendKey(filepath.Join(dir, "keys", "%u-alice"), keyP)
	h.extra = "authorizedkeysfile .ssh/authorized_keys " + filepath.Join(dir, "keys", "%%u-%u") + "\n"
	step("an escaped percent in a key file pattern is a literal percent", "host_ssh_key alice "+fp(keyP))
	h.extra = ""
	board = drift.New()
	s.SetWatch(st, board)

	if err := st.Q.SetSetting(ctx, db.SetSettingParams{Key: baselineKey, Value: "{not json", UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	appendKey(keysPath, newKey("e"))
	step("a damaged baseline is taken again without alerts")
	if err := st.Q.SetSetting(ctx, db.SetSettingParams{Key: baselineKey, Value: `{"users":{"root":{"uid":0,"shell":"/bin/bash"}},"keys":{}}`, UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	step("a baseline of an older format is taken again without alerts")
	keyF := newKey("f")
	appendKey(keysPath, keyF)
	step("after that, new keys alert again", "host_ssh_key alice "+fp(keyF))
}

func TestHostileKeyFiles(t *testing.T) {
	s, _, home := setup(t)
	ctx := t.Context()
	st, err := store.OpenMigrated(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	board := drift.New()
	s.SetWatch(st, board)
	keysPath := filepath.Join(home, keysFile)
	if err := os.MkdirAll(filepath.Dir(keysPath), 0o700); err != nil {
		t.Fatal(err)
	}
	keyA := newKey("a")
	write := func(body string) {
		t.Helper()
		_ = os.Remove(keysPath)
		if err := os.WriteFile(keysPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	drifts := func() []string {
		var out []string
		for _, it := range board.List() {
			out = append(out, it.Code+" "+strings.Join(it.Args, " "))
		}
		return out
	}
	check := func(name string, wantMany bool) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- s.CheckAccounts(ctx, false) }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the account check hangs", name)
		}
		if got := slices.Contains(drifts(), "host_ssh_keys_many alice 1000"); got != wantMany {
			t.Fatalf("%s: too-many-keys drift %v, want %v: %q", name, got, wantMany, drifts())
		}
		if _, err := s.Users(); err != nil {
			t.Fatalf("%s: user list: %v", name, err)
		}
	}

	write(keyA + "\n")
	check("a normal file", false)

	write(keyA + "\n")
	if err := os.Truncate(keysPath, 64<<30); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Keys("alice"); !errors.Is(err, errKeysTooLarge) {
		t.Fatalf("sparse 64 GiB file: %v", err)
	}
	if _, err := s.AddKey("alice", newKey("b")); !errors.Is(err, errKeysTooLarge) {
		t.Fatalf("adding to a sparse 64 GiB file: %v", err)
	}
	check("a sparse 64 GiB file", true)

	write(keyA + "\n")
	check("the file is small again", false)

	_ = os.Remove(keysPath)
	if err := syscall.Mkfifo(keysPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Keys("alice"); !errors.Is(err, errNotRegular) {
		t.Fatalf("fifo: %v", err)
	}
	check("a fifo", false)

	var b strings.Builder
	for i := range maxUserKeys + 1 {
		b.WriteString(newKey("k"+strconv.Itoa(i)) + "\n")
	}
	write(b.String())
	check("more keys than the panel checks", true)
	write(keyA + "\n")
	check("back to one key", false)
}

func TestManyKeysKeepTheBaseline(t *testing.T) {
	s, _, home := setup(t)
	ctx := t.Context()
	st, err := store.OpenMigrated(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	board := drift.New()
	s.SetWatch(st, board)
	keysPath := filepath.Join(home, keysFile)
	if err := os.MkdirAll(filepath.Dir(keysPath), 0o700); err != nil {
		t.Fatal(err)
	}
	keyA := newKey("a")
	many := make([]string, maxUserKeys+1)
	for i := range many {
		many[i] = newKey("k" + strconv.Itoa(i))
	}
	step := func(name string, lines []string, wantMany bool, wantNew ...string) {
		t.Helper()
		if err := os.WriteFile(keysPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		board.ClearPrefix("accounts.key.", func(string) bool { return false })
		if err := s.CheckAccounts(ctx, false); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var noted []string
		gotMany := false
		for _, it := range board.List() {
			switch it.Code {
			case "host_ssh_key":
				noted = append(noted, it.Args[1])
			case "host_ssh_keys_many":
				gotMany = true
			}
		}
		var want []string
		for _, k := range wantNew {
			want = append(want, fingerprintOf(t, k))
		}
		slices.Sort(noted)
		slices.Sort(want)
		if !slices.Equal(noted, want) || gotMany != wantMany {
			t.Fatalf("%s: new keys %q many %v, want %q many %v", name, noted, gotMany, want, wantMany)
		}
	}
	step("one key", []string{keyA}, false)
	step("one key, nothing new", []string{keyA}, false)
	step("more keys than the panel checks", append([]string{keyA}, many...), true)
	reversed := slices.Clone(many)
	slices.Reverse(reversed)
	step("the same keys in reverse", append(reversed, keyA), true)
	step("back to the known key", []string{keyA}, false)
	step("one more key", []string{keyA, many[0]}, false, many[0])
	step("over the limit again", append([]string{keyA}, many...), true)
	step("back under with a key added meanwhile", []string{keyA, many[0], many[1]}, false, many[1])
}

func fingerprintOf(t *testing.T, line string) string {
	t.Helper()
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	return ssh.FingerprintSHA256(pub)
}
