package panel

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/server"
)

type edgeRig struct {
	*listenRig
	edgeErr error
	ds      PanelAccess
}

func newEdgeRig(t *testing.T) *edgeRig {
	r := &edgeRig{listenRig: newListenRig(t)}
	r.svc.d.EdgeUp = func(context.Context) error { return r.edgeErr }
	r.ds = PanelAccess{Domain: "panel.example.com", Certificate: "cert-1", WebServer: new(true)}
	return r
}

func viaEdgeSocket() context.Context {
	ctx := context.WithValue(context.Background(), http.LocalAddrContextKey, &net.UnixAddr{Name: "ingrest-panel.sock", Net: "unix"})
	return server.WithEdge(ctx)
}

func (r *edgeRig) put(ctx context.Context, local bool, edit func(*PanelAccess)) (*PanelAccessView, error) {
	r.t.Helper()
	in := r.ds
	in.Port = 24817
	if edit != nil {
		edit(&in)
	}
	return r.svc.Update(ctx, in, netip.MustParseAddr("192.0.2.99"), local, "admin")
}

func (r *edgeRig) edgeOnly(ctx context.Context, local, on bool) (*PanelAccessView, error) {
	r.t.Helper()
	return r.put(ctx, local, func(in *PanelAccess) { in.EdgeOnly = &on })
}

func (r *edgeRig) closed(step string, want bool) {
	r.t.Helper()
	disk, err := config.Load(r.cfg.Path())
	if err != nil {
		r.t.Fatal(err)
	}
	r.svc.mu.Lock()
	running, pending, binds, wantBinds := r.cfg.ListenEdgeOnly, r.svc.pending != nil, slices.Clone(r.binds), r.cfg.Binds()
	r.svc.mu.Unlock()
	if disk.ListenEdgeOnly != want || running != want || r.svc.PortClosed() != want {
		r.t.Fatalf("%s: closed disk=%v running=%v audience=%v, want %v", step, disk.ListenEdgeOnly, running, r.svc.PortClosed(), want)
	}
	if pending {
		r.t.Fatalf("%s: a change is still pending", step)
	}
	if !slices.Equal(binds, wantBinds) || want != (len(binds) == 0) {
		r.t.Fatalf("%s: server listens on %v, config says %v", step, binds, wantBinds)
	}
	v, err := r.svc.Access(context.Background(), netip.Addr{})
	if err != nil {
		r.t.Fatal(err)
	}
	if v.EdgeOnly == nil || *v.EdgeOnly != want {
		r.t.Fatalf("%s: view edge_only %v", step, v.EdgeOnly)
	}
	for _, u := range v.URLs {
		if want && u != "https://panel.example.com/entry-path-123" || !want && strings.Contains(u, "://panel.example.com/") && strings.Contains(u, ":24817") {
			r.t.Fatalf("%s: url %q", step, u)
		}
	}
	if want && len(v.URLs) != 1 || !want && len(v.URLs) == 0 {
		r.t.Fatalf("%s: urls %v", step, v.URLs)
	}
	if got := r.svc.InterfaceURLs(); want && got != nil {
		r.t.Fatalf("%s: interface urls %v with the port closed", step, got)
	}
}

func TestPanelEdgeOnlySequence(t *testing.T) {
	r := newEdgeRig(t)
	v4 := via("192.0.2.10:24817")
	edge := viaEdgeSocket()

	if _, err := r.put(v4, false, func(in *PanelAccess) { in.WebServer = new(false); in.EdgeOnly = new(true) }); !refused(err, "edge_only") {
		t.Fatalf("closing without the web server: %v", err)
	}
	r.closed("no web server", false)
	if _, err := r.put(v4, false, func(in *PanelAccess) { in.Certificate = ""; in.EdgeOnly = new(true) }); !refused(err, "edge_only") {
		t.Fatalf("closing before the certificate: %v", err)
	}
	r.closed("no certificate", false)
	if _, err := r.put(v4, false, nil); err != nil {
		t.Fatal(err)
	}
	r.edgeErr = errors.New("ingrest-edge is not running")
	if _, err := r.edgeOnly(v4, false, true); !refused(err, "edge_only") {
		t.Fatalf("closing while the edge is down: %v", err)
	}
	r.closed("edge down", false)
	r.edgeErr = nil

	v, err := r.edgeOnly(v4, false, true)
	if err != nil || v.Pending == nil || !v.Pending.EdgeOnly {
		t.Fatalf("closing from the panel port must wait for a confirmation on the domain: %v %+v", err, v)
	}
	if !slices.Equal(v.Pending.URLs, []string{"https://panel.example.com/entry-path-123?to=%2Fsettings%23panel"}) {
		t.Fatalf("pending urls %v", v.Pending.URLs)
	}
	if r.cfg.ListenEdgeOnly || r.svc.PortClosed() || !slices.Equal(r.binds, []string{":24817"}) {
		t.Fatalf("pending closed the port already: %v", r.binds)
	}
	if _, err := r.svc.Confirm(v4, server.LocalAddr(v4), netip.Addr{}); !errors.Is(err, ErrConfirmEdge) {
		t.Fatalf("confirm from the panel port: %v", err)
	}
	if _, err := r.svc.Confirm(context.Background(), netip.Addr{}, netip.Addr{}); !errors.Is(err, ErrConfirmEdge) {
		t.Fatalf("confirm from the local socket: %v", err)
	}
	if _, err := r.put(v4, false, func(in *PanelAccess) { in.WebServer = new(false) }); !errors.Is(err, ErrEdgeOnly) {
		t.Fatalf("web server off while closing is pending: %v", err)
	}
	if _, err := r.put(v4, false, func(in *PanelAccess) { in.Domain = "hooks.example.com"; in.EdgeOnly = new(true) }); !errors.Is(err, ErrEdgeOnly) || r.svc.pending == nil || r.svc.pending.plan.edgeURL != "https://panel.example.com/entry-path-123" {
		t.Fatalf("other domain while closing is pending, closing again: %v", err)
	}
	if _, err := r.svc.Confirm(edge, server.LocalAddr(edge), netip.Addr{}); err != nil {
		t.Fatal(err)
	}
	r.closed("confirmed on the domain", true)
	if _, err := r.edgeOnly(v4, false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.edgeOnly(v4, false, true); err != nil || r.svc.pending == nil {
		t.Fatalf("closing again from the panel port: %v", err)
	}
	if _, err := r.edgeOnly(edge, false, true); err != nil {
		t.Fatal(err)
	}
	r.closed("closed on the domain while a close was pending", true)

	for name, edit := range map[string]func(*PanelAccess){
		"web server off": func(in *PanelAccess) { in.WebServer = new(false) },
		"other domain":   func(in *PanelAccess) { in.Domain = "hooks.example.com" },
		"no domain":      func(in *PanelAccess) { in.Domain, in.Certificate, in.WebServer = "", "", nil },
	} {
		if _, err := r.put(edge, false, edit); !errors.Is(err, ErrEdgeOnly) {
			t.Fatalf("%s with the port closed: %v", name, err)
		}
		r.closed(name+" refused", true)
	}
	for name, cert := range map[string]string{"no certificate": "", "a certificate not issued": "cert-2"} {
		if _, err := r.put(edge, false, func(in *PanelAccess) { in.Certificate = cert }); err == nil {
			t.Fatalf("%s with the port closed: accepted", name)
		}
		r.closed(name+" refused", true)
	}
	if _, err := r.put(edge, false, func(in *PanelAccess) { in.Listen = &PanelListen{Family: FamilyIPv4} }); err != nil {
		t.Fatal(err)
	}
	r.closed("family kept while closed", true)
	if r.cfg.ListenFamily != FamilyIPv4 {
		t.Fatalf("family %q", r.cfg.ListenFamily)
	}
	if _, err := r.put(edge, false, func(in *PanelAccess) { in.Listen = &PanelListen{Family: FamilyIPv4, Interfaces: []string{"wg0"}} }); !errors.Is(err, ErrPanelDomain) {
		t.Fatalf("interfaces with the port closed: %v", err)
	}
	r.closed("interfaces refused", true)

	if _, err := r.edgeOnly(edge, false, false); err != nil {
		t.Fatal(err)
	}
	r.closed("reopened from the domain", false)
	if !slices.Equal(r.binds, []string{"0.0.0.0:24817"}) {
		t.Fatalf("reopened on %v, want the kept family", r.binds)
	}
	if _, err := r.edgeOnly(edge, false, true); err != nil {
		t.Fatal(err)
	}
	r.closed("closed from the domain at once", true)
	if _, err := r.edgeOnly(context.Background(), true, false); err != nil {
		t.Fatal(err)
	}
	r.closed("reopened from the local socket", false)
	if _, err := r.edgeOnly(context.Background(), true, true); err != nil {
		t.Fatal(err)
	}
	r.closed("closed from the local socket", true)
	if _, err := r.edgeOnly(edge, false, false); err != nil {
		t.Fatal(err)
	}

	r.svc.d.ConfirmWindow = 30 * time.Millisecond
	if v, err := r.edgeOnly(v4, false, true); err != nil || v.Pending == nil {
		t.Fatalf("second close: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	r.closed("expired close keeps the port", false)

	if v, err := r.edgeOnly(v4, false, true); err != nil || v.Pending == nil {
		t.Fatalf("third close: %v", err)
	}
	if _, err := r.edgeOnly(v4, false, false); err != nil {
		t.Fatal(err)
	}
	r.closed("pending close dropped by edge_only false", false)
	if r.fw.Load() == 0 {
		t.Fatal("the firewall was never told")
	}
}

func TestPanelEdgeOnlyRestartKeepsIt(t *testing.T) {
	r := newEdgeRig(t)
	edge := viaEdgeSocket()
	if _, err := r.put(edge, false, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.put(edge, false, func(in *PanelAccess) { in.EdgeOnly = new(true); in.Port = 24818 }); err != nil {
		t.Fatal(err)
	}
	disk, err := config.Load(r.cfg.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !disk.ListenEdgeOnly || disk.Listen != ":24818" || !r.svc.PortClosed() {
		t.Fatalf("restart: %+v", disk)
	}
	if _, err := r.put(via("192.0.2.10:24817"), false, func(in *PanelAccess) { in.EdgeOnly = new(false); in.Port = 24819 }); err != nil {
		t.Fatal(err)
	}
	if disk, _ = config.Load(r.cfg.Path()); disk.ListenEdgeOnly || disk.Listen != ":24819" {
		t.Fatalf("reopen with a new port: %+v", disk)
	}
}

func TestPublicEdgeOnlySequence(t *testing.T) {
	svc, fs, srv, cfg := newTest(t)
	cfg.Listen = ":24817"
	edgeErr := error(nil)
	svc.d.EdgeUp = func(context.Context) error { return edgeErr }
	port := 0
	put := func(p PanelPublic) (*PanelAccessView, error) {
		p.Enabled, p.Port = true, port
		v, err := svc.Update(t.Context(), PanelAccess{Port: 24817, Public: &p}, netip.Addr{}, true, "admin")
		if err == nil {
			port = v.Public.Port
		}
		return v, err
	}
	hooks := func(edge, closed *bool) PanelPublic {
		return PanelPublic{Domain: "hooks.example.com", Certificate: "cert-1", WebServer: edge, EdgeOnly: closed}
	}
	check := func(step string, want bool) {
		t.Helper()
		disk, err := config.Load(cfg.Path())
		if err != nil {
			t.Fatal(err)
		}
		if srv.closed != want || cfg.PublicEdgeOnly != want || disk.PublicEdgeOnly != want || disk.PublicListen != srv.public {
			t.Fatalf("%s: server closed=%v running=%v disk=%v (%q vs %q), want %v", step, srv.closed, cfg.PublicEdgeOnly, disk.PublicEdgeOnly, disk.PublicListen, srv.public, want)
		}
		v, err := svc.Access(t.Context(), netip.Addr{})
		if err != nil {
			t.Fatal(err)
		}
		if srv.public != "" && (v.Public.EdgeOnly == nil || *v.Public.EdgeOnly != want) {
			t.Fatalf("%s: view %+v", step, v.Public)
		}
		if want && v.PublicURL != "https://hooks.example.com" {
			t.Fatalf("%s: public url %q", step, v.PublicURL)
		}
	}

	if _, err := put(hooks(nil, new(true))); !refused(err, "public.edge_only") {
		t.Fatalf("closing without the web server: %v", err)
	}
	if srv.public != "" {
		t.Fatalf("a refused change turned the public address on: %q", srv.public)
	}
	if _, err := put(PanelPublic{Domain: "hooks.example.com", WebServer: new(true), EdgeOnly: new(true)}); !refused(err, "public.edge_only") {
		t.Fatalf("closing without a certificate: %v", err)
	}
	if _, err := put(hooks(new(true), nil)); err != nil {
		t.Fatal(err)
	}
	check("through the web server", false)
	edgeErr = errors.New("down")
	if _, err := put(hooks(new(true), new(true))); !refused(err, "public.edge_only") {
		t.Fatalf("closing while the edge is down: %v", err)
	}
	check("edge down", false)
	edgeErr = nil
	applies := fs.applies
	if _, err := put(hooks(new(true), new(true))); err != nil {
		t.Fatal(err)
	}
	check("closed", true)
	if fs.applies != applies {
		t.Fatalf("closing the port reapplied the edge %d times", fs.applies-applies)
	}
	if _, err := put(hooks(nil, nil)); err != nil {
		t.Fatal(err)
	}
	check("omitted keeps it", true)
	if _, err := put(hooks(new(false), nil)); !refused(err, "public.web_server") {
		t.Fatalf("web server off with the port closed: %v", err)
	}
	check("web server off refused", true)
	if _, err := put(hooks(new(false), new(false))); err != nil {
		t.Fatal(err)
	}
	check("opened with the web server off", false)
	if _, err := put(hooks(new(true), new(true))); err != nil {
		t.Fatal(err)
	}
	check("web server and closed in one step", true)
	srv.failListen = true
	if _, err := put(hooks(new(true), new(false))); err == nil {
		t.Fatal("reopening on a taken port succeeded")
	}
	check("reopen failed", true)
	srv.failListen = false
	if _, err := svc.Update(t.Context(), PanelAccess{Port: 24817, Public: &PanelPublic{}}, netip.Addr{}, true, "admin"); err != nil {
		t.Fatal(err)
	}
	check("public off", false)
	if _, err := put(hooks(nil, nil)); err != nil {
		t.Fatal(err)
	}
	check("on again starts open", false)
}

func TestPanelListenFromThePublicPort(t *testing.T) {
	r := newListenRig(t)
	pub := server.MarkPublic(via("192.0.2.10:41234"))
	if err := r.set(pub, FamilyIPv6, false); err != nil {
		t.Fatal(err)
	}
	r.check("public port caller keeps its own port", FamilyIPv6)
	if err := r.set(via("[2001:db8::10]:24817"), "", false, "wg0"); err != nil {
		t.Fatal(err)
	}
	if r.svc.pending == nil {
		t.Fatal("cutting off the panel port caller did not wait for a confirmation")
	}
	if _, err := r.svc.Confirm(server.MarkPublic(via("10.8.0.1:41234")), netip.MustParseAddr("10.8.0.1"), netip.Addr{}); !errors.Is(err, ErrConfirmFrom) {
		t.Fatalf("confirm over the public port: %v", err)
	}
	if _, err := r.svc.Confirm(via("10.8.0.1:24817"), netip.MustParseAddr("10.8.0.1"), netip.Addr{}); err != nil {
		t.Fatal(err)
	}
	r.check("confirmed on the panel port", "", "wg0")
}

func TestPanelRestartFailureDropsPendingSockets(t *testing.T) {
	r := newListenRig(t)
	if err := r.set(context.Background(), FamilyIPv4, true); err != nil {
		t.Fatal(err)
	}
	if err := r.set(via("192.0.2.10:24817"), FamilyIPv6, false); err != nil {
		t.Fatal(err)
	}
	if r.svc.pending == nil || slices.Equal(r.binds, r.cfg.Binds()) {
		t.Fatalf("no pending sockets: %v", r.binds)
	}
	r.svc.d.Restart = func() error { return errors.New("systemd is gone") }
	before := r.cfg.Binds()
	if _, err := r.svc.Update(via("192.0.2.10:24817"), PanelAccess{Port: 24818}, netip.MustParseAddr("192.0.2.99"), false, "admin"); err == nil {
		t.Fatal("restart failure not reported")
	}
	if r.svc.pending != nil || !slices.Equal(r.binds, before) {
		t.Fatalf("after a failed restart: pending %v, binds %v, want the sockets before %v", r.svc.pending != nil, r.binds, before)
	}
}

func TestPanelEdgeOnlyFromThePublicPort(t *testing.T) {
	r := newEdgeRig(t)
	pub := server.MarkPublic(via("192.0.2.10:41234"))
	if _, err := r.put(pub, false, nil); err != nil {
		t.Fatal(err)
	}
	v, err := r.edgeOnly(pub, false, true)
	if err != nil || v.Pending != nil {
		t.Fatalf("closing from the public port: %v, pending %+v", err, v)
	}
	r.closed("closed from the public port", true)
	if _, err := r.edgeOnly(pub, false, false); err != nil {
		t.Fatal(err)
	}
	r.closed("reopened from the public port", false)
}
