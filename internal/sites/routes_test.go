package sites

import (
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
)

func TestRouteToRawEditSequence(t *testing.T) {
	c := newScene(t)
	id := c.create(backendSite("a"))
	invariants := func(step string) *SiteConfig {
		t.Helper()
		cfg := c.config(id)
		if _, err := nginxconf.ParseString(cfg.Content); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if len(cfg.Drift) != 0 || len(cfg.Extra) != 0 {
			t.Fatalf("%s: drift %v extra %v\n%s", step, cfg.Drift, cfg.Extra, cfg.Content)
		}
		sp := c.spec(id)
		if len(cfg.Routes) != len(sp.Locations) {
			t.Fatalf("%s: routes %v", step, cfg.Routes)
		}
		for i, r := range cfg.Routes {
			if r.Path != sp.Locations[i].Path || r.Text == "" || !strings.Contains(cfg.Content, strings.SplitN(r.Text, "\n", 2)[0]) {
				t.Fatalf("%s: route %d %+v", step, i, r)
			}
		}
		for _, line := range strings.Split(sp.Raw, "\n") {
			if line = strings.TrimSpace(line); line != "" && !strings.Contains(cfg.Content, line) {
				t.Fatalf("%s: raw line %q not in file\n%s", step, line, cfg.Content)
			}
		}
		return cfg
	}
	sudo := func(fn func(*Site)) {
		t.Helper()
		if err := c.update(id, sudoOpts, fn); err != nil {
			t.Fatal(err)
		}
	}

	c.mustUpdate(id, func(s *Site) { s.Spec.Locations = []Location{{Path: "/api/", Action: "proxy", Upstream: "app"}} })
	invariants("add route")
	c.mustUpdate(id, func(s *Site) {
		l := &s.Spec.Locations[0]
		l.HTTPS, l.Host, l.StripPrefix = true, "api.test", true
	})
	cfg := invariants("https, host, strip")
	if !strings.Contains(cfg.Routes[0].Text, "proxy_pass https://a_app/;") || !strings.Contains(cfg.Routes[0].Text, "proxy_ssl_name api.test;") {
		t.Fatal(cfg.Routes[0].Text)
	}
	c.fileEdit(id, func(f string) string {
		return strings.Replace(f, "proxy_ssl_name api.test;", "proxy_ssl_name api.test;\n        proxy_ssl_verify off;", 1)
	})
	cfg = c.config(id)
	if len(cfg.Extra) != 1 || !strings.Contains(cfg.Routes[0].Text, "proxy_ssl_verify off;") {
		t.Fatalf("a hand-added route line is extra and shows in the route text: %v\n%s", cfg.Extra, cfg.Routes[0].Text)
	}
	text := cfg.Routes[0].Text
	sudo(func(s *Site) {
		s.Spec.Locations = nil
		s.Spec.Raw = text
	})
	cfg = invariants("rewrite by hand")
	if c.spec(id).Raw != text || strings.Count(cfg.Content, "location /api/ {") != 1 {
		t.Fatalf("raw %q\n%s", c.spec(id).Raw, cfg.Content)
	}
	c.fileEdit(id, func(f string) string { return strings.Replace(f, "proxy_ssl_verify off;", "proxy_ssl_verify on;", 1) })
	invariants("raw edited in the file")
	if !strings.Contains(c.spec(id).Raw, "proxy_ssl_verify on;") {
		t.Fatal(c.spec(id).Raw)
	}
	c.mustUpdate(id, func(s *Site) { s.Spec.MaxBodySize = "8m" })
	invariants("form save keeps raw")
	c.wantLines(id, "proxy_ssl_verify on;", "client_max_body_size 8m;")
	if err := c.update(id, plainOpts, func(s *Site) { s.Spec.Locations = []Location{{Path: "/api/", Action: "proxy", Upstream: "app"}} }); err == nil {
		t.Fatal("route with the path of a raw location accepted")
	}
	sudo(func(s *Site) { s.Spec.Raw = "location / {\n    return 200 own;\n}" })
	cfg = invariants("raw root")
	if strings.Count(cfg.Content, "location / {") != 1 || strings.Contains(cfg.Content, "proxy_pass") {
		t.Fatal(cfg.Content)
	}
	sudo(func(s *Site) { s.Spec.Raw = "" })
	cfg = invariants("raw removed")
	if !strings.Contains(cfg.Content, "proxy_pass http://a_app;") || strings.Contains(cfg.Content, "return 200 own;") {
		t.Fatal(cfg.Content)
	}
}

func TestRawAroundRoutesReadBack(t *testing.T) {
	c := newScene(t)
	id := c.create(backendSite("a"))
	c.mustUpdate(id, func(s *Site) { s.Spec.Locations = []Location{{Path: "/api/", Action: "proxy", Upstream: "app"}} })
	if err := c.update(id, sudoOpts, func(s *Site) {
		s.Spec.Raw = "location /one/ {\n    return 200 one;\n}\nlocation /two/ {\n    return 200 two;\n}"
	}); err != nil {
		t.Fatal(err)
	}
	check := func(step string, want ...string) {
		t.Helper()
		cfg := c.config(id)
		if len(cfg.Drift) != 0 || len(cfg.Extra) != 0 {
			t.Fatalf("%s: drift %v extra %v\n%s", step, cfg.Drift, cfg.Extra, cfg.Content)
		}
		sp := c.spec(id)
		if len(sp.Locations) != 1 || strings.Contains(sp.Raw, "/api/") || strings.Contains(sp.Raw, "location / {") {
			t.Fatalf("%s: routes %v raw %q", step, sp.Locations, sp.Raw)
		}
		for _, w := range want {
			if !strings.Contains(sp.Raw, w) {
				t.Fatalf("%s: raw has no %q: %q", step, w, sp.Raw)
			}
		}
	}
	c.fileEdit(id, func(f string) string {
		i := strings.Index(f, "    location /one/ {")
		j := strings.Index(f[i:], "}\n") + i + 2
		block := f[i:j]
		f = f[:i] + f[j:]
		k := strings.Index(f, "    location /api/ {")
		return f[:k] + block + f[k:]
	})
	check("raw moved before the route", "return 200 one;", "return 200 two;")
	c.fileEdit(id, func(f string) string { return strings.Replace(f, "return 200 two;", "return 200 two2;", 1) })
	check("raw edited after the route", "return 200 one;", "return 200 two2;")
	c.fileEdit(id, func(f string) string { return strings.Replace(f, "return 200 one;", "return 200 one2;", 1) })
	check("raw edited before the route", "return 200 one2;", "return 200 two2;")
	c.mustUpdate(id, func(s *Site) { s.Spec.MaxBodySize = "4m" })
	check("form save", "return 200 one2;", "return 200 two2;")
}

func TestRawPriorityPrefixLocations(t *testing.T) {
	c := newScene(t)
	id := c.create(backendSite("a"))
	if err := c.update(id, sudoOpts, func(s *Site) { s.Spec.Raw = "location ^~ / {\n    return 200 own;\n}" }); err != nil {
		t.Fatal(err)
	}
	if cfg := c.config(id); strings.Contains(cfg.Content, "location / {") || len(cfg.Drift) != 0 {
		t.Fatalf("generated root kept next to a raw ^~ /: %v\n%s", cfg.Drift, cfg.Content)
	}
	if err := c.update(id, sudoOpts, func(s *Site) {
		s.Spec.Raw = "location ^~ /api/ {\n    return 200 own;\n}"
		s.Spec.Locations = []Location{{Path: "/api/", Action: "proxy", Upstream: "app"}}
	}); err == nil {
		t.Fatal("route with the path of a raw ^~ location accepted")
	}
}

func TestRawDirectivesEditedInFile(t *testing.T) {
	c := newScene(t)
	id := c.create(backendSite("d"))
	sudo := func(raw string) {
		t.Helper()
		if err := c.update(id, sudoOpts, func(s *Site) { s.Spec.Raw = raw }); err != nil {
			t.Fatal(err)
		}
	}
	check := func(step string, want ...string) {
		t.Helper()
		cfg := c.config(id)
		if len(cfg.Drift) != 0 || len(cfg.Extra) != 0 {
			t.Fatalf("%s: drift %v extra %v\n%s", step, cfg.Drift, cfg.Extra, cfg.Content)
		}
		raw := c.spec(id).Raw
		for _, w := range want {
			if !strings.Contains(raw, w) {
				t.Fatalf("%s: raw has no %q:\n%s", step, w, raw)
			}
		}
	}
	sudo("add_header X-R \"1\";\nlocation /a/ {\n    return 200 a;\n}\nclient_max_body_size 5m;\nlocation /b/ {\n    return 200 b;\n}")
	check("raw saved")
	c.fileEdit(id, func(f string) string {
		return strings.Replace(f, "client_max_body_size 5m;", "client_max_body_size 10m;", 1)
	})
	check("middle directive edited", "client_max_body_size 10m;", "location /b/ {")
	c.fileEdit(id, func(f string) string { return strings.Replace(f, `add_header X-R "1";`, `add_header X-S "2";`, 1) })
	check("first directive renamed", `add_header X-S "2";`, "client_max_body_size 10m;")
	c.mustUpdate(id, func(s *Site) { s.Spec.MaxBodySize = "8m" })
	check("form save", `add_header X-S "2";`, "client_max_body_size 10m;", "location /a/ {")
	c.wantLines(id, "client_max_body_size 8m;", "client_max_body_size 10m;")
}

func TestRouteTextEditSequence(t *testing.T) {
	c := newScene(t)
	id := c.create(backendSite("e"))
	c.mustUpdate(id, func(s *Site) {
		s.Spec.Upstreams = append(s.Spec.Upstreams, Upstream{Name: "api", Servers: []Server{{Address: "127.0.0.1:9000"}}})
		s.Spec.Locations = []Location{{Path: "/api/", Action: "proxy", Upstream: "app"}}
	})
	api := Location{Path: "/api/"}
	setText := func(step string, edit func(string) string) *SiteConfig {
		t.Helper()
		text := edit(c.config(id).Routes[0].Text)
		if _, err := c.svc.SetRouteText(c.ctx, id, api, text, sudoOpts); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		cfg := c.config(id)
		if _, err := nginxconf.ParseString(cfg.Content); err != nil || len(cfg.Drift) != 0 {
			t.Fatalf("%s: drift %v err %v\n%s", step, cfg.Drift, err, cfg.Content)
		}
		return cfg
	}
	if _, err := c.svc.SetRouteText(c.ctx, id, api, "location /api/ {}", plainOpts); err == nil {
		t.Fatal("route text saved without sudo")
	}
	for _, bad := range []string{"location /api/ {}\nlocation /x/ {}", "add_header X 1;", "location /api/ {"} {
		if _, err := c.svc.SetRouteText(c.ctx, id, api, bad, sudoOpts); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	cfg := setText("line added", func(s string) string {
		return strings.Replace(s, "proxy_http_version 1.1;", "proxy_http_version 1.1;\n    proxy_ssl_verify off;", 1)
	})
	if len(c.spec(id).Locations) != 1 || len(cfg.Extra) != 1 || !strings.Contains(cfg.Routes[0].Text, "proxy_ssl_verify off;") {
		t.Fatalf("hand line: routes %v extra %v\n%s", c.spec(id).Locations, cfg.Extra, cfg.Routes[0].Text)
	}
	c.mustUpdate(id, func(s *Site) {
		l := &s.Spec.Locations[0]
		l.Upstream, l.HTTPS, l.ReadTimeout = "api", true, 90
	})
	cfg = c.config(id)
	if len(cfg.Drift) != 0 || !strings.Contains(cfg.Routes[0].Text, "proxy_ssl_verify off;") ||
		!strings.Contains(cfg.Routes[0].Text, "proxy_pass https://e_api;") || !strings.Contains(cfg.Routes[0].Text, "proxy_read_timeout 90s;") {
		t.Fatalf("form change after a hand line: drift %v\n%s", cfg.Drift, cfg.Routes[0].Text)
	}
	setText("field edited in the block", func(s string) string {
		return strings.Replace(s, "proxy_read_timeout 90s;", "proxy_read_timeout 45s;", 1)
	})
	if l := c.spec(id).Locations[0]; l.ReadTimeout != 45 || l.Upstream != "api" || !l.HTTPS {
		t.Fatalf("block fields not read back: %+v", l)
	}
	setText("path changed", func(s string) string { return strings.Replace(s, "location /api/ {", "location /v2/ {", 1) })
	sp := c.spec(id)
	if len(sp.Locations) != 0 || !strings.Contains(sp.Raw, "location /v2/ {") || !strings.Contains(sp.Raw, "proxy_ssl_verify off;") {
		t.Fatalf("renamed block: routes %v raw\n%s", sp.Locations, sp.Raw)
	}
	if _, err := c.svc.SetRouteText(c.ctx, id, api, "location /api/ {}", sudoOpts); err == nil {
		t.Fatal("text saved for a route the file no longer has")
	}
}

func TestRawBrowserCacheVariables(t *testing.T) {
	c := newScene(t)
	site := backendSite("b")
	site.Spec.Browser = &BrowserCache{HTML: "1d", Immutable: true}
	id := c.create(site)
	raw := "location /m/ {\n    add_header Cache-Control \"$ingrest_imm_b\" always;\n    expires $ingrest_exp_b;\n    proxy_pass http://b_app;\n}"
	if err := c.update(id, sudoOpts, func(s *Site) { s.Spec.Raw = raw }); err != nil {
		t.Fatal(err)
	}
	if err := c.update(id, plainOpts, func(s *Site) { s.Spec.Browser.Immutable = false }); err == nil || !strings.Contains(err.Error(), "$ingrest_imm_b") {
		t.Fatalf("immutable off with the variable in raw: %v", err)
	}
	if err := c.update(id, plainOpts, func(s *Site) { s.Spec.Browser = nil }); err == nil {
		t.Fatal("browser cache off with its variables in raw accepted")
	}
	if err := c.update(id, sudoOpts, func(s *Site) {
		s.Spec.Raw = strings.Replace(raw, "    add_header Cache-Control \"$ingrest_imm_b\" always;\n", "", 1)
		s.Spec.Browser.Immutable = false
	}); err != nil {
		t.Fatal(err)
	}
	cfg := c.config(id)
	if len(cfg.Drift) != 0 || strings.Contains(cfg.Content, "$ingrest_imm_b") {
		t.Fatalf("drift %v\n%s", cfg.Drift, cfg.Content)
	}
}

func TestRootProxyEditSequence(t *testing.T) {
	c := newScene(t)
	id := c.create(backendSite("r"))
	root := Location{Path: "/"}
	check := func(step string) *SiteConfig {
		t.Helper()
		cfg := c.config(id)
		if _, err := nginxconf.ParseString(cfg.Content); err != nil || len(cfg.Drift) != 0 {
			t.Fatalf("%s: drift %v err %v\n%s", step, cfg.Drift, err, cfg.Content)
		}
		return cfg
	}
	cfg := check("created")
	if !strings.HasPrefix(cfg.Root, "location / {") || !strings.Contains(cfg.Root, "proxy_pass http://r_app;") {
		t.Fatalf("root text %q", cfg.Root)
	}
	if err := c.update(id, plainOpts, func(s *Site) { s.Spec.Proxy.Host = "bad host" }); err == nil {
		t.Fatal("bad host accepted")
	}
	c.mustUpdate(id, func(s *Site) { s.Spec.Proxy.HTTPS, s.Spec.Proxy.Host = true, "app.test" })
	cfg = check("https and host")
	for _, want := range []string{"proxy_pass https://r_app;", `proxy_set_header Host "app.test";`, "proxy_ssl_name app.test;"} {
		if !strings.Contains(cfg.Root, want) {
			t.Fatalf("root has no %q:\n%s", want, cfg.Root)
		}
	}
	if _, err := c.svc.SetRouteText(c.ctx, id, root, strings.Replace(cfg.Root, "proxy_ssl_name app.test;", "proxy_ssl_name app.test;\n    proxy_ssl_verify off;\n    proxy_read_timeout 120s;", 1), sudoOpts); err != nil {
		t.Fatal(err)
	}
	cfg = check("root edited in place")
	if p := c.spec(id).Proxy; p.ReadTimeout != 120 || !p.HTTPS || p.Host != "app.test" || !strings.Contains(cfg.Root, "proxy_ssl_verify off;") {
		t.Fatalf("proxy %+v\n%s", p, cfg.Root)
	}
	c.mustUpdate(id, func(s *Site) { s.Spec.Proxy.HTTPS, s.Spec.Proxy.Host = false, "" })
	cfg = check("https off")
	if !strings.Contains(cfg.Root, "proxy_pass http://r_app;") || !strings.Contains(cfg.Root, "proxy_set_header Host $host;") || !strings.Contains(cfg.Root, "proxy_ssl_verify off;") {
		t.Fatalf("form change lost the hand line or kept https:\n%s", cfg.Root)
	}
	if p := c.spec(id).Proxy; p.HTTPS || p.Host != "" {
		t.Fatalf("proxy %+v", p)
	}
	if err := c.update(id, sudoOpts, func(s *Site) { s.Spec.Raw = "location / {\n    return 200 own;\n}" }); err != nil {
		t.Fatal(err)
	}
	if cfg = check("raw root"); cfg.Root != "" {
		t.Fatalf("root text with a raw root: %q", cfg.Root)
	}
}

func TestRootProxyReplacedByReturn(t *testing.T) {
	c := newScene(t)
	id := c.create(backendSite("q"))
	c.mustUpdate(id, func(s *Site) { s.Spec.Proxy.HTTPS, s.Spec.Proxy.Host = true, "app.test" })
	if _, err := c.svc.SetRouteText(c.ctx, id, Location{Path: "/"}, "location / {\n    return 404;\n}", sudoOpts); err != nil {
		t.Fatal(err)
	}
	cfg := c.config(id)
	if p := c.spec(id).Proxy; p.Upstream != "" || p.HTTPS || p.Host != "" || len(cfg.Drift) != 0 {
		t.Fatalf("proxy %+v drift %v\n%s", p, cfg.Drift, cfg.Content)
	}
}
