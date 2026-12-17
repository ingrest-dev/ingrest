package sites

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/nginxconf"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func testPaths(root string) edge.Paths {
	run := filepath.Join(root, "run")
	return edge.Paths{
		Conf: filepath.Join(root, "conf"), Certs: filepath.Join(root, "certs"), ACME: filepath.Join(root, "acme"),
		Sites: filepath.Join(root, "sites"), GeoIP: filepath.Join(root, "geoip"), Logs: filepath.Join(root, "logs"),
		Cache: filepath.Join(root, "cache"), Run: run, Upstreams: filepath.Join(run, "upstreams"), Listen: filepath.Join(run, "listen"),
		APISocket: filepath.Join(run, "api", "api.sock"),
	}
}

type testHost struct{ edge.OSHost }

func (testHost) IPv6() bool { return false }

func newService(t *testing.T) *Service {
	t.Helper()
	root := t.TempDir()
	st := storetest.OpenAt(t, filepath.Join(root, "db"))
	m := edge.NewManager(testPaths(root), st, nil, testHost{})
	if err := m.AllowQUIC(t.Context()); err != nil {
		t.Fatal(err)
	}
	return NewService(st, m, nil)
}

func proxySite(name string, domains ...string) Site {
	return Site{Name: name, Type: TypeProxy, Enabled: true, Spec: Spec{
		Domains:   domains,
		Upstreams: []Upstream{{Name: "app", Servers: []Server{{Address: "127.0.0.1:8080"}}}},
		Proxy:     &Proxy{Upstream: "app"},
	}}
}

func TestValidate(t *testing.T) {
	v := validator{upstreamsDir: "/run/ingrest/upstreams"}
	ok := []Site{
		proxySite("app", "example.com", "*.example.com", "EXAMPLE.org."),
		{Name: "docs", Type: TypeStatic, Spec: Spec{Domains: []string{"docs.example.com"}, Root: "dist", Read: []string{"storage/app/public"}, Static: &Static{SPA: true}, Browser: &BrowserCache{Assets: "7d"}}},
		{Name: "old", Type: TypeRedirect, Spec: Spec{Domains: []string{"old.example.com"}, Redirect: &Redirect{URL: "https://example.com", PreservePath: true}}},
		{Name: "pg", Type: TypeStream, Spec: Spec{Upstreams: []Upstream{{Name: "db", Discovery: true}}, Stream: &Stream{Port: 5432, Upstream: "db"}}},
		{Name: "tls", Type: TypeStream, Spec: Spec{Domains: []string{"git.example.com"}, Upstreams: []Upstream{{Name: "b", Servers: []Server{{Address: "unix:/run/ingrest/upstreams/git.sock"}}}}, Stream: &Stream{Passthrough: true, Upstream: "b"}}},
	}
	for _, s := range ok {
		if err := v.site(&s); err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
	}
	if ok[0].Spec.Domains[2] != "example.org" || ok[4].Spec.Stream.Port != 443 {
		t.Fatal("not normalized")
	}

	mutate := func(f func(*Site)) Site {
		s := proxySite("app", "example.com")
		f(&s)
		return s
	}
	bad := map[string]Site{
		"name":                mutate(func(s *Site) { s.Name = "Bad_Name" }),
		"spec.domains[0]":     mutate(func(s *Site) { s.Spec.Domains = []string{"exa mple.com"} }),
		"spec.domains[1]":     mutate(func(s *Site) { s.Spec.Domains = []string{"a.com", "a.com"} }),
		"spec.domains":        mutate(func(s *Site) { s.Spec.Domains = nil }),
		"spec.proxy.upstream": mutate(func(s *Site) { s.Spec.Proxy.Upstream = "nope" }),
		"spec.upstreams[0].servers[0].address": mutate(func(s *Site) {
			s.Spec.Upstreams[0].Servers[0].Address = "unix:/run/ingrest/upstreams/../../etc/x.sock"
		}),
		"spec.static":           mutate(func(s *Site) { s.Spec.Static = &Static{} }),
		"spec.headers[0].value": mutate(func(s *Site) { s.Spec.Headers = []Header{{Name: "X-A", Value: "a\nb"}} }),
		"spec.raw":              mutate(func(s *Site) { s.Spec.Raw = "} server {" }),
		"spec.max_body_size":    mutate(func(s *Site) { s.Spec.MaxBodySize = "10m; evil" }),
		"spec.read[1]":          mutate(func(s *Site) { s.Spec.Read = []string{"uploads", "../other"} }),
		"spec.read[0]":          mutate(func(s *Site) { s.Spec.Read = []string{"/srv/sites/x"} }),
		"spec.locations[0].path": mutate(func(s *Site) {
			s.Spec.Locations = []Location{{Path: "/.well-known/acme-challenge/x", Action: "proxy", Upstream: "app"}}
		}),
		"spec.locations[0].host": mutate(func(s *Site) {
			s.Spec.Locations = []Location{{Path: "/x", Action: "proxy", Upstream: "app", Host: "a.com\"; return 200"}}
		}),
		"spec.locations[0].upstream": mutate(func(s *Site) { s.Spec.Locations = []Location{{Path: "/x", Action: "proxy", Upstream: "zzz"}} }),
		"spec.upstreams[0].servers":  mutate(func(s *Site) { s.Spec.Upstreams[0].Servers = nil }),
		"spec.upstreams[0].servers[0].address#host": mutate(func(s *Site) {
			s.Spec.Upstreams[0].Servers[0].Address = "evil;host:80"
		}),
		"spec.upstreams[0].servers[0].address#sticky": mutate(func(s *Site) {
			s.Spec.Upstreams[0].Sticky = true
			s.Spec.Upstreams[0].Servers[0].Address = "app.internal:80"
		}),
	}
	for field, s := range bad {
		err := v.site(&s)
		var fe *fielderr.Error
		if !errors.As(err, &fe) || fe.Field != strings.Split(field, "#")[0] || !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v", field, err)
		}
	}
}

func TestRender(t *testing.T) {
	r := Renderer{Paths: testPaths("/x"), IPv6: true, Modules: []string{"brotli"}}
	app := proxySite("app", "example.com")
	app.Spec.Upstreams[0].Keepalive = 16
	app.Spec.Upstreams[0].Balance = "least_conn"
	app.Spec.Compression = true
	app.Spec.Headers = []Header{{Name: "X-Frame-Options", Value: "DENY"}}
	app.Spec.Locations = []Location{
		{Path: "/static/", Match: "prefix", Action: "proxy", Upstream: "app", Cache: &Cache{StatusHeader: true}},
		{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "app"},
	}
	pt := Site{Name: "git", Type: TypeStream, Enabled: true, Spec: Spec{Domains: []string{"git.example.com"}, Upstreams: []Upstream{{Name: "b", Servers: []Server{{Address: "10.0.0.2:443"}}}}, Stream: &Stream{Passthrough: true, Port: 443, Protocol: "tcp", Upstream: "b"}}}
	off := proxySite("off", "off.example.com")
	off.Enabled = false
	b := r.Bundle([]Site{app, pt, off})
	if !b.SNI || b.Files["http.d/off.conf"] != nil {
		t.Fatalf("bundle %v", b.SNI)
	}
	conf := string(b.Files["http.d/app.conf"])
	for _, want := range []string{
		"upstream app_app {\n    zone app_app 256k;\n    least_conn;\n    # field: spec.upstreams[0].servers[0]\n    server 127.0.0.1:8080;\n    keepalive 16;\n}",
		"    listen [::]:80;\n",
		"    # field: spec.domains\n    server_name example.com;\n",
		"    add_header X-Frame-Options \"DENY\" always;\n",
		"    brotli on;\n",
		"location ^~ /.well-known/acme-challenge/ {\n        root /x/acme;",
		"location /static/ {",
		"        add_header X-Frame-Options \"DENY\" always;\n        # field: spec.locations[0].cache\n        add_header X-Cache-Status \"$upstream_cache_status\" always;",
		"fastcgi_pass app_app;",
		"location ~ \"\\\\.php$\" {",
		"proxy_pass http://app_app;",
		"proxy_set_header Connection $ingrest_connection;",
	} {
		if !strings.Contains(conf, want) {
			t.Fatalf("missing %q in\n%s", want, conf)
		}
	}
	stream := string(b.Files["stream.d/git.conf"])
	if !strings.Contains(stream, "listen unix:/x/run/listen/sni-git.sock proxy_protocol;") || !strings.Contains(stream, "proxy_pass git_b;") {
		t.Fatal(stream)
	}
	if string(b.Files["sni.map"]) != "git.example.com unix:/x/run/listen/sni-git.sock;\n" {
		t.Fatal(string(b.Files["sni.map"]))
	}
	if !strings.Contains(string(b.Files[commonFile]), "map $http_upgrade $ingrest_connection {\n    default \"\";\n    ~*^websocket$ upgrade;\n}") {
		t.Fatalf("only websocket may upgrade the backend connection (h2c would tunnel past Shield):\n%s", b.Files[commonFile])
	}

	m := app
	m.Spec.Maintenance = true
	conf = string(r.Bundle([]Site{m}).Files["http.d/app.conf"])
	if !strings.Contains(conf, edge.StubServe(503)) || strings.Contains(conf, "proxy_pass") || !strings.Contains(conf, "acme-challenge") {
		t.Fatal(conf)
	}
}

func TestServiceLifecycle(t *testing.T) {
	svc := newService(t)
	ctx := t.Context()
	opts := Options{Actor: "test"}

	dry, err := svc.Create(ctx, proxySite("app", "example.com"), Options{Actor: "test", DryRun: true})
	if err != nil || !dry.Changed || !strings.Contains(dry.Diff, "+server_name example.com;") && !strings.Contains(dry.Diff, "server_name example.com;") {
		t.Fatalf("dry run: %v %+v", err, dry)
	}
	if list, _ := svc.List(ctx); len(list) != 0 {
		t.Fatal("dry run stored the site")
	}

	res, err := svc.Create(ctx, proxySite("app", "example.com"), opts)
	if err != nil || res.Version == "" || !res.Changed {
		t.Fatalf("create: %v %+v", err, res)
	}
	v1 := res.Version
	conf, err := os.ReadFile(filepath.Join(svc.edge.Paths().Conf, "current", "http.d", "app.conf"))
	if err != nil || !strings.Contains(string(conf), "server_name example.com;") {
		t.Fatalf("rendered: %v %s", err, conf)
	}
	if cfg, err := svc.Config(ctx, res.Site.ID); err != nil || cfg.Path != "http.d/app.conf" || cfg.Content != strings.TrimPrefix(string(conf), edge.DiskHeader) || !cfg.Applied {
		t.Fatalf("config: %v %+v", err, cfg)
	}
	if _, err := svc.Create(ctx, proxySite("app", "other.com"), opts); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("duplicate name: %v", err)
	}
	var fe *fielderr.Error
	if _, err := svc.Create(ctx, proxySite("app2", "example.com"), opts); !errors.As(err, &fe) || fe.Field != "spec.domains[0]" {
		t.Fatalf("duplicate domain: %v", err)
	}

	id := res.Site.ID
	upd := proxySite("app", "example.com", "www.example.com")
	res, err = svc.Update(ctx, id, upd, opts)
	if err != nil || !res.Changed || !strings.Contains(res.Diff, "+    server_name example.com www.example.com;") {
		t.Fatalf("update: %v %+v", err, res)
	}
	got, _ := svc.Get(ctx, id)
	if len(got.Spec.Domains) != 2 || got.Name != "app" {
		t.Fatalf("stored %+v", got)
	}

	if _, err := svc.Delete(ctx, id, opts); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Get(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}

	res, err = svc.Rollback(ctx, v1, opts)
	if err != nil || !res.Changed {
		t.Fatalf("rollback: %v %+v", err, res)
	}
	got, err = svc.Get(ctx, id)
	if err != nil || len(got.Spec.Domains) != 1 {
		t.Fatalf("rolled back site %+v %v", got, err)
	}
	versions, err := svc.edge.Versions(ctx, "", 10)
	if err != nil || len(versions) != 4 || versions[0].Message != "rollback to "+v1 || versions[3].Actor != "test" {
		t.Fatalf("versions %+v %v", versions, err)
	}
	if _, err := svc.Rollback(ctx, "0190e8c0-0000-7000-8000-000000000000", opts); !errors.Is(err, ErrVersionNotFound) {
		t.Fatal(err)
	}

	static := Site{Name: "docs", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"docs.example.com"}}}
	if _, err := svc.Create(ctx, static, opts); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(svc.edge.Paths().Sites, "docs", "public")); err != nil || !fi.IsDir() {
		t.Fatal("static root not created")
	}
}

func TestRenderTLS(t *testing.T) {
	files := func(id string) (string, string, bool) {
		return "/x/certs/" + id + "/fullchain.pem", "/x/certs/" + id + "/privkey.pem", id == "c1"
	}
	r := Renderer{Paths: testPaths("/x"), Certs: files, QUIC: true}
	app := proxySite("app", "example.com")
	app.Spec.TLS = &TLS{Certificate: "c1", HSTS: true, HTTP3: true, Profile: "modern"}
	b := r.Bundle([]Site{app})
	conf := string(b.Files["http.d/app.conf"])
	for _, want := range []string{
		"    listen 80;\n    server_name example.com;\n    location ^~ /.well-known/acme-challenge/ {\n        root /x/acme;\n    }\n    location / {\n        return 301 https://$host$request_uri;",
		"    listen 443 ssl;\n    listen 443 quic;\n    http3 on;\n    http2 on;\n",
		"ssl_certificate /x/certs/c1/fullchain.pem;",
		"ssl_certificate_key /x/certs/c1/privkey.pem;",
		"ssl_protocols TLSv1.3;",
		`add_header Strict-Transport-Security "max-age=63072000" always;`,
		`add_header Alt-Svc "h3=\":443\"; ma=86400" always;`,
	} {
		if !strings.Contains(conf, want) {
			t.Fatalf("missing %q in\n%s", want, conf)
		}
	}
	if !slices.Equal(b.QUIC, []string{"app"}) {
		t.Fatal("quic flag")
	}

	pt := Site{Name: "git", Type: TypeStream, Enabled: true, Spec: Spec{Domains: []string{"git.example.com"}, Upstreams: []Upstream{{Name: "b", Servers: []Server{{Address: "10.0.0.2:443"}}}}, Stream: &Stream{Passthrough: true, Port: 443, Protocol: "tcp", Upstream: "b"}}}
	app.Spec.TLS.KeepHTTP = true
	conf = string(r.Bundle([]Site{app, pt}).Files["http.d/app.conf"])
	if !strings.Contains(conf, "listen unix:/x/run/listen/https.sock ssl proxy_protocol;") || strings.Contains(conf, "return 301") || !strings.Contains(conf, "listen 80;") {
		t.Fatal(conf)
	}

	app.Spec.TLS.Certificate = "pending"
	b = r.Bundle([]Site{app})
	conf = string(b.Files["http.d/app.conf"])
	if strings.Contains(conf, "ssl") || strings.Contains(conf, "Strict-Transport") || len(b.QUIC) > 0 {
		t.Fatal(conf)
	}
}

type testGuard struct{}

func (testGuard) HTTP(list []Site) string { return fmt.Sprintf("# guard %d\n", len(list)) }

func (testGuard) Server(s Site) []string { return []string{"set $shield " + s.Name + ";"} }

func (testGuard) Fingerprints() bool { return false }

func (testGuard) Files(Site) []string { return nil }

func (testGuard) Extra([]Site) map[string][]byte {
	return map[string][]byte{"waf/test.conf": []byte("x")}
}

func TestRenderGuard(t *testing.T) {
	r := Renderer{Paths: testPaths("/x"), Guard: testGuard{}}
	b := r.Bundle([]Site{proxySite("app", "example.com")})
	if string(b.Files[GuardFile]) != "# guard 1\n" {
		t.Fatalf("guard file: %q", b.Files[GuardFile])
	}
	if string(b.Files["waf/test.conf"]) != "x" {
		t.Fatalf("guard extra: %q", b.Files["waf/test.conf"])
	}
	conf := nginxconf.StripMarkers(string(b.Files["http.d/app.conf"]))
	if !strings.Contains(conf, "    server_name example.com;\n    set $ingrest_site app;\n    log_by_lua_block { require(\"ingrest.stats\").log() }\n    set $shield app;\n") {
		t.Fatalf("server lines:\n%s", conf)
	}
	docs := Site{Name: "docs", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"docs.example.com"}, Static: &Static{}}}
	if conf := string(r.Bundle([]Site{docs}).Files["http.d/docs.conf"]); strings.Contains(conf, "log_by_lua") {
		t.Fatalf("static site runs lua:\n%s", conf)
	}
}

func TestRenderPrivate(t *testing.T) {
	addrs := map[string][]netip.Addr{"tailscale0": {netip.MustParseAddr("100.64.0.2"), netip.MustParseAddr("fd7a:115c:a1e0::2")}}
	r := Renderer{Paths: testPaths("/x"), IPv6: true, Mesh: func(n string) []netip.Addr { return addrs[n] }, Certs: func(id string) (string, string, bool) { return "/c.pem", "/k.pem", true }}
	pub := proxySite("pub", "example.com")
	app := proxySite("app", "app.mesh.test")
	app.Spec.Private = "tailscale0"
	b := r.Bundle([]Site{pub, app})
	conf := string(b.Files["http.d/app.conf"])
	if !strings.Contains(conf, "    listen 100.64.0.2:80;\n    listen [fd7a:115c:a1e0::2]:80;\n    # field: spec.domains\n    server_name app.mesh.test;") || strings.Contains(conf, "listen 80;") {
		t.Fatal(conf)
	}
	if pc := string(b.Files["http.d/pub.conf"]); !strings.Contains(pc, "listen 80;") || !strings.Contains(pc, `set $shield "";`) {
		t.Fatal("public site")
	}
	def := string(b.Files[MeshFile])
	if !strings.Contains(def, "listen 100.64.0.2:80 default_server;\n    set $ingrest_site \"\";\n    set $shield \"\";\n    return 444;") || strings.Contains(def, "443") {
		t.Fatal(def)
	}

	app.Spec.TLS = &TLS{Certificate: "c1"}
	b = r.Bundle([]Site{app})
	conf = string(b.Files["http.d/app.conf"])
	if !strings.Contains(conf, "listen 100.64.0.2:443 ssl;") || !strings.Contains(conf, "listen [fd7a:115c:a1e0::2]:80;\n    server_name app.mesh.test;\n    location ^~ /.well-known") {
		t.Fatal(conf)
	}
	if !strings.Contains(string(b.Files[MeshFile]), "listen [fd7a:115c:a1e0::2]:443 ssl default_server;\n    ssl_reject_handshake on;") {
		t.Fatal(string(b.Files[MeshFile]))
	}

	pt := Site{Name: "git", Type: TypeStream, Enabled: true, Spec: Spec{Domains: []string{"git.example.com"}, Upstreams: []Upstream{{Name: "b", Servers: []Server{{Address: "10.0.0.2:443"}}}}, Stream: &Stream{Passthrough: true, Port: 443, Protocol: "tcp", Upstream: "b"}}}
	b = r.Bundle([]Site{app, pt})
	conf = string(b.Files["http.d/app.conf"])
	if !strings.Contains(conf, `if ($proxy_protocol_server_addr$server_addr !~ "^(100\.64\.0\.2|fd7a:115c:a1e0::2)(unix:)?$") {`) || strings.Contains(string(b.Files[MeshFile]), "443") {
		t.Fatal(conf)
	}

	app.Spec.Private = "wt0"
	b = r.Bundle([]Site{app})
	conf = string(b.Files["http.d/app.conf"])
	if strings.Contains(conf, "server {") || !strings.Contains(conf, "not served") || b.Files[MeshFile] != nil {
		t.Fatal(conf)
	}

	v := validator{}
	bad := proxySite("bad", "x.test")
	bad.Spec.Private = "eth0"
	if err := v.site(&bad); err == nil {
		t.Fatal("eth0 accepted")
	}
	bad.Spec.Private = "tailscale0"
	bad.Spec.TLS = &TLS{Certificate: "c", HTTP3: true}
	if err := v.site(&bad); err == nil {
		t.Fatal("http3 accepted")
	}
}

func TestRawNeedsSudo(t *testing.T) {
	svc := newService(t)
	ctx := t.Context()
	site := proxySite("app", "example.com")
	site.Spec.Raw = "server_name panel.example.com;"
	if _, err := svc.Create(ctx, site, Options{Actor: "test", DryRun: true}); !errors.Is(err, ErrSudoRequired) {
		t.Fatalf("raw without sudo: %v", err)
	}
	res, err := svc.Create(ctx, site, Options{Actor: "test", Sudo: true})
	if err != nil {
		t.Fatal(err)
	}
	same := *res.Site
	same.Enabled = false
	if _, err := svc.Update(ctx, same.ID, same, Options{Actor: "test"}); err != nil {
		t.Fatalf("unchanged raw needs no sudo: %v", err)
	}
	same.Spec.Raw += "\nlocation /x {\n    return 204;\n}"
	if _, err := svc.Update(ctx, same.ID, same, Options{Actor: "test"}); !errors.Is(err, ErrSudoRequired) {
		t.Fatalf("raw location without sudo: %v", err)
	}
	same.Spec.Raw = ""
	if _, err := svc.Update(ctx, same.ID, same, Options{Actor: "test"}); err != nil {
		t.Fatalf("removing raw needs no sudo: %v", err)
	}
}

func TestRootVariables(t *testing.T) {
	v := validator{upstreamsDir: "/run/ingrest/upstreams"}
	for _, root := range []string{"public/$http_x", "public;x", "a'b"} {
		s := Site{Name: "st", Type: TypeStatic, Spec: Spec{Domains: []string{"st.example.com"}, Root: root, Static: &Static{}}}
		if err := v.site(&s); err == nil {
			t.Fatalf("root %q accepted", root)
		}
	}
	s := proxySite("fp", "fp.example.com")
	s.Spec.Locations = []Location{{Path: "/", Action: "fastcgi", Upstream: "app", ScriptRoot: "/var/www/$http_x"}}
	if err := v.site(&s); err == nil {
		t.Fatal("script_root with a variable accepted")
	}
}

func TestStreamPortNeedsSudo(t *testing.T) {
	svc := newService(t)
	ctx := t.Context()
	site := Site{Name: "pg", Type: TypeStream, Enabled: true, Spec: Spec{Upstreams: []Upstream{{Name: "db", Servers: []Server{{Address: "127.0.0.1:5432"}}}}, Stream: &Stream{Port: 15432, Upstream: "db"}}}
	if _, err := svc.Create(ctx, site, Options{Actor: "test", DryRun: true}); !errors.Is(err, ErrSudoRequired) {
		t.Fatalf("stream port without sudo: %v", err)
	}
	res, err := svc.Create(ctx, site, Options{Actor: "test", Sudo: true})
	if err != nil {
		t.Fatal(err)
	}
	same := *res.Site
	same.Spec.Stream.ProxyProtocol = true
	if _, err := svc.Update(ctx, same.ID, same, Options{Actor: "test", DryRun: true}); err != nil {
		t.Fatalf("same port needs no sudo: %v", err)
	}
	same.Spec.Stream.Port = 15433
	if _, err := svc.Update(ctx, same.ID, same, Options{Actor: "test", DryRun: true}); !errors.Is(err, ErrSudoRequired) {
		t.Fatalf("new port without sudo: %v", err)
	}
	same.Spec.Stream.Port = 15432
	same.Spec.Upstreams[0].Servers[0].Address = "127.0.0.1:22"
	if _, err := svc.Update(ctx, same.ID, same, Options{Actor: "test", DryRun: true}); !errors.Is(err, ErrSudoRequired) {
		t.Fatalf("retargeted port without sudo: %v", err)
	}
	sni := Site{Name: "sni", Type: TypeStream, Enabled: true, Spec: Spec{Domains: []string{"x.example.com"}, Upstreams: []Upstream{{Name: "db", Servers: []Server{{Address: "127.0.0.1:5432"}}}}, Stream: &Stream{Passthrough: true, Upstream: "db"}}}
	if _, err := svc.Create(ctx, sni, Options{Actor: "test", DryRun: true}); !errors.Is(err, ErrSudoRequired) {
		t.Fatalf("passthrough without sudo: %v", err)
	}
	if _, err := svc.Create(ctx, sni, Options{Actor: "test", DryRun: true, Sudo: true}); err != nil {
		t.Fatalf("passthrough with sudo: %v", err)
	}
}

func TestRenderKeepalive(t *testing.T) {
	r := Renderer{Paths: testPaths("/x")}
	def := proxySite("def", "def.example.com")
	off := proxySite("off", "off.example.com")
	off.Spec.Upstreams[0].NoKeepalive = true
	b := r.Bundle([]Site{def, off})
	if c := string(b.Files["http.d/def.conf"]); !strings.Contains(c, "keepalive 32;") {
		t.Fatal(c)
	}
	if c := string(b.Files["http.d/off.conf"]); strings.Contains(c, "keepalive ") {
		t.Fatal(c)
	}
	off.Spec.Upstreams[0].Keepalive = 8
	if err := (validator{}).upstream("u", &off.Spec.Upstreams[0], false); err == nil {
		t.Fatal("keepalive with keepalive_off accepted")
	}
}

func TestCompressionUsesReadyFiles(t *testing.T) {
	site := Site{Name: "web", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"web.example.com"}, Root: "public", Static: &Static{}, Compression: true}}
	for _, c := range []struct {
		modules, algos, want, absent []string
	}{
		{[]string{"brotli", "zstd"}, nil, []string{"gzip_static on;", "brotli_static on;", "zstd_static on;"}, nil},
		{nil, nil, []string{"gzip_static on;"}, []string{"brotli_static", "zstd_static"}},
		{[]string{"brotli", "zstd"}, []string{"brotli"}, []string{"brotli_static on;"}, []string{"gzip_static", "zstd_static"}},
	} {
		s := site
		s.Spec.Algorithms = c.algos
		conf := string(Renderer{Paths: testPaths("/x"), Modules: c.modules}.Bundle([]Site{s}).Files["http.d/web.conf"])
		for _, w := range c.want {
			if !strings.Contains(conf, w) {
				t.Errorf("modules %v algos %v: missing %q", c.modules, c.algos, w)
			}
		}
		for _, a := range c.absent {
			if strings.Contains(conf, a) {
				t.Errorf("modules %v algos %v: unexpected %q", c.modules, c.algos, a)
			}
		}
	}
	s := site
	s.Spec.Compression = false
	if conf := string((Renderer{Paths: testPaths("/x"), Modules: []string{"brotli"}}).Bundle([]Site{s}).Files["http.d/web.conf"]); strings.Contains(conf, "_static on") {
		t.Fatalf("ready files used with compression off:\n%s", conf)
	}
}

func TestCompressionDefaultsRenderAsBefore(t *testing.T) {
	site := Site{Name: "web", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"web.example.com"}, Root: "public", Static: &Static{}, Compression: true}}
	types := "text/plain text/css text/xml text/javascript application/javascript application/json application/xml application/rss+xml application/manifest+json application/ld+json application/xhtml+xml application/wasm image/svg+xml font/ttf font/otf"
	want := "gzip_comp_level 4;\n    gzip_min_length 256;\n    gzip_types " + types + ";\n" +
		"    brotli on;\n    brotli_static on;\n    brotli_comp_level 4;\n    brotli_min_length 256;\n    brotli_types " + types + ";\n" +
		"    zstd on;\n    zstd_static on;\n    zstd_comp_level 3;\n    zstd_min_length 256;\n    zstd_types " + types + ";\n"
	for _, r := range []Renderer{
		{Paths: testPaths("/x"), Modules: []string{"brotli", "zstd"}},
		{Paths: testPaths("/x"), Modules: []string{"brotli", "zstd"}, Compress: edge.DefaultCompression()},
	} {
		if conf := string(r.Bundle([]Site{site}).Files["http.d/web.conf"]); !strings.Contains(conf, want) {
			t.Fatalf("default compression lines changed:\n%s", conf)
		}
	}
}

func TestCompressionCoversTextFormats(t *testing.T) {
	site := Site{Name: "web", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"web.example.com"}, Root: "public", Static: &Static{}, Compression: true}}
	conf := string(Renderer{Paths: testPaths("/x"), Modules: []string{"brotli", "zstd"}}.Bundle([]Site{site}).Files["http.d/web.conf"])
	for _, algo := range []string{"gzip", "brotli", "zstd"} {
		var types []string
		for line := range strings.Lines(conf) {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), algo+"_types "); ok {
				types = strings.Fields(strings.TrimSuffix(v, ";"))
			}
		}
		for _, want := range []string{"text/css", "application/javascript", "application/json", "image/svg+xml", "application/wasm", "application/ld+json", "application/xhtml+xml"} {
			if !slices.Contains(types, want) {
				t.Errorf("%s_types misses %s: %v", algo, want, types)
			}
		}
		for _, packed := range []string{"image/png", "image/jpeg", "image/webp", "font/woff2"} {
			if slices.Contains(types, packed) {
				t.Errorf("%s_types compresses the already packed %s", algo, packed)
			}
		}
	}
}

func TestPanelDomainSitesNeedSudo(t *testing.T) {
	svc := newService(t)
	svc.SetPanelDomains(func(context.Context) ([]string, error) { return []string{"dash.example.com"}, nil })
	ctx := t.Context()
	user := Options{Actor: "test"}
	other, err := svc.Create(ctx, proxySite("blog", "blog.example.com"), user)
	if err != nil {
		t.Fatalf("an unrelated site: %v", err)
	}
	for _, d := range []string{"dash.example.com", "*.example.com"} {
		if _, err := svc.Create(ctx, proxySite("x", d), Options{Actor: "test", DryRun: true}); !errors.Is(err, ErrSudoRequired) {
			t.Fatalf("%s without sudo: %v", d, err)
		}
	}
	res, err := svc.Create(ctx, proxySite("wild", "*.example.com"), Options{Actor: "test", Sudo: true})
	if err != nil {
		t.Fatal(err)
	}
	wild := *res.Site
	edit := other.Site
	edit.Spec.Upstreams[0].Servers[0].Address = "127.0.0.1:9001"
	if _, err := svc.Update(ctx, edit.ID, *edit, user); err != nil {
		t.Fatalf("an unrelated edit next to the wildcard: %v", err)
	}
	wild.Spec.Upstreams[0].Servers[0].Address = "203.0.113.9:80"
	if _, err := svc.Update(ctx, wild.ID, wild, user); !errors.Is(err, ErrSudoRequired) {
		t.Fatalf("retarget of the panel domain without sudo: %v", err)
	}
	wild.Enabled = false
	if _, err := svc.Update(ctx, wild.ID, wild, user); err != nil {
		t.Fatalf("disabling needs no sudo: %v", err)
	}
	wild.Enabled = true
	if _, err := svc.Update(ctx, wild.ID, wild, user); !errors.Is(err, ErrSudoRequired) {
		t.Fatalf("enabling it again without sudo: %v", err)
	}
	if _, err := svc.Delete(ctx, wild.ID, user); err != nil {
		t.Fatalf("delete needs no sudo: %v", err)
	}
}

func TestListenAddressesNeedSudo(t *testing.T) {
	svc := newService(t)
	ctx := t.Context()
	user := Options{Actor: "test"}
	site := proxySite("app", "app.example.com")
	site.Spec.Listen = []string{"192.0.2.10"}
	if _, err := svc.Create(ctx, site, Options{Actor: "test", DryRun: true}); !errors.Is(err, ErrSudoRequired) {
		t.Fatalf("listen without sudo: %v", err)
	}
	res, err := svc.Create(ctx, site, Options{Actor: "test", Sudo: true})
	if err != nil {
		t.Fatal(err)
	}
	same := *res.Site
	same.Spec.Upstreams[0].Servers[0].Address = "127.0.0.1:9001"
	if _, err := svc.Update(ctx, same.ID, same, user); err != nil {
		t.Fatalf("an unchanged listen needs no sudo: %v", err)
	}
	same.Spec.Listen = []string{"192.0.2.11"}
	if _, err := svc.Update(ctx, same.ID, same, user); !errors.Is(err, ErrSudoRequired) {
		t.Fatalf("a new listen address without sudo: %v", err)
	}
	same.Spec.Listen = nil
	if _, err := svc.Update(ctx, same.ID, same, user); err != nil {
		t.Fatalf("dropping listen needs no sudo: %v", err)
	}
}
