package sites

import (
	"cmp"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/nginxconf"
)

func backendSite(name string) Site {
	return Site{Name: name, Type: TypeProxy, Enabled: true, Spec: Spec{
		Domains:   []string{name + ".test"},
		Upstreams: []Upstream{{Name: "app", Servers: []Server{{Address: "127.0.0.1:8080"}}}},
		Proxy:     &Proxy{Upstream: "app"},
	}}
}

func (c *confScene) fileEdit(id string, edit func(string) string) *SiteConfig {
	c.t.Helper()
	cfg, err := c.svc.Config(c.ctx, id)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.svc.SetConf(c.ctx, id, edit(cfg.Content), sudoOpts); err != nil {
		c.t.Fatal(err)
	}
	if cfg, err = c.svc.Config(c.ctx, id); err != nil {
		c.t.Fatal(err)
	}
	return cfg
}

func (c *confScene) spec(id string) Spec {
	c.t.Helper()
	s, err := c.svc.Get(c.ctx, id)
	if err != nil {
		c.t.Fatal(err)
	}
	return s.Spec
}

func TestFileValuesReachTheForm(t *testing.T) {
	for _, tc := range []struct {
		name  string
		site  func(*Site)
		edit  func(string) string
		check func(Spec) bool
	}{
		{"body size added", nil, func(c string) string {
			return strings.Replace(c, "    location ^~ /.well-known", "    client_max_body_size 50m;\n    location ^~ /.well-known", 1)
		}, func(s Spec) bool { return s.MaxBodySize == "50m" }},
		{
			"domain added", nil, func(c string) string {
				return strings.ReplaceAll(c, "server_name a.test;", "server_name a.test www.a.test;")
			},
			func(s Spec) bool { return slices.Equal(s.Domains, []string{"a.test", "www.a.test"}) },
		},
		{"upstream server", nil, func(c string) string {
			return strings.Replace(c, "server 127.0.0.1:8080;", "server 127.0.0.1:9090 weight=3;\n    server 127.0.0.1:9091 backup;", 1)
		}, func(s Spec) bool {
			return slices.Equal(s.Upstreams[0].Servers, []Server{{Address: "127.0.0.1:9090", Weight: 3}, {Address: "127.0.0.1:9091", Backup: true}})
		}},
		{
			"balance", nil, func(c string) string {
				return strings.Replace(c, "server 127.0.0.1:8080;", "least_conn;\n    server 127.0.0.1:8080;", 1)
			},
			func(s Spec) bool { return s.Upstreams[0].Balance == "least_conn" },
		},
		{"timeouts", nil, func(c string) string {
			return strings.Replace(c, "proxy_set_header Connection $ingrest_connection;", "proxy_set_header Connection $ingrest_connection;\n        proxy_read_timeout 120;\n        proxy_send_timeout 120s;\n        proxy_buffering off;", 1)
		}, func(s Spec) bool { return s.Proxy.ReadTimeout == 120 && s.Proxy.NoBuffering }},
		{"header", nil, func(c string) string {
			return strings.Replace(c, "    location ^~ /.well-known", "    add_header X-Mine \"yes\" always;\n    location ^~ /.well-known", 1)
		}, func(s Spec) bool { return len(s.Headers) == 1 && s.Headers[0] == Header{Name: "X-Mine", Value: "yes"} }},
		{"geo header", nil, func(c string) string {
			return strings.Replace(c, "    location ^~ /.well-known", "    add_header X-Country $ingrest_country always;\n    location ^~ /.well-known", 1)
		}, func(s Spec) bool {
			return len(s.Headers) == 1 && s.Headers[0] == Header{Name: "X-Country", Value: "$ingrest_country"}
		}},
		{"geo pair header", nil, func(c string) string {
			return strings.Replace(c, "    location ^~ /.well-known", "    add_header X-Geo \"$ingrest_country/$ingrest_asn\" always;\n    location ^~ /.well-known", 1)
		}, func(s Spec) bool {
			return len(s.Headers) == 1 && s.Headers[0] == Header{Name: "X-Geo", Value: "$ingrest_country/$ingrest_asn"}
		}},
		{"request id header", nil, func(c string) string {
			return strings.Replace(c, "    location ^~ /.well-known", "    add_header X-Request-Id $ingrest_request_id always;\n    location ^~ /.well-known", 1)
		}, func(s Spec) bool {
			return len(s.Headers) == 1 && s.Headers[0] == Header{Name: "X-Request-Id", Value: "$ingrest_request_id"}
		}},
		{"route https and strip", func(s *Site) {
			s.Spec.Locations = []Location{{Path: "/api/", Action: "proxy", Upstream: "app"}}
		}, func(c string) string {
			return strings.Replace(c, "    location /api/ {\n        set $ingrest_upstream a_app;\n        proxy_pass http://a_app;", "    location /api/ {\n        set $ingrest_upstream a_app;\n        proxy_pass https://a_app/;", 1)
		}, func(s Spec) bool {
			return s.Locations[0].HTTPS && s.Locations[0].StripPrefix && s.Locations[0].Upstream == "app"
		}},
		{"route host", func(s *Site) {
			s.Spec.Locations = []Location{{Path: "/api/", Action: "proxy", Upstream: "app"}}
		}, func(c string) string {
			return regexp.MustCompile(`(location /api/ \{[^}]*?)proxy_set_header Host \$host;`).ReplaceAllString(c, `${1}proxy_set_header Host "api.test";`)
		}, func(s Spec) bool { return s.Locations[0].Host == "api.test" }},
		{"preset header", func(s *Site) { s.Spec.Security = []string{} }, func(c string) string {
			return strings.Replace(c, "    location ^~ /.well-known", "    add_header X-Content-Type-Options \"$ingrest_sec_nosniff\" always;\n    location ^~ /.well-known", 1)
		}, func(s Spec) bool { return slices.Equal(s.Security, []string{"nosniff"}) && len(s.Headers) == 0 }},
		{"preset value by hand", func(s *Site) { s.Spec.Security = []string{} }, func(c string) string {
			return strings.Replace(c, "    location ^~ /.well-known", "    add_header X-Content-Type-Options \"nosniff\" always;\n    location ^~ /.well-known", 1)
		}, func(s Spec) bool {
			return len(s.Security) == 0 && slices.Equal(s.Headers, []Header{{Name: "X-Content-Type-Options", Value: "nosniff"}})
		}},
		{"default presets removed", nil, func(c string) string {
			return regexp.MustCompile(`(?m)^    add_header (X-Frame-Options|Referrer-Policy) .*\n`).ReplaceAllString(c, "")
		}, func(s Spec) bool { return slices.Equal(s.Security, []string{"nosniff"}) && len(s.Headers) == 0 }},
		{"deny rule", nil, func(c string) string {
			return strings.Replace(c, "    location ^~ /.well-known", "    deny 10.0.0.0/8;\n    location ^~ /.well-known", 1)
		}, func(s Spec) bool {
			return s.Access != nil && len(s.Access.Rules) == 1 && s.Access.Rules[0].Source == "10.0.0.0/8"
		}},
		{"new location", nil, func(c string) string {
			return strings.Replace(c, "    location / {", "    location /hook/ {\n        return 204;\n    }\n    location / {", 1)
		}, func(s Spec) bool {
			return len(s.Locations) == 0 && s.Raw == "location /hook/ {\n    return 204;\n}"
		}},
		{"location removed", func(s *Site) {
			s.Spec.Locations = []Location{{Path: "/old/", Action: "proxy", Upstream: "app"}}
		}, func(c string) string {
			return regexp.MustCompile(`(?s)    location /old/ \{.*?\n    \}\n`).ReplaceAllString(c, "")
		}, func(s Spec) bool { return len(s.Locations) == 0 }},
		{
			"raw edited by hand", func(s *Site) {
				s.Spec.Raw = "# own\nlocation /old/ {\n    return 410;\n}"
			}, func(c string) string { return strings.Replace(c, "return 410;", "return 404;", 1) },
			func(s Spec) bool { return s.Raw == "# own\nlocation /old/ {\n    return 404;\n}" },
		},
		{
			"raw directive added after raw", func(s *Site) {
				s.Spec.Raw = "location /old/ {\n    return 410;\n}"
			}, func(c string) string {
				return strings.Replace(c, "        return 410;\n    }\n", "        return 410;\n    }\n    location = /ping {\n        return 200;\n    }\n", 1)
			},
			func(s Spec) bool {
				return s.Raw == "location /old/ {\n    return 410;\n}\nlocation = /ping {\n    return 200;\n}"
			},
		},
		{"location upstream timeout", func(s *Site) {
			s.Spec.Locations = []Location{{Path: "/api/", Action: "proxy", Upstream: "app"}}
		}, func(c string) string {
			return strings.Replace(c, "    location /api/ {", "    location /api/ {\n        client_max_body_size 5m;", 1)
		}, func(s Spec) bool { return s.Locations[0].MaxBodySize == "5m" }},
		{"compression level", compressed(nil), func(c string) string {
			return strings.Replace(c, "gzip_comp_level 4;", "gzip_comp_level 6;", 1)
		}, func(s Spec) bool {
			return s.Compress != nil && reflect.DeepEqual(*s.Compress, edge.EdgeCompression{GzipLevel: 6})
		}},
		{"compression level back to default", compressed(&edge.EdgeCompression{GzipLevel: 6, ZstdLevel: 9}), func(c string) string {
			return strings.Replace(c, "gzip_comp_level 6;", "gzip_comp_level 4;", 1)
		}, func(s Spec) bool { return s.Compress != nil && s.Compress.GzipLevel == 0 && s.Compress.ZstdLevel == 9 }},
		{"compression all defaults", compressed(&edge.EdgeCompression{BrotliLevel: 8}), func(c string) string {
			return strings.Replace(c, "brotli_comp_level 8;", "brotli_comp_level 4;", 1)
		}, func(s Spec) bool { return s.Compress == nil }},
		{"level of an algorithm not in the file kept", func(s *Site) {
			compressed(&edge.EdgeCompression{BrotliLevel: 8})(s)
			s.Spec.Algorithms = []string{"gzip"}
		}, func(c string) string {
			return strings.Replace(c, "gzip_comp_level 4;", "gzip_comp_level 6;", 1)
		}, func(s Spec) bool {
			return s.Compress != nil && reflect.DeepEqual(*s.Compress, edge.EdgeCompression{GzipLevel: 6, BrotliLevel: 8})
		}},
		{"value pinned to the default kept", compressed(&edge.EdgeCompression{GzipLevel: 4}), func(c string) string {
			return strings.Replace(c, "gzip_min_length 256;", "gzip_min_length 512;", 1)
		}, func(s Spec) bool {
			return s.Compress != nil && reflect.DeepEqual(*s.Compress, edge.EdgeCompression{GzipLevel: 4, MinLength: 512})
		}},
		{"compression min length and types", compressed(nil), func(c string) string {
			for _, a := range []string{"gzip", "brotli", "zstd"} {
				c = regexp.MustCompile(a+`_types [^;]*;`).ReplaceAllString(c, a+"_types application/json text/css;")
				c = strings.Replace(c, a+"_min_length 256;", a+"_min_length 1000;", 1)
			}
			return c
		}, func(s Spec) bool {
			return s.Compress != nil && s.Compress.MinLength == 1000 && slices.Equal(s.Compress.Types, []string{"application/json", "text/css"})
		}},
		{"request id added", nil, func(c string) string {
			return strings.Replace(c, "proxy_set_header Connection $ingrest_connection;", "proxy_set_header Connection $ingrest_connection;\n        proxy_set_header X-Request-Id $request_id;", 1)
		}, func(s Spec) bool { return slices.Equal(s.Request, []RequestHeader{{Kind: "request_id"}}) }},
		{"request header renamed", requested("request_id", "country"), func(c string) string {
			return strings.Replace(c, "proxy_set_header X-Request-Id $request_id;", "proxy_set_header X-Trace $request_id;", 1)
		}, func(s Spec) bool {
			return slices.Equal(s.Request, []RequestHeader{{Kind: "request_id", Name: "X-Trace"}, {Kind: "country"}})
		}},
		{"request header removed", requested("request_id"), func(c string) string {
			return strings.Replace(c, "proxy_set_header X-Request-Id $request_id;", "", 1)
		}, func(s Spec) bool { return len(s.Request) == 0 }},
		{"logs off", nil, func(c string) string {
			return strings.Replace(c, "    location ^~ /.well-known", "    access_log off;\n    location ^~ /.well-known", 1)
		}, func(s Spec) bool { return s.Logs != nil && s.Logs.Off }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newScene(t)
			site := backendSite("a")
			if tc.site != nil {
				tc.site(&site)
			}
			id := c.create(site)
			cfg := c.fileEdit(id, tc.edit)
			if !tc.check(c.spec(id)) {
				t.Fatalf("spec %+v\n%s", c.spec(id), cfg.Content)
			}
			if len(cfg.Drift) != 0 {
				t.Fatalf("drift %v\n%s", cfg.Drift, cfg.Content)
			}
			if len(cfg.Extra) != 0 {
				t.Fatalf("extra %v", cfg.Extra)
			}
		})
	}
}

func requested(kinds ...string) func(*Site) {
	return func(s *Site) {
		for _, k := range kinds {
			s.Spec.Request = append(s.Spec.Request, RequestHeader{Kind: k})
		}
	}
}

func TestStaticAndRedirectRead(t *testing.T) {
	c := newScene(t)
	id := c.create(Site{Name: "s", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"s.test"}, Static: &Static{}}})
	cfg := c.fileEdit(id, func(f string) string {
		f = strings.Replace(f, "try_files $uri $uri/ =404;", "try_files $uri $uri/ /index.html;\n        autoindex on;", 1)
		return strings.Replace(f, "/s/public;", "/s/dist;", 1)
	})
	sp := c.spec(id)
	if !sp.Static.SPA || !sp.Static.Listing || sp.Root != "dist" || len(cfg.Drift) != 0 {
		t.Fatalf("%+v %v", sp, cfg.Drift)
	}
	id = c.create(Site{Name: "r", Type: TypeRedirect, Enabled: true, Spec: Spec{Domains: []string{"r.test"}, Redirect: &Redirect{URL: "https://a.test"}}})
	cfg = c.fileEdit(id, func(f string) string {
		return strings.Replace(f, `return 301 "https://a.test";`, `return 302 "https://b.test";`, 1)
	})
	if sp = c.spec(id); sp.Redirect.URL != "https://b.test" || sp.Redirect.Status != 302 || len(cfg.Drift) != 0 {
		t.Fatalf("%+v %v", sp.Redirect, cfg.Drift)
	}
}

func TestUnknownDirectiveStaysInFile(t *testing.T) {
	c := newScene(t)
	id := c.create(backendSite("a"))
	cfg := c.fileEdit(id, func(f string) string {
		return strings.Replace(f, "    location ^~ /.well-known", "    # keep\n    sendfile_max_chunk 1m;\n    location ^~ /.well-known", 1)
	})
	if len(cfg.Extra) != 1 || cfg.Extra[0].Text != "sendfile_max_chunk 1m" {
		t.Fatalf("%v", cfg.Extra)
	}
	c.mustUpdate(id, func(s *Site) { s.Spec.MaxBodySize = "9m" })
	cfg, err := c.svc.Config(c.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# keep", "sendfile_max_chunk 1m;", "client_max_body_size 9m;"} {
		if !strings.Contains(cfg.Content, want) {
			t.Fatalf("missing %q\n%s", want, cfg.Content)
		}
	}
}

func compressed(own *edge.EdgeCompression) func(*Site) {
	return func(s *Site) {
		s.Spec.Compression = true
		s.Spec.Compress = own
	}
}

func TestCompressionThePanelCannotExpressStaysDrift(t *testing.T) {
	for name, edit := range map[string]func(string) string{
		"types differ": func(f string) string {
			return regexp.MustCompile(`brotli_types [^;]*;`).ReplaceAllString(f, "brotli_types text/css;")
		},
		"min length differs": func(f string) string { return strings.Replace(f, "zstd_min_length 256;", "zstd_min_length 64;", 1) },
		"html listed": func(f string) string {
			return strings.Replace(f, "gzip_types text/plain", "gzip_types text/html text/plain", 1)
		},
		"level missing": func(f string) string { return strings.Replace(f, "    gzip_comp_level 4;\n", "", 1) },
	} {
		t.Run(name, func(t *testing.T) {
			c := newScene(t)
			site := backendSite("a")
			compressed(nil)(&site)
			id := c.create(site)
			cfg := c.fileEdit(id, edit)
			if c.spec(id).Compress != nil {
				t.Fatalf("read %+v", c.spec(id).Compress)
			}
			if len(cfg.Drift) == 0 {
				t.Fatalf("no drift\n%s", cfg.Content)
			}
		})
	}
}

func TestValueThePanelCannotExpressStaysDrift(t *testing.T) {
	c := newScene(t)
	id := c.create(backendSite("a"))
	cfg := c.fileEdit(id, func(f string) string {
		return strings.Replace(f, "server 127.0.0.1:8080;", "server 127.0.0.1:8080 max_fails=3;", 1)
	})
	if got := c.spec(id).Upstreams[0].Servers; got[0].Address != "127.0.0.1:8080" {
		t.Fatal(got)
	}
	if len(cfg.Drift) == 0 {
		t.Fatal("no drift")
	}
	if !strings.Contains(cfg.Content, "max_fails=3") {
		t.Fatal("file changed")
	}
}

func TestDomainOwnedByAnotherSiteIsNotAdopted(t *testing.T) {
	c := newScene(t)
	c.create(backendSite("b"))
	id := c.create(backendSite("a"))
	c.fileEdit(id, func(f string) string { return strings.ReplaceAll(f, "server_name a.test;", "server_name b.test;") })
	if got := c.spec(id).Domains; !slices.Equal(got, []string{"a.test"}) {
		t.Fatal(got)
	}
}

func TestRebaseAdoptsOldHandEdits(t *testing.T) {
	c := newScene(t)
	id := c.create(backendSite("a"))
	cfg, err := c.svc.Config(c.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	conf := strings.Replace(dematerialize(cfg.Content), "    location ^~ /.well-known", "    client_max_body_size 77m;\n    location ^~ /.well-known", 1)
	if _, err := c.svc.st.DB.ExecContext(c.ctx, "UPDATE site_files SET conf = ? WHERE site_id = ?", conf, id); err != nil {
		t.Fatal(err)
	}
	if err := c.svc.Rebase(c.ctx); err != nil {
		t.Fatal(err)
	}
	if got := c.spec(id).MaxBodySize; got != "77m" {
		t.Fatal(got)
	}
}

func TestGuardLocationsAreNotRoutes(t *testing.T) {
	f, err := nginxconf.ParseString("server {\n    location = /.ingrest/pow {\n        return 200;\n    }\n    location /x/ {\n        return 204;\n    }\n}\n")
	if err != nil {
		t.Fatal(err)
	}
	s := backendSite("a")
	if !(Renderer{Paths: testPaths("/x")}).readRaw(f, &s) || s.Spec.Raw != "location /x/ {\n    return 204;\n}" {
		t.Fatalf("%q", s.Spec.Raw)
	}
}

func handLine(f string) string {
	return strings.Replace(f, "    location ^~ /.well-known", "    sendfile_max_chunk 1m;\n    location ^~ /.well-known", 1)
}

func TestTLSRedirectSiteKeepsSettings(t *testing.T) {
	c := newScene(t)
	id := c.create(Site{Name: "r", Type: TypeRedirect, Enabled: true, Spec: Spec{
		Domains: []string{"r.test"}, Redirect: &Redirect{URL: "https://a.test"},
		Headers: []Header{{Name: "X-A", Value: "1"}}, TLS: &TLS{Certificate: testCert, HSTS: true},
	}})
	cfg := c.fileEdit(id, handLine)
	sp := c.spec(id)
	if sp.Redirect.URL != "https://a.test" || len(sp.Headers) != 1 || !sp.TLS.HSTS || sp.TLS.KeepHTTP {
		t.Fatalf("%+v %+v", sp.Redirect, sp.TLS)
	}
	if !strings.Contains(cfg.Content, `return 301 "https://a.test";`) {
		t.Fatal(cfg.Content)
	}
}

func TestMaintenanceDoesNotClearSettings(t *testing.T) {
	c := newScene(t)
	site := backendSite("a")
	site.Spec.Compression = true
	site.Spec.Cache = &Cache{TTL: 60}
	site.Spec.Maintenance = true
	site.Spec.TLS = &TLS{Certificate: testCert, HSTS: true, HTTP3: true}
	id := c.create(site)
	c.fileEdit(id, handLine)
	sp := c.spec(id)
	if !sp.Compression || sp.Cache == nil || !sp.TLS.HSTS || !sp.TLS.HTTP3 {
		t.Fatalf("%+v %+v", sp, sp.TLS)
	}
}

func TestPendingCertificateKeepsTLS(t *testing.T) {
	c := newScene(t)
	site := backendSite("a")
	site.Spec.TLS = &TLS{Certificate: testCert, HSTS: true, HTTP3: true, Profile: "modern"}
	r, err := c.svc.renderer(c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.Certs = func(string) (string, string, bool) { return "", "", false }
	if slices.ContainsFunc(r.readers(site), func(x nginxconf.Reader[Site]) bool { return strings.HasPrefix(x.Tag, "spec.tls") }) {
		t.Fatal("TLS readers run without a certificate")
	}
}

func TestCacheOfRoutesSurvivesWithoutMainUpstream(t *testing.T) {
	c := newScene(t)
	site := backendSite("a")
	site.Spec.Proxy.Upstream = ""
	site.Spec.Cache = &Cache{TTL: 60}
	site.Spec.Locations = []Location{{Path: "/api/", Action: "proxy", Upstream: "app"}}
	id := c.create(site)
	cfg := c.fileEdit(id, handLine)
	if c.spec(id).Cache == nil || !strings.Contains(cfg.Content, "proxy_cache ingrest_cache_a;") {
		t.Fatalf("%+v\n%s", c.spec(id).Cache, cfg.Content)
	}
}

func TestUnservedSiteKeepsSettings(t *testing.T) {
	site := backendSite("a")
	site.Spec.MaxBodySize = "9m"
	r := Renderer{}
	got := r.readers(site)
	f, err := nginxconf.ParseString("# site: a\n# not served\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range got {
		if strings.HasPrefix(x.Tag, "spec.upstreams") {
			continue
		}
		v := cloneSite(site)
		if x.Read(f, &v) {
			t.Fatalf("%s read an empty file", x.Tag)
		}
	}
}

func TestRollbackRestoresMainConf(t *testing.T) {
	c := newScene(t)
	id := c.create(backendSite("a"))
	c.mustUpdate(id, func(s *Site) { s.Spec.MaxBodySize = "2m" })
	good := c.svc.edge.CurrentVersion()
	before, err := c.svc.edge.Conf(c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(before.Content, "ssl_session_timeout 1d;", "ssl_session_timeout 2d;", 1)
	if _, err := c.svc.edge.SetConf(c.ctx, text, "", edge.Meta{Actor: "t"}, false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.svc.Rollback(c.ctx, good, sudoOpts); err != nil {
		t.Fatal(err)
	}
	after, err := c.svc.edge.Conf(c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(after.Content, "ssl_session_timeout 1d;") {
		t.Fatal("main configuration was not restored")
	}
}

func TestGeoHeaderSurvivesEdits(t *testing.T) {
	c := newScene(t)
	site := backendSite("a")
	site.Spec.Headers = []Header{{Name: "Content-Security-Policy", Value: "default-src 'self'"}}
	site.Spec.Browser = &BrowserCache{Assets: "1y", Immutable: true}
	site.Spec.Locations = []Location{{Path: "/api/", Action: "proxy", Upstream: "app"}}
	id := c.create(site)
	geo := Header{Name: "X-Country", Value: "$ingrest_country"}
	want := func(step string, server []Header) {
		t.Helper()
		sp := c.spec(id)
		if !slices.Equal(sp.Headers, server) {
			t.Fatalf("%s: server %+v", step, sp.Headers)
		}
		if cfg := c.config(id); len(cfg.Drift) != 0 || len(cfg.Extra) != 0 {
			t.Fatalf("%s: drift %v extra %v\n%s", step, cfg.Drift, cfg.Extra, cfg.Content)
		}
	}
	csp := site.Spec.Headers[0]
	c.fileEdit(id, func(s string) string {
		return strings.Replace(s, "    location ^~ /.well-known", "    add_header X-Country $ingrest_country always;\n    location ^~ /.well-known", 1)
	})
	if cfg := c.config(id); !strings.Contains(cfg.Content, `add_header Cache-Control "$ingrest_imm_a" always;`) || !strings.Contains(cfg.Content, `add_header Content-Security-Policy "$ingrest_csp" always;`) {
		t.Fatal(cfg.Content)
	}
	want("file edit", []Header{csp, geo})
	c.mustUpdate(id, func(s *Site) { s.Spec.MaxBodySize = "20m" })
	want("form save", []Header{csp, geo})
	c.fileEdit(id, func(s string) string {
		return strings.ReplaceAll(s, "    add_header X-Country $ingrest_country always;\n", "")
	})
	want("removed in file", []Header{csp})
}

func TestReadStreamListenWithoutArgs(t *testing.T) {
	for _, src := range []string{"server {\n  listen;\n  proxy_pass db;\n}\n", "server {\n  listen 5433 udp;\n  proxy_pass db;\n}\n", "server {\n  listen 5433 reuseport udp;\n  proxy_pass db;\n}\n"} {
		f, err := nginxconf.ParseString(src)
		if err != nil {
			t.Fatal(err)
		}
		s := Site{Type: TypeStream, Spec: Spec{Stream: &Stream{Port: 5432, Upstream: "db"}}}
		ok := readStream(f, &s)
		if strings.Contains(src, "listen;") {
			if ok || s.Spec.Stream.Port != 5432 {
				t.Fatalf("empty listen read: %v %+v", ok, s.Spec.Stream)
			}
			continue
		}
		if !ok || s.Spec.Stream.Port != 5433 || s.Spec.Stream.Protocol != "udp" {
			t.Fatalf("listen read: %v %+v", ok, s.Spec.Stream)
		}
	}
}

func TestStreamListenEdits(t *testing.T) {
	c := newScene(t)
	id := c.create(Site{Name: "dns", Type: TypeStream, Enabled: true, Spec: Spec{
		Upstreams: []Upstream{{Name: "b", Servers: []Server{{Address: "10.0.0.2:53"}}}},
		Stream:    &Stream{Port: 5353, Upstream: "b"},
	}})
	listen := regexp.MustCompile(`(?m)^(\s*)listen [^;]*;`)
	hand := false
	for _, step := range []struct {
		line, proto string
		port        int
		bad         bool
	}{
		{"listen 5354 udp;", "udp", 5354, false},
		{"listen 5355;", "tcp", 5355, false},
		{"listen 5356 udp;", "udp", 5356, false},
		{"listen 5357 reuseport udp;", "udp", 5356, false},
		{"listen;", "udp", 5356, true},
	} {
		cfg := c.config(id)
		if !listen.MatchString(cfg.Content) {
			t.Fatalf("%s: no listen line:\n%s", step.line, cfg.Content)
		}
		next := listen.ReplaceAllString(cfg.Content, "${1}"+step.line)
		_, err := c.svc.SetConf(c.ctx, id, next, sudoOpts)
		if (err != nil) != step.bad {
			t.Fatalf("%s: %v", step.line, err)
		}
		site, err := c.svc.Get(c.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if !step.bad {
			hand = strings.Contains(step.line, "reuseport")
		}
		if drift := c.config(id).Drift; hand != slices.Contains(drift, "spec.stream") {
			t.Fatalf("%s: drift %v", step.line, drift)
		}
		if site.Spec.Stream.Port != step.port || cmp.Or(site.Spec.Stream.Protocol, "tcp") != step.proto {
			t.Fatalf("%s: %+v\n%s", step.line, site.Spec.Stream, c.config(id).Content)
		}
	}
}
