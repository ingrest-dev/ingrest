package edge

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

func TestEdgeProxyRunsOnlyWhenSitesNeedIt(t *testing.T) {
	rt := newFakeRuntime(engine.Docker)
	m, host := newTestManager(t, rt)
	m.binary = "/opt/ingrest/bin/ingrest"
	need, needErr := false, error(nil)
	m.SetProxyNeed(func(context.Context) (bool, error) { return need, needErr })
	ctx := t.Context()
	step := func(name string, act func() error, active bool, calls ...string) {
		t.Helper()
		host.calls = nil
		if err := act(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !slices.Equal(host.calls, calls) {
			t.Fatalf("%s: systemctl %q, want %q", name, host.calls, calls)
		}
		if host.UnitActive(ctx, ProxyUnit) != active {
			t.Fatalf("%s: active %v", name, !active)
		}
		if _, ok := host.files[ProxyUnitPath]; !ok {
			t.Fatalf("%s: the unit file must stay installed", name)
		}
	}
	ensure := func() error { return m.ensureEdge(ctx, rt) }
	sync := func(v bool) func() error { return func() error { return m.SyncProxy(ctx, v) } }

	step("install without sites that need it", ensure, false, "daemon-reload", "disable --now "+ProxyUnit)
	step("panel start, still not needed", ensure, false)
	step("a site with discovery", sync(true), true, "enable "+ProxyUnit, "restart "+ProxyUnit)
	step("another apply that still needs it", sync(true), true)
	need = true
	step("panel start while needed", ensure, true)
	step("the last such site removed", sync(false), false, "disable --now "+ProxyUnit)
	step("an unrelated apply", sync(false), false)
	needErr = errors.New("db locked")
	step("unknown need starts it to stay safe", ensure, true, "enable "+ProxyUnit, "restart "+ProxyUnit)
	needErr, need = nil, false
	m.binary = "/opt/ingrest/bin/ingrest-new"
	step("unit change while not needed", ensure, false, "daemon-reload", "disable --now "+ProxyUnit)
	need = true
	m.binary = "/opt/ingrest/bin/ingrest"
	step("unit change while needed restarts it", ensure, true, "daemon-reload", "enable "+ProxyUnit, "restart "+ProxyUnit)

	delete(host.files, ProxyUnitPath)
	host.calls = nil
	if err := m.SyncProxy(ctx, false); err != nil || len(host.calls) != 0 {
		t.Fatalf("no unit installed: %v %q", err, host.calls)
	}
}
