package sites

import (
	"strings"
	"testing"
)

const (
	frontTry   = "try_files $uri $uri/ " + phpFrontTry + ";"
	frontIndex = "index index.php index.html;"
)

func checkFront(t *testing.T, step, conf string, on bool) {
	t.Helper()
	checkPHPGuard(t, step, conf)
	handlers := strings.Count(conf, "try_files $uri $uri/ ")
	tries, indexes := strings.Count(conf, frontTry), strings.Count(conf, frontIndex)
	want := 0
	if on {
		want = handlers
	}
	if tries != want || indexes != want || on && handlers == 0 {
		t.Fatalf("%s: front controller %v: %d of %d handlers fall back to index.php, %d index lines:\n%s", step, on, tries, handlers, indexes, conf)
	}
	lines := strings.Split(conf, "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) == frontTry && (i < 4 || strings.TrimSpace(lines[i-4]) != frontIndex) {
			t.Fatalf("%s: index line is not in front of the guard:\n%s", step, conf)
		}
	}
}

func TestFrontControllerEditSequence(t *testing.T) {
	c := newScene(t)
	id := c.create(Site{Name: "shop", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"shop.example.com"}, Static: &Static{}}})
	c.hand(id, "    server_name shop.example.com;\n", "    server_name shop.example.com;\n"+handEdit)
	php := Upstream{Name: "php", Servers: []Server{{Address: "127.0.0.1:9000"}}}
	app := Upstream{Name: "app", Servers: []Server{{Address: "127.0.0.1:8080"}}}
	route := Location{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php"}
	front := func(s *Site) bool {
		return s.Type == TypeStatic && !s.Spec.Maintenance && s.Spec.Static.FrontController
	}
	steps := []struct {
		name    string
		edit    func(*Site)
		refused string
	}{
		{"front without a php route", func(s *Site) { s.Spec.Static.FrontController = true }, "spec.static.front_controller"},
		{"front on a prefix php route", func(s *Site) {
			s.Spec.Upstreams = []Upstream{php}
			s.Spec.Locations = []Location{{Path: "/legacy/", Action: "fastcgi", Upstream: "php"}}
			s.Spec.Static.FrontController = true
		}, "spec.static.front_controller"},
		{"front on an exact php route", func(s *Site) {
			s.Spec.Upstreams = []Upstream{php}
			s.Spec.Locations = []Location{{Path: "/api.php", Match: "exact", Action: "fastcgi", Upstream: "php"}}
			s.Spec.Static.FrontController = true
		}, "spec.static.front_controller"},
		{"front on a raw prefix php block", func(s *Site) {
			s.Spec.Raw = "location /legacy/ {\n    fastcgi_pass 127.0.0.1:9000;\n}"
			s.Spec.Static.FrontController = true
		}, "spec.static.front_controller"},
		{"front on a commented php line", func(s *Site) {
			s.Spec.Raw = "# fastcgi_pass 127.0.0.1:9000;"
			s.Spec.Static.FrontController = true
		}, "spec.static.front_controller"},
		{"php route", func(s *Site) { s.Spec.Upstreams, s.Spec.Locations = []Upstream{php}, []Location{route} }, ""},
		{"front", func(s *Site) { s.Spec.Static.FrontController = true }, ""},
		{"protected path", func(s *Site) {
			s.Spec.Locations = append(s.Spec.Locations, Location{Path: "/admin/", Action: "inherit", Access: &Access{Rules: []AccessRule{{Action: "allow", Source: "192.0.2.0/24"}, {Action: "deny", Source: "all"}}}})
		}, ""},
		{"spa and front", func(s *Site) { s.Spec.Static.SPA = true }, "spec.static.front_controller"},
		{"spa instead", func(s *Site) { s.Spec.Static.SPA, s.Spec.Static.FrontController = true, false }, ""},
		{"front again", func(s *Site) { s.Spec.Static.SPA, s.Spec.Static.FrontController = false, true }, ""},
		{"listing", func(s *Site) { s.Spec.Static.Listing = true }, ""},
		{"drop the php route", func(s *Site) { s.Spec.Locations = s.Spec.Locations[1:] }, "spec.static.front_controller"},
		{"not found", func(s *Site) { s.Spec.Static.FrontController = false }, ""},
		{"routes gone", func(s *Site) { s.Spec.Locations, s.Spec.Upstreams = nil, nil }, ""},
		{"php in own directives", func(s *Site) {
			s.Spec.Raw = "location ~ \\.php$ {\n    fastcgi_pass 127.0.0.1:9000;\n}"
			s.Spec.Static.FrontController = true
		}, ""},
		{"maintenance", func(s *Site) { s.Spec.Maintenance = true }, ""},
		{"maintenance over", func(s *Site) { s.Spec.Maintenance = false }, ""},
		{"proxy", func(s *Site) {
			s.Type, s.Spec.Static, s.Spec.Raw = TypeProxy, nil, ""
			s.Spec.Upstreams, s.Spec.Proxy = []Upstream{app}, &Proxy{Upstream: "app"}
		}, ""},
		{"static php site", func(s *Site) {
			s.Type, s.Spec.Proxy = TypeStatic, nil
			s.Spec.Upstreams, s.Spec.Locations = []Upstream{php}, []Location{route}
			s.Spec.Static = &Static{FrontController: true}
		}, ""},
	}
	checkFront(t, "created", c.disk("shop"), false)
	for _, st := range steps {
		before := c.disk("shop")
		err := c.update(id, sudoOpts, st.edit)
		switch {
		case st.refused != "" && fieldOf(err) != st.refused:
			t.Fatalf("%s: want a refusal on %s, got %v", st.name, st.refused, err)
		case st.refused != "" && c.disk("shop") != before:
			t.Fatalf("%s: a refused change reached the web server", st.name)
		case st.refused == "" && err != nil:
			t.Fatalf("%s: %v", st.name, err)
		}
		c.checkHand(id, "shop")
		if cfg := c.config(id); len(cfg.Drift) != 0 || !onlyHandExtra(cfg) || cfg.GeneratorUpdate {
			t.Fatalf("%s: drift %v extra %v update %v", st.name, cfg.Drift, cfg.Extra, cfg.GeneratorUpdate)
		}
		site, err := c.svc.Get(c.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		checkFront(t, st.name, c.disk("shop"), front(site))
	}
}

func TestFrontControllerRead(t *testing.T) {
	c := newScene(t)
	toFront := func(f string) string {
		f = strings.Replace(f, "        "+phpSourceGuard, "        "+frontIndex+"\n        "+phpSourceGuard, 1)
		return strings.Replace(f, "try_files $uri $uri/ =404;", frontTry, 1)
	}
	php := Spec{
		Domains:   []string{"app.example.com"},
		Static:    &Static{},
		Upstreams: []Upstream{{Name: "php", Servers: []Server{{Address: "127.0.0.1:9000"}}}},
		Locations: []Location{{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php"}},
	}
	id := c.create(Site{Name: "app", Type: TypeStatic, Enabled: true, Spec: php})
	cfg := c.fileEdit(id, toFront)
	if sp := c.spec(id); !sp.Static.FrontController || sp.Static.SPA || len(cfg.Drift) != 0 || len(cfg.Extra) != 0 {
		t.Fatalf("hand-written front controller not read: %+v drift %v extra %v", sp.Static, cfg.Drift, cfg.Extra)
	}
	checkFront(t, "read", c.disk("app"), true)
	cfg = c.fileEdit(id, func(f string) string {
		f = strings.Replace(f, frontIndex+"\n", "", 1)
		return strings.Replace(f, frontTry, "try_files $uri $uri/ =404;", 1)
	})
	if sp := c.spec(id); sp.Static.FrontController || len(cfg.Drift) != 0 {
		t.Fatalf("hand-removed front controller still on: %+v drift %v", sp.Static, cfg.Drift)
	}

	bare := c.create(Site{Name: "bare", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"bare.example.com"}, Static: &Static{}}})
	c.fileEdit(bare, toFront)
	if sp := c.spec(bare); sp.Static.FrontController {
		t.Fatal("front controller read on a site without a PHP-FPM route")
	}
	if d := c.disk("bare"); !strings.Contains(d, frontTry) {
		t.Fatalf("hand edit lost:\n%s", d)
	}
}

func TestServesFront(t *testing.T) {
	for _, c := range []struct {
		loc  Location
		want bool
	}{
		{Location{Path: `\.php$`, Match: "regex", Action: "fastcgi"}, true},
		{Location{Path: `^/index\.php`, Match: "regex", Action: "fastcgi"}, true},
		{Location{Path: `(?<=x)\.php$`, Match: "regex", Action: "fastcgi"}, true},
		{Location{Path: `\.phtml$`, Match: "regex", Action: "fastcgi"}, false},
		{Location{Path: `\.php$`, Match: "regex", Action: "proxy"}, false},
		{Location{Path: "/index.php", Match: "exact", Action: "fastcgi"}, true},
		{Location{Path: "/api.php", Match: "exact", Action: "fastcgi"}, false},
		{Location{Path: "/index", Match: "prefix", Action: "fastcgi"}, true},
		{Location{Path: "/legacy/", Action: "fastcgi"}, false},
	} {
		if got := servesFront(c.loc); got != c.want {
			t.Errorf("%s %q: got %v, want %v", c.loc.Match, c.loc.Path, got, c.want)
		}
	}
	for text, want := range map[string]bool{
		"location ~ \\.php$ {\n  fastcgi_pass php:9000;\n}":                               true,
		"location ~* \\.PHP$ {\n  fastcgi_pass php:9000;\n}":                              true,
		"location =/index.php {\n  fastcgi_pass php:9000;\n}":                             true,
		"location ~ \\.php$ {\n  if ($x) {\n    fastcgi_pass php:9000;\n  }\n}":           true,
		"location / {\n  location ~ \\.php$ {\n    fastcgi_pass php:9000;\n  }\n}":        true,
		"location ~ \\.php$ { fastcgi_param X \"a#b\"; fastcgi_pass php:9000; }":          true,
		"server {\n  location ~ \\.php$ {\n    fastcgi_pass php:9000;\n  }\n}":            true,
		"location /legacy/ {\n  fastcgi_pass php:9000;\n}":                                false,
		"location /legacy/ {\n  location ~ \\.php$ {\n    fastcgi_pass php:9000;\n  }\n}": false,
		"location @php {\n  fastcgi_pass php:9000;\n}":                                    false,
		"location ~ \\.php$ {\n  # fastcgi_pass php:9000;\n}":                             false,
		"# fastcgi_pass php:9000;":                                                        false,
		"":                                                                                false,
	} {
		if got := rawServesFront(text); got != want {
			t.Errorf("%q: got %v, want %v", text, got, want)
		}
	}
}
