package sites

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func staticSite(name string) Site {
	return Site{Name: name, Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{name + ".test"}, Static: &Static{}}}
}

func accessLines(conf string) []string {
	var out []string
	for l := range strings.SplitSeq(conf, "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "access_log") {
			out = append(out, l)
		}
	}
	return out
}

func TestSkipStaticSequence(t *testing.T) {
	c := newScene(t)
	id := c.create(staticSite("docs"))
	app := c.create(backendSite("app"))
	logs := c.svc.edge.Paths().Logs
	shared := "access_log " + filepath.Join(logs, "access.log") + " ingrest"
	own := "access_log " + filepath.Join(logs, "sites", "docs.access.log") + " ingrest"
	cond := " if=" + staticLogVar
	check := func(step string, want *SiteLogs, lines ...string) {
		t.Helper()
		got := c.spec(id).Logs
		if (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Fatalf("%s: spec %+v, want %+v", step, got, want)
		}
		conf := c.config(id).Content
		if have := accessLines(conf); strings.Join(have, "\n") != strings.Join(lines, "\n") {
			t.Fatalf("%s: access_log lines %q, want %q", step, have, lines)
		}
		skip := want != nil && want.SkipStatic
		for _, l := range lines {
			if strings.Contains(l, cond) != skip {
				t.Fatalf("%s: line %q, skip %v", step, l, skip)
			}
		}
		if strings.Contains(conf, statsLogStatic) != skip || strings.Contains(conf, statsLog) {
			t.Fatalf("%s: stats log_by_lua for static %v, skip %v", step, strings.Contains(conf, statsLogStatic), skip)
		}
		if strings.Contains(c.common(), "$ingrest_log_static {") != skip {
			t.Fatalf("%s: common map present %v, skip %v", step, !skip, skip)
		}
		if app := c.disk("app"); !strings.Contains(app, statsLog) || strings.Contains(app, statsLogStatic) {
			t.Fatalf("%s: proxy site lost its stats line", step)
		}
		c.fileEdit(id, func(s string) string { return s + "\n" })
		if got := c.spec(id).Logs; (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Fatalf("%s: read back %+v, want %+v", step, got, want)
		}
	}
	check("defaults", nil)
	c.mustUpdate(id, func(s *Site) { s.Spec.Logs = &SiteLogs{SkipStatic: true} })
	check("skip", &SiteLogs{SkipStatic: true}, shared+cond+";")
	c.mustUpdate(id, func(s *Site) { s.Spec.Logs.File = "json" })
	check("own file", &SiteLogs{SkipStatic: true, File: "json"}, shared+cond+";", own+" buffer=32k flush=1s"+cond+";")
	c.mustUpdate(id, func(s *Site) { s.Spec.Logs.Unbuffered = true })
	check("unbuffered", &SiteLogs{SkipStatic: true, File: "json", Unbuffered: true}, shared+cond+";", own+cond+";")
	c.mustUpdate(id, func(s *Site) { s.Spec.Logs.SkipStatic = false })
	check("skip off", &SiteLogs{File: "json", Unbuffered: true}, shared+";", own+";")
	if err := c.update(id, sudoOpts, func(s *Site) { s.Spec.Logs = &SiteLogs{Off: true, SkipStatic: true} }); err == nil || !strings.Contains(err.Error(), "skip_static") {
		t.Fatalf("off with skip: %v", err)
	}
	check("refused off with skip keeps the file", &SiteLogs{File: "json", Unbuffered: true}, shared+";", own+";")
	c.mustUpdate(id, func(s *Site) { s.Spec.Logs = &SiteLogs{Off: true} })
	check("off", &SiteLogs{Off: true}, "access_log off;")
	c.mustUpdate(id, func(s *Site) { s.Spec.Logs = &SiteLogs{SkipStatic: true, File: "combined"} })
	check("skip again", &SiteLogs{SkipStatic: true, File: "combined"}, shared+cond+";", "access_log "+filepath.Join(logs, "sites", "docs.access.log")+" combined buffer=32k flush=1s"+cond+";")
	c.fileEdit(id, func(s string) string { return strings.ReplaceAll(s, cond, "") })
	check("if= removed by hand", &SiteLogs{File: "combined"}, shared+";", "access_log "+filepath.Join(logs, "sites", "docs.access.log")+" combined buffer=32k flush=1s;")
	c.mustUpdate(id, func(s *Site) { s.Spec.Logs = nil })
	check("back to defaults", nil)
	c.mustUpdate(app, func(s *Site) { s.Spec.Logs = &SiteLogs{SkipStatic: true} })
	if app := c.disk("app"); !strings.Contains(app, statsLogStatic) || strings.Contains(app, statsLog) {
		t.Fatalf("proxy site with skip needs one stats line that also counts static:\n%s", app)
	}
}

func TestSkipStaticRefused(t *testing.T) {
	c := newScene(t)
	for _, s := range []Site{
		{Name: "go", Type: TypeRedirect, Enabled: true, Spec: Spec{Domains: []string{"go.test"}, Redirect: &Redirect{URL: "https://example.com"}}},
		func() Site {
			s := staticSite("raw")
			s.Spec.Custom = "server {\n    listen 80;\n    server_name raw.test;\n}"
			return s
		}(),
	} {
		id := c.create(s)
		if err := c.update(id, sudoOpts, func(s *Site) { s.Spec.Logs = &SiteLogs{SkipStatic: true} }); err == nil || !strings.Contains(err.Error(), "skip_static") {
			t.Fatalf("%s: %v", s.Name, err)
		}
	}
}

func TestStaticLogMap(t *testing.T) {
	c := newScene(t)
	s := staticSite("docs")
	s.Spec.Logs = &SiteLogs{SkipStatic: true}
	c.create(s)
	var pattern string
	for l := range strings.SplitSeq(c.common(), "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, `"~*`) && strings.HasSuffix(l, `" 0;`) {
			pattern = strings.TrimSuffix(strings.TrimPrefix(l, `"~*`), `" 0;`)
		}
	}
	re := regexp.MustCompile("(?i)" + pattern)
	for key, skip := range map[string]bool{
		"GET 200 |0|/app.css":                 true,
		"HEAD 304 on||/a/b/app.min.JS":        true,
		"GET 206 ||/video.mp4":                true,
		"GET 200 ||/font.woff2":               true,
		"GET 200 ||/photo.jpeg":               true,
		"GET 200 ||/app.css?":                 false,
		"GET 404 ||/app.css":                  false,
		"GET 500 ||/app.css":                  false,
		"POST 200 ||/app.css":                 false,
		"GET 200 r1:block||/app.css":          false,
		"GET 200 challenge:challenge||/a.css": true,
		"GET 200 r1:limit||/a.css":            true,
		"GET 200 r1:limit:pow||/a.css":        true,
		"GET 304 r1:allow||/a.css":            true,
		"GET 200 r1:limit:log||/a.css":        false,
		"GET 200 r1:allow:log||/a.css":        false,
		"GET 200 r1:challenge:log||/a.css":    false,
		"GET 200 edge:ban||/a.css":            false,
		"GET 200 r1:limitx||/a.css":           false,
		"GET 200 limit:limit:log||/app.css":   false,
		"GET 200 on|1|/.env.css":              false,
		"GET 200 ||/index.html":               false,
		"GET 200 ||/api/data.json":            false,
		"GET 200 ||/app.css/":                 false,
		"GET 200 ||/app.css\n":                false,
		"GET 2000 ||/app.css":                 false,
		"GET 200 ||/robots.txt":               false,
	} {
		if re.MatchString(key) != skip {
			t.Errorf("%q: skip %v", key, !skip)
		}
	}
}
