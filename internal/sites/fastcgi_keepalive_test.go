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
