package panel

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/server"
)

type cfgFields struct {
	Listen         string   `json:"listen"`
	EntryPath      string   `json:"entry_path"`
	PublicPath     string   `json:"public_path,omitempty"`
	ListenFamily   string   `json:"listen_family,omitempty"`
	ListenIfaces   []string `json:"listen_interfaces,omitempty"`
	ListenEdgeOnly bool     `json:"listen_edge_only,omitempty"`
	PublicListen   string   `json:"public_listen,omitempty"`
	PublicEdgeOnly bool     `json:"public_edge_only,omitempty"`
}

func fieldsOf(c *config.Config) cfgFields {
	return cfgFields{c.Listen, c.EntryPath, c.PublicPath, c.ListenFamily, c.ListenInterfaces, c.ListenEdgeOnly, c.PublicListen, c.PublicEdgeOnly}
}

type accessSnap struct {
	Step     string           `json:"step"`
	Err      string           `json:"err,omitempty"`
	Restart  bool             `json:"restart,omitempty"`
	View     *PanelAccessView `json:"view"`
	Access   string           `json:"access,omitempty"`
	Public   string           `json:"public,omitempty"`
	Disk     cfgFields        `json:"disk"`
	Memory   cfgFields        `json:"memory"`
	Closed   bool             `json:"closed,omitempty"`
	Binds    []string         `json:"binds"`
	Sites    []string         `json:"sites"`
	Applies  int              `json:"applies"`
	Server   serverSnap       `json:"server"`
	Restarts int              `json:"restarts"`
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	var fe *fielderr.Error
	if errors.As(err, &fe) {
		return fe.Field + ": " + fe.Msg
	}
	return err.Error()
}

type serverSnap struct {
	Public    string `json:"public,omitempty"`
	Closed    bool   `json:"closed,omitempty"`
	Cert      string `json:"cert,omitempty"`
	Own       string `json:"own,omitempty"`
	PanelHost string `json:"panel_host,omitempty"`
	PanelCert string `json:"panel_cert,omitempty"`
}

func base(p string) string {
	if p == "" {
		return ""
	}
	return filepath.Base(p)
}

type accessStep struct {
	name  string
	ctx   context.Context
	local bool
	setup func()
	edit  func(*PanelAccess)
	act   func(ctx context.Context) (*PanelAccessView, error)
	after func()
}

func TestAccessEditSequence(t *testing.T) {
	r := newEdgeRig(t)
	srv := r.svc.d.Server.(*fakeServer)
	restarts, failRestart := 0, false
	r.svc.d.Restart = func() error {
		restarts++
		return nil
	}
	r.svc.d.CanRestart = func() error {
		if failRestart {
			return ErrNoSystemd
		}
		return nil
	}
	v4, edge := via("192.0.2.10:24817"), viaEdgeSocket()
	form := PanelAccess{Port: 24817}
	client := netip.MustParseAddr("192.0.2.99")
	pub := func(edit func(*PanelPublic)) func(*PanelAccess) {
		return func(in *PanelAccess) {
			if in.Public == nil {
				in.Public = &PanelPublic{}
			}
			edit(in.Public)
		}
	}
	steps := []accessStep{
		{name: "domain", edit: func(in *PanelAccess) { in.Domain, in.Certificate = "panel.example.com", "cert-1" }},
		{name: "web server on", edit: func(in *PanelAccess) { in.WebServer = new(true) }},
		{name: "public on", edit: pub(func(p *PanelPublic) { p.Enabled, p.Port = true, 24900 })},
		{name: "public domain", edit: pub(func(p *PanelPublic) { p.Domain, p.Certificate, p.WebServer = "hooks.example.com", "cert-1", new(true) })},
		{name: "public closed", edit: pub(func(p *PanelPublic) { p.EdgeOnly = new(true) })},
		{name: "public open", edit: pub(func(p *PanelPublic) { p.EdgeOnly = new(false) })},
		{
			name: "public port refused by the server", setup: func() { srv.failListen = true },
			edit:  pub(func(p *PanelPublic) { p.Port = 24901 }),
			after: func() { srv.failListen = false; form.Public.Port = 24900 },
		},
		{
			name: "web server fails on a domain change", setup: func() { r.sites.fail = errors.New("edge down") },
			edit:  func(in *PanelAccess) { in.Domain = "other.example.com" },
			after: func() { r.sites.fail = nil; form.Domain = "panel.example.com" },
		},
		{name: "listen ipv4", edit: func(in *PanelAccess) { in.Listen = &PanelListen{Family: FamilyIPv4} }},
		{name: "listen wg0 waits", edit: func(in *PanelAccess) { in.Listen = &PanelListen{Family: FamilyIPv4, Interfaces: []string{"wg0"}} }},
		{name: "cancel", act: func(ctx context.Context) (*PanelAccessView, error) { return r.svc.Cancel(ctx, client) }},
		{name: "listen back", edit: func(in *PanelAccess) { in.Listen = &PanelListen{Family: FamilyBoth} }, after: func() { form.Listen = nil }},
		{name: "close the panel port waits", edit: func(in *PanelAccess) { in.EdgeOnly = new(true) }},
		{name: "confirm over the domain", ctx: edge, act: func(ctx context.Context) (*PanelAccessView, error) {
			return r.svc.Confirm(ctx, server.LocalAddr(ctx), client)
		}},
		{name: "open the panel port", ctx: edge, edit: func(in *PanelAccess) { in.EdgeOnly = new(false) }},
		{name: "port", edit: func(in *PanelAccess) { in.Port = 24818 }},
		{
			name: "restart fails", setup: func() { failRestart = true },
			edit:  func(in *PanelAccess) { in.EntryPath = "/NewEntry_12345" },
			after: func() { failRestart = false; form.EntryPath = "" },
		},
		{name: "entry path", edit: func(in *PanelAccess) { in.EntryPath = "/Entry_Path_42" }},
		{name: "public path", edit: pub(func(p *PanelPublic) { p.Path = "/Hook_Path_42" })},
		{name: "public off", edit: pub(func(p *PanelPublic) { p.Enabled = false })},
		{name: "web server off", edit: func(in *PanelAccess) { in.WebServer = new(false) }},
		{name: "domain off", edit: func(in *PanelAccess) { in.Domain, in.Certificate, in.WebServer = "", "", nil }},
		{name: "domain back with the web server", edit: func(in *PanelAccess) {
			in.Domain, in.Certificate, in.WebServer = "panel.example.com", "cert-1", new(true)
		}},
		{name: "close the port with a new domain over the web server", ctx: edge, edit: func(in *PanelAccess) {
			in.Domain, in.EdgeOnly = "other.example.com", new(true)
		}},
	}
	var got []accessSnap
	for _, st := range steps {
		ctx := st.ctx
		if ctx == nil {
			ctx = v4
		}
		if st.setup != nil {
			st.setup()
		}
		var v *PanelAccessView
		var err error
		if st.act != nil {
			v, err = st.act(ctx)
		} else {
			in := form
			if form.Public != nil {
				p := *form.Public
				in.Public = &p
			}
			st.edit(&in)
			if v, err = r.svc.Update(ctx, in, client, st.local, "admin"); err == nil {
				form = in
				form.EdgeOnly = nil
			}
		}
		if st.after != nil {
			st.after()
		}
		got = append(got, r.snapAccess(st.name, v, err, srv, restarts))
	}
	golden(t, "access_sequence.json", got)
}

func (r *edgeRig) snapAccess(step string, resp *PanelAccessView, err error, srv *fakeServer, restarts int) accessSnap {
	r.t.Helper()
	disk, lerr := config.Load(r.cfg.Path())
	if lerr != nil {
		r.t.Fatal(lerr)
	}
	view, verr := r.svc.Access(context.Background(), netip.Addr{})
	if verr != nil {
		r.t.Fatal(verr)
	}
	view.HostInterfaces = nil
	if view.Pending != nil {
		view.Pending.Expires = time.Time{}
	}
	s := accessSnap{
		Step: step, Err: errText(err), Restart: resp != nil && resp.Restart, View: view, Disk: fieldsOf(disk),
		Memory: fieldsOf(r.cfg), Closed: r.svc.PortClosed(), Binds: slices.Clone(r.binds), Applies: r.sites.applies,
		Server:   serverSnap{srv.public, srv.closed, base(srv.cert), base(srv.own), srv.panelHost, base(srv.panelCert)},
		Restarts: restarts,
	}
	for key, out := range map[string]*string{accessKey: &s.Access, publicKey: &s.Public} {
		var raw string
		if err := r.svc.d.Store.DB.QueryRowContext(context.Background(), "SELECT value FROM settings WHERE key = ?", key).Scan(&raw); err == nil {
			*out = raw
		}
	}
	for _, site := range r.sites.all {
		s.Sites = append(s.Sites, site.Name+" "+strings.Join(site.Spec.Domains, ","))
	}
	return s
}

func golden(t *testing.T, name string, v any) {
	t.Helper()
	got, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", name)
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(got, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(want)) != string(got) {
		t.Fatalf("%s changed (UPDATE_GOLDEN=1 rewrites it):\n%s", name, got)
	}
}
