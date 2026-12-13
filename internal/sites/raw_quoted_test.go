package sites

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
)

const quotedRaw = "location = /m {\n    return 200 \"a\n  b\t \nc\";\n}\nlocation = /l {\n    content_by_lua_block {\n        ngx.say([[x\ny]])\n    }\n}"

func checkQuotedRaw(t *testing.T, c *confScene, id, name string, lua bool) {
	t.Helper()
	for _, text := range []string{c.config(id).Content, c.disk("app")} {
		f, err := nginxconf.ParseString(text)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var got []string
		nginxconf.Walk(f.Nodes, func(n *nginxconf.Node) bool {
			if v := n.Values(); n.Name == "return" && len(v) == 2 {
				got = append(got, v[1])
			}
			return true
		})
		if len(got) != 1 || got[0] != "a\n  b\t \nc" {
			t.Fatalf("%s: return values %q:\n%s", name, got, text)
		}
		if lua && strings.Count(text, "ngx.say([[x\ny]])") != 1 {
			t.Fatalf("%s: lua string changed:\n%s", name, text)
		}
	}
	cfg := c.config(id)
	if len(cfg.Drift) != 0 || cfg.GeneratorUpdate {
		t.Fatalf("%s: drift %v generator update %v", name, cfg.Drift, cfg.GeneratorUpdate)
	}
	if raw := c.spec(id).Raw; strings.Count(raw, "\"a\n  b\t \nc\"") != 1 || lua && strings.Count(raw, "[[x\ny]]") != 1 {
		t.Fatalf("%s: raw read back as %q", name, raw)
	}
}

func TestRawQuotedTextKeepsLines(t *testing.T) {
	c := newScene(t)
	s := proxySite("app", "app.test")
	s.Spec.Raw = quotedRaw
	id := c.create(s)
	checkQuotedRaw(t, c, id, "created", true)
	c.mustUpdate(id, func(s *Site) { s.Spec.Compression = true })
	checkQuotedRaw(t, c, id, "compression", true)
	c.mustUpdate(id, func(s *Site) {
		s.Spec.Locations = append(s.Spec.Locations, Location{Path: "/api/", Action: "proxy", Upstream: "app"})
	})
	checkQuotedRaw(t, c, id, "route added", true)
	c.hand(id, "    server_name app.test;\n", "    server_name app.test;\n    add_header X-Own 1;\n")
	checkQuotedRaw(t, c, id, "hand edit", true)
	if err := c.update(id, sudoOpts, func(s *Site) { s.Spec.Raw = s.Spec.Raw + "\nlocation = /n {\n    return 204;\n}" }); err != nil {
		t.Fatal(err)
	}
	checkQuotedRaw(t, c, id, "raw extended", true)
	c.mustUpdate(id, func(s *Site) { s.Spec.MaxBodySize = "9m" })
	checkQuotedRaw(t, c, id, "body size", true)
	if err := c.svc.Rebase(c.ctx); err != nil {
		t.Fatal(err)
	}
	checkQuotedRaw(t, c, id, "restarted", true)
}

func TestRawQuotedTextUpgrade(t *testing.T) {
	old := func(text string) string {
		text = strings.Replace(text, "\n  b\t \nc\";", "\n      b\n    c\";", 1)
		return strings.Replace(text, "[[x\ny]]", "[[x\n    y]]", 1)
	}
	for _, hand := range []bool{false, true} {
		c := newScene(t)
		s := proxySite("app", "app.test")
		s.Spec.Raw = quotedRaw
		id := c.create(s)
		if hand {
			c.hand(id, "    server_name app.test;\n", "    server_name app.test;\n    add_header X-Own 1;\n")
		}
		stored := c.file(id)
		legacy := SiteFile{Conf: old(stored.Conf), Base: old(stored.Base)}
		if legacy.Conf == stored.Conf || legacy.Base == stored.Base {
			t.Fatalf("legacy fixture:\n%s", stored.Conf)
		}
		if _, err := c.svc.st.DB.ExecContext(c.ctx, "UPDATE site_files SET conf = ?, base = ? WHERE site_id = ?", legacy.Conf, legacy.Base, id); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"started", "started twice"} {
			if err := c.svc.Rebase(c.ctx); err != nil {
				t.Fatal(err)
			}
			checkQuotedRaw(t, c, id, fmt.Sprintf("hand edit %v: %s", hand, name), true)
			c.mustUpdate(id, func(s *Site) { s.Spec.Compression = !s.Spec.Compression })
			checkQuotedRaw(t, c, id, fmt.Sprintf("hand edit %v: %s, updated", hand, name), true)
		}
		if hand && strings.Count(c.config(id).Content, "add_header X-Own 1;") != 1 {
			t.Fatalf("hand edit lost:\n%s", c.config(id).Content)
		}
	}
}

func TestRawQuotedTextUpgradeShells(t *testing.T) {
	c := newScene(t)
	s := wpSite("wp")
	s.Spec.Raw = "location ~ \\.note$ {\n    return 200 \"a\n  b\";\n}"
	id := c.create(s)
	c.hand(id, "    server_name wp.test;\n", "    server_name wp.test;\n    add_header X-Own 1;\n")
	stored := c.file(id)
	old := func(text string) string { return strings.ReplaceAll(text, "\n  b\";", "\n      b\";") }
	if strings.Count(old(stored.Conf), "\n      b\";") != 2 {
		t.Fatalf("legacy fixture:\n%s", stored.Conf)
	}
	if _, err := c.svc.st.DB.ExecContext(c.ctx, "UPDATE site_files SET conf = ?, base = ? WHERE site_id = ?", old(stored.Conf), old(stored.Base), id); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"started", "started twice"} {
		if err := c.svc.Rebase(c.ctx); err != nil {
			t.Fatal(err)
		}
		c.mustUpdate(id, func(s *Site) { s.Spec.Compression = !s.Spec.Compression })
		cfg := c.config(id)
		if len(cfg.Drift) != 0 || cfg.GeneratorUpdate || strings.Count(cfg.Content, "\n  b\";\n") != 2 || strings.Count(cfg.Content, "add_header X-Own 1;") != 1 {
			t.Fatalf("%s: drift %v generator update %v:\n%s", name, cfg.Drift, cfg.GeneratorUpdate, cfg.Content)
		}
		if raw := c.spec(id).Raw; raw != s.Spec.Raw {
			t.Fatalf("%s: raw %q", name, raw)
		}
		site, err := c.svc.Get(c.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		checkGuardedPaths(t, *site, cfg.Content)
	}
}

func TestRawQuotedTextOldLayoutHandEdit(t *testing.T) {
	raw := "location = /m {\n    return 200 \"a\n  b\";\n}\nlocation = /e {\n    expires 1d;\n}"
	old := func(text string) string { return strings.Replace(text, "\n  b\";", "\n      b\";", 1) }
	for _, tc := range []struct {
		name, from, to, raw string
	}{
		{"quoted line", "\n      b\";", "\n      B\";", strings.Replace(raw, "  b", "      B", 1)},
		{"other directive", "expires 1d;", "expires 2d;", strings.Replace(old(raw), "1d", "2d", 1)},
	} {
		c := newScene(t)
		s := proxySite("app", "app.test")
		s.Spec.Raw = raw
		id := c.create(s)
		stored := c.file(id)
		edited := strings.Replace(old(stored.Conf), tc.from, tc.to, 1)
		if edited == old(stored.Conf) {
			t.Fatalf("%s: fixture", tc.name)
		}
		if _, err := c.svc.st.DB.ExecContext(c.ctx, "UPDATE site_files SET conf = ?, base = ? WHERE site_id = ?", edited, old(stored.Base), id); err != nil {
			t.Fatal(err)
		}
		for _, step := range []string{"started", "started twice"} {
			if err := c.svc.Rebase(c.ctx); err != nil {
				t.Fatal(err)
			}
			if got := c.spec(id).Raw; got != tc.raw {
				t.Fatalf("%s, %s: raw %q", tc.name, step, got)
			}
			if cfg := c.config(id); len(cfg.Drift) != 0 || cfg.GeneratorUpdate {
				t.Fatalf("%s, %s: drift %v generator update %v:\n%s", tc.name, step, cfg.Drift, cfg.GeneratorUpdate, cfg.Content)
			}
		}
	}
}

func TestRawQuotedTextHandIndent(t *testing.T) {
	c := newScene(t)
	s := proxySite("app", "app.test")
	s.Spec.Raw = "location = /m {\n    return 200 \"a\n  b\";\n}"
	id := c.create(s)
	for _, tc := range []struct{ from, to, raw string }{
		{"\n  b\";", "\n      b\";", "location = /m {\n    return 200 \"a\n      b\";\n}"},
		{"\n      b\";", "\n      b\t\";", "location = /m {\n    return 200 \"a\n      b\t\";\n}"},
	} {
		c.hand(id, tc.from, tc.to)
		if got := c.spec(id).Raw; got != tc.raw {
			t.Fatalf("%q: raw %q", tc.to, got)
		}
		cfg := c.config(id)
		if len(cfg.Drift) != 0 || cfg.GeneratorUpdate || !strings.Contains(cfg.Content, tc.to) {
			t.Fatalf("%q: drift %v generator update %v:\n%s", tc.to, cfg.Drift, cfg.GeneratorUpdate, cfg.Content)
		}
	}
}
