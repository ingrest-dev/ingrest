package sites

import (
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
)

func TestRenderFastCGIKeepConnOnlyWhenSet(t *testing.T) {
	r := Renderer{Paths: testPaths("/x")}
	site := proxySite("app", "example.com")
	site.Spec.Upstreams = append(site.Spec.Upstreams, Upstream{Name: "php", Servers: []Server{{Address: "127.0.0.1:9000"}}})
	site.Spec.Locations = []Location{{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php", ScriptRoot: "/srv/app/public"}}
	steps := []struct {
		name string
		edit func(u *Upstream)
		want bool
	}{
		{"default", func(*Upstream) {}, false},
		{"reuse off", func(u *Upstream) { u.NoKeepalive = true }, false},
		{"reuse on", func(u *Upstream) { u.NoKeepalive = false }, false},
		{"set 4", func(u *Upstream) { u.Keepalive = 4 }, true},
		{"cleared", func(u *Upstream) { u.Keepalive = 0 }, false},
		{"set 2", func(u *Upstream) { u.Keepalive = 2 }, true},
		{"reuse off again", func(u *Upstream) { u.NoKeepalive, u.Keepalive = true, 0 }, false},
	}
	for _, st := range steps {
		st.edit(&site.Spec.Upstreams[1])
		conf := string(r.Bundle([]Site{site}).Files["http.d/app.conf"])
		if got := strings.Contains(conf, "fastcgi_keep_conn on;"); got != st.want {
			t.Fatalf("%s: fastcgi_keep_conn %v, want %v\n%s", st.name, got, st.want, conf)
		}
		if strings.Count(conf, "fastcgi_pass app_php;") != 1 {
			t.Fatalf("%s: fastcgi_pass missing\n%s", st.name, conf)
		}
		if err := (validator{}).site(&site); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
	}
}

func TestFastCGIKeepConnGeneratorUpdate(t *testing.T) {
	c := newScene(t)
	php := proxySite("app", "example.com")
	php.Spec.Upstreams = append(php.Spec.Upstreams,
		Upstream{Name: "php", Servers: []Server{{Address: "127.0.0.1:9000"}}},
		Upstream{Name: "pool", Keepalive: 2, Servers: []Server{{Address: "127.0.0.1:9001"}}})
	php.Spec.Locations = []Location{
		{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php"},
		{Path: `^/pool/.+\.php$`, Match: "regex", Action: "fastcgi", Upstream: "pool"},
	}
	id := c.create(php)
	const (
		hand    = "    # mine\n    gzip_vary on;\n"
		own     = "    location = /api.php {\n        fastcgi_keep_conn on;\n        fastcgi_pass app_php;\n    }\n"
		genPHP  = "fastcgi_pass app_php;\n        fastcgi_keep_conn on;"
		genPool = "fastcgi_pass app_pool;\n        fastcgi_keep_conn on;"
		split   = "fastcgi_pass app_php;\n        fastcgi_split_path_info"
	)
	cfg := c.config(id)
	if _, err := c.svc.SetConf(c.ctx, id, strings.Replace(cfg.Content, "    server_name example.com;\n", "    server_name example.com;\n"+hand+own, 1), sudoOpts); err != nil {
		t.Fatal(err)
	}

	check := func(step string, php, pool, pending bool, stalls int) {
		t.Helper()
		files, err := c.svc.loadFiles(c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		f := files[id]
		if got := strings.Contains(f.Conf, genPHP); got != php {
			t.Fatalf("%s: php keep_conn %v, want %v\n%s", step, got, php, f.Conf)
		}
		if got := strings.Contains(f.Conf, genPool); got != pool {
			t.Fatalf("%s: pool keep_conn %v, want %v\n%s", step, got, pool, f.Conf)
		}
		cfg := c.config(id)
		if !strings.Contains(cfg.Content, hand) || !strings.Contains(cfg.Content, own) {
			t.Fatalf("%s: hand edit or own location lost:\n%s", step, cfg.Content)
		}
		extra := slices.DeleteFunc(slices.Clone(cfg.Extra), func(e nginxconf.Item) bool { return pending && e.Text == "fastcgi_keep_conn on" })
		if cfg.GeneratorUpdate != pending || len(cfg.Drift) != 0 || len(extra) != 0 {
			t.Fatalf("%s: generator update %v drift %v extra %v", step, cfg.GeneratorUpdate, cfg.Drift, cfg.Extra)
		}
		if len(cfg.KeepConn) != stalls {
			t.Fatalf("%s: %d stalling keep_conn lines %v, want %d\n%s", step, len(cfg.KeepConn), cfg.KeepConn, stalls, cfg.Content)
		}
		lines := strings.Split(cfg.Content, "\n")
		for _, k := range cfg.KeepConn {
			if k.Upstream != "php" || strings.TrimSpace(lines[k.Line-1]) != "fastcgi_keep_conn on;" {
				t.Fatalf("%s: %+v points at %q", step, k, lines[k.Line-1])
			}
		}
	}
	check("created", false, true, false, 1)

	legacy := func(col string) string {
		return "replace(" + col + ", '" + strings.ReplaceAll(split, "\n", "'||char(10)||'") + "', '" +
			strings.ReplaceAll("fastcgi_pass app_php;\n        fastcgi_keep_conn on;\n        fastcgi_split_path_info", "\n", "'||char(10)||'") + "')"
	}
	if _, err := c.svc.st.DB.ExecContext(c.ctx, "UPDATE site_files SET conf = "+legacy("conf")+", base = "+legacy("base")+", gen = 'older'"); err != nil {
		t.Fatal(err)
	}
	if err := c.svc.Rebase(c.ctx); err != nil {
		t.Fatal(err)
	}
	check("upgraded", true, true, true, 2)
	if err := c.svc.Rebase(c.ctx); err != nil {
		t.Fatal(err)
	}
	check("restarted", true, true, true, 2)
	if _, err := c.svc.ApplyGenerator(c.ctx, id, plainOpts); err != nil {
		t.Fatal(err)
	}
	check("generator applied", false, true, false, 1)
	if err := c.svc.Rebase(c.ctx); err != nil {
		t.Fatal(err)
	}
	check("applied and restarted", false, true, false, 1)
	c.mustUpdate(id, func(s *Site) { s.Spec.Upstreams[1].Keepalive = 4 })
	check("keepalive set", true, true, false, 0)
	c.mustUpdate(id, func(s *Site) { s.Spec.Upstreams[1].Keepalive = 0 })
	check("keepalive cleared", false, true, false, 1)
	c.mustUpdate(id, func(s *Site) { s.Spec.Upstreams[2].Keepalive, s.Spec.Upstreams[2].NoKeepalive = 0, true })
	check("pool reuse off", false, false, false, 1)
}

func TestOwnServerKeepsItsLines(t *testing.T) {
	const twin = "server {\n    listen 8081;\n    location ~ \"\\.php$\" {\n        fastcgi_pass app_php;\n        fastcgi_keep_conn on;\n        client_max_body_size 5m;\n    }\n}\n"
	const legacyPHP = "fastcgi_pass app_php;\n        fastcgi_keep_conn on;\n        fastcgi_split_path_info"
	for _, before := range []bool{true, false} {
		t.Run(map[bool]string{true: "before", false: "after"}[before], func(t *testing.T) {
			c := newScene(t)
			php := proxySite("app", "example.com")
			php.Spec.Upstreams = append(php.Spec.Upstreams, Upstream{Name: "php", Servers: []Server{{Address: "127.0.0.1:9000"}}})
			php.Spec.Locations = []Location{{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php"}}
			id := c.create(php)
			files, err := c.svc.loadFiles(c.ctx)
			if err != nil {
				t.Fatal(err)
			}
			cur := files[id]
			legacy := func(s string) string {
				return strings.Replace(s, "fastcgi_pass app_php;\n        fastcgi_split_path_info", legacyPHP, 1)
			}
			conf := legacy(cur.Conf) + twin
			if before {
				conf = twin + legacy(cur.Conf)
			}
			if _, err := c.svc.st.DB.ExecContext(c.ctx, "UPDATE site_files SET conf = ?, base = ?, gen = 'older'", conf, legacy(cur.Base)); err != nil {
				t.Fatal(err)
			}
			check := func(step string, generated, pending bool, body string) {
				t.Helper()
				files, err := c.svc.loadFiles(c.ctx)
				if err != nil {
					t.Fatal(err)
				}
				got := files[id].Conf
				if strings.Count(got, twin) != 1 {
					t.Fatalf("%s: own server changed\n%s", step, got)
				}
				gen := strings.Replace(got, twin, "", 1)
				if strings.Contains(gen, legacyPHP) != generated {
					t.Fatalf("%s: generated keep_conn %v, want %v\n%s", step, !generated, generated, got)
				}
				if body != "" && !strings.Contains(gen, "client_max_body_size "+body+";") {
					t.Fatalf("%s: generated server has no client_max_body_size %s\n%s", step, body, got)
				}
				cfg := c.config(id)
				if cfg.GeneratorUpdate != pending || len(cfg.Drift) > 0 {
					t.Fatalf("%s: pending %v drift %v", step, cfg.GeneratorUpdate, cfg.Drift)
				}
				extra := slices.DeleteFunc(slices.Clone(cfg.Extra), func(e nginxconf.Item) bool { return pending && e.Text == "fastcgi_keep_conn on" })
				if len(extra) != 1 || !strings.HasPrefix(extra[0].Text, "server") {
					t.Fatalf("%s: extra %v, want the own server once", step, cfg.Extra)
				}
				if !pending && !nginxconf.Same(gen, files[id].Base) {
					t.Fatalf("%s: generated part does not follow the settings\n%s\n--- render\n%s", step, gen, nginxconf.StripMarkers(files[id].Base))
				}
			}
			if err := c.svc.Rebase(c.ctx); err != nil {
				t.Fatal(err)
			}
			check("upgraded", true, true, "")
			if _, err := c.svc.ApplyGenerator(c.ctx, id, plainOpts); err != nil {
				t.Fatal(err)
			}
			check("generator applied", false, false, "")
			steps := []struct {
				name string
				body string
				edit func(*Site)
			}{
				{"form edit", "20m", func(s *Site) { s.Spec.MaxBodySize = "20m" }},
				{"second form edit", "30m", func(s *Site) { s.Spec.MaxBodySize = "30m" }},
				{"domain changed", "30m", func(s *Site) { s.Spec.Domains = []string{"example.org"} }},
				{"https on", "30m", func(s *Site) { s.Spec.TLS = &TLS{Certificate: testCert} }},
				{"domain and body with https", "40m", func(s *Site) { s.Spec.MaxBodySize = "40m"; s.Spec.Domains = []string{"example.net"} }},
				{"https off", "40m", func(s *Site) { s.Spec.TLS = nil }},
			}
			for _, st := range steps {
				c.mustUpdate(id, st.edit)
				check(st.name, false, false, st.body)
			}
			if got := c.config(id).Content; !strings.Contains(got, "server_name example.net;") {
				t.Fatalf("domain not applied\n%s", got)
			}
		})
	}
}
