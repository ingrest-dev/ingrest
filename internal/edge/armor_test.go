package edge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/engine"
)

type fakeArmor struct {
	tries  int
	reason string
	loads  [][]byte
	fail   func(profile []byte) error
	loaded bool
	saved  []byte
}

func (f *fakeArmor) Unavailable(context.Context) string { return f.reason }

func (f *fakeArmor) Saved() []byte { return f.saved }

func (f *fakeArmor) Load(_ context.Context, profile []byte) error {
	f.tries++
	if f.fail != nil {
		if err := f.fail(profile); err != nil {
			return err
		}
	}
	f.loads = append(f.loads, profile)
	f.loaded, f.saved = true, profile
	return nil
}

func (f *fakeArmor) Loaded() bool { return f.loaded }

func (f *fakeArmor) Unload(context.Context) error {
	f.loaded, f.saved = false, nil
	return nil
}

func (f *fakeArmor) last() string {
	if len(f.loads) == 0 {
		return ""
	}
	return string(f.loads[len(f.loads)-1])
}

type armorRig struct {
	m      *Manager
	rt     *fakeRuntime
	fa     *fakeEdge
	armor  *fakeArmor
	board  *drift.Board
	api    *imageAPI
	spec   engine.ContainerSpec
	bundle Bundle
}

func newArmorRig(t *testing.T, armor *fakeArmor, security ...string) *armorRig {
	t.Helper()
	r := &armorRig{rt: newFakeRuntime(engine.Docker), armor: armor, board: drift.New()}
	r.api = newImageAPI(t)
	r.api.security = security
	r.rt.api = r.api.cli
	r.m, _ = newTestManager(t, r.rt)
	r.m.SetArmor(armor)
	r.m.SetDrift(r.board)
	r.fa = serveFakeEdge(t, r.m.paths.APISocket)
	r.rt.onStart = func(spec engine.ContainerSpec) {
		r.spec = spec
		r.fa.loaded.Store(r.m.CurrentVersion())
		r.fa.healthy.Store(true)
	}
	r.rt.onSignal = func() { r.fa.loaded.Store(r.m.CurrentVersion()) }
	r.bundle = r.siteBundle("a", r.m.paths.Sites+"/a/public")
	r.m.SetSource(func(context.Context) (Bundle, []byte, error) { return r.bundle, []byte(`[]`), nil })
	if _, err := r.m.Deploy(t.Context(), io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *armorRig) siteBundle(site string, dirs ...string) Bundle {
	b := bundleOf("server {\n    root " + strings.Join(dirs, ";\n    root ") + ";\n}\n")
	b.Reads = []SiteRead{{Site: site, Dirs: dirs}}
	return b
}

func (r *armorRig) apply(t *testing.T, b Bundle) error {
	t.Helper()
	prev := r.bundle
	r.bundle = b
	_, err := r.m.Apply(t.Context(), b, Meta{Actor: "test"}, nil)
	if err != nil {
		r.bundle = prev
	}
	return err
}

func (r *armorRig) driftCode() string {
	for _, it := range r.board.List() {
		if it.Key == driftArmor {
			return it.Code
		}
	}
	return ""
}

func (r *armorRig) stop() {
	r.rt.mu.Lock()
	r.rt.byName(ContainerName).Running = false
	r.rt.mu.Unlock()
	r.fa.healthy.Store(false)
}

func armored(spec engine.ContainerSpec) bool {
	return slices.Contains(spec.SecurityOpt, "apparmor="+ProfileName)
}

func (r *armorRig) invariants(t *testing.T, step string) {
	t.Helper()
	k := r.m.KernelStatus(t.Context())
	if k.State != KernelActive {
		t.Fatalf("%s: kernel %+v", step, k)
	}
	if !armored(r.spec) || r.m.Outdated(t.Context()) {
		t.Fatalf("%s: container spec %v outdated %v", step, r.spec.SecurityOpt, r.m.Outdated(t.Context()))
	}
	if !r.armor.loaded || r.armor.last() != string(r.armor.saved) {
		t.Fatalf("%s: the file on disk is not the loaded profile", step)
	}
	want := string(r.m.profileFor(armorInput{reads: r.bundle.Reads}))
	if r.armor.last() != want {
		t.Fatalf("%s: loaded profile is not the one of the applied bundle", step)
	}
	for _, b := range r.bundle.Reads {
		for _, d := range b.Dirs {
			if !strings.Contains(r.armor.last(), escapeGlob(d)+"{,/**}") {
				t.Fatalf("%s: profile misses %s", step, d)
			}
		}
	}
}

func TestArmorUnavailableKeepsDockerDefault(t *testing.T) {
	cases := []struct {
		name     string
		armor    *fakeArmor
		security []string
		reason   string
	}{
		{"lxc", &fakeArmor{reason: "the panel runs in a container (lxc)"}, []string{"name=apparmor"}, "lxc"},
		{"docker", &fakeArmor{}, []string{"name=seccomp,profile=builtin"}, "Docker runs without AppArmor"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newArmorRig(t, c.armor, c.security...)
			if armored(r.spec) || len(r.spec.SecurityOpt) != 0 {
				t.Fatalf("security opts %v", r.spec.SecurityOpt)
			}
			k := r.m.KernelStatus(t.Context())
			if k.State != KernelUnavailable || !strings.Contains(k.Reason, c.reason) {
				t.Fatalf("kernel %+v", k)
			}
			if err := r.apply(t, r.siteBundle("b", r.m.paths.Sites+"/b/public")); err != nil {
				t.Fatal(err)
			}
			r.m.refreshArmor(t.Context())
			if len(c.armor.loads) != 0 || r.driftCode() != "" || r.m.Outdated(t.Context()) {
				t.Fatalf("loads %d drift %q outdated %v", len(c.armor.loads), r.driftCode(), r.m.Outdated(t.Context()))
			}
		})
	}
}

func TestArmorEditSequence(t *testing.T) {
	fa := &fakeArmor{}
	r := newArmorRig(t, fa, "name=apparmor", "name=seccomp,profile=builtin")
	sites := r.m.paths.Sites
	r.invariants(t, "deploy")

	step := func(name string, b Bundle, wantLoads int, reload bool) {
		t.Helper()
		signals := r.rt.signals.Load()
		if err := r.apply(t, b); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		r.invariants(t, name)
		if len(fa.loads) != wantLoads {
			t.Fatalf("%s: %d loads, want %d", name, len(fa.loads), wantLoads)
		}
		if got := r.rt.signals.Load() != signals; got != reload {
			t.Fatalf("%s: reload %v, want %v", name, got, reload)
		}
	}
	step("root changed", r.siteBundle("a", sites+"/a/web"), 2, true)
	if strings.Contains(fa.last(), sites+"/a/public") {
		t.Fatal("old root still readable")
	}
	step("same bundle", r.siteBundle("a", sites+"/a/web"), 2, false)
	widened := r.siteBundle("a", sites+"/a/web")
	widened.Reads[0].Dirs = append(widened.Reads[0].Dirs, sites+"/a/storage")
	step("same config, wider reads", widened, 3, true)
	step("same config again", widened, 3, false)
	step("narrowed back", r.siteBundle("a", sites+"/a/web"), 4, true)

	broken := errors.New("parser: syntax error")
	fa.fail = func(p []byte) error {
		if bytes.Contains(p, []byte(sites+"/a/new{,/**}")) {
			return broken
		}
		return nil
	}
	version := r.m.CurrentVersion()
	err := r.apply(t, r.siteBundle("a", sites+"/a/new"))
	if !errors.Is(err, broken) || !errors.Is(err, ErrKernelRules) || !strings.Contains(err.Error(), armorHint) {
		t.Fatalf("a failed load must fail the apply: %v", err)
	}
	if r.m.CurrentVersion() != version {
		t.Fatal("the config of a failed load was activated")
	}
	r.invariants(t, "failed load keeps the old rules")
	r.m.refreshArmor(t.Context())
	if len(fa.loads) != 4 || fa.tries != 5 {
		t.Fatalf("the watchdog loaded the rejected bundle: loads %d tries %d", len(fa.loads), fa.tries)
	}
	fa.fail = nil
	step("load works again", r.siteBundle("a", sites+"/a/new"), 5, true)

	before := fa.last()
	var atSignal []string
	r.rt.onSignal = func() { atSignal = append(atSignal, fa.last()) }
	r.m.timeout = 300 * time.Millisecond
	if err := r.apply(t, r.siteBundle("a", sites+"/a/rolled")); !errors.Is(err, ErrActivation) {
		t.Fatalf("got %v", err)
	}
	if len(atSignal) != 2 || atSignal[0] == before || atSignal[1] != before {
		t.Fatal("the rollback reload ran before the old profile was back")
	}
	r.rt.onSignal = func() { r.fa.loaded.Store(r.m.CurrentVersion()) }
	r.m.timeout = 2 * time.Second
	r.invariants(t, "after rollback")
	loads := len(fa.loads)
	r.m.refreshArmor(t.Context())
	if len(fa.loads) != loads {
		t.Fatal("the watchdog loaded the profile of a rolled back apply")
	}

	fa.loaded = false
	r.m.refreshArmor(t.Context())
	r.invariants(t, "lost profile loaded again by the watchdog")

	if err := r.m.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	if fa.loaded || fa.saved != nil {
		t.Fatal("profile kept after the web server was removed")
	}
}

func TestArmorLoadFailureFailsDeploy(t *testing.T) {
	fa := &fakeArmor{}
	r := newArmorRig(t, fa, "name=apparmor")
	broken := errors.New("parser missing features")
	fa.loaded, fa.saved = false, nil
	fa.fail = func([]byte) error { return broken }
	if _, err := r.m.Deploy(t.Context(), io.Discard, "test"); !errors.Is(err, broken) {
		t.Fatalf("deploy without loaded rules: %v", err)
	}
	if k := r.m.KernelStatus(t.Context()); k.State != KernelError {
		t.Fatalf("kernel %+v", k)
	}
	k, err := r.m.SetKernel(t.Context(), true, Meta{Actor: "test"})
	if err != nil || k.State != KernelOff || armored(r.spec) {
		t.Fatalf("rules off with a broken parser: %+v %v spec %v", k, err, r.spec.SecurityOpt)
	}
	if err := r.apply(t, r.siteBundle("b", r.m.paths.Sites+"/b/public")); err != nil {
		t.Fatalf("apply with the rules off: %v", err)
	}
	fa.fail = nil
	if _, err := r.m.SetKernel(t.Context(), false, Meta{Actor: "test"}); err != nil {
		t.Fatal(err)
	}
	r.invariants(t, "rules back on")
}

func TestArmorProfileLoadedBeforeAStart(t *testing.T) {
	fa := &fakeArmor{}
	r := newArmorRig(t, fa, "name=apparmor")
	r.rt.startErr = func(spec engine.ContainerSpec) error {
		if armored(spec) && !fa.loaded {
			return errors.New("unable to apply apparmor profile")
		}
		return nil
	}

	r.stop()
	fa.loaded = false
	if down, err := r.m.restartIfDown(t.Context()); !down || err != nil {
		t.Fatalf("down %v err %v", down, err)
	}
	r.invariants(t, "restarted")

	r.stop()
	fa.loaded = false
	broken := errors.New("parser missing features")
	fa.fail = func([]byte) error { return broken }
	if _, err := r.m.restartIfDown(t.Context()); !errors.Is(err, broken) {
		t.Fatalf("got %v", err)
	}
	pulled := len(r.rt.pulled)
	var out strings.Builder
	if _, err := r.m.Repair(t.Context(), &out, "test"); !errors.Is(err, broken) {
		t.Fatalf("repair with a broken parser: %v", err)
	}
	if len(r.rt.pulled) != pulled || strings.Contains(out.String(), "to pull it again") {
		t.Fatalf("repair dropped the image for a kernel rules failure:\n%s", out.String())
	}
	fa.fail = nil
	if _, err := r.m.Repair(t.Context(), &out, "test"); err != nil {
		t.Fatal(err)
	}
	r.invariants(t, "repaired")
}

func TestArmorKeptWhenDockerDoesNotAnswer(t *testing.T) {
	r := &armorRig{rt: newFakeRuntime(engine.Docker), armor: &fakeArmor{}}
	r.api = newImageAPI(t)
	r.api.security = []string{"name=apparmor"}
	r.api.infoFail = true
	r.rt.api = r.api.cli
	r.m, _ = newTestManager(t, r.rt)
	r.m.SetArmor(r.armor)
	if !r.m.armored(t.Context(), Settings{}) {
		t.Fatal("a failed Docker info call takes the profile off the container")
	}
	if r.m.aa.reason.Load() != nil {
		t.Fatal("a failed Docker info call was cached")
	}
	r.api.infoFail = false
	if !r.m.armored(t.Context(), Settings{}) || r.m.aa.reason.Load() == nil {
		t.Fatal("availability not decided once Docker answers")
	}
}

func TestArmorSwitchOffAndOn(t *testing.T) {
	fa := &fakeArmor{}
	r := newArmorRig(t, fa, "name=apparmor")
	ctx := t.Context()
	meta := Meta{Actor: "test"}
	k, err := r.m.SetKernel(ctx, true, meta)
	if err != nil {
		t.Fatal(err)
	}
	if k.State != KernelOff || armored(r.spec) || r.m.Outdated(ctx) {
		t.Fatalf("off: kernel %+v spec %v", k, r.spec.SecurityOpt)
	}
	loads := len(fa.loads)
	if err := r.apply(t, r.siteBundle("a", r.m.paths.Sites+"/a/web")); err != nil {
		t.Fatal(err)
	}
	r.m.refreshArmor(ctx)
	if r.m.KernelStatus(ctx).State != KernelOff || armored(r.spec) || len(fa.loads) != loads {
		t.Fatal("rules touched while off")
	}
	if _, err := r.m.SetKernel(ctx, true, meta); err != nil {
		t.Fatal(err)
	}
	k, err = r.m.SetKernel(ctx, false, meta)
	if err != nil || k.State != KernelActive {
		t.Fatalf("on: kernel %+v %v", k, err)
	}
	r.invariants(t, "on again")
	s, err := r.m.Settings(ctx)
	if err != nil || s.Kernel.Off {
		t.Fatalf("settings %+v %v", s.Kernel, err)
	}
}

func TestArmorSwitchFailureKeepsState(t *testing.T) {
	fa := &fakeArmor{}
	r := newArmorRig(t, fa, "name=apparmor")
	r.rt.createErr = errors.New("create failed")
	if _, err := r.m.SetKernel(t.Context(), true, Meta{Actor: "test"}); err == nil {
		t.Fatal("switch succeeded without a container")
	}
	r.rt.createErr = nil
	if s, _ := r.m.Settings(t.Context()); s.Kernel.Off {
		t.Fatal("failed switch saved off")
	}
	r.invariants(t, "failed switch")
}

func TestArmorSwitchBeforeDeploy(t *testing.T) {
	m, _ := newTestManager(t, newFakeRuntime(engine.Docker))
	m.SetArmor(&fakeArmor{})
	k, err := m.SetKernel(t.Context(), true, Meta{Actor: "test"})
	if err != nil || k.State != KernelOff {
		t.Fatalf("off before deploy: %+v %v", k, err)
	}
	k, err = m.SetKernel(t.Context(), false, Meta{Actor: "test"})
	if err != nil || k.State == KernelOff {
		t.Fatalf("on before deploy: %+v %v", k, err)
	}
}

func TestArmorSwitchStoppedContainer(t *testing.T) {
	fa := &fakeArmor{}
	r := newArmorRig(t, fa, "name=apparmor")
	r.stop()
	if _, err := r.m.SetKernel(t.Context(), true, Meta{Actor: "test"}); !errors.Is(err, ErrNotDeployed) {
		t.Fatalf("got %v", err)
	}
	if s, _ := r.m.Settings(t.Context()); s.Kernel.Off {
		t.Fatal("switch on a stopped container saved off")
	}
}

func TestArmorPendingUntilRedeploy(t *testing.T) {
	fa := &fakeArmor{reason: "apparmor_parser is missing: install the apparmor package"}
	r := newArmorRig(t, fa, "name=apparmor")
	if armored(r.spec) || r.m.KernelStatus(t.Context()).State != KernelUnavailable {
		t.Fatalf("start: %v %+v", r.spec.SecurityOpt, r.m.KernelStatus(t.Context()))
	}
	fa.reason = ""
	if err := r.apply(t, r.bundle); err != nil {
		t.Fatal(err)
	}
	if r.m.KernelStatus(t.Context()).State != KernelUnavailable || len(fa.loads) != 0 {
		t.Fatal("availability changed without a panel restart")
	}
	r.m.aa.reason.Store(nil)
	if !r.m.Outdated(t.Context()) {
		t.Fatal("the container is not outdated once AppArmor is available")
	}
	if err := r.apply(t, r.bundle); err != nil {
		t.Fatal(err)
	}
	if k := r.m.KernelStatus(t.Context()); k.State != KernelPending || armored(r.spec) {
		t.Fatalf("rules loaded, container unarmored: %+v", k)
	}
	if _, err := r.m.Deploy(t.Context(), io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	r.invariants(t, "after deploy")
}

func TestArmorPicksUpNewLinks(t *testing.T) {
	fa := &fakeArmor{}
	r := newArmorRig(t, fa, "name=apparmor")
	base := r.m.paths.Sites + "/a"
	for _, d := range []string{"public", "storage/app/public"} {
		if err := os.MkdirAll(base+"/"+d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.m.refreshArmor(t.Context())
	loads, signals := len(fa.loads), r.rt.signals.Load()
	if err := os.Symlink("../storage/app/public", base+"/public/storage"); err != nil {
		t.Fatal(err)
	}
	r.m.refreshArmor(t.Context())
	if len(fa.loads) != loads+1 || !strings.Contains(fa.last(), base+"/storage/app/public{,/**}") {
		t.Fatalf("a link made after the render is not readable:\n%s", fa.last())
	}
	if r.rt.signals.Load() != signals+1 {
		t.Fatal("no reload after the profile changed")
	}
	r.m.refreshArmor(t.Context())
	if len(fa.loads) != loads+1 || r.rt.signals.Load() != signals+1 {
		t.Fatal("a tick without changes reloaded")
	}
}

func TestArmorRefreshAfterPanelStart(t *testing.T) {
	fa := &fakeArmor{}
	r := newArmorRig(t, fa, "name=apparmor")
	r.m.aa.last.Store(nil)
	fa.loaded = false
	fa.fail = func([]byte) error { return errors.New("parser: syntax error") }
	r.m.refreshArmor(t.Context())
	if r.driftCode() != "edge_apparmor" {
		t.Fatalf("drift %q", r.driftCode())
	}
	fa.fail = nil
	r.m.refreshArmor(t.Context())
	if r.driftCode() != "" || r.m.aa.last.Load() == nil {
		t.Fatalf("drift %q", r.driftCode())
	}
	r.invariants(t, "after panel start")
}

func TestArmorRollbackAfterPanelStart(t *testing.T) {
	fa := &fakeArmor{}
	r := newArmorRig(t, fa, "name=apparmor")
	before := fa.last()
	r.m.aa.last.Store(nil)
	r.rt.onSignal = func() {}
	r.m.timeout = 300 * time.Millisecond
	if err := r.apply(t, r.siteBundle("a", r.m.paths.Sites+"/a/moved")); !errors.Is(err, ErrActivation) {
		t.Fatalf("got %v", err)
	}
	if fa.last() != before || string(fa.saved) != before {
		t.Fatal("a rolled back apply right after a panel start kept the new profile")
	}
	r.rt.onSignal = func() { r.fa.loaded.Store(r.m.CurrentVersion()) }
	r.m.timeout = 2 * time.Second
	r.m.refreshArmor(t.Context())
	r.invariants(t, "watchdog after the rollback")
}

func TestArmorStartsUnderOldRulesWhenLoadFails(t *testing.T) {
	fa := &fakeArmor{}
	r := newArmorRig(t, fa, "name=apparmor")
	r.rt.startErr = func(spec engine.ContainerSpec) error {
		if armored(spec) && !fa.loaded {
			return errors.New("unable to apply apparmor profile")
		}
		return nil
	}
	r.bundle = r.siteBundle("a", r.m.paths.Sites+"/a/new")
	fa.fail = func([]byte) error { return errors.New("parser: syntax error") }
	r.stop()
	if down, err := r.m.restartIfDown(t.Context()); !down || err != nil {
		t.Fatalf("the old rules are loaded, the web server must start: down %v err %v", down, err)
	}
	if !r.rt.byName(ContainerName).Running || r.driftCode() != "edge_apparmor" {
		t.Fatalf("running %v drift %q", r.rt.byName(ContainerName).Running, r.driftCode())
	}
}

func TestArmorLoadRefreshesDenialClasses(t *testing.T) {
	fa := &fakeArmor{}
	r := newArmorRig(t, fa, "name=apparmor", "name=seccomp,profile=builtin")
	now := time.Unix(1_800_000_000, 0)
	r.m.den.now = func() time.Time { return now }
	sites := r.m.paths.Sites
	class := func(site string) string {
		t.Helper()
		p := sites + "/" + site + "/public/.env"
		return r.m.den.class(EdgeDenial{Operation: "open", Mask: "r", Path: p, Site: r.m.den.siteOf(p)})
	}
	steps := []struct {
		name string
		do   func() error
		a, b string
	}{
		{"deploy", func() error { return nil }, DenialHidden, DenialRead},
		{"site b added", func() error {
			b := r.siteBundle("b", sites+"/b/public")
			b.Reads = append(b.Reads, SiteRead{Site: "a", Dirs: []string{sites + "/a/public"}})
			return r.apply(t, b)
		}, DenialHidden, DenialHidden},
		{"site a dropped", func() error { return r.apply(t, r.siteBundle("b", sites+"/b/public")) }, DenialRead, DenialHidden},
		{"rules unloaded", func() error { return r.m.unloadArmor(t.Context()) }, "", ""},
	}
	for _, st := range steps {
		if err := st.do(); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		now = now.Add(time.Second)
		if a, b := class("a"), class("b"); a != st.a || b != st.b {
			t.Fatalf("%s: a %q b %q, want %q %q", st.name, a, b, st.a, st.b)
		}
	}
}

func TestHostArmorRetriesWhenMemoryIsFragmented(t *testing.T) {
	for _, tc := range []struct {
		name              string
		fails, code, runs int
		compacted, ok     bool
	}{
		{"loads at once", 0, 244, 1, false, true},
		{"loads after compaction", 1, 244, 2, true, true},
		{"loads at the last try", 2, 244, 3, true, true},
		{"memory stays short", 9, 244, 3, true, false},
		{"broken profile", 9, 1, 1, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, dir := t.TempDir(), t.TempDir()
			runs, compact := filepath.Join(bin, "runs"), filepath.Join(bin, "compact")
			script := fmt.Sprintf("#!/bin/sh\necho x >> %s\n[ $(wc -l < %s) -gt %d ] && exit 0\necho 'Out of memory' >&2\nexit %d\n",
				runs, runs, tc.fails, tc.code)
			if err := os.WriteFile(filepath.Join(bin, "apparmor_parser"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			h := HostArmor{Dir: dir, Compact: compact}
			err := h.Load(t.Context(), []byte("new"))
			if (err == nil) != tc.ok {
				t.Fatalf("load: %v", err)
			}
			if err != nil && !strings.Contains(err.Error(), "Out of memory") {
				t.Fatalf("the reason is lost: %v", err)
			}
			if got := string(h.Saved()) == "new"; got != tc.ok {
				t.Fatalf("saved %v, want %v", got, tc.ok)
			}
			if data, _ := os.ReadFile(runs); strings.Count(string(data), "x") != tc.runs {
				t.Fatalf("parser runs %q, want %d", data, tc.runs)
			}
			if _, err := os.Stat(compact); (err == nil) != tc.compacted {
				t.Fatalf("compaction: %v", err)
			}
			if left, _ := filepath.Glob(filepath.Join(dir, ".*.new")); len(left) > 0 {
				t.Fatalf("left behind %v", left)
			}
		})
	}
}
