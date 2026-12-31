package sites

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/nginxconf"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

const testCert = "01a00000-0000-7000-8000-000000000001"

type fakeCerts struct{}

func (fakeCerts) Files(id string) (string, string, bool) {
	return "/x/certs/" + id + "/fullchain.pem", "/x/certs/" + id + "/privkey.pem", id == testCert
}

func (fakeCerts) Exists(_ context.Context, id string) (bool, error) { return id == testCert, nil }

type sceneT interface {
	Helper()
	Fatal(...any)
	Fatalf(string, ...any)
}

type confScene struct {
	t   sceneT
	svc *Service
	ctx context.Context
}

func newScene(t *testing.T) *confScene {
	t.Helper()
	root := t.TempDir()
	st := storetest.OpenAt(t, filepath.Join(root, "db"))
	m := edge.NewManager(testPaths(root), st, nil, testHost{})
	if err := m.AllowQUIC(t.Context()); err != nil {
		t.Fatal(err)
	}
	svc := NewService(st, m, fakeCerts{})
	return &confScene{t: t, svc: svc, ctx: t.Context()}
}

var (
	sudoOpts  = Options{Actor: "test", Sudo: true}
	plainOpts = Options{Actor: "test"}
	forceOpts = Options{Actor: "test", Force: true}
)

func (c *confScene) setCompression(v edge.EdgeCompression) {
	c.t.Helper()
	tun, err := c.svc.edge.Tuning(c.ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	tun.Compression = v
	if _, err := c.svc.edge.SetTuning(c.ctx, tun, edge.Meta{Actor: "test"}, false, false); err != nil {
		c.t.Fatal(err)
	}
}

func (c *confScene) wantLines(id string, lines ...string) {
	c.t.Helper()
	cfg, err := c.svc.Config(c.ctx, id)
	if err != nil {
		c.t.Fatal(err)
	}
	d := cfg.Content
	for _, l := range lines {
		if !strings.Contains(d, l) {
			c.t.Fatalf("%s has no %q:\n%s", id, l, d)
		}
	}
}

func (c *confScene) create(s Site) string {
	c.t.Helper()
	res, err := c.svc.Create(c.ctx, s, sudoOpts)
	if err != nil {
		c.t.Fatalf("create %s: %v", s.Name, err)
	}
	return res.Site.ID
}

func (c *confScene) update(id string, opts Options, fn func(*Site)) error {
	c.t.Helper()
	site, err := c.svc.Get(c.ctx, id)
	if err != nil {
		c.t.Fatal(err)
	}
	fn(site)
	_, err = c.svc.Update(c.ctx, id, *site, opts)
	return err
}

func (c *confScene) mustUpdate(id string, fn func(*Site)) {
	c.t.Helper()
	if err := c.update(id, plainOpts, fn); err != nil {
		c.t.Fatal(err)
	}
}

func (c *confScene) config(id string) *SiteConfig {
	c.t.Helper()
	cfg, err := c.svc.Config(c.ctx, id)
	if err != nil {
		c.t.Fatal(err)
	}
	return cfg
}

func (c *confScene) hand(id, from, to string) {
	c.t.Helper()
	cfg := c.config(id)
	if !strings.Contains(cfg.Content, from) {
		c.t.Fatalf("%q not in\n%s", from, cfg.Content)
	}
	if _, err := c.svc.SetConf(c.ctx, id, strings.Replace(cfg.Content, from, to, 1), sudoOpts); err != nil {
		c.t.Fatal(err)
	}
}

func (c *confScene) file(id string) SiteFile {
	c.t.Helper()
	files, err := c.svc.loadFiles(c.ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	return files[id]
}

func (c *confScene) common() string {
	c.t.Helper()
	b, err := os.ReadFile(filepath.Join(c.svc.edge.Paths().Conf, "current", commonFile))
	if err != nil {
		c.t.Fatal(err)
	}
	return string(b)
}

func (c *confScene) disk(name string) string {
	c.t.Helper()
	b, err := os.ReadFile(filepath.Join(c.svc.edge.Paths().Conf, "current", "http.d", name+".conf"))
	if err != nil {
		c.t.Fatal(err)
	}
	return strings.TrimPrefix(string(b), edge.DiskHeader)
}

func parsed(t sceneT, text string) *nginxconf.File {
	t.Helper()
	f, err := nginxconf.ParseString(text)
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	return f
}

func servers(f *nginxconf.File) []*nginxconf.Node {
	return nginxconf.FindAll(f.Nodes, "server")
}

func redirects(server *nginxconf.Node) bool {
	loc := nginxconf.Find(server.Block, "location", "/")
	return loc != nil && nginxconf.Find(loc.Block, "return", "301") != nil
}

func serverWith(t sceneT, text, name string) *nginxconf.Node {
	t.Helper()
	var found []*nginxconf.Node
	for _, s := range servers(parsed(t, text)) {
		if nginxconf.Find(s.Block, name) != nil {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d server blocks hold %s in\n%s", len(found), name, text)
	}
	return found[0]
}

const handEdit = "    # hand edit\n    server_tokens off;\n"

var routeHandEdit = regexp.MustCompile(`(?m)^[ \t]*# own \S+\n[ \t]*add_header X-Own-\S+ 1;\n`)

func (c *confScene) checkHand(id, name string) {
	c.t.Helper()
	f := c.file(id)
	if !strings.Contains(f.Conf, handEdit) {
		c.t.Fatalf("hand edit lost:\n%s", f.Conf)
	}
	if !nginxconf.Same(routeHandEdit.ReplaceAllString(strings.Replace(f.Conf, handEdit, "", 1), ""), f.Base) {
		c.t.Fatalf("file does not follow the settings:\n--- conf\n%s\n--- render\n%s", f.Conf, nginxconf.StripMarkers(f.Base))
	}
	if issues := nginxconf.Validate(parsed(c.t, f.Conf), nginxconf.CtxHTTP, nginxconf.Default()); len(issues) > 0 {
		c.t.Fatalf("%v\n%s", issues, f.Conf)
	}
	if cfg := c.config(id); len(cfg.Drift) > 0 {
		c.t.Fatalf("drift %v", cfg.Drift)
	}
	site, _ := c.svc.Get(c.ctx, id)
	if !site.Enabled {
		return
	}
	d := c.disk(name)
	if d != c.svc.edge.Materialized(f.Conf) {
		c.t.Fatalf("disk differs from the stored file:\n%s", d)
	}
	if s := serverWith(c.t, d, "server_tokens"); redirects(s) {
		c.t.Fatalf("hand edit ended up in the redirect server:\n%s", d)
	}
}

func TestConfFollowsEditorChanges(t *testing.T) {
	c := newScene(t)
	id := c.create(proxySite("app", "example.com"))
	c.hand(id, "    server_name example.com;\n", "    server_name example.com;\n"+handEdit)
	c.checkHand(id, "app")

	var git string
	steps := []struct {
		name string
		do   func()
	}{
		{"add header", func() { c.mustUpdate(id, func(s *Site) { s.Spec.Headers = []Header{{Name: "X-A", Value: "1"}} }) }},
		{"change header", func() { c.mustUpdate(id, func(s *Site) { s.Spec.Headers[0].Value = "2" }) }},
		{"second header", func() {
			c.mustUpdate(id, func(s *Site) { s.Spec.Headers = append(s.Spec.Headers, Header{Name: "X-B", Value: "b c"}) })
		}},
		{"tls on", func() { c.mustUpdate(id, func(s *Site) { s.Spec.TLS = &TLS{Certificate: testCert} }) }},
		{"hsts", func() { c.mustUpdate(id, func(s *Site) { s.Spec.TLS.HSTS = true }) }},
		{"http3", func() { c.mustUpdate(id, func(s *Site) { s.Spec.TLS.HTTP3 = true }) }},
		{"modern profile", func() { c.mustUpdate(id, func(s *Site) { s.Spec.TLS.Profile = "modern" }) }},
		{"alias and canonical", func() {
			c.mustUpdate(id, func(s *Site) {
				s.Spec.Domains = append(s.Spec.Domains, "www.example.com")
				s.Spec.Canonical = "example.com"
			})
		}},
		{"add route", func() {
			c.mustUpdate(id, func(s *Site) {
				s.Spec.Locations = append(s.Spec.Locations, Location{Path: "/api/", Action: "proxy", Upstream: "app", ProxyTuning: ProxyTuning{ReadTimeout: 30}})
			})
		}},
		{"route timeout", func() { c.mustUpdate(id, func(s *Site) { s.Spec.Locations[0].ReadTimeout = 90 }) }},
		{"route https", func() {
			c.mustUpdate(id, func(s *Site) {
				s.Spec.Locations[0].HTTPS = true
				s.Spec.Locations[0].Host = "api.example.com"
				s.Spec.Locations[0].StripPrefix = true
			})
			c.wantLines(id, "proxy_pass https://app_app/;", `proxy_set_header Host "api.example.com";`, "proxy_ssl_name api.example.com;")
		}},
		{"rename route", func() { c.mustUpdate(id, func(s *Site) { s.Spec.Locations[0].Path = "/v1/" }) }},
		{"raw route", func() {
			if err := c.update(id, sudoOpts, func(s *Site) { s.Spec.Raw = "location /static/ {\n    expires 7d;\n}" }); err != nil {
				c.t.Fatal(err)
			}
		}},
		{"php route", func() {
			c.mustUpdate(id, func(s *Site) {
				s.Spec.Locations = append(s.Spec.Locations, Location{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "app"})
			})
		}},
		{"compression", func() { c.mustUpdate(id, func(s *Site) { s.Spec.Compression = true }) }},
		{"site compression level", func() {
			c.mustUpdate(id, func(s *Site) { s.Spec.Compress = &edge.EdgeCompression{GzipLevel: 7} })
			c.wantLines(id, "gzip_comp_level 7;", "brotli_comp_level 4;", "zstd_min_length 256;")
		}},
		{"web server compression defaults", func() {
			c.setCompression(edge.EdgeCompression{GzipLevel: 2, BrotliLevel: 6, MinLength: 1024, Types: []string{"text/css", "application/json"}})
			c.wantLines(id, "gzip_comp_level 7;", "brotli_comp_level 6;", "zstd_comp_level 3;", "gzip_min_length 1024;", "zstd_types text/css application/json;")
		}},
		{"site compression types", func() {
			c.mustUpdate(id, func(s *Site) { s.Spec.Compress.Types = []string{"text/plain"} })
			c.wantLines(id, "gzip_types text/plain;", "brotli_types text/plain;", "gzip_min_length 1024;")
		}},
		{"site compression cleared", func() {
			c.mustUpdate(id, func(s *Site) { s.Spec.Compress = nil })
			c.wantLines(id, "gzip_comp_level 2;", "brotli_types text/css application/json;")
		}},
		{"web server compression reset", func() {
			c.setCompression(edge.EdgeCompression{})
			c.wantLines(id, "gzip_comp_level 4;", "zstd_comp_level 3;", "gzip_min_length 256;", "gzip_types text/plain text/css")
		}},
		{"body size", func() { c.mustUpdate(id, func(s *Site) { s.Spec.MaxBodySize = "20m" }) }},
		{"proxy cache", func() {
			c.mustUpdate(id, func(s *Site) { s.Spec.Cache = &Cache{TTL: 60, StatusHeader: true, BypassCookies: []string{"session"}} })
		}},
		{"route skips cache", func() { c.mustUpdate(id, func(s *Site) { s.Spec.Locations[1].NoCache = true }) }},
		{"deny rule", func() {
			c.mustUpdate(id, func(s *Site) { s.Spec.Access = &Access{Rules: []AccessRule{{Action: "deny", Source: "10.99.0.0/16"}}} })
		}},
		{"security headers", func() { c.mustUpdate(id, func(s *Site) { s.Spec.Security = []string{"nosniff", "csp"} }) }},
		{"real ip", func() {
			c.mustUpdate(id, func(s *Site) { s.Spec.RealIP = &RealIP{Source: "custom", Ranges: []string{"10.0.0.0/8"}} })
		}},
		{"request id from trusted proxy", func() {
			c.mustUpdate(id, func(s *Site) { s.Spec.Request = []RequestHeader{{Kind: "request_id"}} })
			c.wantLines(id, "geo $realip_remote_addr $ingrest_ridt_app {", "    10.0.0.0/8 1;", "proxy_set_header X-Request-Id $ingrest_rid_app;")
			if !strings.Contains(c.common(), `"app" $ingrest_rid_app;`) {
				t.Fatalf("log map misses the site:\n%s", c.common())
			}
		}},
		{"rename request id", func() {
			c.mustUpdate(id, func(s *Site) { s.Spec.Request[0].Name = "X-Trace-Id" })
			c.wantLines(id, `map "$ingrest_ridt_app:$http_x_trace_id" $ingrest_rid_app {`, "proxy_set_header X-Trace-Id $ingrest_rid_app;")
		}},
		{"country without geoip", func() {
			c.mustUpdate(id, func(s *Site) { s.Spec.Request = append(s.Spec.Request, RequestHeader{Kind: "country"}) })
			if got := c.spec(id).Request; len(got) != 2 {
				t.Fatalf("request headers %v", got)
			}
		}},
		{"json logs", func() { c.mustUpdate(id, func(s *Site) { s.Spec.Logs = &SiteLogs{File: "json"} }) }},
		{"sni passthrough appears", func() {
			c.mustUpdate(id, func(s *Site) { s.Spec.RealIP = nil })
			git = c.create(Site{Name: "git", Type: TypeStream, Enabled: true, Spec: Spec{
				Domains:   []string{"git.example.com"},
				Upstreams: []Upstream{{Name: "b", Servers: []Server{{Address: "10.0.0.2:443"}}}},
				Stream:    &Stream{Passthrough: true, Upstream: "b"},
			}})
			if !strings.Contains(c.disk("app"), "https.sock") {
				t.Fatal("app does not listen on the SNI socket")
			}
		}},
		{"request id without real ip", func() {
			c.wantLines(id, "proxy_set_header X-Trace-Id $request_id;")
			if strings.Contains(c.common(), "$ingrest_rid_app") || strings.Contains(c.disk("app"), "geo $realip_remote_addr") {
				t.Fatal("trust map left after real ip was removed")
			}
		}},
		{"request headers off", func() {
			c.mustUpdate(id, func(s *Site) { s.Spec.Request = nil })
			if strings.Contains(c.disk("app"), "X-Trace-Id") {
				t.Fatal("request header left")
			}
		}},
		{"keep http", func() { c.mustUpdate(id, func(s *Site) { s.Spec.TLS.KeepHTTP = true }) }},
		{"redirect http again", func() { c.mustUpdate(id, func(s *Site) { s.Spec.TLS.KeepHTTP = false }) }},
		{"maintenance on", func() { c.mustUpdate(id, func(s *Site) { s.Spec.Maintenance = true }) }},
		{"maintenance off", func() { c.mustUpdate(id, func(s *Site) { s.Spec.Maintenance = false }) }},
		{"own error pages", func() { c.mustUpdate(id, func(s *Site) { s.Spec.OwnErrors = true }) }},
		{"sni passthrough gone", func() {
			if _, err := c.svc.Delete(c.ctx, git, sudoOpts); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(c.disk("app"), "https.sock") {
				t.Fatal("app still listens on the SNI socket")
			}
		}},
		{"remove routes", func() { c.mustUpdate(id, func(s *Site) { s.Spec.Locations = s.Spec.Locations[:1] }) }},
		{"remove headers", func() { c.mustUpdate(id, func(s *Site) { s.Spec.Headers = nil }) }},
		{"drop alias", func() {
			c.mustUpdate(id, func(s *Site) {
				s.Spec.Domains = s.Spec.Domains[:1]
				s.Spec.Canonical = ""
			})
		}},
		{"tls off", func() { c.mustUpdate(id, func(s *Site) { s.Spec.TLS = nil }) }},
		{"disable", func() { c.mustUpdate(id, func(s *Site) { s.Enabled = false }) }},
		{"edit while disabled", func() { c.mustUpdate(id, func(s *Site) { s.Spec.Compression = false }) }},
		{"enable", func() { c.mustUpdate(id, func(s *Site) { s.Enabled = true }) }},
	}
	for _, st := range steps {
		st.do()
		t.Run(st.name, func(t *testing.T) {
			c.t = t
			c.checkHand(id, "app")
		})
		c.t = t
		if t.Failed() {
			return
		}
	}
}

func TestConfServerRoles(t *testing.T) {
	c := newScene(t)
	id := c.create(proxySite("app", "example.com"))
	c.hand(id, "    server_name example.com;\n", "    server_name example.com;\n    location /hand/ {\n        return 200 hand;\n    }\n")
	c.mustUpdate(id, func(s *Site) { s.Spec.TLS = &TLS{Certificate: testCert} })
	d := c.disk("app")
	if n := len(servers(parsed(t, d))); n != 2 {
		t.Fatalf("%d servers:\n%s", n, d)
	}
	main := serverWith(t, d, "ssl_certificate")
	if nginxconf.Find(main.Block, "location", "/hand/") == nil {
		t.Fatalf("hand route left the HTTPS server:\n%s", d)
	}
	c.mustUpdate(id, func(s *Site) { s.Spec.TLS = nil })
	d = c.disk("app")
	if n := len(servers(parsed(t, d))); n != 1 || !strings.Contains(d, "location /hand/") {
		t.Fatalf("after tls off:\n%s", d)
	}
}

func TestConfStreamPortKeepsHandEdits(t *testing.T) {
	c := newScene(t)
	id := c.create(Site{Name: "pg", Type: TypeStream, Enabled: true, Spec: Spec{
		Upstreams: []Upstream{{Name: "db", Servers: []Server{{Address: "127.0.0.1:5432"}}}},
		Stream:    &Stream{Port: 15432, Upstream: "db"},
	}})
	c.hand(id, "    proxy_pass ", "    proxy_timeout 1h;\n    proxy_pass ")
	if err := c.update(id, sudoOpts, func(s *Site) { s.Spec.Stream.Port = 15433 }); err != nil {
		t.Fatal(err)
	}
	f := c.file(id)
	if !strings.Contains(f.Conf, "listen 15433;") || strings.Contains(f.Conf, "15432;") || !strings.Contains(f.Conf, "proxy_timeout 1h;") {
		t.Fatalf("port change:\n%s", f.Conf)
	}
}

func TestConfForceRestoresDeleted(t *testing.T) {
	c := newScene(t)
	id := c.create(proxySite("app", "example.com"))
	c.mustUpdate(id, func(s *Site) {
		s.Spec.Headers = []Header{{Name: "X-A", Value: "1"}}
		s.Spec.Locations = []Location{{Path: "/api/", Action: "proxy", Upstream: "app", ProxyTuning: ProxyTuning{ReadTimeout: 30}}}
	})
	c.hand(id, "proxy_read_timeout 30s;", "proxy_read_timeout 30m;")
	c.hand(id, `    add_header X-A "1" always;`+"\n", `    add_header X-A "1";`+"\n")
	cfg := c.config(id)
	if !slices.Contains(cfg.Drift, "spec.headers") || !slices.ContainsFunc(cfg.Drift, func(f string) bool { return strings.HasPrefix(f, "spec.locations[0]") }) {
		t.Fatalf("drift %v", cfg.Drift)
	}

	change := func(s *Site) {
		s.Spec.Headers[0].Value = "2"
		s.Spec.Locations[0].ReadTimeout = 90
	}
	var ce *ConflictError
	if err := c.update(id, plainOpts, change); !errors.As(err, &ce) {
		t.Fatalf("no conflict: %v", err)
	}
	if err := c.update(id, forceOpts, change); err != nil {
		t.Fatal(err)
	}
	d := c.disk("app")
	if !strings.Contains(d, `add_header X-A "2" always;`) || !strings.Contains(d, "location /api/ {") || !strings.Contains(d, "proxy_read_timeout 90s;") {
		t.Fatalf("panel values not restored:\n%s", d)
	}
	if cfg := c.config(id); len(cfg.Drift) > 0 {
		t.Fatalf("drift after force %v", cfg.Drift)
	}
}

type switchGuard struct{ on *bool }

func (g switchGuard) HTTP([]Site) string { return "" }

func (g switchGuard) Server(Site) []string {
	if *g.on {
		return []string{"set $shield on;", "set $shield_mode block;"}
	}
	return nil
}

func (g switchGuard) Extra([]Site) map[string][]byte { return nil }

func (g switchGuard) Fingerprints() bool { return false }

func (g switchGuard) Files(Site) []string {
	if *g.on {
		return []string{"modsecurity off;"}
	}
	return nil
}

func TestConfHeldDeleteShowsAsDrift(t *testing.T) {
	c := newScene(t)
	on := true
	g := switchGuard{on: &on}
	c.svc.SetGuard(func(context.Context) (Guard, error) { return g, nil })
	id := c.create(proxySite("app", "example.com"))
	other := c.create(proxySite("other", "other.com"))
	c.hand(id, "set $shield_mode block;", "set $shield_mode mine;")
	before := c.config(id).Drift

	on = false
	if _, err := c.svc.ApplyGuard(c.ctx, plainOpts, "shield off", func(context.Context) (Guard, error) { return g, nil }, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(c.disk("other"), "$shield_mode") {
		t.Fatal("untouched site kept the guard")
	}
	if !strings.Contains(c.disk("app"), "set $shield_mode mine;") {
		t.Fatal("hand-edited guard line dropped")
	}
	if cfg := c.config(id); len(cfg.Drift) == 0 || !slices.Equal(cfg.Drift, before) {
		t.Fatalf("held delete not reported: %v (before %v)", cfg.Drift, before)
	}
	if err := c.update(other, plainOpts, func(s *Site) { s.Spec.Compression = true }); err != nil {
		t.Fatalf("other site blocked: %v", err)
	}
	var ce *ConflictError
	if err := c.update(id, plainOpts, func(s *Site) { s.Spec.Compression = true }); !errors.As(err, &ce) {
		t.Fatalf("pending conflict not raised: %v", err)
	}
	if err := c.update(id, forceOpts, func(s *Site) { s.Spec.Compression = true }); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(c.disk("app"), "$shield_mode") {
		t.Fatal("force kept the hand-edited guard line")
	}
	if cfg := c.config(id); len(cfg.Drift) > 0 {
		t.Fatalf("drift %v", cfg.Drift)
	}
}

func TestConfGeneratorNoise(t *testing.T) {
	c := newScene(t)
	id := c.create(proxySite("app", "example.com"))
	for _, q := range []string{
		`UPDATE site_files SET gen = 'old', base = replace(base, '# field: spec.domains', '# field: spec.names')`,
		`UPDATE site_files SET gen = 'old', base = replace(base, 'server_name example.com;', 'server_name    example.com ;')`,
	} {
		if _, err := c.svc.st.DB.ExecContext(c.ctx, q); err != nil {
			t.Fatal(err)
		}
		if err := c.svc.Rebase(c.ctx); err != nil {
			t.Fatal(err)
		}
		if f := c.file(id); f.GenFrom != "" || f.Gen != generator() {
			t.Fatalf("noise became a generator update: %q", q)
		}
	}
	if _, err := c.svc.st.DB.ExecContext(c.ctx, `UPDATE site_files SET gen = 'old', gen_from = base, base = replace(base, '# field: spec.domains', '# field: spec.names')`); err != nil {
		t.Fatal(err)
	}
	if cfg := c.config(id); cfg.GeneratorUpdate {
		t.Fatal("stale marker-only update shown")
	}
}

func TestConfDisabledSite(t *testing.T) {
	c := newScene(t)
	id := c.create(proxySite("app", "example.com"))
	c.mustUpdate(id, func(s *Site) { s.Enabled = false })
	cfg := c.config(id)
	if cfg.Applied {
		t.Fatal("disabled site applied")
	}
	edited := strings.Replace(cfg.Content, "    server_name example.com;\n", "    server_name example.com;\n"+handEdit, 1)
	opts := sudoOpts
	opts.DryRun = true
	res, err := c.svc.SetConf(c.ctx, id, edited, opts)
	if err != nil || !strings.Contains(res.Diff, "+    server_tokens off;") {
		t.Fatalf("dry run of a disabled site: %v %q", err, res.Diff)
	}
	if strings.Contains(c.file(id).Conf, "server_tokens") {
		t.Fatal("dry run saved the file")
	}
	if res, err = c.svc.SetConf(c.ctx, id, edited, sudoOpts); err != nil || !res.Changed {
		t.Fatalf("apply: %v %+v", err, res)
	}
	c.mustUpdate(id, func(s *Site) { s.Enabled = true })
	if !strings.Contains(c.disk("app"), "server_tokens off;") {
		t.Fatal("hand edit lost after enabling")
	}

	c.mustUpdate(id, func(s *Site) { s.Enabled = false })
	if _, err := c.svc.st.DB.ExecContext(c.ctx, `UPDATE site_files SET gen = 'old', base = replace(base, 'X-Forwarded-Host', 'X-Old-Host'), conf = replace(conf, 'X-Forwarded-Host', 'X-Old-Host')`); err != nil {
		t.Fatal(err)
	}
	if err := c.svc.Rebase(c.ctx); err != nil {
		t.Fatal(err)
	}
	opts = plainOpts
	opts.DryRun = true
	if res, err := c.svc.ApplyGenerator(c.ctx, id, opts); err != nil || res.Diff == "" {
		t.Fatalf("generator diff of a disabled site: %v", err)
	}
}

func TestConfBrokenFileIsolated(t *testing.T) {
	c := newScene(t)
	a := c.create(proxySite("a", "a.com"))
	b := c.create(proxySite("b", "b.com"))
	good := c.disk("b")
	if _, err := c.svc.st.DB.ExecContext(c.ctx, `UPDATE site_files SET conf = 'server {' WHERE site_id = ?`, b); err != nil {
		t.Fatal(err)
	}
	if err := c.update(a, plainOpts, func(s *Site) { s.Spec.Compression = true }); err != nil {
		t.Fatalf("one broken file blocks other sites: %v", err)
	}
	if err := c.svc.Refresh(c.ctx, "reload"); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if dematerialize(c.disk("b")) != dematerialize(good) {
		t.Fatalf("broken file reached the disk:\n%s", c.disk("b"))
	}
	if _, err := c.svc.Config(c.ctx, b); err == nil {
		t.Fatal("broken file not reported")
	}
	if err := c.update(b, plainOpts, func(s *Site) { s.Spec.Compression = true }); err == nil {
		t.Fatal("broken file patched silently")
	}
	if err := c.svc.Rebase(c.ctx); err != nil {
		t.Fatalf("rebase: %v", err)
	}
}

func TestConfSourceSavesOnlyOnApply(t *testing.T) {
	c := newScene(t)
	id := c.create(proxySite("app", "example.com"))
	if _, err := c.svc.st.DB.ExecContext(c.ctx, `UPDATE site_files SET gen = 'old'`); err != nil {
		t.Fatal(err)
	}
	b, _, err := c.svc.Source(c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c.file(id).Gen != "old" {
		t.Fatal("source saved files before apply")
	}
	if err := c.svc.st.Tx(c.ctx, func(q *db.Queries) error { return b.Commit(c.ctx, q) }); err != nil {
		t.Fatal(err)
	}
	if c.file(id).Gen != generator() {
		t.Fatal("commit did not save files")
	}
}

func TestConfRollbackRestoresFile(t *testing.T) {
	c := newScene(t)
	id := c.create(proxySite("app", "example.com"))
	cfg := c.config(id)
	res, err := c.svc.SetConf(c.ctx, id, strings.Replace(cfg.Content, "    server_name example.com;\n", "    server_name example.com;\n"+handEdit, 1), sudoOpts)
	if err != nil {
		t.Fatal(err)
	}
	version := res.Version
	c.hand(id, handEdit, "")
	c.mustUpdate(id, func(s *Site) { s.Spec.Headers = []Header{{Name: "X-A", Value: "1"}} })
	if _, err := c.svc.Rollback(c.ctx, version, sudoOpts); err != nil {
		t.Fatal(err)
	}
	d := c.disk("app")
	if !strings.Contains(d, "server_tokens off;") || strings.Contains(d, "X-A") {
		t.Fatalf("rollback:\n%s", d)
	}
	c.checkHand(id, "app")
}

func (c *confScene) stub(title string) {
	c.t.Helper()
	st := edge.EdgeStub{Mode: edge.StubModeSimple, Lang: "en", Title: title}
	if _, err := c.svc.edge.SetStub(c.ctx, "404", st, edge.Meta{Actor: "test"}, false); err != nil {
		c.t.Fatal(err)
	}
}

func (c *confScene) touch(id, value string) string {
	c.t.Helper()
	site, err := c.svc.Get(c.ctx, id)
	if err != nil {
		c.t.Fatal(err)
	}
	site.Spec.Headers = []Header{{Name: "X-V", Value: value}}
	res, err := c.svc.Update(c.ctx, id, *site, plainOpts)
	if err != nil {
		c.t.Fatal(err)
	}
	return res.Version
}

func (c *confScene) stubTitle() string {
	c.t.Helper()
	items, err := c.svc.edge.Stubs(c.ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	for _, it := range items {
		if it.Code == "404" {
			return it.Custom["en"].Title
		}
	}
	return ""
}

func (c *confScene) page() string {
	c.t.Helper()
	b, err := os.ReadFile(filepath.Join(c.svc.edge.Paths().Conf, "current", "stubs", "en", "404.html"))
	if err != nil {
		c.t.Fatal(err)
	}
	return string(b)
}

func (c *confScene) oldVersion(id string) {
	c.t.Helper()
	var raw string
	if err := c.svc.st.DB.QueryRowContext(c.ctx, "SELECT files FROM config_versions WHERE id = ?", id).Scan(&raw); err != nil {
		c.t.Fatal(err)
	}
	var files map[string]string
	if err := json.Unmarshal([]byte(raw), &files); err != nil {
		c.t.Fatal(err)
	}
	delete(files, edge.StubsStateFile)
	conf := files[edge.ConfFile]
	load := regexp.MustCompile(`\n\s*require\("ingrest\.stubs"\)\.load\("[^"]*"\)`)
	if !load.MatchString(conf) {
		c.t.Fatal("no stub loader in the stored file")
	}
	conf = load.ReplaceAllString(conf, "")
	files[edge.ConfFile] = conf
	out, err := json.Marshal(files)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.svc.st.DB.ExecContext(c.ctx, "UPDATE config_versions SET files = ? WHERE id = ?", string(out), id); err != nil {
		c.t.Fatal(err)
	}
}

func TestRollbackRestoresStubs(t *testing.T) {
	c := newScene(t)
	id := c.create(proxySite("app", "example.com"))
	check := func(step, title string) {
		t.Helper()
		if got := c.stubTitle(); got != title {
			t.Fatalf("%s: saved stub %q, want %q", step, got, title)
		}
		c.touch(id, step)
		if title != "" && !strings.Contains(c.page(), title) {
			t.Fatalf("%s: page on disk lacks %q", step, title)
		}
	}
	start := c.touch(id, "0")
	c.stub("First")
	v1 := c.touch(id, "1")
	check("first save", "First")
	c.stub("Second")
	v2 := c.touch(id, "2")
	check("second save", "Second")

	if _, err := c.svc.Rollback(c.ctx, v1, Options{Actor: "test", Sudo: true, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	check("dry run", "Second")
	for range 2 {
		res, err := c.svc.Rollback(c.ctx, v1, sudoOpts)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Notes) != 0 {
			t.Fatalf("notes: %v", res.Notes)
		}
		check("rollback to first", "First")
	}
	if _, err := c.svc.Rollback(c.ctx, v2, sudoOpts); err != nil {
		t.Fatal(err)
	}
	check("forward again", "Second")
	if _, err := c.svc.Rollback(c.ctx, start, sudoOpts); err != nil {
		t.Fatal(err)
	}
	check("before any stub", "")
	stubs, err := c.svc.edge.Stubs(c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(stubs, func(st edge.EdgeStubItem) bool { return st.Code == "404" })
	if i < 0 || !strings.Contains(c.page(), stubs[i].Builtin["en"].Title) {
		t.Fatal("the built-in page must come back")
	}
}

func TestRollbackToVersionBeforeStubFiles(t *testing.T) {
	c := newScene(t)
	id := c.create(proxySite("app", "example.com"))
	old := c.touch(id, "0")
	c.oldVersion(old)
	c.stub("Current")
	c.touch(id, "1")
	res, err := c.svc.Rollback(c.ctx, old, sudoOpts)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Notes) != 2 || !strings.Contains(res.Notes[0], "current stub pages stay") || !strings.Contains(res.Notes[1], "template") {
		t.Fatalf("notes: %v", res.Notes)
	}
	if !strings.Contains(c.disk("app"), "X-V") {
		t.Fatal("the sites of the version must be restored")
	}
	c.touch(id, "2")
	if c.stubTitle() != "Current" || !strings.Contains(c.page(), "Current") {
		t.Fatal("current stubs must stay")
	}
	file, err := c.svc.edge.Conf(c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	conf := file.Content
	if !strings.Contains(conf, `require("ingrest.stubs").load(`) {
		t.Fatalf("rebased file:\n%s", conf)
	}
}

func TestStaleBaseWithinOneSecond(t *testing.T) {
	c := newScene(t)
	id := c.create(Site{Name: "s", Type: TypeStatic, Spec: Spec{Domains: []string{"s.test"}, Root: "public"}})
	for i := range 5 {
		site, err := c.svc.Get(c.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		base := site.UpdatedAt
		opts := sudoOpts
		opts.Base = base
		if err := c.update(id, opts, func(s *Site) { s.Spec.Security = []string{"nosniff"}[:i%2] }); err != nil {
			t.Fatalf("update %d: %v", i, err)
		}
		if err := c.update(id, opts, func(s *Site) { s.Spec.Security = []string{"frame"} }); !errors.Is(err, ErrStale) {
			t.Fatalf("form edit %d from an old base: %v", i, err)
		}
		conf := c.config(id).Content
		if _, err := c.svc.SetConf(c.ctx, id, conf+"\n", opts); !errors.Is(err, ErrStale) {
			t.Fatalf("file edit %d from an old base: %v", i, err)
		}
	}
}

func TestRollbackKeepsUnusableMainConf(t *testing.T) {
	c := newScene(t)
	id := c.create(proxySite("app", "example.com"))
	v1 := c.svc.edge.CurrentVersion()
	row, err := c.svc.st.Q.GetConfigVersion(c.ctx, v1)
	if err != nil {
		t.Fatal(err)
	}
	var files map[string]string
	if err := json.Unmarshal([]byte(row.Files), &files); err != nil {
		t.Fatal(err)
	}
	files[edge.ConfFile] = "http {\n"
	raw, err := json.Marshal(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.svc.st.Q.SetConfigVersionFiles(c.ctx, db.SetConfigVersionFilesParams{ID: v1, Files: string(raw), Hash: row.Hash}); err != nil {
		t.Fatal(err)
	}
	c.mustUpdate(id, func(s *Site) { s.Spec.Headers = []Header{{Name: "X-A", Value: "1"}} })
	before, err := c.svc.edge.Conf(c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false} {
		res, err := c.svc.Rollback(c.ctx, v1, Options{Actor: "test", Sudo: true, DryRun: dry})
		if err != nil {
			t.Fatalf("dry run %v: %v", dry, err)
		}
		if !slices.ContainsFunc(res.Notes, func(n string) bool { return strings.Contains(n, "main configuration was kept") }) {
			t.Fatalf("dry run %v: notes %v", dry, res.Notes)
		}
	}
	if strings.Contains(c.disk("app"), "X-A") {
		t.Fatalf("sites were not restored:\n%s", c.disk("app"))
	}
	after, err := c.svc.edge.Conf(c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.Content != before.Content {
		t.Fatal("main configuration changed")
	}
}

func TestRollbackPreviewUsesRestoredSites(t *testing.T) {
	c := newScene(t)
	c.create(proxySite("app", "example.com"))
	git := c.create(Site{Name: "git", Type: TypeStream, Enabled: true, Spec: Spec{
		Domains:   []string{"git.example.com"},
		Upstreams: []Upstream{{Name: "b", Servers: []Server{{Address: "10.0.0.2:443"}}}},
		Stream:    &Stream{Passthrough: true, Upstream: "b"},
	}})
	with := c.svc.edge.CurrentVersion()
	if _, err := c.svc.Delete(c.ctx, git, sudoOpts); err != nil {
		t.Fatal(err)
	}
	dry, err := c.svc.Rollback(c.ctx, with, Options{Actor: "test", Sudo: true, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dry.Diff, "/https.sock ssl default_server proxy_protocol;") || strings.Count(dry.Diff, "--- a/edge.conf") != 1 {
		t.Fatalf("preview does not show the SNI listen once: %v\n%s", dry.Notes, dry.Diff)
	}
	c.checkMain(false)
	if _, err := c.svc.Rollback(c.ctx, with, sudoOpts); err != nil {
		t.Fatal(err)
	}
	c.checkMain(true)
}

func TestRollbackPreviewRendersSitesWithVersionSettings(t *testing.T) {
	c := newScene(t)
	ipv6 := func(v string) {
		t.Helper()
		tun, err := c.svc.edge.Tuning(c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		tun.IPv6 = v
		if _, err := c.svc.edge.SetTuning(c.ctx, tun, edge.Meta{Actor: "test"}, false, false); err != nil {
			t.Fatal(err)
		}
	}
	ipv6(edge.IPv6On)
	id := c.create(proxySite("app", "example.com"))
	git := c.create(Site{Name: "git", Type: TypeStream, Enabled: true, Spec: Spec{
		Domains:   []string{"git.example.com"},
		Upstreams: []Upstream{{Name: "b", Servers: []Server{{Address: "10.0.0.2:443"}}}},
		Stream:    &Stream{Passthrough: true, Upstream: "b"},
	}})
	with := c.svc.edge.CurrentVersion()
	if !strings.Contains(c.disk("app"), "listen [::]:80;") {
		t.Fatalf("fixture site has no IPv6 listen:\n%s", c.disk("app"))
	}
	if _, err := c.svc.Delete(c.ctx, git, sudoOpts); err != nil {
		t.Fatal(err)
	}
	ipv6(edge.IPv6Off)
	c.mustUpdate(id, func(s *Site) { s.Spec.Headers = []Header{{Name: "X-A", Value: "1"}} })
	dry, err := c.svc.Rollback(c.ctx, with, Options{Actor: "test", Sudo: true, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dry.Diff, "+    listen [::]:80;") || !strings.Contains(dry.Diff, "+        listen [::]:80 default_server") ||
		!strings.Contains(dry.Diff, "/https.sock ssl default_server proxy_protocol;") || !strings.Contains(dry.Diff, "+++ b/stream.d/git.conf") {
		t.Fatalf("preview does not bring IPv6 back to the site and the main file:\n%s", dry.Diff)
	}
	if _, err := c.svc.Rollback(c.ctx, with, sudoOpts); err != nil {
		t.Fatal(err)
	}
	if tun, err := c.svc.edge.Tuning(c.ctx); err != nil || tun.IPv6 != edge.IPv6On {
		t.Fatalf("rollback left ipv6 %q: %v", tun.IPv6, err)
	}
}

func TestRollbackRestoresSitesNeedingVersionModules(t *testing.T) {
	c := newScene(t)
	site := proxySite("app", "example.com")
	site.Spec.Compression = true
	site.Spec.Algorithms = []string{"brotli", "gzip"}
	id := c.create(site)
	c.checkMain(false)
	with := c.svc.edge.CurrentVersion()
	c.mustUpdate(id, func(s *Site) { s.Spec.Algorithms = []string{"gzip"} })
	c.checkMain(false)
	if _, _, err := c.svc.edge.UpdateSettings(c.ctx, func(s *edge.Settings) {
		s.Modules = slices.DeleteFunc(slices.Clone(s.Modules), func(m string) bool { return m == "brotli" })
	}, edge.Meta{Actor: "test"}); err != nil {
		t.Fatal(err)
	}
	c.checkMain(false)
	c.mustUpdate(id, func(s *Site) { s.Spec.Headers = []Header{{Name: "X-A", Value: "1"}} })
	c.checkMain(false)
	c.svc.SetAfterRollback(func(ctx context.Context) error {
		seen, err := c.svc.edge.Settings(ctx)
		if err != nil {
			return err
		}
		stored, err := c.svc.edge.Settings(c.ctx)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(seen, stored) {
			return fmt.Errorf("after rollback sees settings %+v, stored %+v", seen, stored)
		}
		return nil
	})
	for _, dry := range []bool{true, false} {
		res, err := c.svc.Rollback(c.ctx, with, Options{Actor: "test", Sudo: true, DryRun: dry})
		if err != nil {
			t.Fatalf("dry run %v: %v", dry, err)
		}
		if len(res.Notes) != 0 {
			t.Fatalf("dry run %v: notes %v", dry, res.Notes)
		}
		if dry && !strings.Contains(res.Diff, "+load_module modules/ngx_http_brotli_filter_module.so;") {
			t.Fatalf("preview does not load brotli again:\n%s", res.Diff)
		}
	}
	if !slices.Contains(c.spec(id).Algorithms, "brotli") {
		t.Fatalf("site algorithms %v", c.spec(id).Algorithms)
	}
	s, err := c.svc.edge.Settings(c.ctx)
	if err != nil || !slices.Contains(s.Modules, "brotli") {
		t.Fatalf("modules %v: %v", s.Modules, err)
	}
	c.checkMain(false)
}

func TestRollbackWithUnusableMainConfKeepsSettings(t *testing.T) {
	c := newScene(t)
	id := c.create(proxySite("app", "example.com"))
	v1 := c.svc.edge.CurrentVersion()
	row, err := c.svc.st.Q.GetConfigVersion(c.ctx, v1)
	if err != nil {
		t.Fatal(err)
	}
	var files map[string]string
	if err := json.Unmarshal([]byte(row.Files), &files); err != nil {
		t.Fatal(err)
	}
	conf := strings.Replace(files[edge.ConfFile], "/access.log ingrest ", "/elsewhere.log ingrest ", 1)
	if conf == files[edge.ConfFile] || !strings.Contains(conf, "ngx_http_brotli_filter_module.so") {
		t.Fatal("fixture: no shared access log or no brotli in the version")
	}
	files[edge.ConfFile] = conf
	raw, err := json.Marshal(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.svc.st.Q.SetConfigVersionFiles(c.ctx, db.SetConfigVersionFilesParams{ID: v1, Files: string(raw), Hash: row.Hash}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.svc.edge.UpdateSettings(c.ctx, func(s *edge.Settings) {
		s.Modules = slices.DeleteFunc(slices.Clone(s.Modules), func(m string) bool { return m == "brotli" })
	}, edge.Meta{Actor: "test"}); err != nil {
		t.Fatal(err)
	}
	c.mustUpdate(id, func(s *Site) { s.Spec.Headers = []Header{{Name: "X-A", Value: "1"}} })
	c.checkMain(false)
	for _, dry := range []bool{true, false} {
		res, err := c.svc.Rollback(c.ctx, v1, Options{Actor: "test", Sudo: true, DryRun: dry})
		if err != nil {
			t.Fatalf("dry run %v: %v", dry, err)
		}
		if !slices.ContainsFunc(res.Notes, func(n string) bool { return strings.Contains(n, "main configuration was kept") }) {
			t.Fatalf("dry run %v: notes %v", dry, res.Notes)
		}
		s, err := c.svc.edge.Settings(c.ctx)
		if err != nil || slices.Contains(s.Modules, "brotli") {
			t.Fatalf("dry run %v: modules %v: %v", dry, s.Modules, err)
		}
		c.checkMain(false)
	}
}

func TestRollbackRepairsSitesBrokenForCurrentSettings(t *testing.T) {
	c := newScene(t)
	if _, _, err := c.svc.edge.UpdateSettings(c.ctx, func(s *edge.Settings) {
		s.CacheZones = []edge.EdgeCacheZone{{Name: "shared"}}
	}, edge.Meta{Actor: "test"}); err != nil {
		t.Fatal(err)
	}
	id := c.create(proxySite("app", "example.com"))
	v1 := c.svc.edge.CurrentVersion()
	c.mustUpdate(id, func(s *Site) { s.Spec.Cache = &Cache{Zone: "shared"} })
	c.checkMain(false)
	s, err := c.svc.edge.Settings(c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.CacheZones = nil
	if err := c.svc.edge.SaveSettings(c.ctx, s); err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false} {
		if _, err := c.svc.Rollback(c.ctx, v1, Options{Actor: "test", Sudo: true, DryRun: dry}); err != nil {
			t.Fatalf("dry run %v: %v", dry, err)
		}
	}
	if c.spec(id).Cache != nil {
		t.Fatalf("site cache %+v", c.spec(id).Cache)
	}
	c.checkMain(false)
}

func TestRollbackKeepsGoingWhenTheMainConfFails(t *testing.T) {
	c := newScene(t)
	id := c.create(proxySite("app", "example.com"))
	with := c.touch(id, "old")
	c.touch(id, "new")
	after := 0
	c.svc.SetAfterRollback(func(context.Context) error { after++; return nil })
	restore := c.svc.restoreConf
	c.svc.restoreConf = func(ctx context.Context, v string, m edge.Meta, dry bool) (edge.Restored, error) {
		if dry {
			return restore(ctx, v, m, dry)
		}
		return edge.Restored{}, errors.New("disk full")
	}
	dry, err := c.svc.Rollback(c.ctx, with, Options{Actor: "test", Sudo: true, DryRun: true})
	if err != nil || after != 0 || !strings.Contains(c.disk("app"), `"new"`) {
		t.Fatalf("dry run: %+v %v, after %d", dry, err, after)
	}
	res, err := c.svc.Rollback(c.ctx, with, sudoOpts)
	if err != nil {
		t.Fatalf("rollback with a failing main conf: %v", err)
	}
	if !slices.ContainsFunc(res.Notes, func(s string) bool {
		return strings.Contains(s, "main configuration was kept") && strings.Contains(s, "disk full")
	}) {
		t.Fatalf("notes: %v", res.Notes)
	}
	if after != 1 || !strings.Contains(c.disk("app"), `"old"`) {
		t.Fatalf("after rollback ran %d times:\n%s", after, c.disk("app"))
	}
	c.svc.restoreConf = restore
	c.touch(id, "newer")
	if _, err := c.svc.Rollback(c.ctx, with, sudoOpts); err != nil || after != 2 || !strings.Contains(c.disk("app"), `"old"`) {
		t.Fatalf("second rollback: %v, after %d", err, after)
	}
}

func TestConfEditorRefusesAFileTheGuardChanged(t *testing.T) {
	c := newScene(t)
	on := true
	g := switchGuard{on: &on}
	c.svc.SetGuard(func(context.Context) (Guard, error) { return g, nil })
	id := c.create(proxySite("app", "example.com"))
	save := func(cfg *SiteConfig, text string) error {
		t.Helper()
		_, err := c.svc.SetConf(c.ctx, id, text, Options{Actor: "test", Sudo: true, conf: cfg.Hash})
		return err
	}
	opened := c.config(id)
	if !strings.Contains(opened.Content, "set $shield on;") || opened.Hash == "" {
		t.Fatalf("opened: %q\n%s", opened.Hash, opened.Content)
	}
	if again := c.config(id); again.Hash != opened.Hash {
		t.Fatal("hash changes without a change")
	}
	on = false
	if _, err := c.svc.ApplyGuard(c.ctx, plainOpts, "shield off", func(context.Context) (Guard, error) { return g, nil }, nil); err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(opened.Content, "    server_name example.com;\n", "    server_name example.com;\n"+handEdit, 1)
	if err := save(opened, edited); !errors.Is(err, ErrStale) {
		t.Fatalf("save over a guard change: %v", err)
	}
	if strings.Contains(c.disk("app"), "set $shield on;") || strings.Contains(c.disk("app"), "hand edit") {
		t.Fatalf("stale save applied:\n%s", c.disk("app"))
	}
	fresh := c.config(id)
	if fresh.Hash == opened.Hash {
		t.Fatal("guard change kept the hash")
	}
	if err := save(fresh, strings.Replace(fresh.Content, "    server_name example.com;\n", "    server_name example.com;\n"+handEdit, 1)); err != nil {
		t.Fatal(err)
	}
	c.checkHand(id, "app")
	if strings.Contains(c.disk("app"), "set $shield on;") {
		t.Fatal("old guard lines came back")
	}
	if _, err := c.svc.SetConf(c.ctx, id, c.config(id).Content, Options{Actor: "test", Sudo: true}); err != nil {
		t.Fatalf("save without a hash: %v", err)
	}
}

func TestRollbackReportsAnInterruptedMainConf(t *testing.T) {
	c := newScene(t)
	id := c.create(proxySite("app", "example.com"))
	with := c.touch(id, "old")
	c.touch(id, "new")
	after := 0
	c.svc.SetAfterRollback(func(context.Context) error { after++; return nil })
	restore := c.svc.restoreConf
	for i, fail := range []error{edge.ErrActivation, context.Canceled} {
		c.svc.restoreConf = func(context.Context, string, edge.Meta, bool) (edge.Restored, error) { return edge.Restored{}, fail }
		res, err := c.svc.Rollback(c.ctx, with, sudoOpts)
		if !errors.Is(err, fail) || res == nil {
			t.Fatalf("%v: %+v %v", fail, res, err)
		}
		if after != i+1 || !strings.Contains(c.disk("app"), `"old"`) {
			t.Fatalf("%v: after %d\n%s", fail, after, c.disk("app"))
		}
		c.touch(id, "new")
	}
	c.svc.restoreConf = restore
}

func (c *confScene) ageVersion(version, site string, age func(string) string) {
	c.t.Helper()
	var raw string
	if err := c.svc.st.DB.QueryRowContext(c.ctx, "SELECT snapshot FROM config_versions WHERE id = ?", version).Scan(&raw); err != nil {
		c.t.Fatal(err)
	}
	var snap []snapSite
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		c.t.Fatal(err)
	}
	for i := range snap {
		if f := snap[i].File; snap[i].ID == site {
			f.Conf, f.Base, f.Gen = age(f.Conf), age(f.Base), "0.2.0"
		}
	}
	out, err := json.Marshal(snap)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.svc.st.DB.ExecContext(c.ctx, "UPDATE config_versions SET snapshot = ? WHERE id = ?", string(out), version); err != nil {
		c.t.Fatal(err)
	}
}

func TestRollbackToOldFilesKeepsGuards(t *testing.T) {
	c := newScene(t)
	s := wpSite("wp")
	s.Spec.RealIP = &RealIP{Source: "cloudflare"}
	id := c.create(s)
	c.hand(id, "    server_name wp.test;\n", "    server_name wp.test;\n"+handEdit)
	version := c.svc.edge.CurrentVersion()
	guards := []string{phpSourceGuard, phpUploadGuard, edge.BanVar, edge.HiddenVar, "location ^~ /wp-admin/ {"}
	c.ageVersion(version, id, func(text string) string {
		text = dropBanLines(dropUploadGuard(dropPHPGuard(unguard(t, text))))
		text = strings.ReplaceAll(text, "    if ("+edge.HiddenVar+") {\n        return 404;\n    }\n", "")
		for _, g := range guards {
			if strings.Contains(text, g) {
				t.Fatalf("%q is still in the old file:\n%s", g, text)
			}
		}
		return text
	})
	check := func(step string) {
		t.Helper()
		c.checkHand(id, "wp")
		c.wantLines(id, guards...)
		site, err := c.svc.Get(c.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		checkGuardedPaths(t, *site, c.config(id).Content)
	}
	c.mustUpdate(id, func(s *Site) { s.Spec.MaxBodySize = "10m" })
	check("edit")
	if _, err := c.svc.Rollback(c.ctx, version, sudoOpts); err != nil {
		t.Fatal(err)
	}
	if size := c.spec(id).MaxBodySize; size != "" {
		t.Fatalf("body size %q after the rollback", size)
	}
	check("rollback")
	c.restart()
	check("restart")
	c.mustUpdate(id, func(s *Site) { s.Spec.MaxBodySize = "20m" })
	check("edit after the rollback")
}

func TestRollbackKeepsGuardsRemovedByHand(t *testing.T) {
	c := newScene(t)
	id := c.create(wpSite("wp"))
	guard := "    if (" + edge.HiddenVar + ") {\n        return 404;\n    }\n"
	c.hand(id, guard, "")
	version := c.svc.edge.CurrentVersion()
	c.mustUpdate(id, func(s *Site) { s.Spec.MaxBodySize = "10m" })
	if _, err := c.svc.Rollback(c.ctx, version, sudoOpts); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(c.config(id).Content, edge.HiddenVar) {
		t.Fatalf("a guard removed by hand came back:\n%s", c.config(id).Content)
	}
}
