package osupdates

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/runtimes"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
	"github.com/ingrest-dev/ingrest/internal/updlog"
)

type fakeHost struct {
	next      string
	files     map[string][]byte
	calls     []string
	installed bool
	system    string
	failOn    string
	locked    int
	daily     int
	broken    bool
	onRun     func(name string)
}

func newFakeHost(osRelease string) *fakeHost {
	return &fakeHost{files: map[string][]byte{"/etc/os-release": []byte(osRelease)}, system: "1"}
}

const (
	debian13 = "ID=debian\nVERSION_ID=\"13\"\nPRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\n"
	debian12 = "ID=debian\nVERSION_ID=\"12\"\nPRETTY_NAME=\"Debian GNU/Linux 12\"\n"
	ubuntu24 = "ID=ubuntu\nID_LIKE=debian\nVERSION_ID=\"24.04\"\nPRETTY_NAME=\"Ubuntu 24.04\"\n"
	ubuntu26 = "ID=ubuntu\nID_LIKE=debian\nVERSION_ID=\"26.04\"\nPRETTY_NAME=\"Ubuntu 26.04\"\n"
	alma     = "ID=almalinux\nVERSION_ID=\"10\"\nPRETTY_NAME=\"AlmaLinux 10\"\n"
)

func (f *fakeHost) record(name string, args ...string) error {
	line := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, line)
	if strings.Contains(line, "install -y") {
		f.installed = true
	}
	if f.failOn != "" && strings.Contains(line, f.failOn) {
		return errors.New("failed: " + f.failOn)
	}
	return nil
}

func (f *fakeHost) Run(_ context.Context, w io.Writer, name string, args ...string) error {
	if f.onRun != nil {
		f.onRun(name)
	}
	if name == autoBinary && f.locked > 0 {
		f.locked--
		_, _ = io.WriteString(w, "Cache lock can not be acquired, exiting\n")
		return errors.New("exit status 1")
	}
	if name == autoBinary && f.broken {
		f.calls = append(f.calls, strings.Join(append([]string{name}, args...), " "))
		_, _ = io.WriteString(w, "dpkg: error processing package foo (--configure)\n")
		return errors.New("exit status 1")
	}
	if name == autoBinary && f.daily > 0 {
		return errors.New("exit status 1")
	}
	return f.record(name, args...)
}

func (f *fakeHost) Output(_ context.Context, name string, args ...string) ([]byte, error) {
	if err := f.record(name, args...); err != nil {
		return nil, err
	}
	if name == "env" {
		return []byte(f.next), nil
	}
	if name == "systemctl" && slices.Contains(args, "ActiveState") {
		if f.daily > 0 {
			f.daily--
			return []byte("inactive\nactivating\n"), nil
		}
		return []byte("inactive\ninactive\n"), nil
	}
	periodic := f.system
	if file, ok := f.files[AutoFile]; ok {
		if strings.Contains(string(file), `Unattended-Upgrade "0"`) {
			periodic = "0"
		} else {
			periodic = "1"
		}
	}
	return []byte("APT::Periodic::Update-Package-Lists \"1\";\nAPT::Periodic::Unattended-Upgrade \"" + periodic + "\";\n"), nil
}

func (f *fakeHost) LookPath(name string) bool { return name == autoBinary && f.installed }

func (f *fakeHost) ReadFile(path string) ([]byte, error) {
	if d, ok := f.files[path]; ok {
		return d, nil
	}
	return nil, os.ErrNotExist
}

func (f *fakeHost) WriteFile(path string, data []byte) error {
	f.files[path] = data
	return nil
}

func (f *fakeHost) Remove(path string) error {
	delete(f.files, path)
	return nil
}

func (f *fakeHost) ModTime(path string) (time.Time, bool) {
	_, ok := f.files[path]
	return time.Now(), ok
}

func newAutoService(t *testing.T, h *fakeHost) *Service {
	t.Helper()
	st := storetest.Open(t)
	s := NewService(st, &fakeRunner{}, nil)
	s.host, s.lockWait = h, 0
	return s
}

func TestRenderAutoOrigins(t *testing.T) {
	in := OSAutoSettings{Enabled: true, RebootTime: "04:00", RemoveUnused: true}
	for id, want := range map[string]string{"debian": "codename=${distro_codename}-security,label=Debian-Security", "ubuntu": "archive=${distro_codename}-security"} {
		out := string(RenderAuto(id, in))
		if !strings.Contains(out, want) || !strings.Contains(out, "#clear Unattended-Upgrade::Origins-Pattern;") || !strings.Contains(out, "#clear Unattended-Upgrade::Allowed-Origins;") {
			t.Fatalf("%s:\n%s", id, out)
		}
		if strings.Contains(out, "-updates") || strings.Contains(out, "Automatic-Reboot-Time") {
			t.Fatalf("%s must stay security only with no reboot time:\n%s", id, out)
		}
	}
	if out := string(RenderAuto("debian", in)); !strings.Contains(out, "codename=${distro_codename},label=Debian\"") {
		t.Fatalf("Debian moves security fixes into point releases:\n%s", out)
	}
	in.Reboot, in.RebootTime = true, "03:30"
	if out := string(RenderAuto("debian", in)); !strings.Contains(out, `Automatic-Reboot "true"`) || !strings.Contains(out, `Automatic-Reboot-Time "03:30"`) {
		t.Fatal(out)
	}
	if out := string(RenderAuto("debian", OSAutoSettings{})); !strings.Contains(out, `APT::Periodic::Unattended-Upgrade "0"`) || strings.Contains(out, "Origins-Pattern") {
		t.Fatal(out)
	}
}

func TestRenderAutoScopes(t *testing.T) {
	updates := map[string]string{"debian": "origin=Debian,codename=${distro_codename}-updates,label=Debian", "ubuntu": "origin=Ubuntu,archive=${distro_codename}-updates,label=Ubuntu"}
	security := map[string]string{"debian": "codename=${distro_codename}-security,label=Debian-Security", "ubuntu": "archive=${distro_codename}-security"}
	for _, id := range []string{"debian", "ubuntu"} {
		for _, scope := range []string{"", ScopeSecurity, ScopeDistro, ScopeAll} {
			in := OSAutoSettings{Enabled: true, Scope: scope, RebootTime: "04:00", RemoveUnused: true}
			if err := ValidateAuto(in); err != nil {
				t.Fatalf("%s %q: %v", id, scope, err)
			}
			out := string(RenderAuto(id, in))
			all := scope == ScopeAll
			if strings.Contains(out, `"origin=*"`) != all {
				t.Fatalf("%s %q: every origin only for all:\n%s", id, scope, out)
			}
			if !all && !strings.Contains(out, security[id]) {
				t.Fatalf("%s %q lost the security origin:\n%s", id, scope, out)
			}
			if strings.Contains(out, updates[id]) != (scope == ScopeDistro) {
				t.Fatalf("%s %q: -updates only for distro:\n%s", id, scope, out)
			}
			if all && !strings.Contains(out, `"^docker-model-plugin$";`) {
				t.Fatalf("%s: the script also installs the model plugin:\n%s", id, out)
			}
			if all && !strings.Contains(out, `"^containerd[.]io$";`) {
				t.Fatalf("%s: the dot must match only a dot:\n%s", id, out)
			}
			if strings.Contains(out, "Package-Blacklist") != all {
				t.Fatalf("%s %q: Docker packages held only for all:\n%s", id, scope, out)
			}
			for _, p := range runtimes.DockerPackages() {
				if strings.Contains(out, `"^`+heldName.Replace(p)+`$";`) != all {
					t.Fatalf("%s %q: %s hold:\n%s", id, scope, p, out)
				}
			}
			if scope == "" && out != string(RenderAuto(id, OSAutoSettings{Enabled: true, Scope: ScopeSecurity, RebootTime: "04:00", RemoveUnused: true})) {
				t.Fatalf("%s: an empty scope must render as security, older saved settings have none", id)
			}
		}
	}
	if err := ValidateAuto(OSAutoSettings{Scope: "patch", RebootTime: "04:00"}); err == nil {
		t.Fatal("unknown scope accepted")
	}
}

func TestAutoSupportedSystems(t *testing.T) {
	for rel, ok := range map[string]bool{debian12: true, debian13: true, ubuntu24: true, ubuntu26: true, alma: false, "ID=ubuntu\nVERSION_ID=\"22.04\"\n": false, "ID=debian\nVERSION_ID=\"11\"\n": false} {
		h := newFakeHost(rel)
		s := newAutoService(t, h)
		st, err := s.AutoStatus(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if st.Supported != ok {
			t.Fatalf("%q supported %v", rel, st.Supported)
		}
		err = s.SaveAuto(t.Context(), io.Discard, OSAutoSettings{Enabled: true, RebootTime: "04:00"})
		if ok != (err == nil) {
			t.Fatalf("%q save %v", rel, err)
		}
		if !ok && (!errors.Is(err, ErrAutoUnsupported) || h.files[AutoFile] != nil) {
			t.Fatalf("%q must leave the host alone: %v", rel, err)
		}
	}
}

func TestAutoEditSequence(t *testing.T) {
	h := newFakeHost(debian13)
	h.system = "0"
	s := newAutoService(t, h)
	ctx := t.Context()
	on := OSAutoSettings{Enabled: true, RebootTime: "04:00", RemoveUnused: true}
	win := OSAutoSettings{Enabled: true, Reboot: true, RebootTime: "05:00", RemoveUnused: true, Window: true}
	steps := []OSAutoSettings{on, {Enabled: true, Reboot: true, RebootTime: "02:15", RemoveUnused: true}, win, {Enabled: true, RebootTime: "02:15"}, {RebootTime: "02:15"}, win, {RebootTime: "05:00", Window: true}, on}
	for i, in := range steps {
		if err := s.SaveAuto(ctx, io.Discard, in); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		st, err := s.AutoStatus(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if st.Settings != in || !st.Managed || st.Changed || st.Active != in.Enabled || !st.Installed {
			t.Fatalf("step %d: %+v", i, st)
		}
		file := string(h.files[AutoFile])
		if file != string(RenderAuto("debian", in)) {
			t.Fatalf("step %d file:\n%s", i, file)
		}
		timer := strings.Contains(file, `Unattended-Upgrade "1"`)
		if in.Enabled && timer == in.Window || in.Enabled != strings.Contains(file, "Origins-Pattern") {
			t.Fatalf("step %d: window %v, file:\n%s", i, in.Window, file)
		}
	}
	installs := 0
	for _, c := range h.calls {
		if strings.Contains(c, "install -y") {
			installs++
		}
	}
	if installs != 1 {
		t.Fatalf("package must install once, got %d", installs)
	}
}

func TestAutoFollowsSystemUntilSaved(t *testing.T) {
	h := newFakeHost(debian13)
	h.installed = true
	s := newAutoService(t, h)
	st, err := s.AutoStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !st.Active || !st.Settings.Enabled || st.Managed || st.Changed {
		t.Fatalf("%+v", st)
	}
}

func TestAutoFailedCheckRestores(t *testing.T) {
	for _, step := range []string{"--dry-run", "enable --now"} {
		h := newFakeHost(ubuntu24)
		s := newAutoService(t, h)
		ctx := t.Context()
		first := OSAutoSettings{Enabled: true, RebootTime: "04:00"}
		if err := s.SaveAuto(ctx, io.Discard, first); err != nil {
			t.Fatal(err)
		}
		before := slices.Clone(h.files[AutoFile])
		h.failOn = step
		if err := s.SaveAuto(ctx, io.Discard, OSAutoSettings{Enabled: true, Reboot: true, RebootTime: "01:00"}); err == nil {
			t.Fatal("the check must fail")
		}
		h.failOn = ""
		st, err := s.AutoStatus(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if string(h.files[AutoFile]) != string(before) || st.Settings != first || st.Changed {
			t.Fatalf("%s: %+v\n%s", step, st, h.files[AutoFile])
		}
	}

	h := newFakeHost(debian12)
	h.failOn = "--dry-run"
	s := newAutoService(t, h)
	if err := s.SaveAuto(t.Context(), io.Discard, OSAutoSettings{Enabled: true, RebootTime: "04:00"}); err == nil {
		t.Fatal("the check must fail")
	}
	if _, ok := h.files[AutoFile]; ok {
		t.Fatal("a first failed save must remove the file")
	}
}

func TestAutoWaitsForAptLock(t *testing.T) {
	h := newFakeHost(debian12)
	h.locked = 3
	s := newAutoService(t, h)
	in := OSAutoSettings{Enabled: true, RebootTime: "04:00"}
	if err := s.SaveAuto(t.Context(), io.Discard, in); err != nil {
		t.Fatal(err)
	}
	if h.locked != 0 || h.files[AutoFile] == nil {
		t.Fatalf("%d %s", h.locked, h.files[AutoFile])
	}
	h.locked = lockRetries + 2
	if err := s.SaveAuto(t.Context(), io.Discard, OSAutoSettings{Enabled: true, Reboot: true, RebootTime: "01:00"}); err == nil {
		t.Fatal("a lock that stays must fail")
	}
	if string(h.files[AutoFile]) != string(RenderAuto("debian", in)) {
		t.Fatal("a failed save must restore the file")
	}
	h.locked, h.daily = 1, 2
	if err := s.SaveAuto(t.Context(), io.Discard, OSAutoSettings{Enabled: true, Scope: ScopeDistro, RebootTime: "04:00"}); err != nil {
		t.Fatalf("the apt timer run took the unattended-upgrades lock after the cache lock: %v", err)
	}
	if h.locked != 0 || h.daily != 0 {
		t.Fatalf("not retried: %d %d", h.locked, h.daily)
	}
	h.failOn, h.calls = autoBinary+" --dry-run", nil
	if err := s.SaveAuto(t.Context(), io.Discard, OSAutoSettings{Enabled: true, RebootTime: "04:00"}); err == nil {
		t.Fatal("a real dry-run failure with apt idle must fail at once")
	}
	if n := strings.Count(strings.Join(h.calls, "\n"), autoBinary+" --dry-run"); n != 1 {
		t.Fatalf("dry run ran %d times with apt idle", n)
	}
	h.failOn, h.calls, h.broken, h.daily = "", nil, true, 5
	if err := s.SaveAuto(t.Context(), io.Discard, OSAutoSettings{Enabled: true, RebootTime: "04:00"}); err == nil {
		t.Fatal("a package failure must fail")
	}
	if n := strings.Count(strings.Join(h.calls, "\n"), autoBinary+" --dry-run"); n != 1 {
		t.Fatalf("a package failure while the apt timer runs was retried: %d runs", n)
	}
}

func TestRunAutoWithBusyCheck(t *testing.T) {
	h := newFakeHost(debian13)
	h.installed = true
	s := newAutoService(t, h)
	s.checking = true
	h.locked = 2
	if err := s.RunAuto(t.Context(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(h.calls, func(c string) bool { return c == autoBinary+" -v" }) {
		t.Fatalf("%v", h.calls)
	}
	h.installed = false
	if err := s.RunAuto(t.Context(), io.Discard); !errors.Is(err, ErrAutoOff) {
		t.Fatal(err)
	}
}

func TestChecksWaitForTheUnattendedRun(t *testing.T) {
	h := newFakeHost(debian13)
	h.installed = true
	s := newAutoService(t, h)
	var during []error
	h.onRun = func(string) {
		_, err := s.Check(t.Context())
		during = append(during, err)
	}
	if err := s.RunAuto(t.Context(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if len(during) < 2 || slices.ContainsFunc(during, func(err error) bool { return !errors.Is(err, ErrBusy) }) {
		t.Fatalf("checks during the run: %v", during)
	}
	h.onRun = nil
	if _, err := s.Check(t.Context()); err != nil {
		t.Fatalf("check after the run: %v", err)
	}
}

func TestAptBusy(t *testing.T) {
	for text, want := range map[string]bool{
		"E: Could not get lock /var/lib/apt/lists/lock. It is held by process 2316": true,
		"Cache lock can not be acquired, exiting":                                   true,
		"Lock could not be acquired (another package manager running?)":             true,
		"E: Unable to lock directory /var/lib/apt/lists/":                           true,
		"dpkg: error processing package libblockdev3 (--configure)":                 false,
		"Clock skew detected": false,
	} {
		if aptBusy(text) != want {
			t.Fatalf("%q", text)
		}
	}
}

func TestRunAutoFailureIsNotRepeated(t *testing.T) {
	h := newFakeHost(debian13)
	h.installed = true
	h.failOn = autoBinary + " -v"
	s := newAutoService(t, h)
	if err := s.RunAuto(t.Context(), io.Discard); err == nil {
		t.Fatal("the failure must surface")
	}
	runs := 0
	for _, c := range h.calls {
		if c == autoBinary+" -v" {
			runs++
		}
	}
	if runs != 1 {
		t.Fatalf("a real failure ran %d times", runs)
	}
}

func TestAutoFileRemovedIsDrift(t *testing.T) {
	h := newFakeHost(debian13)
	s := newAutoService(t, h)
	board := drift.New()
	s.SetDrift(board)
	ctx := t.Context()
	if err := s.SaveAuto(ctx, io.Discard, OSAutoSettings{Enabled: true, RebootTime: "04:00"}); err != nil {
		t.Fatal(err)
	}
	delete(h.files, AutoFile)
	s.watchAuto(ctx)
	if l := board.List(); len(l) != 1 {
		t.Fatalf("%+v", l)
	}
	st, err := s.AutoStatus(ctx)
	if err != nil || !st.Changed || st.Managed {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestAutoNeverRemovesAllOrphans(t *testing.T) {
	for _, on := range []bool{true, false} {
		out := string(RenderAuto("debian", OSAutoSettings{Enabled: true, RebootTime: "04:00", RemoveUnused: on}))
		if !strings.Contains(out, `Remove-Unused-Dependencies "false"`) {
			t.Fatal(out)
		}
		if strings.Contains(out, `Remove-Unused-Kernel-Packages "true"`) != on {
			t.Fatal(out)
		}
	}
}

func TestAutoTaskRefreshesAfterRun(t *testing.T) {
	h := newFakeHost(debian13)
	s := newAutoService(t, h)
	r := s.run.(*fakeRunner)
	ctx := t.Context()
	if err := s.AutoTask().Run(ctx, false); err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 0 {
		t.Fatalf("no log, no check: %v", r.calls)
	}
	if _, err := s.Check(ctx); err != nil {
		t.Fatal(err)
	}
	r.calls = nil
	h.files[AutoLog] = []byte("x")
	s.now = func() time.Time { return time.Now().Add(-time.Hour) }
	if _, err := s.Check(ctx); err != nil {
		t.Fatal(err)
	}
	r.calls = nil
	if err := s.AutoTask().Run(ctx, false); err != nil {
		t.Fatal(err)
	}
	if len(r.calls) == 0 {
		t.Fatal("a newer log must trigger a check")
	}
}

func TestAutoBadTime(t *testing.T) {
	s := newAutoService(t, newFakeHost(debian13))
	for _, v := range []string{"", "4:00", "24:00", "12:60", `04:00"; x`} {
		if err := s.SaveAuto(t.Context(), io.Discard, OSAutoSettings{RebootTime: v}); err == nil {
			t.Fatalf("%q accepted", v)
		}
	}
}

func TestAutoDrift(t *testing.T) {
	h := newFakeHost(debian13)
	s := newAutoService(t, h)
	board := drift.New()
	s.SetDrift(board)
	ctx := t.Context()
	in := OSAutoSettings{Enabled: true, RebootTime: "04:00"}
	if err := s.SaveAuto(ctx, io.Discard, in); err != nil {
		t.Fatal(err)
	}
	s.watchAuto(ctx)
	if len(board.List()) != 0 {
		t.Fatal("no drift expected")
	}
	h.files[AutoFile] = append(h.files[AutoFile], []byte("// edit\n")...)
	s.watchAuto(ctx)
	if l := board.List(); len(l) != 1 || l[0].Code != "os_auto" {
		t.Fatalf("%+v", l)
	}
	if err := s.SaveAuto(ctx, io.Discard, in); err != nil {
		t.Fatal(err)
	}
	if len(board.List()) != 0 {
		t.Fatal("a save must clear the drift")
	}
}

func TestParseAutoLog(t *testing.T) {
	at, pkgs, failure := ParseAutoLog([]byte(`2026-10-30 06:59:42,000 INFO Starting unattended upgrades script
2026-10-30 06:59:42,100 ERROR old failure
2026-10-31 06:49:28,230 INFO Starting unattended upgrades script
2026-10-31 06:49:28,400 INFO Packages that will be upgraded: bash libc6
2026-10-31 06:49:29,000 INFO All upgrades installed
`))
	if at == nil || at.Day() != 31 || !slices.Equal(pkgs, []string{"bash", "libc6"}) || failure != "" {
		t.Fatalf("%v %v %q", at, pkgs, failure)
	}
	at, pkgs, _ = ParseAutoLog([]byte(`2026-10-30 06:59:42,000 INFO Starting unattended upgrades script
2026-10-30 06:59:43,000 INFO Packages that will be upgraded: bash
2026-10-31 06:49:28,230 INFO Starting unattended upgrades script
2026-10-31 06:49:28,231 INFO The list of kept packages can't be calculated in dry-run mode.
2026-10-31 06:49:28,400 INFO Packages that will be upgraded: curl
`))
	if at == nil || at.Day() != 30 || !slices.Equal(pkgs, []string{"bash"}) {
		t.Fatalf("a dry run must not count: %v %v", at, pkgs)
	}
	_, _, failure = ParseAutoLog([]byte(`2026-10-31 06:49:28,230 INFO Starting unattended upgrades script
2026-10-31 06:49:28,300 ERROR failed to read deb file /var/lib/apt/lists/auxfiles/x (E:Invalid archive signature)
2026-10-31 06:49:29,000 INFO All upgrades installed
`))
	if failure != "" {
		t.Fatalf("a finished run is not a failure: %q", failure)
	}
	if at, pkgs, _ := ParseAutoLog(nil); at != nil || len(pkgs) != 0 {
		t.Fatal("empty log")
	}
}

func TestParseAutoLogSkipsDownloadPass(t *testing.T) {
	install := `2026-11-01 06:39:23,956 INFO Starting unattended upgrades script
2026-11-01 06:39:24,415 INFO No packages found that can be upgraded unattended and no pending auto-removals
`
	download := `2026-11-01 11:50:29,600 INFO Starting unattended upgrades script
2026-11-01 11:50:29,601 INFO Initial whitelist (not strict): 
`
	for _, data := range []string{install + download, install + download + download} {
		at, _, _ := ParseAutoLog([]byte(data))
		if at == nil || at.Hour() != 6 {
			t.Fatalf("a download pass must not count: %v", at)
		}
	}
	if at, _, _ := ParseAutoLog([]byte(download)); at != nil {
		t.Fatalf("only a download pass: %v", at)
	}
	at, pkgs, _ := ParseAutoLog([]byte(install + download + `2026-11-02 06:10:00,000 INFO Starting unattended upgrades script
2026-11-02 06:10:01,000 INFO Packages that will be upgraded: vim
2026-11-02 06:10:09,000 INFO All upgrades installed
`))
	if at == nil || at.Day() != 2 || !slices.Equal(pkgs, []string{"vim"}) {
		t.Fatalf("%v %v", at, pkgs)
	}
}

func TestNextRunFollowsAutoUpdates(t *testing.T) {
	h := newFakeHost(debian13)
	h.next = "Mon 2026-11-02 06:08:28 UTC\n"
	h.installed = true
	s := newAutoService(t, h)
	ctx := t.Context()
	for i, step := range []struct {
		enabled bool
		window  bool
		want    bool
	}{{true, false, true}, {false, false, false}, {true, true, false}, {true, false, true}} {
		if err := s.SaveAuto(ctx, io.Discard, OSAutoSettings{Enabled: step.enabled, RebootTime: "04:00", RemoveUnused: true, Window: step.window}); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		st, err := s.AutoStatus(ctx)
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if (st.NextRun != nil) != step.want {
			t.Fatalf("step %d: enabled %v, next %v", i, step.enabled, st.NextRun)
		}
	}
}

func TestParseNextRun(t *testing.T) {
	at := parseNextRun([]byte("Mon 2026-11-02 06:08:28 UTC\n"))
	if at == nil || !at.Equal(time.Date(2026, 11, 2, 6, 8, 28, 0, time.UTC)) {
		t.Fatalf("%v", at)
	}
	for _, raw := range []string{"", "\n", "n/a"} {
		if parseNextRun([]byte(raw)) != nil {
			t.Fatalf("%q gave a time", raw)
		}
	}
}

func TestRebootHoldSequence(t *testing.T) {
	h := newFakeHost(debian13)
	s := newAutoService(t, h)
	ctx := t.Context()
	held := false
	s.SetRebootHeld(func(context.Context) bool { return held })
	file := func() string { return string(h.files[AutoFile]) }
	check := func(step string, reboot, isHeld, changed bool) {
		t.Helper()
		st, err := s.AutoStatus(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(file(), `Automatic-Reboot "true"`); got != reboot {
			t.Fatalf("%s: file reboots %v, want %v:\n%s", step, got, reboot, file())
		}
		if st.RebootHeld != isHeld || st.Changed != changed || !st.Settings.Reboot {
			t.Fatalf("%s: status %+v", step, st)
		}
	}
	in := OSAutoSettings{Enabled: true, Reboot: true, RebootTime: "03:00", RemoveUnused: true}
	if err := s.SaveAuto(ctx, io.Discard, in); err != nil {
		t.Fatal(err)
	}
	check("saved with reboot", true, false, false)

	held = true
	check("reboot job created, not applied yet", true, true, true)
	s.ApplyHold(ctx)
	check("reboot job created", false, true, false)
	if err := s.SaveAuto(ctx, io.Discard, in); err != nil {
		t.Fatal(err)
	}
	check("saved again while held", false, true, false)

	held = false
	s.ApplyHold(ctx)
	check("reboot job deleted", true, false, false)

	held = true
	h.files[AutoFile] = append(h.files[AutoFile], []byte("// hand edit\n")...)
	s.ApplyHold(ctx)
	if !strings.Contains(file(), "hand edit") {
		t.Fatal("a hand-edited file was rewritten")
	}
	check("hand edit is drift", true, true, true)
}

type memHistory struct{ rows []updlog.UpdateEntry }

func (m *memHistory) Record(_ context.Context, e updlog.UpdateEntry) { m.rows = append(m.rows, e) }

func autoRun(at, body string) string {
	return at + ",100 INFO Starting unattended upgrades script\n" + body
}

func TestOSHistoryRecordsEachFinishedRunOnce(t *testing.T) {
	h := newFakeHost(debian13)
	s := newAutoService(t, h)
	hist := &memHistory{}
	s.SetHistory(hist)
	now := time.Now()
	s.now = func() time.Time { return now.Add(time.Hour) }
	ok1 := autoRun("2026-11-18 04:00:01", "2026-11-18 04:00:02,100 INFO Packages that will be upgraded: libc6 openssl\n2026-11-18 04:01:00,100 INFO All upgrades installed\n")
	none := autoRun("2026-11-19 04:00:01", "2026-11-19 04:00:02,100 INFO No packages found that can be upgraded unattended and no pending auto-removals\n")
	fail := autoRun("2026-11-20 04:00:01", "2026-11-20 04:00:02,100 INFO Packages that will be upgraded: curl\n2026-11-20 04:00:03,100 ERROR dpkg lock is held\n")
	steps := []struct {
		name string
		log  string
		busy bool
		want []string
	}{
		{"no log yet", "", false, nil},
		{"run still writing", ok1, true, nil},
		{"first run settled", ok1, false, []string{"ok libc6 openssl"}},
		{"same run seen again", ok1, false, []string{"ok libc6 openssl"}},
		{"nothing to install", ok1 + none, false, []string{"ok libc6 openssl"}},
		{"failed run", ok1 + none + fail, false, []string{"ok libc6 openssl", "fail curl"}},
		{"restart sees the log again", ok1 + none + fail, false, []string{"ok libc6 openssl", "fail curl"}},
		{"log rotated", "", false, []string{"ok libc6 openssl", "fail curl"}},
	}
	for _, st := range steps {
		if st.log == "" {
			delete(h.files, AutoLog)
		} else {
			h.files[AutoLog] = []byte(st.log)
		}
		if st.busy {
			s.now = func() time.Time { return now }
		} else {
			s.now = func() time.Time { return now.Add(time.Hour) }
		}
		s.recordRun(t.Context())
		var got []string
		for _, e := range hist.rows {
			if e.Kind != updlog.KindOS || e.Actor != "auto" {
				t.Fatalf("%s: %+v", st.name, e)
			}
			r := e.Result
			if r == "" {
				r = updlog.ResultOK
			}
			got = append(got, r+" "+e.To)
		}
		if !slices.Equal(got, st.want) {
			t.Fatalf("%s: history %q, want %q", st.name, got, st.want)
		}
	}
	if hist.rows[1].Error != "dpkg lock is held" {
		t.Fatalf("failure text: %+v", hist.rows[1])
	}
}
