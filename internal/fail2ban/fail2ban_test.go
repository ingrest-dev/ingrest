package fail2ban

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

const jailOut = `Status for the jail: sshd
|- Filter
|  |- Currently failed:	2
|  |- Total failed:	17
|  ` + "`" + `- Journal matches:	_SYSTEMD_UNIT=sshd.service + _COMM=sshd
` + "`" + `- Actions
   |- Currently banned:	2
   |- Total banned:	5
   ` + "`" + `- Banned IP list:	203.0.113.5 2001:db8::1
`

func TestParseStatus(t *testing.T) {
	jails := parseJails("Status\n|- Number of jail:\t2\n`- Jail list:\tsshd, nginx-http-auth\n")
	if len(jails) != 2 || jails[1] != "nginx-http-auth" {
		t.Fatalf("jails %v", jails)
	}
	j := parseJail("sshd", jailOut)
	if j.Failed != 2 || j.TotalFailed != 17 || j.Banned != 2 || j.TotalBanned != 5 || len(j.Bans) != 2 || j.Bans[1].IP != "2001:db8::1" {
		t.Fatalf("jail %+v", j)
	}
	bans := parseBans("203.0.113.5 \t2026-10-31 10:00:00 + 3600 = 2026-10-31 11:00:00\n")
	if len(bans) != 1 || bans[0].IP != "203.0.113.5" || bans[0].Until == nil {
		t.Fatalf("bans %+v", bans)
	}
	if v := parseVersion("Fail2Ban v1.1.0\n\nCopyright"); v != "1.1.0" {
		t.Fatalf("version %q", v)
	}
}

type fakeRunner struct {
	calls    []string
	testErr  error
	unbanErr error
	socket   string
	booting  int
	enabled  bool
	active   bool
	failed   bool
	dies     bool
	onStart  func()
	bans     map[string][]string
	bin      string
	version  string
}

func (f *fakeRunner) reloads() int {
	n := 0
	for _, c := range f.calls {
		if c == "fail2ban-client reload" {
			n++
		}
	}
	return n
}

func (f *fakeRunner) LookPath(name string) string {
	if name == "fail2ban-client" && f.bin != "" {
		return f.bin
	}
	return "/nonexistent/" + name
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	line := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, line)
	if strings.HasSuffix(line, "--test") {
		return nil, f.testErr
	}
	if line == "fail2ban-client ping" && f.booting > 0 {
		f.booting--
		return nil, errors.New("socket not ready")
	}
	state := func(ok bool) ([]byte, error) {
		if !ok {
			return nil, errors.New("exit status 1")
		}
		return nil, nil
	}
	switch line {
	case "systemctl enable --now fail2ban":
		f.enabled, f.active, f.failed = true, !f.dies, f.dies
		if f.onStart != nil {
			f.onStart()
		}
		if f.dies {
			return nil, nil
		}
		return nil, os.WriteFile(f.socket, nil, 0o600)
	case "systemctl disable --now fail2ban":
		f.enabled, f.active = false, false
		return nil, os.RemoveAll(f.socket)
	case "systemctl is-enabled --quiet fail2ban":
		return state(f.enabled)
	case "systemctl is-active --quiet fail2ban":
		return state(f.active)
	case "systemctl is-failed --quiet fail2ban":
		return state(f.failed)
	case "fail2ban-client ping":
		if f.booting == 0 && f.active {
			return nil, os.WriteFile(f.socket, nil, 0o600)
		}
	}
	if line == "fail2ban-client status" {
		names := make([]string, 0, len(f.bans))
		for name := range f.bans {
			names = append(names, name)
		}
		slices.Sort(names)
		return []byte("Status\n|- Number of jail:\t2\n`- Jail list:\t" + strings.Join(names, ", ") + "\n"), nil
	}
	if line == "fail2ban-client --version" {
		return []byte("Fail2Ban v" + f.version + "\n"), nil
	}
	if len(args) == 2 && args[0] == "status" {
		return []byte(fmt.Sprintf("Status\n   |- Currently banned:\t%d\n", len(f.bans[args[1]]))), nil
	}
	if len(args) == 4 && args[0] == "get" && args[2] == "banip" {
		var b strings.Builder
		for _, ip := range f.bans[args[1]] {
			b.WriteString(ip + " \t2026-10-31 10:00:00 + 3600 = 2026-10-31 11:00:00\n")
		}
		return []byte(b.String()), nil
	}
	if len(args) == 4 && args[0] == "set" && args[2] == "unbanip" {
		if f.unbanErr != nil && args[3] == "198.51.100.7" {
			return nil, f.unbanErr
		}
		f.bans[args[1]] = slices.DeleteFunc(f.bans[args[1]], func(ip string) bool { return ip == args[3] })
	}
	return nil, nil
}

func (f *fakeRunner) Install(context.Context, io.Writer) error { return nil }

func service(t *testing.T, r *fakeRunner) (*Service, Paths) {
	t.Helper()
	dir := t.TempDir()
	p := Paths{DropIn: filepath.Join(dir, "90.local"), Server: filepath.Join(dir, "fail2ban.d", "90.local"), Socket: filepath.Join(dir, "sock"), Ufw: filepath.Join(dir, "ufw.conf")}
	r.socket = p.Socket
	return NewService(r, p, Env{
		SSHPorts: func(context.Context) ([]int, error) { return []int{22, 2222}, nil },
		Protected: func(context.Context) ([]netip.Prefix, error) {
			return []netip.Prefix{netip.MustParsePrefix("198.51.100.7/32")}, nil
		},
	}), p
}

func TestUpdateWritesJailAndStartsService(t *testing.T) {
	r := &fakeRunner{}
	s, p := service(t, r)
	in := DefaultSettings()
	if err := s.Update(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(p.DropIn)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"ignoreip = 127.0.0.1/8 ::1 198.51.100.7\n", "banaction = nftables[type=multiport]\n", "[sshd]\n", "backend = systemd\n", "port = 22,2222\n", "maxretry = 5\n"} {
		if !strings.Contains(text, want) {
			t.Fatalf("no %q in:\n%s", want, text)
		}
	}
	if got := parseDropIn(text); !got.Increment {
		t.Fatalf("round trip %+v", got)
	}
	if err := s.Update(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if n := r.reloads(); n != 0 {
		t.Fatalf("same file reloaded %d times", n)
	}
	in.MaxRetry = 7
	if err := s.Update(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if n := r.reloads(); n != 1 {
		t.Fatalf("new file reloaded %d times", n)
	}
}

func TestRefreshFollowsTheAllowlist(t *testing.T) {
	r := &fakeRunner{bans: map[string][]string{"sshd": {"203.0.113.5", "198.51.100.7"}, "nginx": {"203.0.113.9", "2001:db8::1"}}}
	s, p := service(t, r)
	keep := []netip.Prefix{}
	s.env.Protected = func(context.Context) ([]netip.Prefix, error) { return keep, nil }
	if err := s.Update(t.Context(), DefaultSettings()); err != nil {
		t.Fatal(err)
	}
	if err := s.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := r.reloads(); n != 0 || len(r.bans["sshd"]) != 2 || len(r.bans["nginx"]) != 2 {
		t.Fatalf("nothing changed, but reloads %d, bans %v", n, r.bans)
	}

	keep = []netip.Prefix{netip.MustParsePrefix("198.51.100.7/32")}
	if err := s.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p.DropIn)
	if !strings.Contains(string(data), "ignoreip = 127.0.0.1/8 ::1 198.51.100.7\n") {
		t.Fatalf("address did not reach ignoreip:\n%s", data)
	}
	if !slices.Equal(r.bans["sshd"], []string{"203.0.113.5"}) || len(r.bans["nginx"]) != 2 {
		t.Fatalf("after one address: %v", r.bans)
	}

	keep = append(keep, netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("2001:db8::/32"))
	if err := s.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(r.bans["sshd"]) != 0 || len(r.bans["nginx"]) != 0 {
		t.Fatalf("after networks: %v", r.bans)
	}

	keep = nil
	if err := s.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(p.DropIn)
	if strings.Contains(string(data), "198.51.100.7") {
		t.Fatalf("removed address stays in ignoreip:\n%s", data)
	}
}

func TestRefreshLeavesAStoppedServiceStopped(t *testing.T) {
	r := &fakeRunner{}
	s, p := service(t, r)
	keep := []netip.Prefix{}
	s.env.Protected = func(context.Context) ([]netip.Prefix, error) { return keep, nil }
	if err := s.Update(t.Context(), DefaultSettings()); err != nil {
		t.Fatal(err)
	}
	if err := s.Control(t.Context(), "stop"); err != nil {
		t.Fatal(err)
	}
	r.calls = nil
	for _, addr := range []string{"", "9.9.9.9/32", "8.8.8.8/32"} {
		if addr != "" {
			keep = []netip.Prefix{netip.MustParsePrefix(addr)}
		}
		if err := s.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		if s.running() || slices.Contains(r.calls, "systemctl enable --now fail2ban") {
			t.Fatalf("refresh with %q started a stopped service: %v", addr, r.calls)
		}
		data, err := os.ReadFile(p.DropIn)
		if err != nil {
			t.Fatal(err)
		}
		if ip, _, _ := strings.Cut(addr, "/"); !strings.Contains(string(data), ip) {
			t.Fatalf("%q did not reach ignoreip:\n%s", addr, data)
		}
	}
	if err := s.Control(t.Context(), "start"); err != nil {
		t.Fatal(err)
	}
	if !s.running() {
		t.Fatal("start did not start the service")
	}
}

func TestRefreshNeverStartsTheService(t *testing.T) {
	for name, state := range map[string]fakeRunner{
		"stopped in the panel": {},
		"systemctl stop":       {enabled: true},
		"failed":               {enabled: true, failed: true, testErr: errors.New("broken jail.d")},
	} {
		t.Run(name, func(t *testing.T) {
			r := &fakeRunner{}
			s, p := service(t, r)
			if err := s.Update(t.Context(), DefaultSettings()); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(p.Socket); err != nil {
				t.Fatal(err)
			}
			r.enabled, r.active, r.failed, r.testErr, r.calls = state.enabled, false, state.failed, state.testErr, nil
			for _, ip := range []string{"198.51.100.7", "9.9.9.9", "9.9.9.9", "8.8.8.8"} {
				s.env.Protected = func(context.Context) ([]netip.Prefix, error) {
					return []netip.Prefix{netip.MustParsePrefix(ip + "/32")}, nil
				}
				if err := s.Refresh(t.Context()); err != nil {
					t.Fatalf("%s: a service that is down blocks the caller: %v", ip, err)
				}
				data, err := os.ReadFile(p.DropIn)
				if err != nil || !strings.Contains(string(data), "::1 "+ip+"\n") {
					t.Fatalf("%s did not reach ignoreip: %v\n%s", ip, err, data)
				}
			}
			for _, c := range r.calls {
				if c != "systemctl is-active --quiet fail2ban" && c != "systemctl try-restart fail2ban" {
					t.Fatalf("refresh of a service that is down ran %q", c)
				}
			}
		})
	}
}

func TestRefreshWaitsForAStartingService(t *testing.T) {
	for name, keep := range map[string]string{"same files": "198.51.100.7", "new address": "203.0.113.5"} {
		t.Run(name, func(t *testing.T) {
			r := &fakeRunner{bans: map[string][]string{"sshd": {keep, "203.0.113.9"}}}
			s, p := service(t, r)
			if err := s.Update(t.Context(), DefaultSettings()); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(p.Socket); err != nil {
				t.Fatal(err)
			}
			s.env.Protected = func(context.Context) ([]netip.Prefix, error) {
				return []netip.Prefix{netip.MustParsePrefix(keep + "/32")}, nil
			}
			r.booting = 2
			if err := s.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(r.bans["sshd"], []string{"203.0.113.9"}) {
				t.Fatalf("protected address stays banned: %v", r.bans)
			}
			if want := map[string]int{"same files": 0, "new address": 1}[name]; r.reloads() != want {
				t.Fatalf("reloads %d, want %d", r.reloads(), want)
			}
		})
	}
}

func TestRefreshRestartsASlowStart(t *testing.T) {
	r := &fakeRunner{}
	s, p := service(t, r)
	if err := s.Update(t.Context(), DefaultSettings()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(p.Socket); err != nil {
		t.Fatal(err)
	}
	s.env.Protected = func(context.Context) ([]netip.Prefix, error) {
		return []netip.Prefix{netip.MustParsePrefix("9.9.9.9/32")}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r.booting, r.calls = 1<<30, nil
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(r.calls, "systemctl try-restart fail2ban") {
		t.Fatalf("a slow service keeps the old file: %v", r.calls)
	}
}

func TestRecoverStartsOnlyAFailedEnabledService(t *testing.T) {
	for _, tc := range []struct {
		name            string
		enabled, failed bool
		foreign, dies   bool
		start, wantErr  bool
	}{
		{name: "failed", enabled: true, failed: true, start: true},
		{name: "failed and dies again", enabled: true, failed: true, dies: true, start: true, wantErr: true},
		{name: "failed, then stopped in the panel", failed: true},
		{name: "systemctl stop", enabled: true},
		{name: "not set up by the panel", enabled: true, failed: true, foreign: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeRunner{}
			s, p := service(t, r)
			if err := s.Update(t.Context(), DefaultSettings()); err != nil {
				t.Fatal(err)
			}
			r.calls = nil
			if err := s.Recover(t.Context()); err != nil || len(r.calls) != 0 {
				t.Fatalf("a running service was touched: %v, %v", r.calls, err)
			}
			if err := os.Remove(p.Socket); err != nil {
				t.Fatal(err)
			}
			if tc.foreign {
				if err := os.Remove(p.DropIn); err != nil {
					t.Fatal(err)
				}
			}
			r.enabled, r.active, r.failed, r.dies, r.calls = tc.enabled, false, tc.failed, tc.dies, nil
			s.env.Protected = func(context.Context) ([]netip.Prefix, error) {
				return []netip.Prefix{netip.MustParsePrefix("9.9.9.9/32")}, nil
			}
			r.onStart = func() {
				if data, _ := os.ReadFile(p.DropIn); !strings.Contains(string(data), "::1 9.9.9.9\n") {
					t.Errorf("started with an old file:\n%s", data)
				}
			}
			err := s.Recover(t.Context())
			if (err != nil) != tc.wantErr || slices.Contains(r.calls, "systemctl enable --now fail2ban") != tc.start || s.running() != (tc.start && !tc.dies) {
				t.Fatalf("running %v, err %v, calls %v", s.running(), err, r.calls)
			}
		})
	}
}

func TestRefreshLiftsWithoutOurFile(t *testing.T) {
	r := &fakeRunner{bans: map[string][]string{"sshd": {"198.51.100.7"}}}
	s, p := service(t, r)
	if err := os.WriteFile(p.Socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(r.bans["sshd"]) != 0 {
		t.Fatalf("bans %v", r.bans)
	}
	if _, err := os.Stat(p.DropIn); !os.IsNotExist(err) {
		t.Fatalf("refresh created the drop-in: %v", err)
	}
}

func TestRefreshKeepsGoingAfterAFailedUnban(t *testing.T) {
	r := &fakeRunner{bans: map[string][]string{"a": {"198.51.100.7"}, "b": {"198.51.100.8"}}, unbanErr: errors.New("busy")}
	s, p := service(t, r)
	s.env.Protected = func(context.Context) ([]netip.Prefix, error) {
		return []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}, nil
	}
	if err := os.WriteFile(p.Socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Refresh(t.Context()); !errors.Is(err, r.unbanErr) {
		t.Fatalf("err %v", err)
	}
	if len(r.bans["b"]) != 0 {
		t.Fatalf("second jail skipped: %v", r.bans)
	}
}

func TestUfwKeepsItsBanAction(t *testing.T) {
	r := &fakeRunner{}
	s, p := service(t, r)
	if err := os.WriteFile(p.Ufw, []byte("ENABLED=yes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	data, err := s.render(t.Context(), DefaultSettings())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "banaction") {
		t.Fatalf("ban action forced over ufw:\n%s", data)
	}
}

func TestFailedTestRestoresFile(t *testing.T) {
	r := &fakeRunner{}
	s, p := service(t, r)
	if err := os.WriteFile(p.DropIn, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.testErr = errors.New("bad config")
	if err := s.Update(t.Context(), DefaultSettings()); err == nil {
		t.Fatal("no error")
	}
	if data, _ := os.ReadFile(p.DropIn); string(data) != "old\n" {
		t.Fatalf("file %q", data)
	}
	if _, err := os.Stat(p.Server); !os.IsNotExist(err) {
		t.Fatalf("new server file stays after a failed test: %v", err)
	}
	if err := os.Remove(p.DropIn); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(t.Context(), DefaultSettings()); err == nil {
		t.Fatal("no error")
	}
	if _, err := os.Stat(p.DropIn); !os.IsNotExist(err) {
		t.Fatalf("new file stays after a failed test: %v", err)
	}
}

func TestUnbanChecksInput(t *testing.T) {
	r := &fakeRunner{}
	s, p := service(t, r)
	if err := os.WriteFile(p.Socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var fe *fielderr.Error
	if err := s.Unban(t.Context(), "sshd", "1.2.3.4; rm"); !errors.As(err, &fe) {
		t.Fatalf("err %v", err)
	}
	if err := s.Unban(t.Context(), "-x", "1.2.3.4"); !errors.Is(err, ErrNoJail) {
		t.Fatalf("err %v", err)
	}
}

func TestControlWaitsForTheServer(t *testing.T) {
	for _, action := range []string{"start", "restart"} {
		r := &fakeRunner{booting: 2}
		s, _ := service(t, r)
		if err := s.Control(t.Context(), action); err != nil {
			t.Fatal(err)
		}
		if r.booting != 0 || !slices.Contains(r.calls, "fail2ban-client ping") {
			t.Fatalf("%s returned before the server answered: %v", action, r.calls)
		}
	}
	r := &fakeRunner{}
	s, _ := service(t, r)
	if err := s.Control(t.Context(), "stop"); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(r.calls, "fail2ban-client ping") {
		t.Fatalf("stop waited for the server: %v", r.calls)
	}
}

func TestControlStopsWaitingWhenCanceled(t *testing.T) {
	r := &fakeRunner{booting: 1 << 30}
	s, _ := service(t, r)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan struct{})
	go func() {
		s.waitClient(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("still waiting after cancel")
	}
}

func TestStatusSkipsRepeatedCalls(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "fail2ban-client")
	if err := os.WriteFile(bin, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &fakeRunner{bin: bin, version: "1.1.0", bans: map[string][]string{"sshd": {}}}
	s, p := service(t, r)
	if err := os.WriteFile(p.Socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	count := func(prefix string) int {
		n := 0
		for _, c := range r.calls {
			if strings.HasPrefix(c, prefix) {
				n++
			}
		}
		return n
	}
	step := func(name, version string, versions, banips, bans int) {
		t.Helper()
		st, err := s.Status(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if st.Version != version || len(st.Jails) != 1 || len(st.Jails[0].Bans) != bans {
			t.Fatalf("%s: status %+v", name, st)
		}
		if got := count("fail2ban-client --version"); got != versions {
			t.Fatalf("%s: %d version calls, want %d", name, got, versions)
		}
		if got := count("fail2ban-client get sshd banip"); got != banips {
			t.Fatalf("%s: %d banip calls, want %d", name, got, banips)
		}
	}
	step("first", "1.1.0", 1, 0, 0)
	step("again", "1.1.0", 1, 0, 0)
	r.bans["sshd"] = []string{"203.0.113.5"}
	step("banned", "1.1.0", 1, 1, 1)
	r.version = "1.1.1"
	if err := os.WriteFile(bin, []byte("v1.1"), 0o600); err != nil {
		t.Fatal(err)
	}
	step("upgraded", "1.1.1", 2, 2, 1)
	if err := s.Unban(t.Context(), "sshd", "203.0.113.5"); err != nil {
		t.Fatal(err)
	}
	step("unbanned", "1.1.1", 2, 2, 0)
	r.bin = ""
	step("no stat", "1.1.1", 3, 2, 0)
	step("no stat again", "1.1.1", 4, 2, 0)
}

func TestPurgeAgeKeepsBanHistory(t *testing.T) {
	r := &fakeRunner{}
	s, p := service(t, r)
	ctx := t.Context()
	in := DefaultSettings()
	purge := func(step string, want int) {
		t.Helper()
		data, err := os.ReadFile(p.Server)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if line := fmt.Sprintf("[Definition]\ndbpurgeage = %d\n", want); !strings.Contains(string(data), line) {
			t.Fatalf("%s: no %q in:\n%s", step, line, data)
		}
		if want < in.BanTime || in.Increment && want < maxBanTime {
			t.Fatalf("%s: bans outlive their history: purge %d, ban %d", step, want, in.BanTime)
		}
	}
	live := func() string {
		for i := len(r.calls) - 1; i >= 0; i-- {
			if strings.HasPrefix(r.calls[i], "fail2ban-client set dbpurgeage ") {
				return strings.TrimPrefix(r.calls[i], "fail2ban-client set dbpurgeage ")
			}
		}
		return ""
	}
	steps := []struct {
		name string
		edit func()
		want int
	}{
		{"defaults", func() {}, maxBanTime},
		{"increment off", func() { in.Increment = false }, minPurge},
		{"long ban", func() { in.BanTime = 365 * 24 * 3600 }, 365 * 24 * 3600},
		{"increment on", func() { in.Increment = true }, 365 * 24 * 3600},
		{"short ban", func() { in.BanTime = 600 }, maxBanTime},
	}
	for i, st := range steps {
		st.edit()
		if err := s.Update(ctx, in); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		purge(st.name, st.want)
		if i > 0 && live() != fmt.Sprint(st.want) {
			t.Fatalf("%s: the running server keeps purge age %q", st.name, live())
		}
	}
	calls := len(r.calls)
	if err := s.Update(ctx, in); err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != calls {
		t.Fatalf("unchanged settings touched fail2ban: %v", r.calls[calls:])
	}
	if err := os.Remove(p.Server); err != nil {
		t.Fatal(err)
	}
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	purge("refresh", maxBanTime)
	if live() != fmt.Sprint(maxBanTime) {
		t.Fatalf("refresh did not fix the running server: %q", live())
	}
}
