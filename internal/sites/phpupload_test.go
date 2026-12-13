package sites

import (
	"regexp"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func dropUploadGuard(text string) string {
	lines := strings.Split(text, "\n")
	out := lines[:0]
	for i := 0; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == phpUploadGuard+" {" {
			i += 2
			continue
		}
		out = append(out, lines[i])
	}
	return strings.Join(out, "\n")
}

func unguardedFastCGI(site, conf string) (passes int, ok bool) {
	lines := strings.Split(conf, "\n")
	for i, l := range lines {
		if !strings.HasPrefix(strings.TrimSpace(l), "fastcgi_pass "+site+"_") {
			continue
		}
		passes++
		if i < 3 || strings.TrimSpace(lines[i-3]) != phpUploadGuard+" {" || strings.TrimSpace(lines[i-2]) != "return 404;" || strings.TrimSpace(lines[i-1]) != "}" {
			return passes, false
		}
	}
	return passes, true
}

func checkUploadGuard(t *testing.T, step, site, conf string, want int) {
	t.Helper()
	passes, ok := unguardedFastCGI(site, conf)
	if !ok {
		t.Fatalf("%s: a FastCGI route runs PHP from upload folders:\n%s", step, conf)
	}
	if n := strings.Count(conf, phpUploadGuard); n != passes || n != want {
		t.Fatalf("%s: %d guards for %d FastCGI routes, want %d:\n%s", step, n, passes, want, conf)
	}
}

func TestPHPUploadGuardPaths(t *testing.T) {
	pattern := regexp.MustCompile(`"([^"]+)"`).FindStringSubmatch(phpUploadGuard)[1]
	re := regexp.MustCompile("(?i)" + pattern)
	for _, p := range []string{
		"/wp-content/uploads/2026/12/shell.php", "/wp-content/uploads/x.PHP", "/wp-content/uploads/a.php5", "/uploads/a/b.phtml",
		"/uploads/x.phar", "/storage/x.php", "/storage/app/public/x.php/extra", "/sites/default/files/x.php", "/blog/wp-content/uploads/x.phps",
		"/upload/x.php", "/img/p/1/x.php", "/image/catalog/x.php", "/images/stories/x.php", "/tmp/x.php", "/temp/x.php", "/logs/x.php",
		"/vendor/acme/lib/x.php", "/media/x.php", "/pub/media/catalog/x.php", "/fileadmin/x.php", "/typo3temp/x.php",
		"/wp-content/cache/x.php", "/blog/images/x.php", "/wp-content/upgrade/plugin-x/shell.php", "/wp-content/blogs.dir/2/files/x.php",
	} {
		if !re.MatchString(p) {
			t.Errorf("%s runs", p)
		}
	}
	for _, p := range []string{
		"/index.php", "/wp-admin/upload.php", "/wp-login.php", "/wp-admin/async-upload.php", "/uploadsx/x.php", "/my-uploads/x.php",
		"/wp-content/uploads/x.jpg", "/storage.php", "/wp-content/uploads/x.php.jpg", "/sites/x.php", "/files/x.php",
		"/cache/admin.php", "/cache/usage.php", "/files/index.php", "/files/coursefilesedit.php", "/lib/editor/tiny/plugins/media/manage.php",
		"/admin/media/x.php", "/images.php", "/vendorx/x.php", "/mediax/x.php", "/blog/media/x.php", "/wp-content/upgrade.php", "/wp-content/blogsxdir/x.php",
	} {
		if re.MatchString(p) {
			t.Errorf("%s is blocked", p)
		}
	}
}

func TestPHPUploadGuardEditSequence(t *testing.T) {
	c := newScene(t)
	id := c.create(Site{Name: "wp", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"wp.example.com"}, Static: &Static{}}})
	c.hand(id, "    server_name wp.example.com;\n", "    server_name wp.example.com;\n"+handEdit)
	php := Upstream{Name: "php", Servers: []Server{{Address: "127.0.0.1:9000"}}}
	app := Upstream{Name: "app", Servers: []Server{{Address: "127.0.0.1:8080"}}}
	route := Location{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php", ScriptRoot: "/var/www/html"}
	steps := []struct {
		name string
		edit func(*Site)
		want int
	}{
		{"php route", func(s *Site) { s.Spec.Upstreams = []Upstream{php, app}; s.Spec.Locations = []Location{route} }, 1},
		{"script root", func(s *Site) { s.Spec.Locations[0].ScriptRoot = "/srv/app/public" }, 1},
		{"path shell", func(s *Site) {
			s.Spec.Locations = append(s.Spec.Locations, Location{
				Path: "/wp-admin/", Action: "inherit",
				Access: &Access{Rules: []AccessRule{{Action: "allow", Source: "192.0.2.0/24"}, {Action: "deny", Source: "all"}}},
			})
		}, 2},
		{"prefix fastcgi", func(s *Site) {
			s.Spec.Locations = append(s.Spec.Locations, Location{Path: "/legacy/", Action: "fastcgi", Upstream: "php"})
		}, 3},
		{"prefix to proxy", func(s *Site) { s.Spec.Locations[2] = Location{Path: "/legacy/", Action: "proxy", Upstream: "app"} }, 2},
		{"proxy back to fastcgi", func(s *Site) { s.Spec.Locations[2] = Location{Path: "/legacy/", Action: "fastcgi", Upstream: "php"} }, 3},
		{"keepalive", func(s *Site) { s.Spec.Upstreams[0].Keepalive = 8 }, 3},
		{"raw fastcgi", func(s *Site) { s.Spec.Raw = "location ~ \\.phtml$ {\n    fastcgi_pass 127.0.0.1:9000;\n}" }, 3},
		{"raw gone", func(s *Site) { s.Spec.Raw = "" }, 3},
		{"maintenance", func(s *Site) { s.Spec.Maintenance = true }, 0},
		{"back", func(s *Site) { s.Spec.Maintenance = false }, 3},
		{"routes gone", func(s *Site) { s.Spec.Locations, s.Spec.Upstreams = nil, nil }, 0},
	}
	for _, st := range steps {
		if err := c.update(id, sudoOpts, st.edit); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		c.checkHand(id, "wp")
		if cfg := c.config(id); len(cfg.Drift) != 0 || !onlyHandExtra(cfg) || cfg.GeneratorUpdate {
			t.Fatalf("%s: drift %v extra %v update %v", st.name, cfg.Drift, cfg.Extra, cfg.GeneratorUpdate)
		}
		checkUploadGuard(t, st.name, "wp", c.disk("wp"), st.want)
	}
}

func TestPHPUploadGuardUpgrade(t *testing.T) {
	c := newScene(t)
	site := proxySite("wp", "wp.example.com")
	site.Spec.Upstreams = append(site.Spec.Upstreams, Upstream{Name: "php", Servers: []Server{{Address: "127.0.0.1:9000"}}})
	site.Spec.Locations = []Location{
		{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php", ScriptRoot: "/var/www/html"},
		{Path: "/wp-admin/", Action: "inherit"},
		{Path: "/legacy/", Action: "fastcgi", Upstream: "php"},
	}
	id := c.create(site)
	c.hand(id, "    set $ingrest_site wp;\n", "    set $ingrest_site wp;\n"+handEdit)
	cur := c.file(id)
	old := db.UpsertSiteFileParams{SiteID: id, Conf: dropUploadGuard(cur.Conf), Base: dropUploadGuard(cur.Base), Gen: cur.Gen, GenFrom: cur.GenFrom}
	if strings.Contains(old.Conf+old.Base, phpUploadGuard) || strings.Count(cur.Conf, phpUploadGuard) != 3 {
		t.Fatalf("fixture:\n%s", cur.Conf)
	}
	up := upgradeFile(db.SiteFile{SiteID: id, Conf: old.Conf, Base: old.Base, Gen: old.Gen, GenFrom: old.GenFrom})
	if up.Conf != cur.Conf || up.Base != cur.Base {
		t.Fatalf("upgrade differs from the render:\n--- want\n%s\n--- got\n%s", cur.Conf, up.Conf)
	}
	if again := upgradeFile(db.SiteFile{SiteID: id, Conf: up.Conf, Base: up.Base, Gen: up.Gen}); again.Conf != up.Conf || again.Base != up.Base {
		t.Fatal("second upgrade changed the file")
	}
	if removed := upgradeFile(db.SiteFile{SiteID: id, Conf: old.Conf, Base: up.Base, Gen: up.Gen}); removed.Conf != old.Conf {
		t.Fatal("hand-removed guard came back")
	}
	custom := db.SiteFile{Conf: old.Conf, Base: "# field: spec.custom\n" + old.Base, Gen: old.Gen}
	if got := upgradeFile(custom); got.Conf != custom.Conf {
		t.Fatal("custom file changed")
	}
	if err := c.svc.st.Q.UpsertSiteFile(c.ctx, old); err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"start", "second start"} {
		if err := c.svc.Rebase(c.ctx); err != nil {
			t.Fatal(err)
		}
		c.checkHand(id, "wp")
		if got := c.file(id); got.Conf != cur.Conf || got.GenFrom != "" {
			t.Fatalf("%s:\n%s", step, got.Conf)
		}
		if cfg := c.config(id); cfg.GeneratorUpdate || len(cfg.Drift) != 0 || !onlyHandExtra(cfg) {
			t.Fatalf("%s: generator update %v drift %v extra %v", step, cfg.GeneratorUpdate, cfg.Drift, cfg.Extra)
		}
		checkUploadGuard(t, step, "wp", c.disk("wp"), 3)
	}
}

func TestPHPUploadGuardUpgradeLeavesRawAlone(t *testing.T) {
	c := newScene(t)
	const raw = "location ~ \\.phtml$ {\n    fastcgi_pass 127.0.0.1:9000;\n}"
	site := proxySite("wp", "wp.example.com")
	site.Spec.Upstreams = append(site.Spec.Upstreams, Upstream{Name: "php", Servers: []Server{{Address: "127.0.0.1:9000"}}})
	site.Spec.Locations = []Location{{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php"}}
	site.Spec.Raw = raw
	id := c.create(site)
	cur := c.file(id)
	old := db.UpsertSiteFileParams{SiteID: id, Conf: dropUploadGuard(cur.Conf), Base: dropUploadGuard(cur.Base), Gen: cur.Gen, GenFrom: cur.GenFrom}
	if err := c.svc.st.Q.UpsertSiteFile(c.ctx, old); err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"start", "second start"} {
		if err := c.svc.Rebase(c.ctx); err != nil {
			t.Fatal(err)
		}
		if got := c.spec(id).Raw; got != raw {
			t.Fatalf("%s: raw changed:\n%s", step, got)
		}
		checkUploadGuard(t, step, "wp", c.disk("wp"), 1)
	}
	if err := c.update(id, sudoOpts, func(s *Site) { s.Spec.Domains = append(s.Spec.Domains, "www.example.com") }); err != nil {
		t.Fatal(err)
	}
	checkUploadGuard(t, "form edit", "wp", c.disk("wp"), 1)
}
