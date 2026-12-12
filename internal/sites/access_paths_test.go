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
	locs := fileLocations(f)
	var regex []*node
	for _, n := range locs {
		if regexLocation(n) {
			regex = append(regex, n)
		}
	}
	for _, l := range s.Spec.Locations {
		if l.Match != "" && l.Match != "prefix" {
			continue
		}
		n := locationNode(f, l)
		if n == nil {
			t.Fatalf("no block for %s:\n%s", l.Path, content)
		}
		guarded := slices.Equal(n.Values(), []string{"^~", l.Path})
		if guarded != (l.Access != nil) {
			t.Fatalf("route %s with access %v renders %v:\n%s", l.Path, l.Access != nil, n.Values(), content)
		}
		want := regex
		if !guarded {
			want = nil
		}
		nested := nginxconf.FindAll(n.Block, "location")
		same := func(a, b *node) bool { return nginxconf.Equal(a, b, f.Src, f.Src) }
		if !slices.EqualFunc(nested, want, same) {
			t.Fatalf("route %s nests %d blocks, want copies of the %d regex blocks:\n%s", l.Path, len(nested), len(want), content)
		}
	}
}

func TestProtectedPathRender(t *testing.T) {
	r := Renderer{Paths: testPaths("/x")}
	s := wpSite("wp")
	s.Spec.Locations = append(s.Spec.Locations,
		Location{Path: "/open/", Action: "inherit"},
		Location{Path: `\.(css|js)$`, Match: "regex", Action: "inherit", Access: &Access{Rules: []AccessRule{{Action: "allow", Source: "all"}}}},
	)
	s.Spec.Raw = "location ~* \\.phar$ {\n    deny all;\n}\nlocation /raw/ {\n    return 204;\n}"
	if err := (validator{}).site(&s); err != nil {
		t.Fatal(err)
	}
	conf := string(r.Bundle([]Site{s}).Files["http.d/wp.conf"])
	checkGuardedPaths(t, s, conf)
	for _, want := range []string{
		"    location ^~ /wp-admin/ {\n",
		"        location ~ \"\\\\.php$\" {\n            # field: spec.locations[1]\n            fastcgi_pass wp_php;",
		"        # field: spec.raw\n        location ~* \\.phar$ {\n            deny all;\n        }\n    }\n",
		"    location /open/ {\n",
	} {
		if !strings.Contains(conf, want) {
			t.Fatalf("missing %q in\n%s", want, conf)
		}
	}
	if strings.Count(conf, "deny all;") != 3 {
		t.Fatalf("raw deny must stay in its copy:\n%s", conf)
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
	if err := c.update(id, sudoOpts, func(s *Site) { s.Spec.Raw = "location ~* \\.phar$ {\n    return 404;\n}" }); err != nil {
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
	text := strings.Replace(rt.Text, "{\n", "{\n    add_header X-Admin 1;\n", 1)
	if _, err := c.svc.SetRouteText(c.ctx, id, Location{Path: "/wp-admin/"}, text, sudoOpts); err != nil {
		t.Fatal(err)
	}
	step("route text")
	c.wantLines(id, "add_header X-Admin 1;")
	c.mustUpdate(id, func(s *Site) { s.Spec.Locations = slices.Delete(s.Spec.Locations, 1, 2) })
	step("first regex dropped")
	c.mustUpdate(id, func(s *Site) { s.Spec.Locations[0].Access = nil })
	step("password off")
	c.wantLines(id, "add_header X-Admin 1;", strings.TrimSpace(handEdit))
	c.mustUpdate(id, func(s *Site) {
		s.Spec.Locations[0].Access = &Access{Rules: []AccessRule{{Action: "deny", Source: "all"}}}
	})
	step("deny again")
	c.wantLines(id, "location ^~ /wp-admin/ {", "add_header X-Admin 1;", strings.TrimSpace(handEdit))
}

func unguard(t *testing.T, text string) string {
	t.Helper()
	for {
		f, err := nginxconf.ParseString(text)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(fileLocations(f), func(n *node) bool { return n.Values()[0] == "^~" && n.Values()[1] != "/.well-known/acme-challenge/" })
		if i < 0 {
			return text
		}
		n := fileLocations(f)[i]
		if nested := nginxconf.FindAll(n.Block, "location"); len(nested) > 0 {
			if f, err = f.Delete(nested[len(nested)-1]); err != nil {
				t.Fatal(err)
			}
			text = f.String()
			continue
		}
		if f, err = f.Splice(n.Args[0].Start, n.Args[1].Start, ""); err != nil {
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
		if cfg.Content != fresh {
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
	base := "server {\n    set $ingrest_site a;\n    # field: spec.locations[0].path\n    location /admin/ {\n        # field: spec.locations[0].access\n        deny all;\n    }\n    location ~ \"\\.php$\" {\n        allow all;\n        fastcgi_pass a_php;\n    }\n}\n"
	conf := "server {\n    set $ingrest_site a;\n    location /admin/ { deny all; add_header X-Own 1; }\n    location ~ \"\\.php$\" {\n        allow all;\n        fastcgi_pass a_php;\n        # own\n    }\n}\n"
	paths := accessPaths(base)
	if !slices.Equal(paths, []string{"/admin/"}) {
		t.Fatalf("paths %v", paths)
	}
	got := guardAccessPaths(conf, paths)
	want := "server {\n    set $ingrest_site a;\n    location ^~ /admin/ { deny all; add_header X-Own 1; \n        location ~ \"\\.php$\" {\n            allow all;\n            fastcgi_pass a_php;\n            # own\n        }\n    }\n    location ~ \"\\.php$\" {\n        allow all;\n        fastcgi_pass a_php;\n        # own\n    }\n}\n"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if again := guardAccessPaths(got, accessPaths(guardAccessPaths(base, paths))); again != got {
		t.Fatalf("second run changed the file:\n%s", again)
	}
}
