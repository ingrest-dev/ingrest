package sshd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func adminsLeft(t *testing.T, s *Service) int {
	t.Helper()
	c, err := s.config(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.adminLogins(t.Context(), c, "", "", "")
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
