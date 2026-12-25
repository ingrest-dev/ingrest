package panel

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/doctor"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/netifs"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
	"github.com/ingrest-dev/ingrest/internal/tlsutil"
)

type fakeSites struct {
	last    *sites.Site
	all     []sites.Site
	q       *db.Queries
	applies int
	fail    error
}

func pick(list []sites.Site, name string) *sites.Site {
	for i := range list {
		if list[i].Name == name {
			return &list[i]
		}
	}
	return nil
}

func mainSite(t *testing.T, svc *Service) *sites.Site {
	t.Helper()
	list, err := svc.Sites(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return pick(list, sites.PanelSite)
}

func (f *fakeSites) ApplyPanel(ctx context.Context, _ sites.Options, p []sites.Site, commit edge.Commit) (*sites.Result, error) {
	f.last, f.all = pick(p, sites.PanelSite), p
	f.applies++
	if f.fail != nil {
		return nil, f.fail
	}
	return &sites.Result{}, commit(ctx, f.q)
}

type fakeServer struct {
	restricted   bool
	public       string
	publicIfaces []string
	closed       bool
	cert         string
	own          string
	failListen   bool
	panelHost    string
	panelCert    string
	missing      []string
}

func (f *fakeServer) SetPanelCert(domain, cert, _ string) error {
	f.panelHost, f.panelCert = domain, cert
	return nil
}

func (f *fakeServer) SetPublicOwn(cert, _ string) error {
	f.own = cert
	return nil
}

func (f *fakeServer) Restricted() bool { return f.restricted }

func (f *fakeServer) SetPublic(addr string, ifaces []string, closed bool) error {
	if f.failListen && addr != "" && !closed {
		return errors.New("bind")
	}
	f.public, f.publicIfaces, f.closed = addr, slices.Clone(ifaces), closed
	return nil
}

func (f *fakeServer) SetPublicCert(cert, _ string) error {
	f.cert = cert
	return nil
}

func (f *fakeServer) PublicAddr() string { return f.public }

func (f *fakeServer) PublicOn() bool {
	if f.public == "" {
		return false
	}
	return f.closed || len(f.publicIfaces) == 0 || slices.ContainsFunc(f.publicIfaces, func(i string) bool { return !slices.Contains(f.missing, i) })
}

func newTest(t *testing.T) (*Service, *fakeSites, *fakeServer, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	st := storetest.OpenAt(t, filepath.Join(dir, "db"))
	cfg := config.Default()
	cfg.Listen = "127.0.0.1:24817"
	cfg.EntryPath = "/entry-path-123"
	cfg.TLS = config.TLS{Cert: "c", Key: "k"}
	cfg.Paths.Data = dir
	if err := cfg.Save(filepath.Join(dir, "config.yaml")); err != nil {
		t.Fatal(err)
	}
	chain, key := filepath.Join(dir, "cert-1.pem"), filepath.Join(dir, "cert-1.key")
	if err := tlsutil.GenerateNeutral(chain, key); err != nil {
		t.Fatal(err)
	}
	fs, srv := &fakeSites{q: st.Q}, &fakeServer{}
	svc := NewService(Deps{
		Store: st, Config: cfg, Sites: fs, Server: srv, Sockets: "/run/ingrest-edge/panel",
		CertOK: func(_ context.Context, id string) (bool, error) { return id == "cert-1", nil },
		CertFor: func(_ context.Context, id, domain string) (string, string, error) {
			if id != "cert-1" || domain != "hooks.example.com" && domain != "panel.example.com" {
				return "", "", errors.New("the certificate does not cover " + domain)
			}
			return chain, key, nil
		},
		HostIP:     func() string { return "192.0.2.10" },
		Restart:    func() error { return nil },
		CanRestart: func() error { return nil },
	})
	return svc, fs, srv, cfg
}

func TestUpdateDomainAndAllowlist(t *testing.T) {
	svc, fs, srv, cfg := newTest(t)
	client := netip.MustParseAddr("203.0.113.7")
	srv.restricted = true
	in := PanelAccess{Domain: "Panel.Example.com", Certificate: "cert-1", WebServer: new(true), Port: 24817}
	v, err := svc.Update(t.Context(), in, client, false, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if fs.last == nil || fs.last.Spec.Domains[0] != "panel.example.com" || fs.last.Spec.TLS == nil {
		t.Fatalf("panel site %+v", fs.last)
	}
	if got := fs.last.Spec.Upstreams[0].Servers[0].Address; got != "unix:/run/ingrest-edge/panel/"+sites.PanelSocket {
		t.Fatalf("upstream %s", got)
	}
	if !v.Restricted || v.Restart || len(v.Warnings) == 0 {
		t.Fatalf("restricted %v restart %v warnings %v", v.Restricted, v.Restart, v.Warnings)
	}
	if data, err := os.ReadFile(cfg.Path()); err == nil && strings.Contains(string(data), "allow_ips") {
		t.Fatalf("allow_ips written back: %s", data)
	}
	if site := mainSite(t, svc); site == nil {
		t.Fatal("no panel site")
	}
}

func TestUpdateRejects(t *testing.T) {
	svc, _, _, _ := newTest(t)
	client := netip.MustParseAddr("203.0.113.7")
	cases := []PanelAccess{
		{Port: 24817, Domain: "*.example.com"},
		{Port: 24817, Domain: "panel.example.com", Certificate: "missing"},
		{Port: 443},
	}
	for i, in := range cases {
		if _, err := svc.Update(t.Context(), in, client, false, "admin"); err == nil {
			t.Fatalf("case %d accepted", i)
		}
	}
}

func TestDoctorRunsAreKept(t *testing.T) {
	s := &Service{}
	runs := 0
	s.runDoctor = func(ctx context.Context) []doctor.Check {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("a run must have a deadline")
		}
		runs++
		return []doctor.Check{}
	}
	s.doctor(t.Context())
	s.doctor(t.Context())
	if runs != 1 {
		t.Fatalf("%d runs", runs)
	}
	s.doctorAt = time.Now().Add(-2 * doctorKeep)
	s.doctor(t.Context())
	if runs != 2 {
		t.Fatalf("%d runs", runs)
	}
}

func TestAccessURLs(t *testing.T) {
	const entry = "/entry-path-123"
	hostIP := func() string { return "192.0.2.5" }
	cases := []struct {
		name   string
		listen string
		hostIP func() string
		ds     *domainSetting
		want   []string
	}{
		{"bound host", "127.0.0.1:24817", hostIP, nil, []string{"https://127.0.0.1:24817" + entry}},
		{"any v4", "0.0.0.0:24817", hostIP, nil, []string{"https://192.0.2.5:24817" + entry}},
		{"any v6", "[::]:24817", hostIP, nil, []string{"https://192.0.2.5:24817" + entry}},
		{"empty host", ":24817", hostIP, nil, []string{"https://192.0.2.5:24817" + entry}},
		{"no host ip", ":24817", nil, nil, []string{}},
		{"host ip unknown", "0.0.0.0:24817", func() string { return "" }, nil, []string{}},
		{"domain with a certificate", "127.0.0.1:24817", nil, &domainSetting{Domain: "p.example.com", Certificate: "cert-1", WebServer: true}, []string{"https://p.example.com" + entry, "https://p.example.com:24817" + entry, "https://127.0.0.1:24817" + entry}},
		{"domain with a dead certificate", "127.0.0.1:24817", nil, &domainSetting{Domain: "p.example.com", Certificate: "gone", WebServer: true}, []string{"http://p.example.com" + entry, "https://127.0.0.1:24817" + entry}},
		{"domain without a certificate", "127.0.0.1:24817", nil, &domainSetting{Domain: "p.example.com", WebServer: true}, []string{"http://p.example.com" + entry, "https://127.0.0.1:24817" + entry}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			svc, _, _, cfg := newTest(t)
			cfg.Listen = c.listen
			svc.d.HostIP = c.hostIP
			if c.ds != nil {
				if err := svc.saveJSON(t.Context(), accessKey, *c.ds); err != nil {
					t.Fatal(err)
				}
			}
			v, err := svc.Access(t.Context(), netip.Addr{})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(v.URLs, c.want) {
				t.Fatalf("urls %v, want %v", v.URLs, c.want)
			}
		})
	}
}

func TestAccessURLsNameTheExternalAddress(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	svc.d.HostIP = func() string { return "192.168.0.130" }
	external := ""
	svc.d.Outward = func(hosts []string) []string {
		if external == "" || !slices.Contains(hosts, "192.168.0.130") {
			return hosts
		}
		return append([]string{external}, hosts...)
	}
	svc.d.Interfaces = func(...string) []netifs.HostInterface {
		return []netifs.HostInterface{
			{Name: "ens3", Up: true, Addresses: []netifs.HostAddress{{Address: "192.168.0.130", Family: "ipv4"}}},
			{Name: "wg0", Up: true, Addresses: []netifs.HostAddress{{Address: "10.8.0.1", Family: "ipv4"}}},
		}
	}
	for _, step := range []struct {
		name       string
		external   string
		listen     string
		interfaces []string
		family     string
		want       []string
	}{
		{"not set", "", ":24817", nil, "", []string{"192.168.0.130"}},
		{"set", "9.9.9.9", ":24817", nil, "", []string{"9.9.9.9", "192.168.0.130"}},
		{"on the interface behind it", "9.9.9.9", ":24817", []string{"ens3"}, "", []string{"9.9.9.9", "192.168.0.130"}},
		{"on a tunnel only", "9.9.9.9", ":24817", []string{"wg0"}, "", []string{"10.8.0.1"}},
		{"IPv4 only", "9.9.9.9", ":24817", nil, FamilyIPv4, []string{"9.9.9.9", "192.168.0.130"}},
		{"loopback only", "9.9.9.9", "127.0.0.1:24817", nil, "", []string{"127.0.0.1"}},
		{"removed", "", ":24817", nil, "", []string{"192.168.0.130"}},
	} {
		external, cfg.Listen, cfg.ListenInterfaces, cfg.ListenFamily = step.external, step.listen, step.interfaces, step.family
		v, err := svc.Access(t.Context(), netip.Addr{})
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		for _, h := range step.want {
			want = append(want, "https://"+h+":24817"+cfg.EntryPath)
		}
		if !slices.Equal(v.URLs, want) {
			t.Fatalf("%s: urls %v, want %v", step.name, v.URLs, want)
		}
	}
}

func TestCertReadyWithoutLookup(t *testing.T) {
	svc, _, _, _ := newTest(t)
	svc.d.CertOK = nil
	if ok, err := svc.certReady(t.Context(), "cert-1"); ok || err != nil {
		t.Fatalf("no lookup: %v %v", ok, err)
	}
}

func TestPortChange(t *testing.T) {
	t.Setenv("INVOCATION_ID", "")
	svc, _, _, cfg := newTest(t)
	client := netip.MustParseAddr("203.0.113.7")
	for _, port := range []int{80, 443} {
		_, err := svc.Update(t.Context(), PanelAccess{Port: port}, client, false, "admin")
		var fe *fielderr.Error
		if !errors.As(err, &fe) || fe.Field != "port" || !strings.Contains(fe.Msg, "web server") {
			t.Fatalf("port %d: %v", port, err)
		}
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	v, err := svc.Update(t.Context(), PanelAccess{Port: port}, client, false, "admin")
	if err != nil {
		t.Fatalf("free port: %v", err)
	}
	if !v.Restart || cfg.Listen != "127.0.0.1:"+strconv.Itoa(port) {
		t.Fatalf("restart %v, listen %s", v.Restart, cfg.Listen)
	}
}

func TestNewServiceRestartDefault(t *testing.T) {
	if NewService(Deps{}).d.Restart == nil {
		t.Fatal("no restart function")
	}
}

func TestPasskeyOrigins(t *testing.T) {
	cases := []struct {
		name   string
		listen string
		ds     domainSetting
		want   []string
	}{
		{"own port and web server", "0.0.0.0:24817", domainSetting{Domain: "p.example.com", Certificate: "cert-1", WebServer: true}, []string{"https://p.example.com:24817", "https://p.example.com"}},
		{"own port only", "0.0.0.0:24817", domainSetting{Domain: "p.example.com", Certificate: "cert-1"}, []string{"https://p.example.com:24817"}},
		{"panel on 443", "0.0.0.0:443", domainSetting{Domain: "p.example.com", Certificate: "cert-1"}, []string{"https://p.example.com"}},
		{"dead certificate", "0.0.0.0:24817", domainSetting{Domain: "p.example.com", Certificate: "gone", WebServer: true}, nil},
		{"no domain", "0.0.0.0:24817", domainSetting{}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			svc, _, _, cfg := newTest(t)
			cfg.Listen = c.listen
			if err := svc.saveJSON(t.Context(), accessKey, c.ds); err != nil {
				t.Fatal(err)
			}
			if got := svc.PasskeyOrigins(t.Context()); !slices.Equal(got, c.want) {
				t.Fatalf("origins %v, want %v", got, c.want)
			}
		})
	}
}

func TestAccessClientNetwork(t *testing.T) {
	svc, _, _, _ := newTest(t)
	svc.d.Network = func(ip netip.Addr) (uint32, string) {
		if ip == netip.MustParseAddr("198.51.100.9") {
			return 64496, "Example Net"
		}
		return 0, ""
	}
	for _, c := range []struct {
		ip   netip.Addr
		asn  uint32
		org  string
		want string
	}{
		{netip.MustParseAddr("198.51.100.9"), 64496, "Example Net", "198.51.100.9"},
		{netip.MustParseAddr("192.168.1.5"), 0, "", "192.168.1.5"},
		{netip.Addr{}, 0, "", ""},
	} {
		v, err := svc.Access(t.Context(), c.ip)
		if err != nil {
			t.Fatal(err)
		}
		if v.ClientIP != c.want || v.ClientASN != c.asn || v.ClientASNOrg != c.org {
			t.Fatalf("%v: ip %q asn %d org %q", c.ip, v.ClientIP, v.ClientASN, v.ClientASNOrg)
		}
	}
}
