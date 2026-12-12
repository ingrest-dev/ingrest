package sites

import (
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
)

func wpSite(name string) Site {
	return Site{Name: name, Type: TypeStatic, Enabled: true, Spec: Spec{
		Domains:   []string{name + ".test"},
		Static:    &Static{},
		AuthUsers: []AuthUser{{Name: "admin", Password: "$2a$10$abcdefghijklmnopqrstuvABCDEFGHIJKLMNOPQRSTUVWXYZ01234"}},
		Upstreams: []Upstream{{Name: "php", Servers: []Server{{Address: "127.0.0.1:9000"}}}},
		Locations: []Location{
			{Path: "/wp-admin/", Action: "inherit", Access: &Access{Auth: true, Rules: []AccessRule{{Action: "allow", Source: "10.0.0.0/8"}, {Action: "deny", Source: "all"}}}},
			{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php", ScriptRoot: "/var/www/html"},
		},
	}}
}

func checkGuardedPaths(t sceneT, s Site, content string) {
	t.Helper()
	if s.Spec.Maintenance || s.Type == TypeStream {
		return
	}
	f, err := nginxconf.ParseString(content)
	if err != nil {
		t.Fatal(err)
	}
	var copies []string
	for _, n := range fileLocations(f) {
		if regexLocation(n) {
			copies = append(copies, nestedCopy(f.NodeText(n)))
		}
	}
	want, err := nginxconf.ParseString(strings.Join(copies, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range s.Spec.Locations {
		if l.Match != "" && l.Match != "prefix" {
			continue
		}
		n := locationNode(f, l)
		if n == nil {
			t.Fatalf("no block for %s:\n%s", l.Path, content)
		}
		inner := shellInner(n)
		if (inner != nil) != (l.Access != nil) || slices.Equal(n.Values(), []string{"^~", l.Path}) != (l.Access != nil) {
			t.Fatalf("route %s with access %v renders %v, inner block %v:\n%s", l.Path, l.Access != nil, n.Values(), inner != nil, content)
		}
		var nested []*node
		for _, c := range n.Block {
			if c.Name == "location" && c != inner {
				nested = append(nested, c)
			}
		}
		if inner == nil {
			if len(nested) > 0 {
				t.Fatalf("open route %s nests %d blocks:\n%s", l.Path, len(nested), content)
			}
			continue
		}
		same := func(a, b *node) bool { return nginxconf.Equal(a, b, f.Src, want.Src) }
		if !slices.EqualFunc(nested, want.Nodes, same) {
			t.Fatalf("route %s nests %d blocks, want copies of the %d regex blocks:\n%s", l.Path, len(nested), len(want.Nodes), content)
		}
	}
}

func shellDirectives(t *testing.T, content, path string) []string {
	t.Helper()
	f, err := nginxconf.ParseString(content)
	if err != nil {
		t.Fatal(err)
	}
	n := locationNode(f, Location{Path: path})
	if n == nil {
		t.Fatalf("no block for %s:\n%s", path, content)
	}
	var names []string
	for _, c := range n.Block {
		if c.Name != "location" {
			names = append(names, c.Name)
		}
	}
	return names
}

func TestProtectedPathRender(t *testing.T) {
	r := Renderer{Paths: testPaths("/x")}
	s := wpSite("wp")
	s.Spec.Locations = append(s.Spec.Locations,
		Location{Path: "/open/", Action: "inherit"},
		Location{Path: `\.bak$`, Match: "regex", Action: "inherit", Access: &Access{Rules: []AccessRule{{Action: "deny", Source: "all"}}}},
	)
	s.Spec.Raw = "location ~*\\.phar$ {\n    return 404;\n}\nlocation /raw/ {\n    return 204;\n}"
	if err := (validator{}).site(&s); err != nil {
		t.Fatal(err)
	}
	conf := string(r.Bundle([]Site{s}).Files["http.d/wp.conf"])
	checkGuardedPaths(t, s, conf)
	for _, want := range []string{
		"    location ^~ /wp-admin/ {\n        # field: spec.locations[0].access\n        allow 10.0.0.0/8;\n        deny all;\n        auth_basic \"wp\";",
		"        location ~ \"\\\\.php$\" {\n            # field: spec.locations[1]\n            fastcgi_pass wp_php;",
		"        location ~ \"\\\\.bak$\" {\n            satisfy all;\n            auth_basic off;\n            # field: spec.locations[3].access\n            deny all;",
		"        # field: spec.raw\n        location ~*\\.phar$ {\n            return 404;\n        }\n        # field: spec.locations[0]\n        location /wp-admin/ {\n",
		"    location /open/ {\n",
	} {
		if !strings.Contains(conf, want) {
			t.Fatalf("missing %q in\n%s", want, conf)
		}
	}
	if got := shellDirectives(t, conf, "/wp-admin/"); !slices.Equal(got, []string{"allow", "deny", "auth_basic", "auth_basic_user_file"}) {
		t.Fatalf("shell directives %v", got)
	}
}

func TestProtectedPathKeepsRouteSettingsApart(t *testing.T) {
	r := Renderer{Paths: testPaths("/x")}
	s := proxySite("app", "app.test")
	s.Spec.Cache = &Cache{TTL: 60}
	s.Spec.Locations = []Location{
		{Path: "/app/", Action: "inherit", MaxBodySize: "50m", Access: &Access{Satisfy: "any", Rules: []AccessRule{{Action: "allow", Source: "10.0.0.0/8"}, {Action: "deny", Source: "all"}}}},
		{Path: "^/app/api/", Match: "regex", Action: "proxy", Upstream: "app", NoCache: true},
	}
	if err := (validator{}).site(&s); err != nil {
		t.Fatal(err)
	}
	conf := string(r.Bundle([]Site{s}).Files["http.d/app.conf"])
	checkGuardedPaths(t, s, conf)
	if got := shellDirectives(t, conf, "/app/"); !slices.Equal(got, []string{"satisfy", "allow", "deny"}) {
		t.Fatalf("shell carries %v, want only access", got)
	}
	f, err := nginxconf.ParseString(conf)
	if err != nil {
		t.Fatal(err)
	}
	inner := shellInner(locationNode(f, Location{Path: "/app/"}))
	if find(inner.Block, "proxy_cache") == nil || find(inner.Block, "client_max_body_size") == nil {
		t.Fatalf("route settings must stay in the inner block:\n%s", conf)
	}
}

func TestProtectedPathEdits(t *testing.T) {
	c := newScene(t)
	s := wpSite("wp")
	s.Spec.Locations[0].Access = nil
	id := c.create(s)
	step := func(name string) {
		t.Helper()
		cfg := c.config(id)
		if len(cfg.Drift) != 0 || cfg.GeneratorUpdate {
			t.Fatalf("%s: drift %v generator update %v", name, cfg.Drift, cfg.GeneratorUpdate)
		}
		site, err := c.svc.Get(c.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		checkGuardedPaths(t, *site, cfg.Content)
	}
	step("created open")
	c.hand(id, "    server_name wp.test;\n", "    server_name wp.test;\n"+handEdit)
	step("hand edit")
	c.mustUpdate(id, func(s *Site) { s.Spec.Locations[0].Access = &Access{Auth: true} })
	step("password on")
	c.wantLines(id, "location ^~ /wp-admin/ {", strings.TrimSpace(handEdit))
	if err := c.update(id, sudoOpts, func(s *Site) { s.Spec.Raw = "location ~*\\.phar$ {\n    return 404;\n}" }); err != nil {
		t.Fatal(err)
	}
	step("raw regex")
	c.mustUpdate(id, func(s *Site) { s.Spec.Upstreams[0].Servers[0].Address = "127.0.0.1:9001" })
	step("upstream moved")
	c.mustUpdate(id, func(s *Site) {
		s.Spec.Locations = append(s.Spec.Locations, Location{Path: `\.cgi$`, Match: "regex", Action: "fastcgi", Upstream: "php", ScriptRoot: "/var/www/html"})
	})
	step("second regex")
	cfg := c.config(id)
	rt := cfg.Routes[0]
	text := strings.Replace(rt.Text, "    location /wp-admin/ {\n", "    location /wp-admin/ {\n        add_header X-Admin 1;\n", 1)
	if _, err := c.svc.SetRouteText(c.ctx, id, Location{Path: "/wp-admin/"}, text, sudoOpts); err != nil {
		t.Fatal(err)
	}
	step("route text")
	c.wantLines(id, "add_header X-Admin 1;")
	c.hand(id, "\n    location ~ \"\\\\.php$\" {\n", "\n    location ~ \"\\\\.php$\" {\n        fastcgi_read_timeout 300s;\n")
	if got := strings.Count(c.config(id).Content, "fastcgi_read_timeout 300s;"); got != 2 {
		t.Fatalf("hand edit reaches %d of 2 php blocks:\n%s", got, c.config(id).Content)
	}
	c.mustUpdate(id, func(s *Site) { s.Spec.Locations = slices.Delete(s.Spec.Locations, 2, 3) })
	step("second regex dropped")
	c.mustUpdate(id, func(s *Site) { s.Spec.Locations[0].Access = nil })
	step("password off")
	c.wantLines(id, "add_header X-Admin 1;", strings.TrimSpace(handEdit))
	c.mustUpdate(id, func(s *Site) {
		s.Spec.Locations[0].Access = &Access{Rules: []AccessRule{{Action: "deny", Source: "all"}}}
	})
	step("deny again")
	c.wantLines(id, "location ^~ /wp-admin/ {", "add_header X-Admin 1;", strings.TrimSpace(handEdit))
	if got := strings.Count(c.config(id).Content, "fastcgi_read_timeout 300s;"); got != 2 {
		t.Fatalf("hand edit reaches %d of 2 php blocks:\n%s", got, c.config(id).Content)
	}
}

func unguard(t *testing.T, text string) string {
	t.Helper()
	for {
		f, err := nginxconf.ParseString(text)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(fileLocations(f), func(n *node) bool { return shellInner(n) != nil })
		if i < 0 {
			return text
		}
		n := fileLocations(f)[i]
		inner := shellInner(n)
		if k := slices.IndexFunc(n.Block, func(c *node) bool { return c.Name == "location" && c != inner }); k >= 0 {
			if f, err = f.Delete(n.Block[k]); err != nil {
				t.Fatal(err)
			}
			text = f.String()
			continue
		}
		var b strings.Builder
		b.WriteString("location " + n.Args[1].Raw + " {\n")
		for _, c := range n.Block {
			if c != inner {
				b.WriteString("    " + f.NodeText(c) + "\n")
			}
		}
		for _, c := range inner.Block {
			b.WriteString("    " + strings.ReplaceAll(f.NodeText(c), "\n", "\n    ") + "\n")
		}
		b.WriteString("}")
		if f, err = f.Replace(n, b.String()); err != nil {
			t.Fatal(err)
		}
		text = f.String()
	}
}

func TestProtectedPathUpgradeReplay(t *testing.T) {
	c := newScene(t)
	s := wpSite("wp")
	s.Spec.Raw = "location ~* \\.phar$ {\n    return 404;\n}"
	id := c.create(s)
	c.hand(id, "    server_name wp.test;\n", "    server_name wp.test;\n"+handEdit)
	fresh := c.config(id).Content
	stored := c.file(id)
	legacy := SiteFile{Conf: unguard(t, stored.Conf), Base: unguard(t, stored.Base)}
	if legacy.Conf == stored.Conf || strings.Contains(legacy.Conf, "^~ /wp-admin/") || strings.Count(legacy.Conf, `location ~ "\\.php$"`) != 1 {
		t.Fatalf("legacy fixture:\n%s", legacy.Conf)
	}
	if _, err := c.svc.st.DB.ExecContext(c.ctx, "UPDATE site_files SET conf = ?, base = ? WHERE site_id = ?", legacy.Conf, legacy.Base, id); err != nil {
		t.Fatal(err)
	}
	check := func(name string) {
		t.Helper()
		cfg := c.config(id)
		if !nginxconf.Same(cfg.Content, fresh) || !strings.Contains(cfg.Content, handEdit) {
			t.Fatalf("%s: file differs from a fresh render\n--- want\n%s\n--- got\n%s", name, fresh, cfg.Content)
		}
		if len(cfg.Drift) != 0 || cfg.GeneratorUpdate {
			t.Fatalf("%s: drift %v generator update %v", name, cfg.Drift, cfg.GeneratorUpdate)
		}
		site, err := c.svc.Get(c.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		checkGuardedPaths(t, *site, cfg.Content)
	}
	for _, name := range []string{"started", "started twice"} {
		if err := c.svc.Rebase(c.ctx); err != nil {
			t.Fatal(err)
		}
		check(name)
	}
	c.mustUpdate(id, func(s *Site) { s.Spec.Compression = true })
	c.wantLines(id, "location ^~ /wp-admin/ {", strings.TrimSpace(handEdit), "gzip on;")
}

func TestGuardAccessPathsKeepsHandEdits(t *testing.T) {
	base := "server {\n    set $ingrest_site a;\n    # field: spec.locations[0].path\n    location /admin/ {\n        # field: spec.locations[0].access\n        deny all;\n        # field: spec.locations[0]\n        try_files $uri =404;\n    }\n    location ~\"\\.php$\" {\n        allow all;\n        fastcgi_pass a_php;\n    }\n}\n"
	conf := "server {\n    set $ingrest_site a;\n    location /admin/ { deny all; add_header X-Own 1; try_files $uri =404; }\n    location ~\"\\.php$\" {\n        allow all;\n        fastcgi_pass a_php;\n        # own\n    }\n}\n"
	paths := accessPaths(base)
	if !slices.Equal(paths, []string{"/admin/"}) {
		t.Fatalf("paths %v", paths)
	}
	got := guardAccessPaths(conf, paths)
	want := "server {\n    set $ingrest_site a;\n    location ^~ /admin/ {\n        deny all;\n        location ~\"\\.php$\" {\n            satisfy all;\n            auth_basic off;\n            allow all;\n            fastcgi_pass a_php;\n            # own\n        }\n        location /admin/ {\n            add_header X-Own 1;\n            try_files $uri =404;\n        }\n    }\n    location ~\"\\.php$\" {\n        allow all;\n        fastcgi_pass a_php;\n        # own\n    }\n}\n"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if again := guardAccessPaths(got, accessPaths(guardAccessPaths(base, paths))); again != got {
		t.Fatalf("second run changed the file:\n%s", again)
	}
}
