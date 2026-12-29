package sites

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
	"github.com/ingrest-dev/ingrest/internal/store/db"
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
	rw := regexCopiesOf(f)
	var copies []string
	for _, k := range rw.order {
		copies = append(copies, rw.text[k])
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
		shell := l.Action == "inherit"
		if (inner != nil) != shell || slices.Equal(n.Values(), []string{"^~", l.Path}) != shell {
			t.Fatalf("route %s (%s) renders %v, inner block %v:\n%s", l.Path, l.Action, n.Values(), inner != nil, content)
		}
		var nested []*node
		for _, c := range n.Block {
			if c.Name == "location" && c != inner {
				nested = append(nested, c)
			}
		}
		if inner == nil {
			for _, c := range nested {
				if w := rw.text[locKey(c)]; w != "" && sameText(f, c, w) {
					t.Fatalf("route %s keeps a copy of %s:\n%s", l.Path, locKey(c), content)
				}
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
		"        location ~ \"\\\\.php$\" {\n            # field: spec.locations[1]\n            " + phpUploadGuard + " {\n                return 404;\n            }\n            fastcgi_pass wp_php;",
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
	c.hand(id, "            fastcgi_read_timeout 300s;\n", "            fastcgi_read_timeout 300s;\n            fastcgi_buffering off;\n")
	c.hand(id, "        location /wp-admin/ {\n", "        location ~ \\.css$ {\n            auth_basic off;\n        }\n        location /wp-admin/ {\n            deny 10.0.0.5;\n")
	c.mustUpdate(id, func(s *Site) { s.Spec.Compression = true })
	c.mustUpdate(id, func(s *Site) { s.Spec.Locations[0].Access = &Access{Auth: true} })
	content := c.config(id).Content
	for _, want := range []string{"fastcgi_buffering off;", "location ~ \\.css$ {\n            auth_basic off;", "        location /wp-admin/ {\n            deny 10.0.0.5;\n"} {
		if strings.Count(content, want) != 1 {
			t.Fatalf("hand edit %q inside the shell lost or moved:\n%s", want, content)
		}
	}
}

func TestProtectedPathLeavesOwnShells(t *testing.T) {
	c := newScene(t)
	s := wpSite("wp")
	s.Spec.Raw = "location ^~ /static/ {\n    location ~ \\.php$ {\n        deny all;\n    }\n    location /static/ {\n        try_files $uri =404;\n    }\n}"
	id := c.create(s)
	c.mustUpdate(id, func(s *Site) { s.Spec.Compression = true })
	c.mustUpdate(id, func(s *Site) { s.Spec.Locations[0].Access = nil })
	f, err := nginxconf.ParseString(c.config(id).Content)
	if err != nil {
		t.Fatal(err)
	}
	own := locationNode(f, Location{Path: "/static/"})
	if own == nil || shellInner(own) == nil || len(nginxconf.FindAll(own.Block, "location")) != 2 || !strings.Contains(f.NodeText(own), "deny all;") {
		t.Fatalf("own ^~ block changed:\n%s", f.String())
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

func TestWrapFileKeepsHandEdits(t *testing.T) {
	base := "server {\n    set $ingrest_site a;\n    auth_basic \"a\";\n    # field: spec.locations[0].path\n    location /admin/ {\n        # field: spec.locations[0].access\n        deny all;\n        # field: spec.locations[0]\n        try_files $uri =404;\n    }\n    location ~\"\\.php$\" {\n        deny 192.0.2.1;\n        fastcgi_pass a_php;\n    }\n}\n"
	conf := "server {\n    set $ingrest_site a;\n    auth_basic \"a\";\n    location /admin/ { deny all; add_header X-Own 1; try_files $uri =404; }\n    location ~\"\\.php$\" {\n        deny 192.0.2.1;\n        fastcgi_pass a_php;\n        # own\n    }\n}\n"
	got := wrapFile(SiteFile{Conf: conf, Base: base, Gen: "g"}, []string{"/admin/"})
	want := "server {\n    set $ingrest_site a;\n    auth_basic \"a\";\n    location ^~ /admin/ {\n        deny all;\n        location ~\"\\.php$\" {\n            satisfy all;\n            auth_basic \"a\";\n            deny 192.0.2.1;\n            fastcgi_pass a_php;\n            # own\n        }\n        location /admin/ {\n            add_header X-Own 1;\n            try_files $uri =404;\n        }\n    }\n    location ~\"\\.php$\" {\n        deny 192.0.2.1;\n        fastcgi_pass a_php;\n        # own\n    }\n}\n"
	if got.Conf != want {
		t.Fatalf("got\n%s\nwant\n%s", got.Conf, want)
	}
	if !strings.Contains(got.Base, "# field: spec.locations[0].path\n    location ^~ /admin/ {") || got.Gen != "g" {
		t.Fatalf("base:\n%s", got.Base)
	}
	if again := wrapFile(got, []string{"/admin/"}); again != got {
		t.Fatalf("second run changed the file:\n%s", again.Conf)
	}
}

func TestSyncProtectedOddFiles(t *testing.T) {
	base := "server {\n    set $ingrest_site a;\n    # field: spec.locations[0].path\n    location ^~ /a/ {\n        location /a/ {\n        }\n    }\n}\n"
	conf := "server {\n    set $ingrest_site a;\n    location { return 404; }\n    location ^~ /a/ {\n        location /a/ {\n        }\n    }\n}\n"
	if got := syncProtected(conf, conf, base); got != conf {
		t.Fatalf("changed:\n%s", got)
	}
	flat := strings.Replace(conf, "    location ^~ /a/ {\n        location /a/ {\n        }\n    }\n", "    location /a/ {\n    }\n", 1)
	f := SiteFile{Conf: flat, Base: base, Gen: "g"}
	if got := wrapFile(f, []string{"/a/"}); got != f {
		t.Fatalf("a flat block the user made from a shell was wrapped again:\n%s", got.Conf)
	}
	fill := accessFill{auth: []string{`auth_basic "a";`}, authFile: []string{"auth_basic_user_file /a.htpasswd;"}}
	got := nestedCopy("location ~ x {\n    auth_basic_user_file /b.htpasswd;\n}", fill)
	if strings.Count(got, "auth_basic_user_file") != 1 || !strings.Contains(got, `auth_basic "a";`) {
		t.Fatalf("copy:\n%s", got)
	}
	if text := "location ~ x {\n    satisfy all;\n    deny all;\n    auth_basic off;\n}"; nestedCopy(text, fill) != text {
		t.Fatal("a copy with every access directive must stay as it is")
	}
}

func TestProtectedPathRawServerAccess(t *testing.T) {
	c := newScene(t)
	s := wpSite("wp")
	s.Spec.Raw = "deny 203.0.113.0/24;\nlocation ~ \\.dat$ {\n    auth_basic off;\n}"
	id := c.create(s)
	c.mustUpdate(id, func(s *Site) { s.Spec.Compression = true })
	cfg := c.config(id)
	if len(cfg.Drift) != 0 || len(cfg.Extra) != 0 {
		t.Fatalf("drift %v extra %v:\n%s", cfg.Drift, cfg.Extra, cfg.Content)
	}
	if !strings.Contains(cfg.Content, "        location ~ \\.dat$ {\n            satisfy all;\n            deny 203.0.113.0/24;\n            auth_basic off;") {
		t.Fatalf("copy without the server rules:\n%s", cfg.Content)
	}
	site, err := c.svc.Get(c.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	checkGuardedPaths(t, *site, cfg.Content)
}

func TestRouteActionSwitchKeepsHandEdits(t *testing.T) {
	c := newScene(t)
	s := proxySite("app", "app.test")
	s.Spec.Upstreams = append(s.Spec.Upstreams, Upstream{Name: "php", Servers: []Server{{Address: "127.0.0.1:9000"}}})
	s.Spec.Locations = []Location{
		{Path: "/api/", Action: "proxy", Upstream: "app"},
		{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php"},
	}
	id := c.create(s)
	step := func(name string, shell bool) {
		t.Helper()
		cfg := c.config(id)
		if len(cfg.Drift) != 0 || cfg.GeneratorUpdate {
			t.Fatalf("%s: drift %v generator update %v\n%s", name, cfg.Drift, cfg.GeneratorUpdate, cfg.Content)
		}
		if strings.Count(cfg.Content, "add_header X-Own 1;") != 1 {
			t.Fatalf("%s: hand edit lost or doubled:\n%s", name, cfg.Content)
		}
		if strings.Contains(cfg.Content, "location ^~ /api/ {") != shell {
			t.Fatalf("%s: shell %v:\n%s", name, !shell, cfg.Content)
		}
		site, err := c.svc.Get(c.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		checkGuardedPaths(t, *site, cfg.Content)
	}
	c.hand(id, "    location /api/ {\n", "    location /api/ {\n        add_header X-Own 1;\n")
	step("hand edit", false)
	c.mustUpdate(id, func(s *Site) { s.Spec.Locations[0].Action, s.Spec.Locations[0].Upstream = "inherit", "" })
	step("inherit", true)
	c.mustUpdate(id, func(s *Site) {
		s.Spec.Locations[0].Access = &Access{Rules: []AccessRule{{Action: "deny", Source: "all"}}}
	})
	step("protected", true)
	c.mustUpdate(id, func(s *Site) { s.Spec.Locations[0].Access = nil })
	c.mustUpdate(id, func(s *Site) { s.Spec.Locations[0].Action, s.Spec.Locations[0].Upstream = "proxy", "app" })
	step("proxy again", false)
	c.mustUpdate(id, func(s *Site) { s.Spec.Locations[0].Action, s.Spec.Locations[0].Upstream = "inherit", "" })
	step("inherit again", true)
	c.hand(id, "        location ~ \"\\\\.php$\" {\n", "        location ~ \"\\\\.php$\" {\n            return 403;\n")
	c.mustUpdate(id, func(s *Site) { s.Spec.Locations[0].Action, s.Spec.Locations[0].Upstream = "proxy", "app" })
	step("proxy with an edited copy", false)
	if content := c.config(id).Content; !strings.Contains(content, "            return 403;\n") {
		t.Fatalf("edited copy lost:\n%s", content)
	}
}

func TestProtectedPathCopiesFollowHandEdits(t *testing.T) {
	c := newScene(t)
	s := wpSite("wp")
	s.Spec.Raw = "location ~ \\.txt$ {\n    return 200 \"a\nb\";\n}"
	id := c.create(s)
	clean := func(step string) {
		t.Helper()
		f := c.file(id)
		cfg := c.config(id)
		if len(cfg.Drift) != 0 || len(cfg.Extra) != 0 || f.Conf != nginxconf.StripMarkers(f.Base) {
			t.Fatalf("%s: drift %v extra %v\n--- conf\n%s\n--- base\n%s", step, cfg.Drift, cfg.Extra, f.Conf, nginxconf.StripMarkers(f.Base))
		}
		if strings.Count(cfg.Content, "\nb\";\n") != 2 {
			t.Fatalf("%s: quoted text changed in a copy:\n%s", step, cfg.Content)
		}
	}
	clean("created")
	c.mustUpdate(id, func(s *Site) { s.Spec.Compression = true })
	clean("updated")

	c.hand(id, "\n    location / {\n", "\n    location ~ \\.csv$ {\n        return 404;\n    }\n    location / {\n")
	if got := strings.Count(c.config(id).Content, "location ~ \\.csv$ {"); got != 2 {
		t.Fatalf("hand-added regex block has %d of 2 blocks:\n%s", got, c.config(id).Content)
	}
	c.hand(id, "        location ~ \\.csv$ {\n            return 404;\n        }\n", "")
	c.mustUpdate(id, func(s *Site) { s.Spec.Compression = false })
	if got := strings.Count(c.config(id).Content, "location ~ \\.csv$ {"); got != 1 {
		t.Fatalf("a copy deleted by hand came back (%d blocks):\n%s", got, c.config(id).Content)
	}
}

func TestShellRoutesSkipCustomSites(t *testing.T) {
	s := wpSite("wp")
	if got := shellRoutes(s); !slices.Equal(got, []string{"/wp-admin/"}) {
		t.Fatalf("routes %v", got)
	}
	s.Spec.Custom = "server {}"
	if got := shellRoutes(s); got != nil {
		t.Fatalf("custom site routes %v", got)
	}
}

func TestSyncProtectedRespectsDeletedCopies(t *testing.T) {
	base := "server {\n    set $ingrest_site a;\n    # field: spec.locations[0].path\n    location ^~ /a/ {\n        location /a/ {\n        }\n    }\n}\n"
	nested := regexp.MustCompile(`(?s)\n        location ~ \\\.csv\$ \{.*?\n        \}`)
	top := regexp.MustCompile(`(?s)\n    location ~ \\\.csv\$ \{.*?\n    \}`)
	source := func(body string) func(string) string {
		return func(c string) string {
			block := "\n    location ~ \\.csv$ {\n        " + body + "\n    }"
			if top.MatchString(c) {
				return top.ReplaceAllLiteralString(c, block)
			}
			return strings.TrimSuffix(c, "}\n") + block[1:] + "\n}\n"
		}
	}
	dropCopy := func(c string) string { return nested.ReplaceAllString(c, "") }
	both := func(fs ...func(string) string) func(string) string {
		return func(c string) string {
			for _, f := range fs {
				c = f(c)
			}
			return c
		}
	}
	prev := ""
	cur := base
	for _, st := range []struct {
		name string
		edit func(string) string
		want int
	}{
		{"source added", source("return 404;"), 2},
		{"copy deleted", dropCopy, 1},
		{"next render", func(c string) string { return c }, 1},
		{"source changed after the deletion", source("return 410;"), 2},
		{"copy deleted while the source changes", both(dropCopy, source("deny all;")), 1},
		{"site access changed", func(c string) string {
			return strings.Replace(c, "set $ingrest_site a;\n", "set $ingrest_site a;\n    allow 10.0.0.0/8;\n", 1)
		}, 1},
		{"source reindented", func(c string) string {
			return strings.Replace(c, "\n        deny all;\n    }", "\n            deny all;\n    }", 1)
		}, 1},
		{"source changed later", source("return 403;"), 2},
	} {
		got := syncProtected(st.edit(cur), prev, base)
		if n := strings.Count(got, "location ~ \\.csv$"); n != st.want {
			t.Fatalf("%s: %d blocks, want %d:\n%s", st.name, n, st.want, got)
		}
		prev, cur = got, got
	}
}

func TestRegexCopiesFollowTheRouteOrder(t *testing.T) {
	c := newScene(t)
	id := c.create(Site{Name: "shop", Type: TypeStatic, Enabled: true, Spec: Spec{
		Domains:   []string{"shop.example.com"},
		Static:    &Static{},
		AuthUsers: []AuthUser{{Name: "admin", Password: "$2a$10$abcdefghijklmnopqrstuvABCDEFGHIJKLMNOPQRSTUVWXYZ01234"}},
		Raw:       "location ~ ^/raw {\n    return 204;\n}",
		Locations: []Location{
			{Path: "/admin", Action: "inherit", Access: &Access{Auth: true}},
			{Path: `^/a`, Match: "regex", Action: "inherit"},
			{Path: `^/b`, Match: "regex", Action: "inherit"},
		},
	}})
	flip := func(s *Site) {
		l := s.Spec.Locations
		l[len(l)-1], l[len(l)-2] = l[len(l)-2], l[len(l)-1]
	}
	cur := c.file(id)
	c.mustUpdate(id, flip)
	flipped := c.file(id).Base
	swap := func(text string, shell, top bool) string {
		f := parsed(t, text)
		for _, in := range []struct {
			on bool
			of func() []*node
		}{
			{shell, func() []*node {
				locs := fileLocations(f)
				return locs[slices.IndexFunc(locs, func(n *node) bool { return locKey(n) == "^~ /admin" })].Block
			}},
			{top, func() []*node { return fileLocations(f) }},
		} {
			if !in.on {
				continue
			}
			var list []*node
			for _, n := range in.of() {
				if regexLocation(n) {
					list = append(list, n)
				}
			}
			if len(list) < 2 {
				t.Fatalf("no copies:\n%s", text)
			}
			slices.Reverse(list)
			next, err := f.Arrange(list)
			if err != nil {
				t.Fatal(err)
			}
			f = next
		}
		return f.String()
	}
	for name, old := range map[string]SiteFile{
		"copies left behind":        {Conf: swap(cur.Conf, true, false), Base: cur.Base},
		"file left behind":          {Conf: cur.Conf, Base: flipped},
		"file and copies different": {Conf: swap(cur.Conf, false, true), Base: cur.Base},
	} {
		if err := c.svc.st.Q.UpsertSiteFile(c.ctx, db.UpsertSiteFileParams{SiteID: id, Conf: old.Conf, Base: old.Base, Gen: "0.2.10"}); err != nil {
			t.Fatal(err)
		}
		for _, step := range []string{"start", "second start"} {
			c.restart()
			if cfg := c.config(id); len(cfg.Drift) > 0 {
				t.Fatalf("%s, %s: drift %v\n%s", name, step, cfg.Drift, cfg.Content)
			}
		}
		for range 2 {
			c.mustUpdate(id, flip)
			if cfg := c.config(id); len(cfg.Drift) > 0 {
				t.Fatalf("%s, reordered: drift %v\n%s", name, cfg.Drift, cfg.Content)
			}
		}
	}
}
