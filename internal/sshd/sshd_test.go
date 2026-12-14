package sshd

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/netifs"
	"github.com/ingrest-dev/ingrest/internal/netifs/netifstest"
	"golang.org/x/crypto/ssh"
)

var (
	keyA = newKey("alice@laptop")
	keyB = newKey("bob")
)

func newKey(comment string) string {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		panic(err)
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))) + " " + comment
}

type fakeHost struct {
	dropIn    string
	config    string
	mu        sync.Mutex
	calls     []string
	testErr   error
	reloadErr error
	reloaded  int
	socket    bool
	extra     string
	configErr error

	brokenListen bool
	privsep      string
	restarts     int

	debian      bool
	fromSocket  bool
	dead        bool
	restartErr  error
	svcDisabled bool
	group       string
	sudoRoot    map[string]bool
	sudoNoPass  map[string]bool
	runuserErr  error
	sudoRS      bool
	sudoHang    map[string]bool
	rootErr     error
	sudoCached  map[string]bool
	killedAfter bool
}

func exitOne() error {
	return exec.CommandContext(context.Background(), "sh", "-c", "exit 1").Run()
}

func killed() error {
	return exec.CommandContext(context.Background(), "sh", "-c", "kill -KILL $$").Run()
}

func (h *fakeHost) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := filepath.Base(name) + " " + strings.Join(args, " ")
	h.mu.Lock()
	h.calls = append(h.calls, cmd)
	h.mu.Unlock()
	if rest, ok := strings.CutPrefix(cmd, "sudo -n -l -U "); ok {
		name, _, _ := strings.Cut(rest, " ")
		h.mu.Lock()
		defer h.mu.Unlock()
		root, set := h.sudoRoot[name]
		if !set {
			data, _ := os.ReadFile(h.group)
			root = slices.ContainsFunc(strings.Split(string(data), "\n"), func(l string) bool {
				f := strings.Split(l, ":")
				return len(f) == 4 && f[0] == "sudo" && slices.Contains(strings.Split(f[3], ","), name)
			})
		}
		if h.rootErr != nil {
			return nil, h.rootErr
		}
		if !root {
			return nil, exitOne()
		}
		return []byte("/bin/sh\n"), nil
	}
	if _, rest, ok := strings.Cut(cmd, "runuser -u "); ok {
		name, _, _ := strings.Cut(rest, " ")
		h.mu.Lock()
		hang := h.sudoHang[name]
		h.mu.Unlock()
		if hang {
			<-ctx.Done()
			return nil, errors.New("signal: killed")
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		switch {
		case h.runuserErr != nil:
			return nil, h.runuserErr
		case h.sudoCached[name] && !strings.Contains(cmd, " sudo -k "):
			return nil, nil
		case h.killedAfter:
			return []byte("sudo: a password is required\n"), killed()
		case !h.sudoNoPass[name] && h.sudoRS:
			return []byte("sudo: interactive authentication is required\n"), exitOne()
		case !h.sudoNoPass[name]:
			return []byte("sudo: a password is required\n"), exitOne()
		}
		return nil, nil
	}
	switch cmd {
	case "sshd -T":
		if h.configErr != nil {
			return nil, h.configErr
		}
		st, ports, addrs := h.parse()
		yes := map[bool]string{true: "yes", false: "no"}
		var out []byte
		for _, p := range ports {
			out = fmt.Appendf(out, "port %d\n", p)
		}
		out = fmt.Appendf(out, "addressfamily %s\n", sshdFamilies[st.AddressFamily])
		for _, a := range addrs {
			for _, p := range ports {
				out = fmt.Appendf(out, "listenaddress %s\n", netip.AddrPortFrom(netip.MustParseAddr(a), uint16(p)))
			}
		}
		return fmt.Appendf(out, "passwordauthentication %s\npermitrootlogin %s\n%s", yes[st.PasswordAuth], st.PermitRootLogin, h.extra), nil
	case "sshd -t":
		if h.privsep != "" {
			if _, err := os.Stat(h.privsep); err != nil {
				return nil, errors.New("sshd -t: exit status 255: Missing privilege separation directory: " + h.privsep)
			}
		}
		return nil, h.testErr
	case "systemctl show ssh.socket --property=BindIPv6Only --value":
		return []byte("default\n"), nil
	case "systemctl is-active --quiet ssh.socket":
		if !h.socket {
			return nil, errors.New("inactive")
		}
	case "systemctl is-active --quiet sshd.service":
		return nil, errors.New("inactive")
	case "systemctl reset-failed ssh.socket ssh.service":
		h.mu.Lock()
		h.restarts = 0
		h.mu.Unlock()
	case "systemctl is-enabled --quiet ssh.service":
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.svcDisabled {
			return nil, errors.New("disabled")
		}
	case "systemctl enable ssh.service", "systemctl disable ssh.service":
		h.mu.Lock()
		h.svcDisabled = cmd == "systemctl disable ssh.service"
		h.mu.Unlock()
	case "systemctl disable --now ssh.socket":
		h.mu.Lock()
		h.socket = false
		h.mu.Unlock()
	case "systemctl enable --now ssh.socket":
		h.mu.Lock()
		h.socket, h.dead, h.fromSocket = true, false, true
		h.mu.Unlock()
	case "systemctl restart ssh.service":
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.restartErr != nil {
			h.dead = true
			return nil, h.restartErr
		}
		h.dead, h.fromSocket = false, h.socket
		h.reloaded++
	case "systemctl reload ssh.service", "systemctl restart ssh.socket":
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.debian && cmd == "systemctl restart ssh.socket" && !h.dead {
			h.socket = false
			return nil, errors.New("Job failed: Socket service ssh.service already active, refusing")
		}
		if h.debian && cmd == "systemctl reload ssh.service" && h.fromSocket && !h.socket {
			h.dead = true
			return nil, errors.New("Job for ssh.service failed: Cannot bind any address")
		}
		if cmd == "systemctl restart ssh.socket" {
			h.restarts++
			if h.restarts > 5 {
				return nil, errors.New("Job for ssh.socket failed: start-limit-hit")
			}
		}
		if h.reloadErr == nil {
			h.reloaded++
		}
		return nil, h.reloadErr
	}
	return nil, nil
}

func (h *fakeHost) parse() (Settings, []int, []string) {
	st := Settings{PasswordAuth: true, PermitRootLogin: "without-password", AddressFamily: FamilyAny}
	var ports []int
	var addrs []string
	if data, err := os.ReadFile(h.dropIn); err == nil {
		for _, l := range strings.Split(string(data), "\n") {
			k, v, _ := strings.Cut(l, " ")
			switch k {
			case "Port":
				var p int
				_, _ = fmt.Sscanf(v, "%d", &p)
				ports = append(ports, p)
			case "AddressFamily":
				st.AddressFamily, _ = familyOf(v)
			case "ListenAddress":
				addrs = append(addrs, v)
			case "PasswordAuthentication":
				st.PasswordAuth = v == "yes"
			case "PermitRootLogin":
				st.PermitRootLogin = v
			}
		}
	}
	if data, err := os.ReadFile(h.config); err == nil {
		for _, l := range strings.Split(string(data), "\n") {
			if v, ok := strings.CutPrefix(l, "ListenAddress "); ok && !slices.Contains(addrs, v) {
				addrs = append(addrs, v)
			}
		}
	}
	if len(ports) == 0 {
		ports = []int{22}
	}
	if len(addrs) == 0 {
		addrs = wildcards(st.AddressFamily)
	}
	return st, ports, addrs
}

func (h *fakeHost) sockets() ([]Listener, error) {
	_, ports, addrs := h.parse()
	h.mu.Lock()
	broken, dead, socketOnly := h.brokenListen, h.dead, h.debian && h.socket
	h.mu.Unlock()
	if dead {
		return nil, nil
	}
	if socketOnly {
		return []Listener{{Addr: netip.IPv6Unspecified(), Port: 22, IPv4: true, IPv6: true}}, nil
	}
	var out []Listener
	for _, p := range ports {
		if h.socket && slices.Equal(addrs, wildcards(FamilyAny)) {
			out = append(out, Listener{Addr: netip.IPv6Unspecified(), Port: p, IPv4: true, IPv6: true})
			continue
		}
		var bound []netip.Addr
		for _, raw := range slices.Backward(addrs) {
			a := netip.MustParseAddr(raw)
			if broken && !a.IsUnspecified() {
				a = netip.IPv4Unspecified()
			}
			if !h.socket && slices.ContainsFunc(bound, func(o netip.Addr) bool {
				return o == a || o.Is4() == a.Is4() && (o.IsUnspecified() || a.IsUnspecified())
			}) {
				continue
			}
			bound = append(bound, a)
			l := Listener{Addr: a, Port: p, IPv4: a.Is4(), IPv6: a.Is6()}
			if h.socket && a == netip.IPv6Unspecified() {
				l.IPv4 = true
			}
			out = append(out, l)
		}
	}
	return out, nil
}

func (h *fakeHost) setReloadErr(err error) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reloadErr = err
	return h.reloaded
}

func (h *fakeHost) reloads() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reloaded
}

func (h *fakeHost) log() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.calls, "\n")
}

func testHost(eth0 ...string) netifs.Source {
	return netifstest.Source(
		netifstest.Iface("eth0", true, eth0...),
		netifstest.Iface("wg0", true, "10.8.0.1"),
		netifstest.Iface("lo", true, "127.0.0.1", "::1"),
	)
}

func setup(t *testing.T) (*Service, *fakeHost, string) {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, "home", "alice")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	passwd := fmt.Sprintf("root:x:0:0:root:%s:/bin/bash\ndaemon:x:1:1::/usr/sbin:/usr/sbin/nologin\nalice:x:%d:%d::%s:/bin/bash\nnobody:x:65534:65534::/nonexistent:/bin/sh\n",
		filepath.Join(dir, "root"), os.Getuid(), os.Getgid(), home)
	paths := Paths{
		Config: filepath.Join(dir, "sshd_config"), DropIn: filepath.Join(dir, "sshd_config.d", "00-ingrest.conf"), Passwd: filepath.Join(dir, "passwd"),
		Group: filepath.Join(dir, "group"), Shadow: filepath.Join(dir, "shadow"), SocketGenerator: filepath.Join(dir, "sshd-socket-generator"),
		Sysctl: filepath.Join(dir, "60-ingrest-sshd.conf"), ProcSys: filepath.Join(dir, "proc"),
	}
	for _, fam := range []string{"ipv4", "ipv6"} {
		if err := os.MkdirAll(filepath.Join(paths.ProcSys, "net", fam), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(paths.ProcSys, "net", fam, "ip_nonlocal_bind"), []byte("0\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for f, body := range map[string]string{
		paths.SocketGenerator: "",
		paths.Passwd:          passwd,
		paths.Group:           "root:x:0:\nsudo:x:27:alice\n",
		paths.Shadow:          "root:!:20000::::::\nalice:$y$j9T$abc:20000::::::\n",
	} {
		if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(paths.Config, []byte("Include /etc/ssh/sshd_config.d/*.conf\nKbdInteractiveAuthentication no\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &fakeHost{dropIn: paths.DropIn, config: paths.Config, group: paths.Group}
	s := NewService(paths, h.run)
	s.ifaces = testHost("192.0.2.10", "2001:db8::10")
	s.SetListeners(h.sockets)
	s.settle = 50 * time.Millisecond
	s.v6onlyDefault = func() bool { return false }
	s.SetSudo(func() bool { return true })
	s.SetAdmins(func(context.Context) ([]string, error) { return []string{"alice"}, nil })
	return s, h, home
}

func TestUsersAndKeys(t *testing.T) {
	s, _, home := setup(t)
	users, err := s.Users()
	if err != nil || len(users) != 2 || users[0].Name != "root" || users[1].Name != "alice" {
		t.Fatalf("users %+v %v", users, err)
	}
	if _, err := s.AddKey("alice", "not a key"); err == nil {
		t.Fatal("invalid key accepted")
	}
	k, err := s.AddKey("alice", keyA)
	if err != nil || k.Type != "ssh-ed25519" || k.Comment != "alice@laptop" || !strings.HasPrefix(k.Fingerprint, "SHA256:") {
		t.Fatalf("add %+v %v", k, err)
	}
	if _, err := s.AddKey("alice", keyA); err == nil {
		t.Fatal("duplicate key accepted")
	}
	if _, err := s.AddKey("alice", `from="10.0.0.0/8" `+keyB); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(home, ".ssh", "authorized_keys"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("authorized_keys %v %v", fi, err)
	}
	if di, _ := os.Stat(filepath.Join(home, ".ssh")); di.Mode().Perm() != 0o700 {
		t.Fatal(di.Mode())
	}
	keys, _ := s.Keys("alice")
	if len(keys) != 2 || keys[1].Options != `from="10.0.0.0/8"` {
		t.Fatalf("keys %+v", keys)
	}
	if err := s.DeleteKey(t.Context(), "alice", keys[0].ID); err != nil {
		t.Fatal(err)
	}
	if keys, _ := s.Keys("alice"); len(keys) != 1 || keys[0].Comment != "bob" {
		t.Fatalf("after delete %+v", keys)
	}
	if err := s.DeleteKey(t.Context(), "alice", "0000000000000000"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := s.Keys("daemon"); !errors.Is(err, ErrNotFound) {
		t.Fatal("system user exposed")
	}

	if err := os.Remove(filepath.Join(home, ".ssh", "authorized_keys")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(home, ".ssh", "authorized_keys")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddKey("alice", keyA); err == nil {
		t.Fatal("wrote through a symlink")
	}
}

func TestUpdate(t *testing.T) {
	s, h, _ := setup(t)
	ctx := t.Context()
	st, err := s.Status(ctx)
	if err != nil || !st.Available || st.Managed || st.Settings.PermitRootLogin != "prohibit-password" || st.Settings.Port != 22 {
		t.Fatalf("status %+v %v", st, err)
	}
	var fe *fielderr.Error
	if _, err := s.Update(ctx, Settings{Port: 22, PermitRootLogin: "no"}); !errors.As(err, &fe) || fe.Field != "password_auth" {
		t.Fatalf("no keys guard: %v", err)
	}
	if _, err := s.AddKey("alice", keyA); err != nil {
		t.Fatal(err)
	}
	refreshed := 0
	s.OnChange(func(context.Context) error { refreshed++; return nil })
	st, err = s.Update(ctx, Settings{Port: 2222, PermitRootLogin: "no"})
	if err != nil || !st.Managed || st.Settings.Port != 2222 || st.Settings.PasswordAuth || refreshed != 1 || st.Pending == nil || st.Pending.Previous != 22 {
		t.Fatalf("update %+v %v", st, err)
	}
	if len(st.Ports) != 2 {
		t.Fatalf("both ports must listen until confirmation: %v", st.Ports)
	}
	if _, err := s.Update(ctx, Settings{Port: 2200, PermitRootLogin: "no"}); !errors.Is(err, ErrPending) {
		t.Fatalf("second change during pending: %v", err)
	}
	if st, err = s.Confirm(ctx); err != nil || st.Pending != nil || len(st.Ports) != 1 || refreshed != 2 {
		t.Fatalf("confirm %+v %v", st, err)
	}
	data, _ := os.ReadFile(s.paths.DropIn)
	if string(data) != "Port 2222\nAddressFamily any\nPasswordAuthentication no\nKbdInteractiveAuthentication no\nPermitRootLogin no\n" {
		t.Fatal(string(data))
	}
	if !strings.Contains(h.log(), "systemctl reload ssh.service") {
		t.Fatalf("not reloaded: %v", h.log())
	}
	keys, _ := s.Keys("alice")
	if err := s.DeleteKey(ctx, "alice", keys[0].ID); !errors.As(err, &fe) {
		t.Fatalf("last key guard: %v", err)
	}

	h.testErr = errors.New("bad config")
	if _, err := s.Update(ctx, Settings{Port: 2200, PasswordAuth: true, PermitRootLogin: "yes"}); err == nil {
		t.Fatal("sshd -t failure ignored")
	}
	if data2, _ := os.ReadFile(s.paths.DropIn); string(data2) != string(data) {
		t.Fatal("drop-in not restored")
	}

	h.testErr = nil
	h.socket = true
	h.mu.Lock()
	h.calls = nil
	h.mu.Unlock()
	if _, err := s.Update(ctx, Settings{Port: 22, PasswordAuth: true, PermitRootLogin: "yes"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.log(), "systemctl restart ssh.socket") {
		t.Fatalf("socket not restarted: %v", h.log())
	}

	if err := os.WriteFile(s.paths.Config, []byte("Port 22\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, Settings{Port: 22, PasswordAuth: true, PermitRootLogin: "yes"}); err == nil {
		t.Fatal("missing Include accepted")
	}
}

func TestDefaultPathsComplete(t *testing.T) {
	v := reflect.ValueOf(DefaultPaths())
	for i := range v.NumField() {
		if v.Field(i).String() == "" {
			t.Fatalf("DefaultPaths leaves %s empty", v.Type().Field(i).Name)
		}
	}
}

func TestRunnerKillsTheWholeGroupOnTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := execRunner(ctx, "sh", "-c", "sleep 30 & wait")
	if err == nil {
		t.Fatal("no error after the time limit")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("a child holding the output kept the call for %s", d)
	}
}
