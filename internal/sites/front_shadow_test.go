package sites

import (
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
)

func TestPickLocation(t *testing.T) {
	for _, c := range []struct {
		name, conf, want string
		known            bool
	}{
		{"exact before regex", `location ~ php { return 404; } location = /index.php { fastcgi_pass x; }`, "= /index.php", true},
		{"exact in one word", `location ~ php { return 404; } location =/index.php { fastcgi_pass x; }`, "=/index.php", true},
		{"regex before prefix", `location / {} location ~ \.php$ { fastcgi_pass x; }`, `~ \.php$`, true},
		{"first regex wins", `location ~ \.php$ { return 404; } location ~ index { fastcgi_pass x; }`, `~ \.php$`, true},
		{"case-insensitive regex", `location / {} location ~* \.PHP$ { fastcgi_pass x; }`, `~* \.PHP$`, true},
		{"case-sensitive regex", `location / {} location ~ \.PHP$ { fastcgi_pass x; }`, "/", true},
		{"caret stops regex", `location ^~ /index { return 403; } location ~ \.php$ { fastcgi_pass x; }`, "^~ /index", true},
		{"longest prefix", `location ^~ /i { return 403; } location /index { } location ~ \.php$ { fastcgi_pass x; }`, `~ \.php$`, true},
		{"nested regex first", `location / { location ~ \.php$ { fastcgi_pass x; } } location ~ index { return 404; }`, `~ \.php$`, true},
		{"outer regex after a nested prefix", `location / { location /index { } } location ~ \.php$ { fastcgi_pass x; }`, `~ \.php$`, true},
		{"caret shell keeps its copies", `location ^~ / { location ~ \.php$ { fastcgi_pass x; } location / { } } location ~ \.php$ { return 404; }`, `~ \.php$`, true},
		{"caret shell without a copy", `location ^~ / { location / { } } location ~ \.php$ { fastcgi_pass x; }`, "/", true},
		{"nested in a regex", `location ~ \.php$ { location ~ index { return 404; } fastcgi_pass x; }`, "~ index", true},
		{"named ignored", `location @php { fastcgi_pass x; } location / {}`, "/", true},
		{"regex Go cannot read", `location ~ ^/(?!static/) { return 404; } location ~ \.php$ { fastcgi_pass x; }`, "", false},
		{"nothing", `location /static/ {}`, "", true},
	} {
		f, err := nginxconf.ParseString(c.conf)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		n, _, known := pickLocation(f.Nodes, frontScript)
		got := ""
		if n != nil {
			got = strings.Join(n.Values(), " ")
		}
		if got != c.want || known != c.known {
			t.Errorf("%s: got %q known %v, want %q known %v", c.name, got, known, c.want, c.known)
		}
	}
}

func TestFrontShadow(t *testing.T) {
	for _, c := range []struct {
		name, server string
		answer       string
		reaches      bool
		known        bool
	}{
		{"php route", `location / {} location ~ \.php$ { fastcgi_pass x; }`, `~ \.php$`, true, true},
		{"blocking block", `location = /index.php { return 404; } location ~ \.php$ { fastcgi_pass x; }`, "= /index.php", false, true},
		{"nothing answers", `location /static/ {}`, "", false, true},
		{"regex Go cannot read", `location ~ ^/(?!a) {} location ~ \.php$ { fastcgi_pass x; }`, "", false, false},
		{"not a site file", `location / {}`, "", false, false},
	} {
		conf := "server {\n    set $ingrest_site shop;\n    " + c.server + "\n}\n"
		if c.name == "not a site file" {
			conf = "server {"
		}
		n, reaches, known := frontShadow(conf)
		got := ""
		if n != nil {
			got = strings.Join(n.Values(), " ")
		}
		if got != c.answer || reaches != c.reaches || known != c.known {
			t.Errorf("%s: got %q reaches %v known %v", c.name, got, reaches, known)
		}
	}
}

func TestFrontBlocked(t *testing.T) {
	front := Site{Type: TypeStatic, Spec: Spec{Static: &Static{FrontController: true}}}
	server := func(body string) string { return "server {\n    set $ingrest_site shop;\n    " + body + "\n}\n" }
	for _, c := range []struct {
		name string
		site func(Site) Site
		conf string
		want *SiteFrontBlock
	}{
		{"reaches php", nil, server(`location / {} location ~ \.php$ { fastcgi_pass x; }`), nil},
		{"blocked", nil, server("location = /index.php { return 404; }\n    location ~ \\.php$ { fastcgi_pass x; }"), &SiteFrontBlock{Location: "= /index.php", Line: 3}},
		{"nothing answers", nil, server("location /static/ {}"), &SiteFrontBlock{}},
		{"regex Go cannot read", nil, server(`location ~ ^/(?!a) {} location ~ \.php$ { fastcgi_pass x; }`), nil},
		{"front off", func(s Site) Site { s.Spec.Static = &Static{}; return s }, server("location /static/ {}"), nil},
		{"maintenance", func(s Site) Site { s.Spec.Maintenance = true; return s }, server("location /static/ {}"), nil},
		{"custom", func(s Site) Site { s.Spec.Custom = "server {}"; return s }, server("location /static/ {}"), nil},
	} {
		site := front
		if c.site != nil {
			site = c.site(site)
		}
		got := frontBlocked(site, c.conf)
		if (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestFrontControllerWarnEdits(t *testing.T) {
	c := newScene(t)
	php := Upstream{Name: "php", Servers: []Server{{Address: "127.0.0.1:9000"}}}
	app := Upstream{Name: "app", Servers: []Server{{Address: "127.0.0.1:8080"}}}
	route := Location{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php"}
	early := Location{Path: `^/index\.php`, Match: "regex", Action: "proxy", Upstream: "app"}
	id := c.create(Site{Name: "shop", Type: TypeStatic, Enabled: true, Spec: Spec{
		Domains:   []string{"shop.example.com"},
		Static:    &Static{},
		Upstreams: []Upstream{php, app},
		Locations: []Location{route},
	}})
	c.hand(id, "    server_name shop.example.com;\n", "    server_name shop.example.com;\n"+handEdit)
	const late = "location ~* \\.(php|phtml)$ {\n    return 404;\n}"
	spec := func(edit func(*Site)) func() error {
		return func() error { return c.update(id, sudoOpts, edit) }
	}
	steps := []struct {
		name    string
		do      func() error
		refused bool
		blocked string
	}{
		{"front", spec(func(s *Site) { s.Spec.Static.FrontController = true }), false, ""},
		{"raw exact block", spec(func(s *Site) { s.Spec.Raw = "location = /index.php {\n    return 404;\n}" }), false, "= /index.php"},
		{"raw caret prefix", spec(func(s *Site) { s.Spec.Raw = "location ^~ /index {\n    return 403;\n}" }), false, "^~ /index"},
		{"raw php regex after the route", spec(func(s *Site) { s.Spec.Raw = late }), false, ""},
		{"route before the php route", spec(func(s *Site) { s.Spec.Locations = []Location{early, route} }), false, `~ ^/index\.php`},
		{"route removed", spec(func(s *Site) { s.Spec.Locations = []Location{route} }), false, ""},
		{"password on the whole site", spec(func(s *Site) {
			s.Spec.Locations = append(s.Spec.Locations, Location{Path: "/", Action: "inherit", Access: &Access{Rules: []AccessRule{{Action: "allow", Source: "192.0.2.0/24"}, {Action: "deny", Source: "all"}}}})
		}), false, ""},
		{"whole site open again", spec(func(s *Site) { s.Spec.Locations = s.Spec.Locations[:1] }), false, ""},
		{"regex Go cannot read", spec(func(s *Site) {
			s.Spec.Locations = []Location{{Path: `^/(?!static/)`, Match: "regex", Action: "proxy", Upstream: "app"}, route}
		}), false, ""},
		{"routes back", spec(func(s *Site) { s.Spec.Locations = []Location{route} }), false, ""},
		{"front off", spec(func(s *Site) { s.Spec.Static.FrontController = false }), false, ""},
		{"exact block with front off", spec(func(s *Site) { s.Spec.Raw = "location = /index.php {\n    return 404;\n}" }), false, ""},
		{"front on over the exact block", spec(func(s *Site) { s.Spec.Static.FrontController = true }), false, "= /index.php"},
		{"maintenance", spec(func(s *Site) { s.Spec.Maintenance = true }), false, ""},
		{"maintenance over", spec(func(s *Site) { s.Spec.Maintenance = false }), false, "= /index.php"},
		{"exact block passes to php", spec(func(s *Site) { s.Spec.Raw = "location = /index.php {\n    fastcgi_pass 127.0.0.1:9000;\n}" }), false, ""},
		{"custom server", spec(func(s *Site) { s.Spec.Custom = "server {\n    listen 80;\n}" }), true, ""},
		{"raw php regex again", spec(func(s *Site) { s.Spec.Raw = late }), false, ""},
		{"php route answers 404 by hand", func() error {
			_, err := c.svc.SetRouteText(c.ctx, id, route, "location ~ \"\\\\.php$\" {\n    return 404;\n}", sudoOpts)
			return err
		}, false, `~ \.php$`},
		{"raw block moved up by hand", func() error {
			f := c.config(id).Content
			block := "    location ~* \\.(php|phtml)$ {\n        return 404;\n    }\n"
			head := "    location ~ \"\\\\.php$\" {\n"
			if !strings.Contains(f, block) || !strings.Contains(f, head) {
				t.Fatalf("blocks not in\n%s", f)
			}
			f = strings.Replace(strings.Replace(f, block, "", 1), head, block+head, 1)
			_, err := c.svc.SetConf(c.ctx, id, f, sudoOpts)
			return err
		}, false, `~* \.(php|phtml)$`},
	}
	for _, st := range steps {
		before := c.disk("shop")
		err := st.do()
		switch {
		case st.refused && fieldOf(err) != "spec.static.front_controller":
			t.Fatalf("%s: want a refusal, got %v", st.name, err)
		case st.refused && c.disk("shop") != before:
			t.Fatalf("%s: a refused change reached the web server", st.name)
		case !st.refused && err != nil:
			t.Fatalf("%s: %v", st.name, err)
		}
		if !strings.HasSuffix(st.name, "by hand") {
			c.checkHand(id, "shop")
		}
		cfg := c.config(id)
		got := ""
		if cfg.FrontBlocked != nil {
			got = cfg.FrontBlocked.Location
			if line := strings.Split(cfg.Content, "\n")[cfg.FrontBlocked.Line-1]; !strings.Contains(line, "location") {
				t.Fatalf("%s: line %d is %q", st.name, cfg.FrontBlocked.Line, line)
			}
		}
		if got != st.blocked {
			t.Fatalf("%s: blocked by %q, want %q:\n%s", st.name, got, st.blocked, cfg.Content)
		}
	}
}
