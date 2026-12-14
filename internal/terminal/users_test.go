package terminal

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/sshd"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type fakeHost struct {
	t        *testing.T
	dir      string
	paths    sshd.Paths
	uid      int
	mu       sync.Mutex
	calls    []string
	fail     map[string]error
	partial  bool
	onRun    func(name string)
	root     string
	password bool
}

func (h *fakeHost) read(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

func (h *fakeHost) write(path, body string) {
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *fakeHost) edit(path string, fn func(lines []string) []string) {
	lines := strings.Split(strings.TrimRight(h.read(path), "\n"), "\n")
	h.write(path, strings.Join(fn(lines), "\n")+"\n")
}

func (h *fakeHost) addToGroup(group, user string) {
	h.edit(h.paths.Group, func(lines []string) []string {
		for i, l := range lines {
			f := strings.Split(l, ":")
			if f[0] != group {
				continue
			}
			members := slices.DeleteFunc(strings.Split(f[3], ","), func(m string) bool { return m == "" })
			if !slices.Contains(members, user) {
				members = append(members, user)
			}
			f[3] = strings.Join(members, ",")
			lines[i] = strings.Join(f, ":")
		}
		return lines
	})
}

func (h *fakeHost) dropFromGroup(group, user string) {
	h.edit(h.paths.Group, func(lines []string) []string {
		for i, l := range lines {
			f := strings.Split(l, ":")
			if f[0] == group {
				f[3] = strings.Join(slices.DeleteFunc(strings.Split(f[3], ","), func(m string) bool { return m == user }), ",")
				lines[i] = strings.Join(f, ":")
			}
		}
		return lines
	})
}

func (h *fakeHost) setShell(user, shell string) {
	h.edit(h.paths.Passwd, func(lines []string) []string {
		for i, l := range lines {
			if f := strings.Split(l, ":"); f[0] == user {
				f[6] = shell
				lines[i] = strings.Join(f, ":")
			}
		}
		return lines
	})
}

func (h *fakeHost) removeUser(user string) {
	for _, p := range []string{h.paths.Passwd, h.paths.Shadow} {
		h.edit(p, func(lines []string) []string {
			return slices.DeleteFunc(lines, func(l string) bool { return strings.HasPrefix(l, user+":") })
		})
	}
}

func (h *fakeHost) addUser(name string, uid int, home, shell string) {
	h.edit(h.paths.Passwd, func(lines []string) []string {
		return append(lines, fmt.Sprintf("%s:x:%d:%d::%s:%s", name, uid, os.Getgid(), home, shell))
	})
	h.edit(h.paths.Shadow, func(lines []string) []string { return append(lines, name+":!:20000::::::") })
}

func (h *fakeHost) sshd(_ context.Context, name string, args ...string) ([]byte, error) {
	if filepath.Base(name) == "sshd" && len(args) == 1 && args[0] == "-T" {
		yes := map[bool]string{true: "yes", false: "no"}
		return fmt.Appendf(nil, "port 22\npasswordauthentication %s\npermitrootlogin %s\n", yes[h.password], h.root), nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case filepath.Base(name) == "sudo" && len(args) == 7 && args[1] == "-l":
		root := slices.ContainsFunc(strings.Split(h.read(h.paths.Group), "\n"), func(l string) bool {
			f := strings.Split(l, ":")
			return len(f) == 4 && f[0] == "sudo" && slices.Contains(strings.Split(f[3], ","), args[3])
		})
		if !root {
			return nil, sudoExit()
		}
	case name == "env" && len(args) > 3 && filepath.Base(args[1]) == "runuser":
		return []byte("sudo: a password is required\n"), sudoExit()
	case name == "env":
		return nil, nil
	}
	return nil, nil
}

func (h *fakeHost) run(_ context.Context, stdin, name string, args ...string) error {
	h.mu.Lock()
	h.calls = append(h.calls, name+" "+strings.Join(args, " "))
	h.mu.Unlock()
	if h.onRun != nil {
		h.onRun(name)
	}
	if err := h.fail[name]; err != nil {
		if name == "useradd" && h.partial {
			h.addUser(args[len(args)-1], h.uid, "/nonexistent", "/bin/bash")
		}
		return err
	}
	switch name {
	case "useradd":
		user := args[len(args)-1]
		flag := func(f string) string {
			if i := slices.Index(args, f); i >= 0 {
				return args[i+1]
			}
			return ""
		}
		home := flag("--home-dir")
		if err := os.MkdirAll(home, 0o755); err != nil {
			return err
		}
		h.addUser(user, h.uid, home, flag("--shell"))
		if g := flag("--groups"); g != "" {
			h.addToGroup(g, user)
		}
	case "chpasswd":
		user, _, _ := strings.Cut(strings.TrimSpace(stdin), ":")
		h.edit(h.paths.Shadow, func(lines []string) []string {
			for i, l := range lines {
				if strings.HasPrefix(l, user+":") {
					lines[i] = user + ":$y$j9T$hash:20000::::::"
				}
			}
			return lines
		})
	case "usermod":
		h.addToGroup(args[len(args)-2], args[len(args)-1])
	case "userdel":
		h.removeUser(args[len(args)-1])
	case "gpasswd":
		h.dropFromGroup(args[len(args)-1], args[len(args)-2])
	}
	return nil
}

type harness struct {
	*fakeHost
	u     *Users
	ssh   *sshd.Service
	board *drift.Board
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	uid := os.Getuid()
	if uid < 1000 {
		uid = 1500
	}
	paths := sshd.Paths{
		Config: filepath.Join(dir, "sshd_config"), DropIn: filepath.Join(dir, "sshd_config.d", "00-ingrest.conf"),
		Passwd: filepath.Join(dir, "passwd"), Group: filepath.Join(dir, "group"), Shadow: filepath.Join(dir, "shadow"),
		Shells: filepath.Join(dir, "shells"),
	}
	h := &fakeHost{t: t, dir: dir, paths: paths, uid: uid, root: "prohibit-password", password: true, fail: map[string]error{}}
	h.write(paths.Passwd, fmt.Sprintf("root:x:0:0::%s:/bin/bash\ndaemon:x:1:1::/usr/sbin:/usr/sbin/nologin\n", dir))
	h.write(paths.Group, "root:x:0:\nsudo:x:27:\nusers:x:100:\n")
	h.write(paths.Shadow, "root:!:20000::::::\n")
	h.write(paths.Config, "Include /etc/ssh/sshd_config.d/*.conf\n")
	h.write(paths.Shells, "# /etc/shells\n/bin/bash\n/bin/sh\n")
	st := storetest.OpenAt(t, filepath.Join(dir, "db"))
	s := sshd.NewService(paths, h.sshd)
	s.SetSudo(func() bool { return true })
	board := drift.New()
	s.SetWatch(st, board)
	if err := s.CheckAccounts(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	u := NewUsers(st, s, board, nil)
	u.run = h.run
	u.shells = func() HostShells {
		return HostShells{
			Shells: []string{"/bin/bash", "/bin/sh", "/usr/bin/zsh"}, Default: "/bin/bash",
			Login: []string{"/bin/bash", "/bin/sh", "/usr/bin/zsh"}, LoginDefault: "/bin/bash",
		}
	}
	s.SetAdmins(u.Admins)
	return &harness{fakeHost: h, u: u, ssh: s, board: board}
}

func (h *harness) home(name string) string { return filepath.Join(h.dir, "home", name) }

func (h *harness) check(step string) []TermUser {
	h.t.Helper()
	ctx := h.t.Context()
	list, err := h.u.List(ctx)
	if err != nil {
		h.t.Fatalf("%s: %v", step, err)
	}
	cands, err := h.u.Candidates(ctx)
	if err != nil {
		h.t.Fatalf("%s: %v", step, err)
	}
	for _, c := range cands {
		if slices.ContainsFunc(list, func(u TermUser) bool { return u.Name == c.Name }) {
			h.t.Fatalf("%s: %s is both listed and a candidate", step, c.Name)
		}
	}
	for _, u := range list {
		if u.Name == "root" {
			h.t.Fatalf("%s: root listed", step)
		}
		if _, err := os.Stat(filepath.Join(h.dir, "private")); err == nil {
			h.t.Fatalf("%s: a private key was written to disk", step)
		}
	}
	if err := h.ssh.CheckAccounts(ctx, false); err != nil {
		h.t.Fatalf("%s: %v", step, err)
	}
	for _, it := range h.board.List() {
		if strings.HasPrefix(it.Key, "accounts.") && slices.ContainsFunc(list, func(u TermUser) bool { return u.Created && u.Name == it.Args[0] }) {
			h.t.Fatalf("%s: a user created by the panel reported as host drift: %s %v", step, it.Code, it.Args)
		}
	}
	if h.root == "no" {
		if names, _ := h.u.Admins(ctx); len(names) == 0 {
			h.t.Fatalf("%s: root login off without listed users", step)
		}
	}
	return list
}

func fieldOf(err error) string {
	var sfe *fielderr.Error
	if errors.As(err, &sfe) {
		return sfe.Field
	}
	return ""
}

func pubKey(t *testing.T) string {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	sp, _ := ssh.NewPublicKey(pub)
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))) + " laptop"
}

func TestUsersSequence(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	pw := "correct-horse-battery"

	if list := h.check("empty"); len(list) != 0 {
		t.Fatalf("list starts empty: %+v", list)
	}

	ann, _, err := h.u.Create(ctx, TermUserCreate{Name: "ann", Login: "password", Password: pw, Home: h.home("ann"), Sudo: true}, "host")
	if err != nil {
		t.Fatal(err)
	}
	if !ann.Sudo || !ann.Password || ann.State != StateOK || !ann.Created || ann.Shell != "/bin/bash" {
		t.Fatalf("ann %+v", ann)
	}
	h.check("ann created")

	bob, private, err := h.u.Create(ctx, TermUserCreate{Name: "bob", Login: "key", Home: h.home("bob")}, "host")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(private, "OPENSSH PRIVATE KEY") || bob.Keys != 1 || bob.Sudo || bob.Password {
		t.Fatalf("bob %+v %q", bob, private)
	}
	signer, err := ssh.ParsePrivateKey([]byte(private))
	if err != nil {
		t.Fatal(err)
	}
	keys, _ := h.ssh.Keys("bob")
	if keys[0].Fingerprint != ssh.FingerprintSHA256(signer.PublicKey()) || keys[0].Comment != "bob@host" {
		t.Fatalf("authorized key does not match the returned private key: %+v", keys)
	}
	h.check("bob created")

	h.addUser("carol", h.uid, h.home("carol"), "/bin/sh")
	cands, _ := h.u.Candidates(ctx)
	if len(cands) != 1 || cands[0].Name != "carol" {
		t.Fatalf("candidates %+v", cands)
	}
	carol, err := h.u.Connect(ctx, TermUserConnect{Name: "carol", Sudo: true})
	if err != nil || !carol.Sudo || carol.Created {
		t.Fatalf("carol %+v %v", carol, err)
	}
	if _, err := h.u.Connect(ctx, TermUserConnect{Name: "carol"}); !errors.Is(err, ErrUserListed) {
		t.Fatalf("second connect: %v", err)
	}
	h.check("carol connected")

	if _, err := h.u.Disconnect(ctx, carol.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ssh.Lookup("carol"); err != nil {
		t.Fatal("disconnect removed the host user")
	}
	if !strings.Contains(h.read(h.paths.Group), "carol") {
		t.Fatal("disconnect changed groups")
	}
	h.check("carol disconnected")
	for _, c := range h.calls {
		if strings.HasPrefix(c, "userdel") {
			t.Fatalf("a user was deleted: %v", h.calls)
		}
	}

	h.root = "no"
	if err := h.ssh.CheckDisconnect(ctx, "ann", nil); !errors.Is(err, sshd.ErrLastAdmin) {
		t.Fatalf("ann is the only admin: %v", err)
	}
	if _, err := h.u.Disconnect(ctx, ann.ID); !errors.Is(err, sshd.ErrLastAdmin) {
		t.Fatalf("last admin disconnected: %v", err)
	}
	h.check("last admin kept")
	if _, err := h.u.Disconnect(ctx, bob.ID); err != nil {
		t.Fatalf("bob is not an admin: %v", err)
	}
	h.check("bob disconnected")

	if _, err := h.u.Account(ctx, ann.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.u.Account(ctx, "01900000-0000-7000-8000-000000000000"); !errors.Is(err, ErrUserNotFound) {
		t.Fatal(err)
	}
}

func TestCreateValidation(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	pw := "correct-horse-battery"
	h.addUser("taken", h.uid, h.home("taken"), "/bin/bash")
	if err := os.MkdirAll(h.home("exists"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		in    TermUserCreate
		field string
	}{
		{TermUserCreate{Name: "Bad Name", Login: "password", Password: pw}, "name"},
		{TermUserCreate{Name: "root", Login: "password", Password: pw}, "name"},
		{TermUserCreate{Name: "taken", Login: "password", Password: pw}, "name"},
		{TermUserCreate{Name: "dan", Login: "password", Password: pw, Shell: "/usr/bin/fish"}, "shell"},
		{TermUserCreate{Name: "dan", Login: "password", Password: pw, Shell: "/usr/bin/zsh", Home: h.home("dan")}, "shell"},
		{TermUserCreate{Name: "dan", Login: "password", Password: pw, Home: "relative"}, "home"},
		{TermUserCreate{Name: "dan", Login: "password", Password: pw, Home: "/home/../etc"}, "home"},
		{TermUserCreate{Name: "dan", Login: "password", Password: pw, Home: h.home("exists")}, "home"},
		{TermUserCreate{Name: "dan", Login: "password", Password: "short"}, "password"},
		{TermUserCreate{Name: "dan", Login: "password", Password: "line one\nline two!"}, "password"},
		{TermUserCreate{Name: "dan", Login: "password"}, "password"},
		{TermUserCreate{Name: "dan", Login: "key", Sudo: true, Home: h.home("dan")}, "password"},
		{TermUserCreate{Name: "dan", Login: "key", Key: "not a key", Home: h.home("dan")}, "key"},
		{TermUserCreate{Name: "dan", Login: "password", Password: pw, Key: pubKey(t), Home: h.home("dan")}, "key"},
		{TermUserCreate{Name: "dan", Login: "magic", Home: h.home("dan")}, "login"},
	} {
		if _, _, err := h.u.Create(ctx, c.in, "host"); fieldOf(err) != c.field {
			t.Errorf("%+v: want %s, got %v", c.in, c.field, err)
		}
	}
	if len(h.calls) != 0 {
		t.Fatalf("validation ran commands: %v", h.calls)
	}

	h.write(h.paths.Group, "users:x:100:\n")
	if _, _, err := h.u.Create(ctx, TermUserCreate{Name: "dan", Login: "password", Password: pw, Home: h.home("dan"), Sudo: true}, "host"); !errors.Is(err, sshd.ErrNoSudo) {
		t.Fatalf("no sudo group: %v", err)
	}
	if len(h.calls) != 0 {
		t.Fatalf("useradd ran without a sudo group: %v", h.calls)
	}

	u, _, err := h.u.Create(ctx, TermUserCreate{Name: "dan", Login: "key", Key: pubKey(t), Password: pw, Home: h.home("dan")}, "host")
	if err != nil || u.Keys != 1 || !u.Password {
		t.Fatalf("pasted key with a password: %+v %v", u, err)
	}
}

func TestCreateRollsBack(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	h.fail["chpasswd"] = errors.New("chpasswd: exit status 1: BAD PASSWORD: The password fails the dictionary check")
	if _, _, err := h.u.Create(ctx, TermUserCreate{Name: "eve", Login: "password", Password: "correct-horse-battery", Home: h.home("eve"), Sudo: true}, "host"); fieldOf(err) != "password" {
		t.Fatalf("a PAM rejection must land on the password field: %v", err)
	} else if !strings.HasSuffix(err.Error(), "The password fails the dictionary check") {
		t.Fatalf("the host reason is lost: %v", err)
	} else if strings.Contains(err.Error(), "correct-horse") {
		t.Fatalf("password leaked into the error: %v", err)
	}
	if _, err := h.ssh.Lookup("eve"); !errors.Is(err, sshd.ErrNotFound) {
		t.Fatal("half-created user kept")
	}
	if list := h.check("rolled back"); len(list) != 0 {
		t.Fatalf("listed after rollback: %+v", list)
	}

	h.fail = map[string]error{"useradd": errors.New("useradd: group sudo does not exist")}
	h.calls = nil
	if _, _, err := h.u.Create(ctx, TermUserCreate{Name: "eve", Login: "password", Password: "correct-horse-battery", Home: h.home("eve2")}, "host"); err == nil {
		t.Fatal("useradd failure ignored")
	}
	if slices.ContainsFunc(h.calls, func(c string) bool { return strings.HasPrefix(c, "userdel") }) {
		t.Fatalf("rolled back a user it did not create: %v", h.calls)
	}
	h.partial = true
	h.calls = nil
	h.fail["useradd"] = exec.CommandContext(t.Context(), "sh", "-c", "exit 1").Run()
	if _, _, err := h.u.Create(ctx, TermUserCreate{Name: "eve", Login: "password", Password: "correct-horse-battery", Home: h.home("eve4")}, "host"); err == nil {
		t.Fatal("useradd failure ignored")
	}
	if _, err := h.ssh.Lookup("eve"); err != nil {
		t.Fatalf("useradd exit 1 does not mean it wrote passwd; a user created elsewhere was removed: %v", h.calls)
	}
	h.removeUser("eve")
	h.calls = nil
	h.fail["useradd"] = exec.CommandContext(t.Context(), "sh", "-c", "exit 12").Run()
	if _, _, err := h.u.Create(ctx, TermUserCreate{Name: "eve", Login: "password", Password: "correct-horse-battery", Home: h.home("eve3")}, "host"); err == nil {
		t.Fatal("partial useradd ignored")
	}
	if _, err := h.ssh.Lookup("eve"); !errors.Is(err, sshd.ErrNotFound) {
		t.Fatalf("a user left behind by a failed useradd was kept: %v", h.calls)
	}
	if list := h.check("partial useradd"); len(list) != 0 {
		t.Fatalf("listed after a failed useradd: %+v", list)
	}

	h.partial = false
	h.fail = map[string]error{"chpasswd": errors.New("chpasswd: exit status 1"), "userdel": errors.New("userdel: exit status 10")}
	if _, _, err := h.u.Create(ctx, TermUserCreate{Name: "eve", Login: "password", Password: "correct-horse-battery", Home: h.home("eve5")}, "host"); err == nil || !strings.Contains(err.Error(), "roll back the new user") {
		t.Fatalf("failed rollback not reported: %v", err)
	}
	h.fail = map[string]error{}
	if err := h.ssh.CheckAccounts(ctx, false); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(h.board.List(), func(it drift.Item) bool { return it.Key == "accounts.user.eve" }) {
		t.Fatalf("a user left by a failed rollback stays in the baseline: %+v", h.board.List())
	}
}

func TestConnectRollsBackSudo(t *testing.T) {
	h := newHarness(t)
	h.addUser("ann", h.uid, h.home("ann"), "/bin/bash")
	ctx, cancel := context.WithCancel(t.Context())
	h.onRun = func(name string) {
		if name == "usermod" {
			cancel()
		}
	}
	if _, err := h.u.Connect(ctx, TermUserConnect{Name: "ann", Sudo: true}); err == nil {
		t.Fatal("connect survived a failed insert")
	}
	h.onRun = nil
	if a, err := h.ssh.Lookup("ann"); err != nil || a.Sudo {
		t.Fatalf("sudo kept after a failed connect: %+v %v %v", a, err, h.calls)
	}
	if list := h.check("failed connect"); len(list) != 0 {
		t.Fatalf("listed after a failed connect: %+v", list)
	}
	if _, err := h.u.Connect(t.Context(), TermUserConnect{Name: "ann", Sudo: true}); err != nil {
		t.Fatal(err)
	}
	if list := h.check("connect again"); len(list) != 1 || !list[0].Sudo {
		t.Fatalf("connect after rollback: %+v", list)
	}
}

func TestCreateKeepsTakenName(t *testing.T) {
	h := newHarness(t)
	h.fail["useradd"] = exec.CommandContext(t.Context(), "sh", "-c", "exit 9").Run()
	h.partial = true
	if _, _, err := h.u.Create(t.Context(), TermUserCreate{Name: "eve", Login: "password", Password: "correct-horse-battery", Home: h.home("eve")}, "host"); err == nil {
		t.Fatal("useradd failure ignored")
	}
	if _, err := h.ssh.Lookup("eve"); err != nil {
		t.Fatalf("removed a user created elsewhere under the same name: %v %v", err, h.calls)
	}
	if list := h.check("name taken"); len(list) != 0 {
		t.Fatalf("listed after a failed create: %+v", list)
	}
}

func driftCodes(b *drift.Board, name string) string {
	var out []string
	for _, it := range b.List() {
		if it.Key == driftPrefix+name || strings.HasPrefix(it.Key, driftPrefix+name+driftSep) {
			out = append(out, it.Code)
		}
	}
	slices.Sort(out)
	return strings.Join(out, ",")
}

func TestUsersDrift(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	pw := "correct-horse-battery"
	ann, _, err := h.u.Create(ctx, TermUserCreate{Name: "ann", Login: "password", Password: pw, Home: h.home("ann"), Sudo: true}, "host")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.u.Create(ctx, TermUserCreate{Name: "anna", Login: "password", Password: pw, Home: h.home("anna")}, "host"); err != nil {
		t.Fatal(err)
	}
	step := func(name, want string) {
		t.Helper()
		if err := h.u.Check(ctx, false); err != nil {
			t.Fatal(err)
		}
		if got := driftCodes(h.board, "ann"); got != want {
			t.Fatalf("%s: drift %q, want %q", name, got, want)
		}
		if got := driftCodes(h.board, "anna"); got != "" {
			t.Fatalf("%s: drift leaked to anna: %q", name, got)
		}
		h.check(name)
	}
	step("clean", "")
	step("unchanged stamp", "")

	h.setShell("ann", "/bin/sh")
	step("shell changed", "terminal_user_shell")
	if list, _ := h.u.List(ctx); list[0].Shell != "/bin/sh" || list[0].State != StateOK {
		t.Fatalf("shell change not adopted: %+v", list[0])
	}

	h.dropFromGroup("sudo", "ann")
	step("left sudo", "terminal_user_shell,terminal_user_sudo")
	h.addToGroup("sudo", "ann")
	step("back in sudo", "terminal_user_shell,terminal_user_sudo_added")

	h.board = drift.New()
	h.u.drift = h.board
	h.setShell("ann", "/bin/bash")
	h.dropFromGroup("sudo", "ann")
	step("shell and sudo in one pass", "terminal_user_shell,terminal_user_sudo")
	h.addToGroup("sudo", "ann")

	h.board = drift.New()
	h.u.drift = h.board
	h.setShell("ann", "/usr/sbin/nologin")
	step("nologin", "terminal_user_shell,terminal_user_sudo_added")
	if list, _ := h.u.List(ctx); list[0].State != StateNoLogin {
		t.Fatalf("state %+v", list[0])
	}
	if _, err := h.u.Account(ctx, ann.ID); !errors.Is(err, ErrUserGone) {
		t.Fatalf("shell opened for a nologin user: %v", err)
	}
	h.setShell("ann", "/bin/bash")

	h.board = drift.New()
	h.u.drift = h.board
	h.removeUser("ann")
	step("removed", "terminal_user_missing")
	if list, _ := h.u.List(ctx); list[0].State != StateMissing {
		t.Fatalf("state %+v", list[0])
	}

	h.addUser("ann", 4242, h.home("ann"), "/bin/bash")
	step("recreated", "terminal_user_replaced")

	h.removeUser("ann")
	h.addUser("ann", h.uid, h.home("ann"), "/bin/bash")
	step("restored with another shell", "terminal_user_shell")

	h.removeUser("ann")
	h.setShell("anna", "/bin/sh")
	if err := h.u.Check(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got := driftCodes(h.board, "anna"); got != "terminal_user_shell" {
		t.Fatalf("anna: %q", got)
	}
	if _, err := h.u.Disconnect(ctx, ann.ID); err != nil {
		t.Fatal(err)
	}
	if got := driftCodes(h.board, "ann"); got != "" {
		t.Fatalf("drift kept after disconnect: %s", got)
	}
	if got := driftCodes(h.board, "anna"); got != "terminal_user_shell" {
		t.Fatalf("disconnecting ann cleared anna: %q", got)
	}
}

func TestUsersDriftDottedNames(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	h.addUser("ann", h.uid, h.home("ann"), "/bin/bash")
	h.addUser("ann.b", h.uid+1, h.home("ann.b"), "/bin/bash")
	ann, err := h.u.Connect(ctx, TermUserConnect{Name: "ann"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.u.Connect(ctx, TermUserConnect{Name: "ann.b"}); err != nil {
		t.Fatal(err)
	}
	h.setShell("ann.b", "/bin/sh")
	if err := h.u.Check(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got := driftCodes(h.board, "ann.b"); got != "terminal_user_shell" {
		t.Fatalf("drift of a dotted name: %q", got)
	}
	if _, err := h.u.Disconnect(ctx, ann.ID); err != nil {
		t.Fatal(err)
	}
	if got := driftCodes(h.board, "ann.b"); got != "terminal_user_shell" {
		t.Fatalf("disconnecting ann cleared ann.b: %q", got)
	}
	if err := h.u.Check(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got := driftCodes(h.board, "ann.b"); got != "terminal_user_shell" {
		t.Fatalf("check after disconnect cleared ann.b: %q", got)
	}
}

func TestLoginShells(t *testing.T) {
	dir := t.TempDir()
	bash := filepath.Join(dir, "bash")
	alias := filepath.Join(dir, "bash-link")
	zsh := filepath.Join(dir, "zsh")
	for _, f := range []string{bash, zsh} {
		if err := os.WriteFile(f, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(bash, alias); err != nil {
		t.Fatal(err)
	}
	got := loginShells([]string{alias, bash, zsh}, zsh)
	if strings.Join(got, " ") != zsh+" "+alias {
		t.Fatalf("the preferred shell goes first and symlinks collapse: %v", got)
	}
	if got := loginShells(nil, "/bin/bash"); len(got) != 0 {
		t.Fatalf("a shell missing from /etc/shells is never offered: %v", got)
	}
	rbash := filepath.Join(dir, "rbash")
	gitShell := filepath.Join(dir, "git-shell")
	if err := os.Symlink(bash, rbash); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gitShell, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	got = loginShells([]string{"# /etc/shells", rbash, gitShell, zsh, alias}, bash)
	if strings.Join(got, " ") != alias+" "+zsh {
		t.Fatalf("no-login shells are skipped and an alias of the preferred shell goes first: %v", got)
	}
}

func TestSwitchArgs(t *testing.T) {
	orig := lookPath
	t.Cleanup(func() { lookPath = orig })
	lookPath = func(p string) (string, error) {
		if p == "/usr/sbin/runuser" {
			return p, nil
		}
		return "", errors.New("missing")
	}
	if path, args := switchArgs("ann"); path != "/usr/sbin/runuser" || !slices.Contains(args, "--whitelist-environment=COLORTERM,LANG") || args[len(args)-1] != "ann" {
		t.Fatal(path, args)
	}
	lookPath = func(p string) (string, error) {
		if p == "su" {
			return "/bin/su", nil
		}
		return "", errors.New("missing")
	}
	if path, args := switchArgs("ann"); path != "/bin/su" || strings.Join(args, " ") != "-l -- ann" {
		t.Fatalf("su must not get util-linux options: %s %v", path, args)
	}
}

func TestHostAs(t *testing.T) {
	a := sshd.Account{User: sshd.User{Name: "ann", UID: 1001, Home: "/nonexistent", Shell: "/bin/zsh"}}
	spec := HostAs("box", a, "/srv")
	if spec.User != "ann" || spec.Shell != "/bin/zsh" || spec.Kind != "host" || spec.Target != "box" {
		t.Fatalf("%+v", spec)
	}
	if _, args := userCommand("ann", ""); slices.Contains(args, "-c") {
		t.Fatalf("no start dir means a plain login: %v", args)
	}
	for _, bad := range []string{"relative", "/srv/../etc", "/srv/../"} {
		if _, args := userCommand("ann", bad); slices.Contains(args, "-c") {
			t.Fatalf("%q must be ignored: %v", bad, args)
		}
	}
	if _, args := userCommand("ann", "/srv"); args[len(args)-2] != "-c" || args[len(args)-3] != "ann" {
		t.Fatalf("the command goes after the user name: %v", args)
	}
	for _, dir := range []string{"/srv/", "/srv//"} {
		if _, args := userCommand("ann", dir); args[len(args)-1] != startScript("/srv") {
			t.Fatalf("%q opens /srv like the root shell does: %v", dir, args)
		}
	}
}

func TestStartScript(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "it's $(touch pwned) dir")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(t.TempDir(), "shell")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\npwd\necho \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(d string) string {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", startScript(d))
		cmd.Env = []string{"SHELL=" + fake, "PATH=/usr/bin:/bin"}
		cmd.Dir = t.TempDir()
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if got := run(dir); got != dir+"\n-i\n" {
		t.Fatalf("got %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
		t.Fatal("the start dir was evaluated by the shell")
	}
	if got := run("/nonexistent/dir"); !strings.HasSuffix(got, "\n-i\n") {
		t.Fatalf("an unreachable dir still opens the shell: %q", got)
	}
}

func TestRootShellSetting(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	for i, want := range []bool{false, true, false} {
		if i > 0 {
			if err := h.u.SetRootShell(ctx, want); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := h.u.RootShell(ctx); err != nil || got != want {
			t.Fatalf("step %d: %v %v", i, got, err)
		}
	}
}

func TestCreateAcceptsShellAlias(t *testing.T) {
	h := newHarness(t)
	bash := filepath.Join(h.dir, "bash")
	alias := filepath.Join(h.dir, "bash-link")
	if err := os.WriteFile(bash, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bash, alias); err != nil {
		t.Fatal(err)
	}
	h.write(h.paths.Shells, bash+"\n"+alias+"\n")
	h.u.shells = func() HostShells { return HostShells{Login: []string{bash}, LoginDefault: bash} }
	u, _, err := h.u.Create(t.Context(), TermUserCreate{Name: "eve", Login: "password", Password: "correct-horse-battery", Shell: alias, Home: h.home("eve")}, "host")
	if err != nil {
		t.Fatalf("a listed alias of an offered shell was refused: %v", err)
	}
	if list := h.check("alias shell"); len(list) != 1 || list[0].ID != u.ID {
		t.Fatalf("listed after create: %+v", list)
	}
}

func TestHostReason(t *testing.T) {
	for in, want := range map[string]string{
		"chpasswd: exit status 1: BAD PASSWORD: The password fails the dictionary check\nchpasswd: (user eve) pam_chauthtok() failed, error:\nAuthentication token manipulation error\nchpasswd: (line 1, user eve) password not changed": "The password fails the dictionary check",
		"chpasswd: exit status 1: chpasswd: cannot lock /etc/shadow; try again later.": "cannot lock /etc/shadow; try again later.",
		"chpasswd: exit status 1: ": "exit status 1",
	} {
		if got := hostReason(in); got != want {
			t.Fatalf("%q: got %q, want %q", in, got, want)
		}
	}
}

func sudoExit() error {
	return exec.CommandContext(context.Background(), "sh", "-c", "exit 1").Run()
}
