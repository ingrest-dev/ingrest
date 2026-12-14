package sshd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func adminsLeft(t *testing.T, s *Service) int {
	t.Helper()
	c, err := s.config(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	n, _, err := s.adminCheck(t.Context(), c, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRootLoginGuard(t *testing.T) {
	s, h, _ := setup(t)
	ctx := t.Context()
	var names []string
	s.SetAdmins(func(context.Context) ([]string, error) { return names, nil })
	invariant := func(step string) {
		t.Helper()
		st, err := s.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if st.Settings.PermitRootLogin == "no" && adminsLeft(t, s) == 0 {
			t.Fatalf("%s: root login is off with no admin left", step)
		}
	}
	field := func(err error) string {
		var fe *fielderr.Error
		if errors.As(err, &fe) {
			return fe.Field
		}
		return ""
	}
	rootOff := Settings{Port: 22, PasswordAuth: true, PermitRootLogin: "no"}
	keysOnly := Settings{Port: 22, PermitRootLogin: "no"}

	if _, err := s.Update(ctx, rootOff); field(err) != "permit_root_login" {
		t.Fatalf("no listed users: %v", err)
	}
	invariant("no users")

	names = []string{"alice"}
	if err := os.WriteFile(s.paths.Shadow, []byte("alice:!:20000::::::\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, rootOff); field(err) != "permit_root_login" {
		t.Fatalf("an admin without a password cannot sudo: %v", err)
	}
	if err := os.WriteFile(s.paths.Shadow, []byte("alice:$y$j9T$abc:20000::::::\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.SetSudo(func() bool { return false })
	if _, err := s.Update(ctx, rootOff); field(err) != "permit_root_login" {
		t.Fatalf("sudo not installed: %v", err)
	}
	s.SetSudo(func() bool { return true })
	h.extra = "denygroups sudo\n"
	if _, err := s.Update(ctx, rootOff); field(err) != "permit_root_login" {
		t.Fatalf("DenyGroups ignored: %v", err)
	}
	h.extra = ""

	if _, err := s.Update(ctx, rootOff); err != nil {
		t.Fatal(err)
	}
	invariant("root off with a password admin")

	if _, err := s.Update(ctx, keysOnly); field(err) != "password_auth" {
		t.Fatalf("passwords off without keys: %v", err)
	}
	invariant("passwords off refused")

	if _, err := s.AddKey("alice", `command="/bin/true" `+keyB); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddKey("alice", keyA); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, keysOnly); err != nil {
		t.Fatal(err)
	}
	invariant("passwords off with a key")

	keys, _ := s.Keys("alice")
	if err := s.DeleteKey(ctx, "alice", keys[1].ID); field(err) != "key" {
		t.Fatalf("last admin key deleted: %v", err)
	}
	if err := s.DeleteKey(ctx, "alice", keys[0].ID); err != nil {
		t.Fatalf("a forced-command key is not a way in: %v", err)
	}
	invariant("key deleted")

	if err := s.CheckDisconnect(ctx, "alice", nil); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("last admin disconnected: %v", err)
	}

	if err := os.WriteFile(s.paths.Group, []byte("sudo:x:27:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckDisconnect(ctx, "alice", nil); err != nil {
		t.Fatalf("nothing to lose once the admin left sudo outside the panel: %v", err)
	}
	if _, err := s.Update(ctx, Settings{Port: 22, PasswordAuth: true, PermitRootLogin: "no"}); err != nil {
		t.Fatalf("a change that does not make things worse must pass: %v", err)
	}
	if _, err := s.Update(ctx, Settings{Port: 22, PasswordAuth: true, PermitRootLogin: "prohibit-password"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckDisconnect(ctx, "alice", nil); err != nil {
		t.Fatal(err)
	}
}

func TestAccounts(t *testing.T) {
	s, _, _ := setup(t)
	if g, err := s.SudoGroup(); err != nil || g != "sudo" {
		t.Fatal(g, err)
	}
	if err := os.WriteFile(s.paths.Group, []byte("wheel:x:10:alice\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if g, err := s.SudoGroup(); err != nil || g != "wheel" {
		t.Fatal(g, err)
	}
	a, err := s.Lookup("alice")
	if err != nil || !a.Sudo || !a.Password || !a.Login {
		t.Fatalf("%+v %v", a, err)
	}
	if a, err := s.Lookup("daemon"); err != nil || a.Login {
		t.Fatalf("daemon %+v %v", a, err)
	}
	if _, err := s.Lookup("ghost"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	acc, err := s.Accounts()
	if err != nil || len(acc) != 1 || acc[0].Name != "alice" {
		t.Fatalf("root and system users are not candidates: %+v %v", acc, err)
	}
	if err := os.WriteFile(s.paths.Group, []byte("users:x:100:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SudoGroup(); !errors.Is(err, ErrNoSudo) {
		t.Fatal(err)
	}
}

func TestRootKeepsAWayIn(t *testing.T) {
	s, h, home := setup(t)
	ctx := t.Context()
	var names []string
	s.SetAdmins(func(context.Context) ([]string, error) { return names, nil })
	rootHome := filepath.Join(filepath.Dir(filepath.Dir(home)), "root")
	rootKeys := filepath.Join(rootHome, keysFile)
	if err := os.MkdirAll(filepath.Dir(rootKeys), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.paths.Shadow, []byte("root:$y$j9T$root:20000::::::\nalice:$y$j9T$abc:20000::::::\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	invariant := func(step string) {
		t.Helper()
		c, err := s.config(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !s.rootLogin(c, "", "") && adminsLeft(t, s) == 0 {
			t.Fatalf("%s: neither root nor a terminal admin can log in", step)
		}
	}
	field := func(err error) string {
		var fe *fielderr.Error
		if errors.As(err, &fe) {
			return fe.Field
		}
		return ""
	}

	if _, err := s.Update(ctx, Settings{Port: 22, PasswordAuth: true, PermitRootLogin: "yes"}); err != nil {
		t.Fatal(err)
	}
	invariant("root with a password")
	if _, err := s.Update(ctx, Settings{Port: 22, PasswordAuth: true, PermitRootLogin: "prohibit-password"}); field(err) != "permit_root_login" {
		t.Fatalf("root without a key lost its password login: %v", err)
	}
	invariant("prohibit-password refused")

	if err := os.WriteFile(rootKeys, []byte(keyA+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, Settings{Port: 22, PasswordAuth: true, PermitRootLogin: "prohibit-password"}); err != nil {
		t.Fatal(err)
	}
	invariant("prohibit-password with a root key")
	keys, err := s.readKeys(User{Name: "root", Home: rootHome})
	if err != nil || len(keys) != 1 {
		t.Fatalf("root keys %v %v", keys, err)
	}
	if err := s.DeleteKey(ctx, "root", keys[0].ID); field(err) != "key" {
		t.Fatalf("the last root key deleted: %v", err)
	}
	invariant("root key delete refused")

	names = []string{"alice"}
	if err := s.CheckDisconnect(ctx, "alice", nil); err != nil {
		t.Fatalf("root still logs in with its key: %v", err)
	}
	if err := os.Remove(rootKeys); err != nil {
		t.Fatal(err)
	}
	invariant("root key removed outside the panel")
	if err := s.CheckDisconnect(ctx, "alice", nil); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("the last way in disconnected: %v", err)
	}

	if _, err := s.AddKey("alice", keyB); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, Settings{Port: 22, PermitRootLogin: "prohibit-password"}); err != nil {
		t.Fatal(err)
	}
	h.configErr = errors.New("sshd -T: exit status 255")
	keys, _ = s.Keys("alice")
	if err := s.DeleteKey(ctx, "alice", keys[0].ID); err == nil {
		t.Fatal("the last key deleted while the guard could not read sshd settings")
	}
	h.configErr = nil
	if keys, _ := s.Keys("alice"); len(keys) != 1 {
		t.Fatalf("key removed: %v", keys)
	}
	invariant("config error")
}

func TestAdminsKeepAWayInWhileRootCannot(t *testing.T) {
	s, _, home := setup(t)
	ctx := t.Context()
	bobHome := filepath.Join(filepath.Dir(home), "bob")
	if err := os.MkdirAll(filepath.Join(bobHome, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bobHome, keysFile), []byte(keyB+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	passwd, err := os.ReadFile(s.paths.Passwd)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.paths.Passwd, append(passwd, "bob:x:1500:1500::"+bobHome+":/bin/bash\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	invariant := func(step string) {
		t.Helper()
		c, err := s.config(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !s.rootLogin(c, "", "") && adminsLeft(t, s) == 0 {
			t.Fatalf("%s: neither root nor a terminal admin can log in", step)
		}
	}
	field := func(err error) string {
		var fe *fielderr.Error
		if errors.As(err, &fe) {
			return fe.Field
		}
		return ""
	}

	if _, err := s.Update(ctx, Settings{Port: 22, PasswordAuth: true, PermitRootLogin: "prohibit-password"}); err != nil {
		t.Fatal(err)
	}
	invariant("root without a key, alice with a password")
	if _, err := s.Update(ctx, Settings{Port: 22, PermitRootLogin: "prohibit-password"}); field(err) != "password_auth" {
		t.Fatalf("passwords turned off while only bob had a key: %v", err)
	}
	invariant("passwords off refused")
	if _, err := s.Update(ctx, Settings{Port: 22, PasswordAuth: true, PermitRootLogin: "no"}); err != nil {
		t.Fatal(err)
	}
	invariant("root login off, alice with a password")
	if _, err := s.Update(ctx, Settings{Port: 22, PermitRootLogin: "prohibit-password"}); field(err) != "password_auth" {
		t.Fatalf("root login on and passwords off blamed the wrong field: %v", err)
	}
	invariant("root login on with passwords off refused")

	if _, err := s.AddKey("alice", keyA); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, Settings{Port: 22, PermitRootLogin: "prohibit-password"}); err != nil {
		t.Fatal(err)
	}
	invariant("passwords off with an alice key")
	keys, _ := s.Keys("alice")
	if err := s.DeleteKey(ctx, "alice", keys[0].ID); field(err) != "key" {
		t.Fatalf("the last admin key deleted while root cannot log in: %v", err)
	}
	invariant("alice key delete refused")
	if err := s.CheckDisconnect(ctx, "alice", nil); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("the last way in disconnected: %v", err)
	}

	rootKeys := filepath.Join(filepath.Dir(filepath.Dir(home)), "root", keysFile)
	if err := os.MkdirAll(filepath.Dir(rootKeys), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootKeys, []byte(newKey("root@laptop")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteKey(ctx, "alice", keys[0].ID); err != nil {
		t.Fatalf("root has a key, alice may drop hers: %v", err)
	}
	invariant("alice key deleted with a root key")
}

func TestRootOffWithRealAdmins(t *testing.T) {
	s, h, home := setup(t)
	ctx := t.Context()
	names := []string{"alice"}
	s.SetAdmins(func(context.Context) ([]string, error) { return names, nil })
	s.SetSudo(func() bool { return true })
	rootKeys := filepath.Join(filepath.Dir(filepath.Dir(home)), "root", keysFile)
	if err := os.MkdirAll(filepath.Dir(rootKeys), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootKeys, []byte(keyA+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	keysOnly := Settings{Port: 22, PermitRootLogin: "prohibit-password"}
	rootOff := Settings{Port: 22, PermitRootLogin: "no"}
	if _, err := s.Update(ctx, keysOnly); err != nil {
		t.Fatal(err)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(step, want string) {
		t.Helper()
		_, err := s.Update(ctx, rootOff)
		var fe *fielderr.Error
		if !errors.As(err, &fe) || fe.Field != "permit_root_login" || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v, want permit_root_login with %q", step, err, want)
		}
		if st, _ := s.Status(ctx); st.Settings.PermitRootLogin != "prohibit-password" {
			t.Fatalf("%s: root login changed to %s", step, st.Settings.PermitRootLogin)
		}
	}
	allowed := func(step string) {
		t.Helper()
		if _, err := s.Update(ctx, rootOff); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if adminsLeft(t, s) == 0 {
			t.Fatalf("%s: root off with no admin left", step)
		}
		if _, err := s.Update(ctx, keysOnly); err != nil {
			t.Fatal(err)
		}
	}

	refused("sudo group and a password, but SSH passwords are off and no key", "alice: SSH password login is off and the user has no usable key")
	h.mu.Lock()
	for _, c := range h.calls {
		if strings.Contains(c, "-U alice") || strings.Contains(c, "-u alice") {
			t.Fatalf("sudo ran for an admin who has no SSH way in: %s", c)
		}
	}
	h.mu.Unlock()
	if _, err := s.AddKey("alice", keyB); err != nil {
		t.Fatal(err)
	}
	allowed("the same admin with a key")

	write(s.paths.Group, "root:x:0:\nsudo:x:27:\n")
	write(s.paths.Shadow, "root:!:20000::::::\nalice:!:20000::::::\n")
	refused("key, no sudo group, no sudoers rule", "alice: no root shell through sudo")
	h.sudoRoot = map[string]bool{"alice": true}
	h.sudoNoPass = map[string]bool{"alice": true}
	allowed("cloud-init style: sudoers.d NOPASSWD, key, locked password")

	h.sudoNoPass["alice"] = false
	refused("sudo asks for a password the user does not have", "alice: sudo asks for a password and the user has none")
	write(s.paths.Shadow, "root:!:20000::::::\nalice:$y$j9T$abc:20000::::::\n")
	allowed("sudoers.d rule with a password")
	h.sudoRS = true
	allowed("sudo-rs asks for the password in its own words")
	h.sudoRS = false

	unchecked := func(step string, err error) {
		t.Helper()
		if !errors.Is(err, ErrUnchecked) || !strings.Contains(err.Error(), "alice: could not check sudo") {
			t.Fatalf("%s: %v, want %v naming alice", step, err, ErrUnchecked)
		}
		if st, _ := s.Status(ctx); st.Settings.PermitRootLogin != "prohibit-password" && st.Settings.PermitRootLogin != "no" {
			t.Fatalf("%s: root login changed to %s", step, st.Settings.PermitRootLogin)
		}
	}
	h.killedAfter = true
	_, err := s.Update(ctx, rootOff)
	unchecked("sudo killed after asking for a password is no answer", err)
	h.killedAfter = false
	h.runuserErr = errors.New(`exec: "runuser": executable file not found in $PATH`)
	_, err = s.Update(ctx, rootOff)
	unchecked("the password check could not run", err)
	h.runuserErr = nil
	s.sudoWait = 20 * time.Millisecond
	h.sudoHang = map[string]bool{"alice": true}
	_, err = s.Update(ctx, rootOff)
	unchecked("sudo hangs on a slow sudoers source", err)
	if !strings.Contains(err.Error(), "did not answer in time") {
		t.Fatalf("hang reason: %v", err)
	}
	h.sudoHang = nil
	allowed("sudo answers again")

	if _, err := s.Update(ctx, rootOff); err != nil {
		t.Fatal(err)
	}
	keys, err := s.Keys("alice")
	if err != nil || len(keys) != 1 {
		t.Fatalf("alice keys: %v %d", err, len(keys))
	}
	h.sudoHang = map[string]bool{"alice": true}
	if err := s.DeleteKey(ctx, "alice", keys[0].ID); err == nil {
		t.Fatal("root off, sudo hangs: the admin's last key was deleted")
	}
	unchecked("root off, sudo hangs: disconnect the admin", s.CheckDisconnect(ctx, "alice", nil))
	h.sudoHang = nil
	for _, e := range []error{errors.New("exec: WaitDelay expired before I/O complete"), killed()} {
		h.rootErr = e
		unchecked(fmt.Sprintf("a root check that ended with %v is not 'no rights'", e), s.CheckDisconnect(ctx, "alice", nil))
	}
	h.rootErr = nil
	if _, err := s.Update(ctx, keysOnly); err != nil {
		t.Fatal(err)
	}
	rootKeyList, err := s.Keys("root")
	if err != nil || len(rootKeyList) != 1 {
		t.Fatalf("root keys: %v %d", err, len(rootKeyList))
	}
	h.sudoHang = map[string]bool{"alice": true}
	unchecked("sudo hangs: delete root's last key", s.DeleteKey(ctx, "root", rootKeyList[0].ID))
	if err := s.CheckDisconnect(ctx, "bob", nil); err != nil {
		t.Fatalf("root login on: disconnecting another user is refused: %v", err)
	}
	h.sudoHang, s.sudoWait = nil, sudoWait
	if keys, _ := s.Keys("alice"); len(keys) != 1 {
		t.Fatalf("alice keys after refusals: %d", len(keys))
	}

	write(s.paths.Shadow, "root:!:20000::::::\nalice:!:20000::::::\n")
	h.sudoCached = map[string]bool{"alice": true}
	refused("password locked after a recent sudo: the cached login is no NOPASSWD", "alice: sudo asks for a password and the user has none")
	h.sudoCached = nil
	write(s.paths.Shadow, "root:!:20000::::::\nalice:$y$j9T$abc:20000::::::\n")

	h.sudoRoot["alice"] = false
	write(s.paths.Group, "root:x:0:\nsudo:x:27:alice\n")
	refused("sudo decides, not the group", "alice: no root shell through sudo")

	h.sudoRoot["alice"], h.sudoNoPass["alice"] = true, true
	names = []string{"alice", "gone"}
	allowed("a listed user missing from the host does not block another admin")
	names = []string{"gone"}
	refused("only a missing user is listed", "gone: not a login account on this host")
	names = nil
	refused("nobody listed", "Terminal → Users lists nobody")
}
