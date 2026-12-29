package sites

import (
	"cmp"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func accessAt(t *testing.T, conf, uri string) (string, bool) {
	t.Helper()
	f := parsed(t, conf)
	n, _, known := pickLocation(serverBlock(f), uri)
	if n == nil || !known {
		t.Fatalf("no location for %s in\n%s", uri, conf)
	}
	if find(n.Block, "return") != nil {
		return "", true
	}
	for ; n != nil; n = n.Parent {
		var lines []string
		for _, d := range n.Block {
			if isAccess(d) {
				lines = append(lines, f.NodeText(d))
			}
		}
		if len(lines) > 0 {
			return strings.Join(lines, " "), false
		}
	}
	return "", false
}

func checkFrontAccess(t *testing.T, step string, s Spec, conf string) {
	t.Helper()
	for _, l := range s.Locations {
		if l.Access == nil || l.Match == "regex" {
			continue
		}
		tails := []string{"", "/x", "/x.php"}
		if l.Match == "exact" {
			tails = tails[:1]
		}
		for _, tail := range tails {
			want, _ := accessAt(t, conf, l.Path+tail)
			got, _ := accessAt(t, conf, "/index.php"+l.Path+tail)
			if want == "" || got != want {
				t.Fatalf("%s: %s%s has %q, the same path after /index.php %q:\n%s", step, l.Path, tail, want, got, conf)
			}
			if _, refused := accessAt(t, conf, "/index.php"+strings.TrimPrefix(l.Path, "/")+tail); !refused {
				t.Fatalf("%s: %s%s without a slash after /index.php is served:\n%s", step, l.Path, tail, conf)
			}
		}
	}
	want, _ := accessAt(t, conf, "/blog/2026/")
	if got, refused := accessAt(t, conf, "/index.php/blog/2026/"); refused || got != want {
		t.Fatalf("%s: other paths after /index.php have %q, want %q", step, got, want)
	}
}

func frontSite() Site {
	return Site{Name: "shop", Type: TypeStatic, Enabled: true, Spec: Spec{
		Domains:   []string{"shop.example.com"},
		Static:    &Static{FrontController: true},
		AuthUsers: []AuthUser{{Name: "admin", Password: "$2a$10$abcdefghijklmnopqrstuvABCDEFGHIJKLMNOPQRSTUVWXYZ01234"}},
		Upstreams: []Upstream{{Name: "php", Servers: []Server{{Address: "127.0.0.1:9000"}}}},
		Locations: []Location{
			{Path: "/admin", Action: "inherit", Access: &Access{Auth: true}},
			{Path: "/login", Match: "exact", Action: "inherit", Access: &Access{Rules: []AccessRule{{Action: "allow", Source: "10.0.0.0/8"}, {Action: "deny", Source: "all"}}}},
			{Path: "/open/", Action: "inherit"},
			{Path: "/admin/public/", Action: "inherit"},
			{Path: "/admin/ping", Match: "exact", Action: "inherit"},
			{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php"},
		},
	}}
}

func TestFrontAccessEditSequence(t *testing.T) {
	c := newScene(t)
	id := c.create(frontSite())
	c.hand(id, "    server_name shop.example.com;\n", "    server_name shop.example.com;\n"+handEdit)
	const guard = "location ^~ /index.php/admin {"
	for _, st := range []struct {
		name  string
		edit  func(*Site)
		count int
	}{
		{"no change", func(*Site) {}, 1},
		{"closed child", func(s *Site) { s.Spec.Locations[3].Access = &Access{Auth: true} }, 1},
		{"open child", func(s *Site) { s.Spec.Locations[3].Access = nil }, 1},
		{"address rules", func(s *Site) {
			s.Spec.Locations[0].Access.Rules = []AccessRule{{Action: "deny", Source: "10.0.0.66"}, {Action: "allow", Source: "10.0.0.0/8"}, {Action: "deny", Source: "all"}}
		}, 1},
		{"another order", func(s *Site) {
			r := s.Spec.Locations[0].Access.Rules
			r[0], r[1] = r[1], r[0]
		}, 1},
		{"site access", func(s *Site) {
			s.Spec.Access = &Access{Rules: []AccessRule{{Action: "deny", Source: "192.0.2.1"}}}
		}, 1},
		{"no site access", func(s *Site) { s.Spec.Access = nil }, 1},
		{"front off", func(s *Site) { s.Spec.Static.FrontController = false }, 0},
		{"front on", func(s *Site) { s.Spec.Static.FrontController = true }, 1},
		{"route to the backend", func(s *Site) { s.Spec.Locations[0] = Location{Path: "/admin", Action: "fastcgi", Upstream: "php"} }, 0},
		{"route back", func(s *Site) {
			s.Spec.Locations[0] = Location{Path: "/admin", Action: "inherit", Access: &Access{Auth: true}}
		}, 1},
		{"maintenance", func(s *Site) { s.Spec.Maintenance = true }, 0},
		{"served again", func(s *Site) { s.Spec.Maintenance = false }, 1},
		{"path without access", func(s *Site) { s.Spec.Locations[0].Access = nil }, 0},
		{"access again", func(s *Site) { s.Spec.Locations[0].Access = &Access{Auth: true} }, 1},
	} {
		c.mustUpdate(id, st.edit)
		for _, step := range []string{st.name, st.name + ", restart"} {
			c.checkHand(id, "shop")
			cfg, spec := c.config(id), c.spec(id)
			if n := strings.Count(cfg.Content, guard); n != st.count {
				t.Fatalf("%s: %d guarded blocks, want %d:\n%s", step, n, st.count, cfg.Content)
			}
			if len(cfg.Drift) > 0 || !onlyHandExtra(cfg) || strings.Contains(spec.Raw, frontScript) {
				t.Fatalf("%s: drift %v extra %v raw %q", step, cfg.Drift, cfg.Extra, spec.Raw)
			}
			for _, p := range []string{"/admin/public/x", "/admin/ping"} {
				want, _ := accessAt(t, cfg.Content, p)
				if got, refused := accessAt(t, cfg.Content, frontScript+p); !spec.Maintenance && st.name != "front off" && (refused || got != want) {
					t.Fatalf("%s: %s has %q, the same path after /index.php %q:\n%s", step, p, want, got, cfg.Content)
				}
			}
			if st.count > 0 {
				spec.Locations = slices.DeleteFunc(spec.Locations, func(l Location) bool { return cmp.Or(l.Match, "prefix") == "prefix" && l.Path != "/admin" })
				checkFrontAccess(t, step, spec, cfg.Content)
			}
			c.restart()
		}
	}
}

func TestFrontAccessKeepsOwnBlocks(t *testing.T) {
	c := newScene(t)
	s := frontSite()
	s.Spec.Raw = "location ^~ /index.php/admin {\n    deny all;\n}"
	id := c.create(s)
	if conf := c.disk("shop"); strings.Count(conf, "/index.php/admin") != 1 || strings.Contains(conf, "/index.phpadmin") {
		t.Fatalf("own block doubled:\n%s", conf)
	}
	c.restart()
	if raw := c.spec(id).Raw; raw != s.Spec.Raw {
		t.Fatalf("raw text %q", raw)
	}
}

func dropFrontBlocks(t *testing.T, text string) string {
	t.Helper()
	for {
		f := parsed(t, text)
		locs := fileLocations(f)
		i := slices.IndexFunc(locs, func(n *node) bool {
			_, p := locationParts(n.Values())
			return strings.HasPrefix(p, frontScript)
		})
		if i < 0 {
			return text
		}
		next, err := f.Delete(locs[i])
		if err != nil {
			t.Fatal(err)
		}
		text = next.String()
	}
}

func TestFrontAccessUpgrade(t *testing.T) {
	c := newScene(t)
	id := c.create(frontSite())
	c.hand(id, "    server_name shop.example.com;\n", "    server_name shop.example.com;\n"+handEdit)
	cur := c.file(id)
	old := db.UpsertSiteFileParams{SiteID: id, Conf: dropFrontBlocks(t, cur.Conf), Base: dropFrontBlocks(t, cur.Base), Gen: "0.2.10"}
	up := upgradeStored(SiteFile{Conf: old.Conf, Base: old.Base, Gen: old.Gen})
	if !nginxconf.Same(up.Conf, cur.Conf) || !nginxconf.Same(up.Base, cur.Base) || strings.Contains(up.Conf, nginxconf.Marker) {
		t.Fatalf("upgrade differs from the render:\n--- want\n%s\n--- got\n%s", cur.Conf, up.Conf)
	}
	if again := upgradeStored(up); again != up {
		t.Fatalf("second upgrade changed the file:\n%s", again.Conf)
	}
	if removed := upgradeStored(SiteFile{Conf: old.Conf, Base: up.Base, Gen: up.Gen}); removed.Conf != old.Conf {
		t.Fatal("blocks removed by hand came back")
	}
	if err := c.svc.st.Q.UpsertSiteFile(c.ctx, old); err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"start", "second start"} {
		c.restart()
		cfg := c.config(id)
		if len(cfg.Drift) > 0 || !onlyHandExtra(cfg) || cfg.GeneratorUpdate {
			t.Fatalf("%s: drift %v extra %v update %v", step, cfg.Drift, cfg.Extra, cfg.GeneratorUpdate)
		}
		c.checkHand(id, "shop")
		checkFrontAccess(t, step, c.spec(id), cfg.Content)
	}
	c.mustUpdate(id, func(s *Site) { s.Spec.Locations[0].Path = "/private" })
	checkFrontAccess(t, "rename", c.spec(id), c.config(id).Content)
	if strings.Contains(c.config(id).Content, "admin {") {
		t.Fatalf("blocks of the old path stay:\n%s", c.config(id).Content)
	}
}
