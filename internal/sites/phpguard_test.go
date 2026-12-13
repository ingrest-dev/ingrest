package sites

import (
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func dropPHPGuard(text string) string {
	lines := strings.Split(text, "\n")
	out := lines[:0]
	for i := 0; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == phpSourceGuard+" {" {
			i += 2
			continue
		}
		out = append(out, lines[i])
	}
	return strings.Join(out, "\n")
}

func onlyHandExtra(cfg *SiteConfig) bool {
	for _, e := range cfg.Extra {
		if !strings.Contains(handEdit, e.Text) {
			return false
		}
	}
	return true
}

func checkPHPGuard(t *testing.T, step, conf string) {
	t.Helper()
	lines := strings.Split(conf, "\n")
	for i, l := range lines {
		if !strings.HasPrefix(strings.TrimSpace(l), "try_files $uri $uri/ ") {
			continue
		}
		if i < 3 || strings.TrimSpace(lines[i-3]) != phpSourceGuard+" {" || strings.TrimSpace(lines[i-2]) != phpGuardAction(spaFallback(strings.HasSuffix(l, "/index.html;"))) {
			t.Fatalf("%s: a location serving files from disk has no PHP source guard:\n%s", step, conf)
		}
	}
	if strings.Count(conf, phpSourceGuard) != strings.Count(conf, "try_files $uri $uri/ ") {
		t.Fatalf("%s: guard outside a location serving files from disk:\n%s", step, conf)
	}
}

func TestPHPSourceGuardEditSequence(t *testing.T) {
	c := newScene(t)
	id := c.create(Site{Name: "docs", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"docs.example.com"}, Static: &Static{}}})
	c.hand(id, "    server_name docs.example.com;\n", "    server_name docs.example.com;\n"+handEdit)
	php := Upstream{Name: "php", Servers: []Server{{Address: "127.0.0.1:9000"}}}
	app := Upstream{Name: "app", Servers: []Server{{Address: "127.0.0.1:8080"}}}
	steps := []struct {
		name string
		edit func(*Site)
		disk int
	}{
		{"spa", func(s *Site) { s.Spec.Static.SPA = true }, 1},
		{"listing", func(s *Site) { s.Spec.Static.Listing = true }, 1},
		{"inherit route", func(s *Site) {
			s.Spec.Locations = []Location{{Path: "/admin/", Action: "inherit", Access: &Access{Rules: []AccessRule{{Action: "allow", Source: "192.0.2.0/24"}, {Action: "deny", Source: "all"}}}}}
		}, 2},
		{"php and proxy routes", func(s *Site) {
			s.Spec.Upstreams = []Upstream{php, app}
			s.Spec.Locations = append(s.Spec.Locations,
				Location{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php"},
				Location{Path: "/api/", Action: "proxy", Upstream: "app"})
		}, 2},
		{"raw root", func(s *Site) { s.Spec.Raw = "location / {\n    return 200 own;\n}" }, 1},
		{"raw gone", func(s *Site) { s.Spec.Raw = "" }, 2},
		{"routes gone", func(s *Site) { s.Spec.Locations, s.Spec.Upstreams = nil, nil }, 1},
		{"maintenance", func(s *Site) { s.Spec.Maintenance = true }, 0},
		{"back", func(s *Site) { s.Spec.Maintenance, s.Spec.Static.SPA = false, false }, 1},
	}
	checkPHPGuard(t, "created", c.disk("docs"))
	for _, st := range steps {
		if err := c.update(id, sudoOpts, st.edit); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		c.checkHand(id, "docs")
		if cfg := c.config(id); len(cfg.Drift) != 0 || !onlyHandExtra(cfg) || cfg.GeneratorUpdate {
			t.Fatalf("%s: drift %v extra %v update %v", st.name, cfg.Drift, cfg.Extra, cfg.GeneratorUpdate)
		}
		d := c.disk("docs")
		checkPHPGuard(t, st.name, d)
		if n := strings.Count(d, phpSourceGuard); n != st.disk {
			t.Fatalf("%s: %d guards, want %d:\n%s", st.name, n, st.disk, d)
		}
	}
	proxy := c.create(proxySite("app", "app.example.com"))
	if d := c.disk("app"); strings.Contains(d, phpSourceGuard) {
		t.Fatalf("a proxy site passes .php paths to its backend:\n%s", d)
	}
	c.mustUpdate(proxy, func(s *Site) { s.Spec.Locations = []Location{{Path: "/legacy/", Action: "inherit"}} })
	if d := c.disk("app"); strings.Contains(d, phpSourceGuard) {
		t.Fatalf("an inherit route of a proxy site passes .php paths to its backend:\n%s", d)
	}
}

func TestPHPSourceGuardUpgrade(t *testing.T) {
	c := newScene(t)
	site := Site{Name: "docs", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"docs.example.com"}, Static: &Static{SPA: true}, TLS: &TLS{Certificate: testCert}}}
	site.Spec.Locations = []Location{{Path: "/admin/", Action: "inherit"}}
	id := c.create(site)
	c.hand(id, "    set $ingrest_site docs;\n", "    set $ingrest_site docs;\n"+handEdit)
	cur := c.file(id)
	old := db.UpsertSiteFileParams{SiteID: id, Conf: dropPHPGuard(cur.Conf), Base: dropPHPGuard(cur.Base), Gen: cur.Gen, GenFrom: cur.GenFrom}
	if strings.Contains(old.Conf+old.Base, phpSourceGuard) || strings.Count(cur.Conf, phpSourceGuard) != 2 {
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
		c.checkHand(id, "docs")
		if got := c.file(id); got.Conf != cur.Conf || got.GenFrom != "" {
			t.Fatalf("%s:\n%s", step, got.Conf)
		}
		if cfg := c.config(id); cfg.GeneratorUpdate || len(cfg.Drift) != 0 || !onlyHandExtra(cfg) {
			t.Fatalf("%s: generator update %v drift %v extra %v", step, cfg.GeneratorUpdate, cfg.Drift, cfg.Extra)
		}
	}
}

func TestPHPSourceGuardUpgradeLeavesRawAlone(t *testing.T) {
	c := newScene(t)
	const raw = "location ~ \\.php$ {\n    try_files $uri $uri/ =404;\n    fastcgi_pass 127.0.0.1:9000;\n}"
	site := Site{Name: "docs", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"docs.example.com"}, Static: &Static{}, Raw: raw}}
	id := c.create(site)
	c.hand(id, "    set $ingrest_site docs;\n", "    set $ingrest_site docs;\n"+handEdit)
	cur := c.file(id)
	old := db.UpsertSiteFileParams{SiteID: id, Conf: dropPHPGuard(cur.Conf), Base: dropPHPGuard(cur.Base), Gen: cur.Gen, GenFrom: cur.GenFrom}
	if err := c.svc.st.Q.UpsertSiteFile(c.ctx, old); err != nil {
		t.Fatal(err)
	}
	check := func(step string) {
		t.Helper()
		c.checkHand(id, "docs")
		if got := c.spec(id).Raw; got != raw {
			t.Fatalf("%s: raw changed:\n%s", step, got)
		}
		for name, text := range map[string]string{"conf": c.file(id).Conf, "disk": c.disk("docs")} {
			if n := strings.Count(text, phpSourceGuard); n != 1 {
				t.Fatalf("%s: %s has %d guards, want only the root's:\n%s", step, name, n, text)
			}
		}
	}
	for _, step := range []string{"start", "second start"} {
		if err := c.svc.Rebase(c.ctx); err != nil {
			t.Fatal(err)
		}
		check(step)
	}
	if err := c.update(id, sudoOpts, func(s *Site) { s.Spec.Domains = append(s.Spec.Domains, "www.example.com") }); err != nil {
		t.Fatal(err)
	}
	check("form edit")
}

func TestLegacyStaticRouteKeepsPHPGuard(t *testing.T) {
	s := Site{Name: "a", Type: TypeProxy, Spec: Spec{}}
	text := Renderer{}.legacyText(s, legacyLocation{Location: Location{Path: "/files/", Action: "static"}, SPA: true})
	checkPHPGuard(t, "legacy static route", text)
	if !strings.Contains(text, phpSourceGuard) {
		t.Fatalf("legacy static route has no guard:\n%s", text)
	}
}
