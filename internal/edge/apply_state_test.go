package edge

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type applyRig struct {
	m  *Manager
	rt *fakeRuntime
	fa *fakeEdge
}

func newApplyRig(t *testing.T) *applyRig {
	t.Helper()
	rt := newFakeRuntime(engine.Docker)
	m, _ := newTestManager(t, rt)
	fa := serveFakeEdge(t, m.paths.APISocket)
	rt.onStart = func(engine.ContainerSpec) {
		fa.loaded.Store(m.CurrentVersion())
		fa.healthy.Store(true)
	}
	bundle := Bundle{Files: map[string][]byte{"http.d/a.conf": []byte("server {\n}\n")}}
	m.SetSource(func(context.Context) (Bundle, []byte, error) { return bundle, []byte(`[]`), nil })
	if _, err := m.Deploy(t.Context(), io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	return &applyRig{m: m, rt: rt, fa: fa}
}

func bundleOf(text string) Bundle {
	return Bundle{Files: map[string][]byte{"http.d/a.conf": []byte(text)}}
}

func setKey(key, value string) Commit {
	return func(ctx context.Context, q *db.Queries) error {
		return q.SetSetting(ctx, db.SetSettingParams{Key: key, Value: value, UpdatedAt: store.Now()})
	}
}

func (r *applyRig) setting(t *testing.T, key string) string {
	t.Helper()
	v, err := r.m.st.Q.GetSetting(t.Context(), key)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestFailedBundleCommitUndoesEveryWrite(t *testing.T) {
	r := newApplyRig(t)
	ctx := t.Context()
	before, conf := r.m.CurrentVersion(), r.setting(t, confKey)
	boom := errors.New("second write failed")
	b := bundleOf("server {\n    a;\n}\n")
	b.Commit = func(context.Context, *db.Queries) error { return boom }
	if _, err := r.m.Apply(ctx, b, Meta{Actor: "test"}, setKey("shield.config", "new")); !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
	if got := r.setting(t, "shield.config"); got != "" {
		t.Fatalf("first write survived the rollback: %q", got)
	}
	if got := r.setting(t, confKey); got != conf {
		t.Fatal("main file changed by a rolled back apply")
	}
	if r.m.CurrentVersion() != before {
		t.Fatal("edge kept the failed version")
	}
	if _, err := r.m.Apply(ctx, bundleOf("server {\n    a;\n}\n"), Meta{Actor: "test"}, setKey("shield.config", "new")); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if got := r.setting(t, "shield.config"); got != "new" {
		t.Fatalf("retry lost the write: %q", got)
	}
}

func TestCanceledClientKeepsLiveVersion(t *testing.T) {
	r := newApplyRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cut := func(ctx context.Context, q *db.Queries) error {
		cancel()
		return setKey("shield.config", "new")(ctx, q)
	}
	res, err := r.m.Apply(ctx, bundleOf("server {\n    b;\n}\n"), Meta{Actor: "test", Message: "edit"}, cut)
	if err != nil {
		t.Fatalf("a live change must not be reported as failed: %v", err)
	}
	if !res.Changed || r.m.CurrentVersion() != res.ID {
		t.Fatalf("%+v", res)
	}
	v, err := r.m.Version(t.Context(), res.ID)
	if err != nil || v.Status != StatusApplied {
		t.Fatalf("version missing from history: %+v %v", v, err)
	}
	if got := r.setting(t, "shield.config"); got != "new" {
		t.Fatalf("got %q", got)
	}
	same, err := r.m.Apply(t.Context(), bundleOf("server {\n    b;\n}\n"), Meta{Actor: "test"}, nil)
	if err != nil || same.Changed {
		t.Fatalf("next apply must see no change: %+v %v", same, err)
	}
}

func TestUnchangedApplyReloadsStaleEdge(t *testing.T) {
	r := newApplyRig(t)
	ctx := t.Context()
	cur := r.m.CurrentVersion()
	b, _, _ := r.m.bundle(ctx)
	sent := r.rt.signals.Load()
	if res, err := r.m.Apply(ctx, b, Meta{Actor: "test"}, nil); err != nil || res.Changed {
		t.Fatalf("%+v %v", res, err)
	}
	if r.rt.signals.Load() != sent {
		t.Fatal("no reload is needed while the edge runs the current version")
	}
	r.fa.loaded.Store("some-other-version")
	if res, err := r.m.Apply(ctx, b, Meta{Actor: "test"}, nil); err != nil || res.Changed {
		t.Fatalf("%+v %v", res, err)
	}
	if r.rt.signals.Load() != sent+1 {
		t.Fatal("the edge stayed on a version the panel rolled back")
	}
	if got, _ := r.fa.loaded.Load().(string); got != cur {
		t.Fatalf("loaded %q want %q", got, cur)
	}
}

func TestWatchReportsWrongLoadedVersion(t *testing.T) {
	r := newApplyRig(t)
	board := drift.New()
	r.m.SetDrift(board)
	ctx := t.Context()
	r.m.checkLoaded(ctx)
	if got := board.List(); len(got) != 0 {
		t.Fatalf("no drift expected: %+v", got)
	}
	r.fa.loaded.Store("some-other-version")
	r.m.checkLoaded(ctx)
	got := board.List()
	if len(got) != 1 || got[0].Code != "edge_loaded" {
		t.Fatalf("%+v", got)
	}
	r.fa.loaded.Store(r.m.CurrentVersion())
	r.m.checkLoaded(ctx)
	if got := board.List(); len(got) != 0 {
		t.Fatalf("drift must clear: %+v", got)
	}
}

func TestQUICBPFFollowsTheSetting(t *testing.T) {
	r := newApplyRig(t)
	ctx := t.Context()
	if err := r.m.AllowQUIC(ctx); err != nil {
		t.Fatal(err)
	}
	bundle := Bundle{QUIC: []string{"a"}, Files: map[string][]byte{"http.d/a.conf": []byte("server {\n}\n")}}
	r.m.SetSource(func(context.Context) (Bundle, []byte, error) { return bundle, []byte(`[]`), nil })
	if err := r.m.Refresh(ctx, Meta{Actor: "t"}); err != nil {
		t.Fatal(err)
	}
	confBPF := func() bool {
		conf, err := os.ReadFile(filepath.Join(r.m.paths.Conf, currentLink, ConfFile))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(conf), "\nquic_bpf on;\n")
	}
	var startedBPF atomic.Bool
	r.rt.onStart = func(spec engine.ContainerSpec) {
		bpf := confBPF()
		if bpf && !slices.Contains(spec.CapAdd, "BPF") {
			r.fa.healthy.Store(false)
			return
		}
		startedBPF.Store(bpf)
		r.fa.loaded.Store(r.m.CurrentVersion())
		r.fa.healthy.Store(true)
	}
	r.rt.onSignal = func() { r.fa.loaded.Store(r.m.CurrentVersion()) }
	check := func(step string, on bool) {
		t.Helper()
		r.rt.mu.Lock()
		c := r.rt.byName(ContainerName)
		r.rt.mu.Unlock()
		if c == nil || !c.Running || r.m.Healthy(ctx) != nil {
			t.Fatalf("%s: edge is not running", step)
		}
		want := []string{"CHOWN", "DAC_OVERRIDE", "KILL", "NET_BIND_SERVICE", "SETGID", "SETUID"}
		if on {
			want = append(want, "BPF", "NET_ADMIN", "PERFMON")
		}
		if !slices.Equal(c.spec.CapAdd, want) || !slices.Equal(c.spec.CapDrop, []string{"ALL"}) {
			t.Fatalf("%s: container caps add %v drop %v, want add %v drop ALL", step, c.spec.CapAdd, c.spec.CapDrop, want)
		}
		if got := confBPF(); got != on {
			t.Fatalf("%s: quic_bpf in edge.conf %v, want %v", step, got, on)
		}
		if startedBPF.Load() != on {
			t.Fatalf("%s: nginx reads quic_bpf only at start, the running master started with %v", step, startedBPF.Load())
		}
		if r.m.Outdated(ctx) {
			t.Fatalf("%s: container spec differs from the settings", step)
		}
		if tun, err := r.m.Tuning(ctx); err != nil || tun.QUICBPF != on {
			t.Fatalf("%s: saved quic_bpf %v, %v", step, tun.QUICBPF, err)
		}
	}
	set := func(on bool) error {
		tun := DefaultTuning()
		tun.QUIC = true
		tun.QUICBPF = on
		_, err := r.m.SetTuning(ctx, tun, Meta{Actor: "t"}, false, false)
		return err
	}
	probes := func() int {
		n := 0
		for _, c := range r.rt.tested {
			if strings.Contains(c, "quic_bpf on;") {
				n++
			}
		}
		return n
	}
	check("deployed", false)
	if err := set(true); err != nil {
		t.Fatal(err)
	}
	if probes() != 1 {
		t.Fatalf("quic_bpf enabled after %d probes", probes())
	}
	check("enabled", true)
	if err := set(false); err != nil {
		t.Fatal(err)
	}
	check("disabled", false)
	r.rt.createErr = errors.New("create failed")
	if err := set(true); err == nil {
		t.Fatal("enabled without a new container")
	}
	r.rt.createErr = nil
	check("create failed", false)
	r.rt.probeOut = "nginx: [alert] failed to create BPF map (1: Operation not permitted)"
	if err := set(true); err == nil || !strings.Contains(err.Error(), "quic_bpf does not work") {
		t.Fatalf("unsupported host: %v", err)
	}
	check("refused", false)
	r.rt.probeOut = ""
	rctx, cancel := context.WithCancel(ctx)
	prev := r.rt.onStart
	r.rt.onStart = func(spec engine.ContainerSpec) {
		cancel()
		prev(spec)
	}
	tun := DefaultTuning()
	tun.QUIC, tun.QUICBPF = true, true
	_, _ = r.m.SetTuning(rctx, tun, Meta{Actor: "t"}, false, false)
	r.rt.onStart = prev
	check("switched by a request that died with the edge", true)
}

func TestWatchReportsUnhealthyEdge(t *testing.T) {
	r := newApplyRig(t)
	board := drift.New()
	r.m.SetDrift(board)
	ctx := t.Context()
	codes := func() []string {
		var out []string
		for _, it := range board.List() {
			out = append(out, it.Code)
		}
		return out
	}
	edge := r.rt.byName(ContainerName)
	steps := []struct {
		name    string
		healthy bool
		do      func()
		want    []string
	}{
		{"healthy", true, nil, nil},
		{"first failure", false, nil, nil},
		{"second failure", false, nil, nil},
		{"third failure", false, nil, []string{"edge_unhealthy"}},
		{"still failing", false, nil, []string{"edge_unhealthy"}},
		{"answers again", true, nil, nil},
		{"one failure after recovery", false, nil, nil},
		{"second failure after recovery", false, nil, nil},
		{"docker restarts the edge", false, func() { edge.Restarts++ }, nil},
		{"second failure after the restart", false, nil, nil},
		{"third failure after the restart", false, nil, []string{"edge_unhealthy"}},
		{"container stopped", false, func() { edge.Running = false }, nil},
		{"container back, failing", false, func() { edge.Running = true }, nil},
	}
	for _, st := range steps {
		r.fa.healthy.Store(st.healthy)
		if st.do != nil {
			st.do()
		}
		r.m.checkLoaded(ctx)
		if got := codes(); !slices.Equal(got, st.want) {
			t.Fatalf("%s: drift %v, want %v", st.name, got, st.want)
		}
	}
}
