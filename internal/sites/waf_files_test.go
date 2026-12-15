package sites

import (
	"context"
	"strings"
	"testing"
)

func checkWAFFiles(t *testing.T, step, conf string, on bool) {
	t.Helper()
	lines := strings.Split(conf, "\n")
	off, files := 0, 0
	for i, l := range lines {
		switch strings.TrimSpace(l) {
		case "modsecurity off;":
			off++
			block := ""
			for _, n := range lines[i+1:] {
				if strings.TrimSpace(n) == "}" && !strings.HasPrefix(strings.TrimSpace(block), "if") {
					break
				}
				block += n + "\n"
			}
			if !strings.Contains(block, "try_files $uri $uri/ ") || strings.Contains(block, phpFrontTry) {
				t.Fatalf("%s: modsecurity off outside a file handler:\n%s", step, conf)
			}
		case "try_files $uri $uri/ =404;", "try_files $uri $uri/ /index.html;":
			files++
		}
	}
	want := 0
	if on {
		want = files
	}
	if off != want {
		t.Fatalf("%s: WAF %v: %d of %d file handlers skip it:\n%s", step, on, off, files, conf)
	}
	if on && !strings.Contains(conf, "set $shield on;") || !on && strings.Contains(conf, "set $shield on;") {
		t.Fatalf("%s: server guard does not follow WAF %v:\n%s", step, on, conf)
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
	steps := []struct {
		name  string
		guard bool
		edit  func(*Site)
	}{
		{"waf on", true, waf(true)},
		{"php route", false, func(s *Site) {
			s.Spec.Upstreams = []Upstream{php}
			s.Spec.Locations = []Location{{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php"}}
		}},
		{"front controller", false, func(s *Site) { s.Spec.Static.FrontController = true }},
		{"protected path", false, func(s *Site) {
			s.Spec.Locations = append(s.Spec.Locations, Location{Path: "/admin/", Action: "inherit", Access: &Access{Rules: []AccessRule{{Action: "allow", Source: "192.0.2.0/24"}, {Action: "deny", Source: "all"}}}})
		}},
		{"waf off", true, waf(false)},
		{"files again", false, func(s *Site) { s.Spec.Static.FrontController = false }},
		{"waf on again", true, waf(true)},
		{"spa", false, func(s *Site) { s.Spec.Static.SPA = true }},
		{"listing", false, func(s *Site) { s.Spec.Static.SPA, s.Spec.Static.Listing = false, true }},
		{"browser cache", false, func(s *Site) { s.Spec.Browser = &BrowserCache{Assets: "7d"} }},
		{"routes gone", false, func(s *Site) { s.Spec.Locations, s.Spec.Upstreams = nil, nil }},
		{"waf off at the end", true, waf(false)},
	}
	for _, st := range steps {
		if st.guard {
			st.edit(nil)
		} else if err := c.update(id, plainOpts, st.edit); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		conf := c.disk("shop")
		checkWAFFiles(t, st.name, conf, on)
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
