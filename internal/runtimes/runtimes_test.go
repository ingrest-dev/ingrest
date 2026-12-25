package runtimes

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestParseOSRelease(t *testing.T) {
	cases := []struct {
		data   string
		family Family
		script bool
	}{
		{"PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nID=debian\nVERSION_ID=\"13\"\nVERSION_CODENAME=trixie\n", FamilyApt, true},
		{"ID=ubuntu\nID_LIKE=debian\nVERSION_ID=\"24.04\"\n", FamilyApt, true},
		{"ID=linuxmint\nID_LIKE=\"ubuntu debian\"\n", FamilyApt, false},
		{"ID=\"rocky\"\nID_LIKE=\"rhel centos fedora\"\n", FamilyDnf, false},
		{"ID=fedora\n", FamilyDnf, true},
		{"ID=arch\n", FamilyOther, false},
	}
	for _, c := range cases {
		o := ParseOSRelease([]byte(c.data))
		if o.Family() != c.family || o.DockerScript() != c.script {
			t.Errorf("%q: family %s script %v", c.data, o.Family(), o.DockerScript())
		}
	}
	if o := ParseOSRelease([]byte(cases[0].data)); o.Pretty != "Debian GNU/Linux 13 (trixie)" || o.Codename != "trixie" {
		t.Errorf("parsed %+v", o)
	}
}

func TestVersions(t *testing.T) {
	for in, want := range map[string]string{
		"5:29.0.1-1~debian.13~trixie": "29.0.1",
		"26.1.5+dfsg1-9+deb13u1":      "26.1.5",
		"Docker version 26.1.5+dfsg1": "26.1.5",
		"29.1.2-1.fc41":               "29.1.2",
	} {
		if got := CleanVersion(in); got != want {
			t.Errorf("CleanVersion(%q) = %q, want %q", in, got, want)
		}
	}
	if compareVersions("6.10.0", "6.9.9") <= 0 || compareVersions("29.0.1", "29.0.1") != 0 || compareVersions("", "1.0.0") >= 0 || compareVersions("1.0.0", "") <= 0 {
		t.Error("compareVersions")
	}
}

type fakeHost struct {
	mu    sync.Mutex
	out   map[string]string
	path  map[string]bool
	runs  []string
	onRun func(cmd string)
	fail  string

	honorCancel bool
}

func (f *fakeHost) set(cmd, out string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.out[cmd] = out
}

func (f *fakeHost) Output(_ context.Context, name string, args ...string) ([]byte, error) {
	key := name + " " + strings.Join(args, " ")
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, v := range f.out {
		if strings.HasPrefix(key, k) {
			return []byte(v), nil
		}
	}
	return nil, fmt.Errorf("exit status 1")
}

func (f *fakeHost) Run(ctx context.Context, w io.Writer, name string, args ...string) error {
	cmd := name + " " + strings.Join(args, " ")
	f.runs = append(f.runs, cmd)
	if f.onRun != nil {
		f.onRun(cmd)
	}
	if f.honorCancel && ctx.Err() != nil {
		return ctx.Err()
	}
	if f.fail != "" && strings.HasPrefix(cmd, f.fail) {
		return fmt.Errorf("exit status 1")
	}
	return nil
}

func (f *fakeHost) RunUnit(ctx context.Context, w io.Writer, name string, args ...string) error {
	if !f.LookPath("systemd-run") {
		return f.Run(ctx, w, name, args...)
	}
	return f.Run(ctx, w, "systemd-run", append(unitArgs(name), args...)...)
}

func (f *fakeHost) LookPath(name string) bool { return f.path[name] }

func newTestService(t *testing.T, osRelease string, host *fakeHost, up map[string]string) *Service {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/os-release"), []byte(osRelease), 0o644); err != nil {
		t.Fatal(err)
	}
	st := storetest.Open(t)
	s := NewService(Deps{Store: st, Host: host, Root: root, Upgradable: func(context.Context) map[string]string { return up }})
	s.arch = "amd64"
	return s
}

func item(t *testing.T, st *RuntimesStatus, k Kind) RuntimeInstall {
	t.Helper()
	for _, it := range st.Items {
		if it.Kind == k {
			return it
		}
	}
	t.Fatalf("no %s", k)
	return RuntimeInstall{}
}

func TestStatusDebianDistro(t *testing.T) {
	host := &fakeHost{out: map[string]string{
		"dpkg-query -W -f ${Package} ${db:Status-Abbrev} ${Version}\n docker-ce": "docker.io ii  26.1.5+dfsg1-9+deb13u1\n",
	}}
	s := newTestService(t, "ID=debian\nPRETTY_NAME=\"Debian 13\"\n", host, nil)
	st, err := s.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	d := item(t, st, Docker)
	if !d.Installed || d.Source != SourceDistro || d.Version != "26.1.5" || d.Method != SourceOfficial || d.Action != ActionSwitch {
		t.Errorf("docker %+v", d)
	}
	if st.OS != "Debian 13" || st.Manager != "apt" {
		t.Errorf("status %+v", st)
	}
}

func TestStatusOfficial(t *testing.T) {
	host := &fakeHost{out: map[string]string{
		"dpkg-query": "docker-ce ii 5:29.0.1-1~debian.13~trixie\n",
	}}
	s := newTestService(t, "ID=debian\n", host, map[string]string{"docker-ce": "5:29.1.0-1~debian.13~trixie"})
	ctx := context.Background()
	if err := s.d.Store.Q.SetSetting(ctx, settingParams(`{"docker":"29.0.1","checked_at":"2026-10-23T00:00:00Z"}`)); err != nil {
		t.Fatal(err)
	}
	st, err := s.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d := item(t, st, Docker)
	if d.Source != SourceOfficial || d.Action != ActionUpdate || d.Latest != "29.1.0" {
		t.Errorf("docker %+v", d)
	}
	if st.CheckedAt == nil {
		t.Error("checked_at")
	}
}

func TestStatusUnsupported(t *testing.T) {
	s := newTestService(t, "ID=arch\n", &fakeHost{path: map[string]bool{"dockerd": true}, out: map[string]string{"dockerd --version": "Docker version 29.0.0, build x"}}, nil)
	st, err := s.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	d := item(t, st, Docker)
	if d.Method != "" || d.Reason != "unsupported_os" || d.Source != SourceOther || d.Version != "29.0.0" {
		t.Errorf("docker %+v", d)
	}
}

func TestCheck(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		switch r.URL.Path {
		case "/docker/x86_64/":
			fmt.Fprint(w, `<a href="docker-29.9.1.tgz">docker-29.9.1.tgz</a><a href="docker-29.10.0.tgz">x</a><a href="docker-29.9.2.tgz">x</a>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := newTestService(t, "ID=ubuntu\nID_LIKE=debian\n", &fakeHost{}, nil)
	s.dockerIndex = srv.URL + "/docker/"
	s.now = func() time.Time { return time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC) }
	task := s.Task()
	if task.Key != "runtimes.check" || task.Every != checkInterval || !task.Pausable {
		t.Fatalf("task %+v", task)
	}
	if err := task.Run(context.Background(), false); err != nil || hits != 0 {
		t.Fatalf("background check of missing runtimes: %v, %d requests", err, hits)
	}
	if err := task.Run(context.Background(), true); err != nil || hits != 1 {
		t.Fatalf("manual run: %v, %d requests", err, hits)
	}
	if err := s.d.Store.Q.SetSetting(context.Background(), settingParams(`{"docker":`)); err != nil {
		t.Fatal(err)
	}
	st, err := s.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Error != "" || item(t, st, Docker).Latest != "29.10.0" {
		t.Errorf("status %+v", st)
	}
	s.dockerIndex = srv.URL + "/gone/"
	if err := task.Run(context.Background(), true); err == nil || !strings.Contains(err.Error(), "docker") {
		t.Fatalf("a failed check is not reported to the task: %v", err)
	}
}

func settingParams(v string) db.SetSettingParams {
	return db.SetSettingParams{Key: settingsKey, Value: v, UpdatedAt: store.Now()}
}

func TestWriteConfigCreatesParent(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	path := filepath.Join(t.TempDir(), "etc", "docker", "daemon.json")
	if err := writeConfig(path, []byte("{}\n"), publicFile); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "{}\n" {
		t.Fatalf("%q %v", b, err)
	}
	if fi, err := os.Stat(filepath.Dir(path)); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("a new /etc/docker under the panel umask: %v %v", fi.Mode(), err)
	}
}

func TestRestartUserDaemons(t *testing.T) {
	host := &fakeHost{}
	s := NewService(Deps{Host: host, RootlessUsers: func(context.Context) []string { return []string{"alice"} }})
	var log strings.Builder
	s.restartUserDaemons(t.Context(), &log)
	if len(host.runs) != 1 || host.runs[0] != "systemctl --user -M alice@ try-restart docker.service" {
		t.Fatalf("runs %v", host.runs)
	}
	if !strings.Contains(log.String(), "alice") {
		t.Fatalf("log %q", log.String())
	}
}

func TestDockerUpdateRestartsRootlessOnlyOnAChange(t *testing.T) {
	const query = "dpkg-query -W -f ${Package} ${db:Status-Abbrev} ${Version}\n docker-ce"
	for i, changed := range []bool{false, true, true} {
		host := &fakeHost{out: map[string]string{query: "docker-ce ii  5:29.1.2-1~debian.13~trixie\n"}}
		if i == 2 {
			host.fail = "systemctl enable"
		}
		if changed {
			host.onRun = func(cmd string) {
				if strings.Contains(cmd, "--only-upgrade") {
					host.out[query] = "docker-ce ii  5:29.1.3-1~debian.13~trixie\n"
				}
			}
		}
		s := NewService(Deps{
			Host: host, RootlessUsers: func(context.Context) []string { return []string{"alice"} },
			Layout: func(context.Context) engine.Layout { return engine.Layout{} },
		})
		var log strings.Builder
		if err := s.updateDocker(t.Context(), &log, FamilyApt, ""); (err != nil) != (i == 2) {
			t.Fatalf("step %d: %v", i, err)
		}
		restarted := slices.ContainsFunc(host.runs, func(r string) bool { return strings.Contains(r, "try-restart") })
		if restarted != changed {
			t.Fatalf("changed=%v: runs %v", changed, host.runs)
		}
	}
}

func TestDockerUpdateInstallsOnlyTheApprovedVersion(t *testing.T) {
	const query = "dpkg-query -W -f ${Package} ${db:Status-Abbrev} ${Version}\n docker-ce"
	for _, tc := range []struct {
		candidate, want string
		installs        bool
	}{
		{"5:29.1.4-1~debian.13~trixie", "29.1.3", false},
		{"5:29.1.3-1~debian.13~trixie", "29.1.3", true},
		{"5:29.1.3-1~debian.13~trixie", "29.1.5", true},
		{"", "29.1.3", false},
	} {
		host := &fakeHost{out: map[string]string{
			query:                        "docker-ce ii  5:29.1.2-1~debian.13~trixie\n",
			"apt-cache policy docker-ce": "docker-ce:\n  Installed: 5:29.1.2-1~debian.13~trixie\n  Candidate: " + tc.candidate + "\n",
		}}
		s := NewService(Deps{Host: host, Layout: func(context.Context) engine.Layout { return engine.Layout{} }})
		err := s.updateDocker(t.Context(), io.Discard, FamilyApt, tc.want)
		installed := slices.ContainsFunc(host.runs, func(r string) bool { return strings.Contains(r, "--only-upgrade") })
		if installed != tc.installs || errors.Is(err, ErrNotApproved) == tc.installs {
			t.Fatalf("candidate %s: installed %v, %v", tc.candidate, installed, err)
		}
	}
}

func TestDnfDockerUpdateWithNothingOffered(t *testing.T) {
	const rpm = "rpm -q --qf %{NAME} %{VERSION}-%{RELEASE}\n docker-ce"
	const query = "dnf -q repoquery --refresh --upgrades"
	for _, tc := range []struct {
		name     string
		offered  *string
		installs bool
	}{
		{"nothing to upgrade", new(""), true},
		{"approved", new("29.1.3"), true},
		{"newer than approved", new("29.1.4"), false},
		{"query failed", nil, false},
	} {
		host := &fakeHost{out: map[string]string{rpm: "docker-ce 29.1.2-1.el9\n"}}
		if tc.offered != nil {
			host.out[query] = *tc.offered + "\n"
		}
		s := NewService(Deps{Host: host, Layout: func(context.Context) engine.Layout { return engine.Layout{} }})
		err := s.updateDocker(t.Context(), io.Discard, FamilyDnf, "29.1.3")
		installed := slices.ContainsFunc(host.runs, func(r string) bool { return strings.HasPrefix(r, "dnf upgrade") })
		if installed != tc.installs || errors.Is(err, ErrNotApproved) == tc.installs {
			t.Fatalf("%s: installed %v, %v", tc.name, installed, err)
		}
	}
}

func TestDockerSwitchKeepsDistroDockerUntilTheScriptIsHere(t *testing.T) {
	const query = "dpkg-query -W -f ${Package} ${db:Status-Abbrev} ${Version}\n docker"
	up := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !up {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte("#!/bin/sh\necho installed\n"))
	}))
	t.Cleanup(srv.Close)
	host := &fakeHost{out: map[string]string{query: "docker.io ii  26.1.5+dfsg1-9+deb13u1\ndocker-compose-v2 ii  2.40.3+ds1-0ubuntu1\n"}, path: map[string]bool{"systemd-run": true}}
	s := newTestService(t, "ID=debian\nPRETTY_NAME=\"Debian 13\"\n", host, nil)
	s.d.Client = srv.Client()
	s.dockerScript = srv.URL
	s.d.Layout = func(context.Context) engine.Layout { return engine.Layout{} }

	up = false
	if err := s.installDocker(t.Context(), io.Discard, ""); err == nil {
		t.Fatal("install went on without the script")
	}
	if slices.ContainsFunc(host.runs, func(r string) bool { return strings.Contains(r, " remove ") }) {
		t.Fatalf("distro Docker removed before the script was downloaded: %v", host.runs)
	}

	up, host.runs = true, nil
	_ = s.installDocker(t.Context(), io.Discard, "")
	units := slices.DeleteFunc(slices.Clone(host.runs), func(r string) bool { return !strings.HasPrefix(r, "systemd-run ") })
	if len(units) != 1 || !strings.Contains(units[0], " remove -y -q docker.io docker-compose-v2 && rm -f "+dockerNuke+" && sh ") {
		t.Fatalf("a panel death between the removal and the script leaves no Docker: %v", units)
	}
	for _, want := range []string{" apt-get -o Dpkg::Use-Pty=0 remove ", " sh "} {
		i := slices.IndexFunc(host.runs, func(r string) bool { return strings.Contains(r, want) })
		if i < 0 || !strings.HasPrefix(host.runs[i], "systemd-run ") {
			t.Fatalf("%q does not run in its own unit: %v", want, host.runs)
		}
		if !strings.Contains(host.runs[i], " -E APT_CONFIG=") {
			t.Fatalf("%q runs without the apt lock wait: %s", want, host.runs[i])
		}
	}
}

type markWriter struct {
	strings.Builder
	seen, mark string
}

func (m *markWriter) Write(p []byte) (int, error) {
	n, _ := m.Builder.Write(p)
	if strings.Contains(m.String(), m.seen) {
		_ = os.WriteFile(m.mark, nil, 0o600)
	}
	return n, nil
}

func TestRunUnitKeepsTheUnitOffThePanelPipe(t *testing.T) {
	dir, tmp := t.TempDir(), t.TempDir()
	script := `#!/bin/sh
echo "$@"
for a in "$@"; do case "$a" in StandardOutput=append:*) log=${a#StandardOutput=append:};; esac; done
echo unpacking >> "$log" || exit 2
i=0
while [ ! -e "$MARK" ] && [ $i -lt 100 ]; do sleep 0.05; i=$((i+1)); done
[ -e "$MARK" ] || exit 3
echo configured >> "$log"
`
	if err := os.WriteFile(filepath.Join(dir, "systemd-run"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	mark := filepath.Join(dir, "mark")
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("TMPDIR", tmp)
	t.Setenv("MARK", mark)
	t.Setenv("https_proxy", "http://proxy.example.test:3128")
	out := &markWriter{seen: "unpacking\n", mark: mark}
	if err := (OSHost{}).RunUnit(t.Context(), out, "apt-get", "install", "-y", "fail2ban"); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	got := out.String()
	if !strings.HasPrefix(got, "unpacking\nconfigured\n") {
		t.Fatalf("unit output did not reach the job while the unit ran:\n%s", got)
	}
	if !strings.Contains(got, "-p StandardOutput=append:"+tmp+"/") || strings.Contains(got, "--pipe") || !strings.Contains(got, " --wait ") ||
		!strings.Contains(got, " -E APT_CONFIG=") || !strings.Contains(got, " -E https_proxy=http://proxy.example.test:3128 ") ||
		!strings.HasSuffix(strings.TrimSpace(got), " apt-get install -y fail2ban") {
		t.Fatalf("systemd-run %s", got)
	}
	if left, _ := filepath.Glob(filepath.Join(tmp, "ingrest-unit-*")); len(left) != 0 {
		t.Fatalf("unit log left behind: %v", left)
	}
}

func TestEnsureAppArmor(t *testing.T) {
	cases := []struct {
		name, os, enabled string
		securityfs, have  bool
		want              bool
	}{
		{"debian kernel without parser", "ID=debian\n", "Y", true, false, true},
		{"parser present", "ID=debian\n", "Y", true, true, false},
		{"lxc without securityfs", "ID=debian\n", "Y", false, false, false},
		{"apparmor off", "ID=ubuntu\nID_LIKE=debian\n", "N", true, false, false},
		{"dnf host", "ID=fedora\n", "Y", true, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			host := &fakeHost{}
			s := newTestService(t, c.os, host, nil)
			write := func(rel, data string) {
				p := filepath.Join(s.d.Root, rel)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			write("sys/module/apparmor/parameters/enabled", c.enabled+"\n")
			if c.securityfs {
				write("sys/kernel/security/apparmor/profiles", "")
			}
			if c.have {
				write("usr/sbin/apparmor_parser", "")
			}
			s.ensureAppArmor(t.Context(), io.Discard)
			got := slices.ContainsFunc(host.runs, func(r string) bool { return strings.HasSuffix(r, "install -y -q apparmor") })
			if got != c.want {
				t.Fatalf("installed %v, want %v: %v", got, c.want, host.runs)
			}
		})
	}
}

func TestDockerNukeScriptNeverOutlivesTheSwitch(t *testing.T) {
	const query = "dpkg-query -W -f ${Package} ${db:Status-Abbrev} ${Version}\n docker"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("#!/bin/sh\necho installed\n"))
	}))
	t.Cleanup(srv.Close)
	host := &fakeHost{out: map[string]string{query: "docker.io rc  29.1.3-0ubuntu4.1\n"}, path: map[string]bool{"systemd-run": true}}
	s := newTestService(t, "ID=ubuntu\nPRETTY_NAME=\"Ubuntu 26.04\"\n", host, nil)
	s.d.Client = srv.Client()
	s.dockerScript = srv.URL
	s.d.Layout = func(context.Context) engine.Layout { return engine.Layout{} }
	nuke := s.path(dockerNuke)
	plant := func() {
		if err := os.MkdirAll(filepath.Dir(nuke), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(nuke, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.installDocker(t.Context(), io.Discard, ""); err != nil {
		t.Fatal(err)
	}
	units := slices.DeleteFunc(slices.Clone(host.runs), func(r string) bool { return !strings.HasPrefix(r, "systemd-run ") })
	if len(units) != 1 || strings.Contains(units[0], " remove ") || !strings.Contains(units[0], "rm -f "+dockerNuke+" && sh ") {
		t.Fatalf("switch with docker.io only in rc state keeps the purge script: %v", units)
	}

	host.out[query] = "docker-ce ii  5:29.10.1-1~ubuntu.26.04~resolute\n"
	for i, planted := range []bool{true, false, true} {
		if planted {
			plant()
		}
		var log strings.Builder
		if err := s.updateDocker(t.Context(), &log, FamilyApt, ""); err != nil {
			t.Fatalf("update %d: %v", i, err)
		}
		if s.exists(dockerNuke) {
			t.Fatalf("update %d left %s", i, dockerNuke)
		}
		if strings.Contains(log.String(), "Warning:") {
			t.Fatalf("update %d: %s", i, log.String())
		}
	}
}

func TestAptRunsLeaveServicesRunning(t *testing.T) {
	t.Setenv("NEEDRESTART_MODE", "a")
	last := ""
	for _, v := range hostEnv() {
		if strings.HasPrefix(v, "NEEDRESTART_MODE=") {
			last = v
		}
	}
	if last != "NEEDRESTART_MODE=l" {
		t.Fatalf("host env ends with %q, want list mode", last)
	}
	unit := strings.Join(unitArgs("apt-get"), " ")
	if !strings.Contains(unit, "-E NEEDRESTART_MODE=l") || strings.Contains(unit, "NEEDRESTART_MODE=a") {
		t.Fatalf("unit args: %s", unit)
	}
}
