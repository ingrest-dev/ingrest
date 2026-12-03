package postgres

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/mount"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func parsePEMCert(t *testing.T, raw []byte) *x509.Certificate {
	t.Helper()
	b, _ := pem.Decode(raw)
	if b == nil {
		t.Fatal("no PEM block")
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestReplTLSChain(t *testing.T) {
	now := time.Now()
	ca, err := newCA("main", now)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := serverCert(ca, netip.MustParseAddr("192.0.2.10"), now)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(parsePEMCert(t, ca.cert))
	leaf := parsePEMCert(t, srv.cert)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
		t.Fatal(err)
	}
	if err := leaf.VerifyHostname("192.0.2.10"); err != nil {
		t.Fatal(err)
	}
	if leaf.VerifyHostname("192.0.2.11") == nil {
		t.Fatal("certificate valid for another address")
	}
	other, err := newCA("other", now)
	if err != nil {
		t.Fatal(err)
	}
	alien := x509.NewCertPool()
	alien.AddCert(parsePEMCert(t, other.cert))
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: alien}); err == nil {
		t.Fatal("verified by a foreign CA")
	}
}

type endpointRig struct {
	*swapRig
	ready   bool
	changes int
	conf    [][]string
}

func newEndpointRig(t *testing.T) *endpointRig {
	e := &endpointRig{swapRig: newSwapRig(t, 18), ready: true}
	if err := e.st.Q.SetPgVersion(t.Context(), db.SetPgVersionParams{Major: 18, Image: Images[18], UpdatedAt: store.Now(), ID: "pg1"}); err != nil {
		t.Fatal(err)
	}
	e.reload()
	e.svc.deps.FirewallReady = func(context.Context) (bool, error) { return e.ready, nil }
	e.svc.deps.FirewallChanged = func(context.Context) error { e.changes++; return nil }
	e.svc.replConf = func(_ context.Context, _ db.PgInstance, stmts []string) error {
		e.conf = append(e.conf, stmts)
		return nil
	}
	return e
}

func (e *endpointRig) box() *fakeBox {
	return e.docker.boxes[ContainerName("x")]
}

func TestEndpointLifecycle(t *testing.T) {
	e := newEndpointRig(t)
	ctx := t.Context()
	if err := e.svc.SetEndpoint(ctx, "pg1", PgReplEndpointInput{Advertise: "192.0.2.10"}); err != nil {
		t.Fatal(err)
	}
	if e.changes != 1 {
		t.Fatalf("firewall refreshed %d times before the container changed", e.changes)
	}
	if got := e.svc.ReplPorts(ctx); len(got) != 1 || got[0].Port != replPortFirst || got[0].Instance != "x" {
		t.Fatalf("ports before the job: %+v", got)
	}
	if err := e.svc.RunEndpoint(ctx, nopLog{}, "pg1"); err != nil {
		t.Fatal(err)
	}
	b := e.box()
	if b.labels[labelEndpoint] != "15432" || !slices.Contains(b.cmd, "ssl=on") || !slices.Contains(b.cmd, "ssl_min_protocol_version=TLSv1.3") {
		t.Fatalf("container: labels %v cmd %v", b.labels, b.cmd)
	}
	binds := b.bindings["5432/tcp"]
	if len(binds) != 2 || binds[0].HostIP != "127.0.0.1" || binds[0].HostPort != "55432" || binds[1].HostIP != "0.0.0.0" || binds[1].HostPort != "15432" {
		t.Fatalf("bindings %+v", binds)
	}
	if !slices.ContainsFunc(b.mounts, func(m mount.Mount) bool { return m.Target == tlsMount && m.ReadOnly }) {
		t.Fatalf("mounts %+v", b.mounts)
	}
	dir := e.svc.tlsDir("pg1")
	for _, f := range []string{"ca.crt", "server.crt", "server.key"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	if fi, _ := os.Stat(filepath.Join(dir, "server.key")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v", fi.Mode())
	}
	if len(e.conf) != 1 || !strings.Contains(strings.Join(e.conf[0], ";"), "wal_compression = 'zstd'") || !strings.Contains(strings.Join(e.conf[0], ";"), "'4096MB'") {
		t.Fatalf("settings %v", e.conf)
	}
	v, err := e.svc.Get(ctx, "pg1")
	if err != nil || v.Recreate {
		t.Fatalf("recreate flag after the job: %+v %v", v, err)
	}
	rep, err := e.svc.Replication(ctx, "pg1")
	if err != nil || rep.Endpoint == nil || !rep.Endpoint.Applied || rep.Endpoint.Port != 15432 {
		t.Fatalf("%+v %v", rep, err)
	}

	caBefore, _ := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err := e.svc.SetEndpoint(ctx, "pg1", PgReplEndpointInput{Advertise: "192.0.2.20", SlotKeepMB: 512}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunEndpoint(ctx, nopLog{}, "pg1"); err != nil {
		t.Fatal(err)
	}
	if e.box() != b {
		t.Fatal("an address change recreated the container")
	}
	srv, _ := os.ReadFile(filepath.Join(dir, "server.crt"))
	if err := parsePEMCert(t, srv).VerifyHostname("192.0.2.20"); err != nil {
		t.Fatal(err)
	}
	if caAfter, _ := os.ReadFile(filepath.Join(dir, "ca.crt")); string(caAfter) != string(caBefore) {
		t.Fatal("CA changed with the address")
	}
	if last := strings.Join(e.conf[len(e.conf)-1], ";"); !strings.Contains(last, "'512MB'") {
		t.Fatalf("settings %v", last)
	}

	e.box().labels[labelEndpoint] = ""
	if v, _ := e.svc.Get(ctx, "pg1"); !v.Recreate {
		t.Fatal("missing endpoint on the container does not ask for a recreate")
	}
	e.box().labels[labelEndpoint] = "15432"

	if err := e.svc.RemoveEndpoint(ctx, "pg1"); err != nil {
		t.Fatal(err)
	}
	if got := e.svc.ReplPorts(ctx); len(got) != 1 {
		t.Fatalf("drop rule gone before the container: %+v", got)
	}
	if err := e.svc.RunEndpoint(ctx, nopLog{}, "pg1"); err != nil {
		t.Fatal(err)
	}
	b = e.box()
	if b.labels[labelEndpoint] != "" || slices.Contains(b.cmd, "ssl=on") || len(b.bindings["5432/tcp"]) != 1 {
		t.Fatalf("after removal: labels %v cmd %v bindings %v", b.labels, b.cmd, b.bindings)
	}
	if got := e.svc.ReplPorts(ctx); len(got) != 0 {
		t.Fatalf("ports after removal %+v", got)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("TLS dir left: %v", err)
	}
	if rep, _ := e.svc.Replication(ctx, "pg1"); rep.Endpoint != nil {
		t.Fatalf("endpoint left %+v", rep.Endpoint)
	}
}

func TestFencedEndpointRemoval(t *testing.T) {
	e := newEndpointRig(t)
	ctx := t.Context()
	if err := e.svc.SetEndpoint(ctx, "pg1", PgReplEndpointInput{Advertise: "192.0.2.10"}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunEndpoint(ctx, nopLog{}, "pg1"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Fence(ctx, "pg1", "failover"); err != nil {
		t.Fatal(err)
	}
	b := e.box()
	if b.running {
		t.Fatal("fence left it running")
	}
	if err := e.svc.RemoveEndpoint(ctx, "pg1"); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunEndpoint(ctx, nopLog{}, "pg1"); err != nil {
		t.Fatalf("removal on a fenced instance: %v", err)
	}
	if e.box() != b || b.running {
		t.Fatal("removal recreated or started the fenced instance")
	}
	if got := e.svc.ReplPorts(ctx); len(got) != 0 {
		t.Fatalf("ports after removal %+v", got)
	}
	if rep, _ := e.svc.Replication(ctx, "pg1"); rep.Endpoint != nil {
		t.Fatalf("endpoint left %+v", rep.Endpoint)
	}
	if _, err := os.Stat(filepath.Join(e.svc.tlsDir("pg1"), "server.crt")); err != nil {
		t.Fatalf("TLS files the stopped container still mounts: %v", err)
	}
	if err := e.svc.SetEndpoint(ctx, "pg1", PgReplEndpointInput{Advertise: "192.0.2.10"}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunEndpoint(ctx, nopLog{}, "pg1"); !errors.Is(err, ErrFenced) || b.running {
		t.Fatalf("new endpoint on a fenced instance: %v, running %v", err, b.running)
	}
}

func TestEndpointRefused(t *testing.T) {
	e := newEndpointRig(t)
	ctx := t.Context()
	for _, bad := range []string{"", "10.0.0.256", "::1", "2001:db8::1", "127.0.0.1", "0.0.0.0", "224.0.0.1"} {
		var fe *fielderr.Error
		if err := e.svc.SetEndpoint(ctx, "pg1", PgReplEndpointInput{Advertise: bad}); !errors.As(err, &fe) || fe.Field != "advertise" {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	var fe *fielderr.Error
	if err := e.svc.SetEndpoint(ctx, "pg1", PgReplEndpointInput{Advertise: "192.0.2.10", SlotKeepMB: 100}); !errors.As(err, &fe) || fe.Field != "slot_keep_mb" {
		t.Fatal(err)
	}
	e.ready = false
	if err := e.svc.SetEndpoint(ctx, "pg1", PgReplEndpointInput{Advertise: "192.0.2.10"}); !errors.Is(err, ErrEndpoint) {
		t.Fatal(err)
	}
	if got := e.svc.ReplPorts(ctx); len(got) != 0 || e.changes != 0 {
		t.Fatalf("refused endpoint left state: %+v %d", got, e.changes)
	}
	if err := e.svc.RemoveEndpoint(ctx, "pg1"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestHbaOpenRefusedWithEndpoint(t *testing.T) {
	e := newEndpointRig(t)
	ctx := t.Context()
	if err := e.svc.SetEndpoint(ctx, "pg1", PgReplEndpointInput{Advertise: "192.0.2.10"}); err != nil {
		t.Fatal(err)
	}
	var fe *fielderr.Error
	if _, err := e.svc.SetHba(ctx, "pg1", PgHbaInput{Preset: hbaPresetOpen}); !errors.As(err, &fe) || fe.Field != "preset" {
		t.Fatal(err)
	}
}

func TestHbaOpenWithUnreadableEndpointIsNotAFieldError(t *testing.T) {
	e := newEndpointRig(t)
	ctx := t.Context()
	if _, err := e.st.DB.ExecContext(ctx, "ALTER TABLE pg_repl_endpoints RENAME TO pg_repl_endpoints_gone"); err != nil {
		t.Fatal(err)
	}
	var fe *fielderr.Error
	_, err := e.svc.SetHba(ctx, "pg1", PgHbaInput{Preset: hbaPresetOpen})
	if err == nil || errors.As(err, &fe) {
		t.Fatalf("err = %v", err)
	}
}

func TestEndpointFirewallRefreshRunsWithoutTheServiceLock(t *testing.T) {
	e := newEndpointRig(t)
	locked := 0
	e.svc.deps.FirewallChanged = func(context.Context) error {
		if !e.svc.mu.TryLock() {
			locked++
			return nil
		}
		e.svc.mu.Unlock()
		return nil
	}
	for _, advertise := range []string{"192.0.2.10", "192.0.2.11"} {
		if err := e.svc.SetEndpoint(t.Context(), "pg1", PgReplEndpointInput{Advertise: advertise}); err != nil {
			t.Fatal(err)
		}
	}
	if locked > 0 {
		t.Fatalf("%d firewall refreshes ran under the service lock", locked)
	}
}
