package sites

import (
	"context"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/edge"
)

func checkWAFFiles(t *testing.T, step, conf string, skip bool) {
	t.Helper()
	lines := strings.Split(conf, "\n")
	off, files := 0, 0
	for i, l := range lines {
		switch strings.TrimSpace(l) {
		case "modsecurity off;":
			off++
			var block strings.Builder
			depth := 1
			for _, n := range lines[i+1:] {
				depth += strings.Count(n, "{") - strings.Count(n, "}")
				if depth <= 0 {
					break
				}
				block.WriteString(n + "\n")
			}
			if !strings.Contains(block.String(), "try_files $uri $uri/ =404;") {
				t.Fatalf("%s: modsecurity off outside a plain file handler:\n%s", step, conf)
			}
		case "try_files $uri $uri/ =404;":
			files++
		}
	}
	want := 0
	if skip {
		want = files
	}
	if off != want {
		t.Fatalf("%s: skip %v: %d of %d file handlers skip the WAF:\n%s", step, skip, off, files, conf)
	}
}

func TestWAFFilesEditSequence(t *testing.T) {
	c := newScene(t)
	on := false
	g := switchGuard{on: &on}
	provide := func(context.Context) (Guard, error) { return g, nil }
	c.svc.SetGuard(provide)
	id := c.create(Site{Name: "shop", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"shop.example.com"}, Static: &Static{}}})
	api := c.create(proxySite("api", "api.example.com"))
	c.hand(id, "    server_name shop.example.com;\n", "    server_name shop.example.com;\n"+handEdit)
	php := Upstream{Name: "php", Servers: []Server{{Address: "127.0.0.1:9000"}}}
	waf := func(v bool) func(*Site) {
		return func(*Site) {
			on = v
			if _, err := c.svc.ApplyGuard(c.ctx, plainOpts, "waf", provide, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	files := func(f edge.EdgeFiles) func(*Site) {
		return func(*Site) {
			if _, err := c.svc.edge.SetFiles(c.ctx, f, edge.Meta{Actor: "test"}, false); err != nil {
				t.Fatal(err)
			}
			if _, err := c.svc.ApplyGuard(c.ctx, plainOpts, "files", provide, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	steps := []struct {
		name  string
		guard bool
		skip  bool
		edit  func(*Site)
	}{
		{"waf on", true, true, waf(true)},
		{"php route", false, true, func(s *Site) {
			s.Spec.Upstreams = []Upstream{php}
			s.Spec.Locations = []Location{{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php"}}
		}},
		{"front controller", false, false, func(s *Site) { s.Spec.Static.FrontController = true }},
		{"protected path", false, false, func(s *Site) {
			s.Spec.Locations = append(s.Spec.Locations, Location{Path: "/admin/", Action: "inherit", Access: &Access{Rules: []AccessRule{{Action: "allow", Source: "192.0.2.0/24"}, {Action: "deny", Source: "all"}}}})
		}},
		{"waf off", true, false, waf(false)},
		{"files again", false, false, func(s *Site) { s.Spec.Static.FrontController = false }},
		{"waf on again", true, true, waf(true)},
		{"spa", false, false, func(s *Site) { s.Spec.Static.SPA = true }},
		{"listing", false, true, func(s *Site) { s.Spec.Static.SPA, s.Spec.Static.Listing = false, true }},
		{"hidden exception", false, false, func(s *Site) { s.Spec.Hidden = &SiteHidden{Allow: []string{".env"}} }},
		{"hidden off", false, false, func(s *Site) { s.Spec.Hidden = &SiteHidden{Off: true} }},
		{"hidden back", false, true, func(s *Site) { s.Spec.Hidden = nil }},
		{"server serves hidden files", true, false, files(edge.EdgeFiles{Hidden: edge.EdgeHidden{Off: true}})},
		{"server drops a default group", true, false, files(edge.EdgeFiles{Hidden: edge.EdgeHidden{Groups: map[string]bool{"secrets": false}}})},
		{"server adds a group and a pattern", true, true, files(edge.EdgeFiles{Hidden: edge.EdgeHidden{Groups: map[string]bool{"sourcemaps": true}, Extra: []string{"/quarantine/"}}})},
		{"server defaults", true, true, files(edge.EdgeFiles{})},
		{"browser cache", false, true, func(s *Site) { s.Spec.Browser = &BrowserCache{Assets: "7d"} }},
		{"routes gone", false, true, func(s *Site) { s.Spec.Locations, s.Spec.Upstreams = nil, nil }},
		{"waf off at the end", true, false, waf(false)},
	}
	for _, st := range steps {
		if st.guard {
			st.edit(nil)
		} else if err := c.update(id, plainOpts, st.edit); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		conf := c.disk("shop")
		checkWAFFiles(t, st.name, conf, st.skip)
		if on != strings.Contains(conf, "set $shield on;") {
			t.Fatalf("%s: server guard does not follow WAF %v:\n%s", st.name, on, conf)
		}
		if !strings.Contains(conf, handEdit) {
			t.Fatalf("%s: hand edit lost:\n%s", st.name, conf)
		}
		if strings.Contains(c.disk("api"), "modsecurity off;") {
			t.Fatalf("%s: proxy site skips the WAF:\n%s", st.name, c.disk("api"))
		}
		for _, sid := range []string{id, api} {
			if d := c.config(sid).Drift; len(d) > 0 {
				t.Fatalf("%s: drift %v", st.name, d)
			}
		}
	}
}
