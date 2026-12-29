package sites

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store/db"
	"pgregory.net/rapid"
)

func (c *confScene) checkMain(sni bool) {
	c.t.Helper()
	conf, err := c.svc.edge.Conf(c.ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	if len(conf.Drift) != 0 {
		c.t.Fatalf("main configuration drift %v", conf.Drift)
	}
	onSocket := strings.Contains(conf.Content, "/https.sock ssl default_server proxy_protocol;")
	onPort := strings.Contains(conf.Content, "listen 443 ssl default_server")
	if onSocket != sni || onPort == sni {
		c.t.Fatalf("https default server with sni %v: socket %v, port %v", sni, onSocket, onPort)
	}
}

type editMachine struct {
	c       *confScene
	id      string
	stream  string
	counter int
	hand    string
	edited  map[string]bool
}

func (m *editMachine) edit(fn func(*Site)) {
	m.c.mustUpdate(m.id, fn)
}

func (m *editMachine) site(t *rapid.T) *Site {
	site, err := m.c.svc.Get(m.c.ctx, m.id)
	if err != nil {
		t.Fatal(err)
	}
	return site
}

func (m *editMachine) next(prefix string) string {
	m.counter++
	return fmt.Sprintf("%s%d", prefix, m.counter)
}

func (m *editMachine) actions() map[string]func(*rapid.T) {
	return map[string]func(*rapid.T){
		"addHeader": func(t *rapid.T) {
			name := m.next("X-H")
			value := rapid.SampledFrom([]string{"1", "b c", "a;b"}).Draw(t, "value")
			m.edit(func(s *Site) { s.Spec.Headers = append(s.Spec.Headers, Header{Name: name, Value: value}) })
		},
		"changeHeader": func(t *rapid.T) {
			n := len(m.site(t).Spec.Headers)
			if n == 0 {
				t.Skip("no headers")
			}
			i := rapid.IntRange(0, n-1).Draw(t, "header")
			value := m.next("v")
			m.edit(func(s *Site) { s.Spec.Headers[i].Value = value })
		},
		"dropHeader": func(t *rapid.T) {
			n := len(m.site(t).Spec.Headers)
			if n == 0 {
				t.Skip("no headers")
			}
			i := rapid.IntRange(0, n-1).Draw(t, "header")
			m.edit(func(s *Site) { s.Spec.Headers = slices.Delete(s.Spec.Headers, i, i+1) })
		},
		"handHeader": func(t *rapid.T) {
			site := m.site(t)
			headers := site.Spec.Headers
			if len(headers) == 0 || site.Spec.Maintenance {
				t.Skip("no served headers")
			}
			h := headers[rapid.IntRange(0, len(headers)-1).Draw(t, "header")]
			if strings.ContainsAny(h.Value, " ;") {
				t.Skip("quoted value")
			}
			directive := `add_header ` + h.Name + ` "` + h.Value + `"`
			if !strings.Contains(m.c.config(m.id).Content, directive) {
				t.Skip("directive is not in the file")
			}
			value := m.next("hand")
			m.c.hand(m.id, directive, `add_header `+h.Name+` "`+value+`"`)
			if !slices.ContainsFunc(m.site(t).Spec.Headers, func(x Header) bool { return x.Name == h.Name && x.Value == value }) {
				t.Fatalf("hand edit of %s is not read back: %+v", h.Name, m.site(t).Spec.Headers)
			}
		},
		"toggleTLS": func(t *rapid.T) {
			m.edit(func(s *Site) {
				if s.Spec.TLS == nil {
					s.Spec.TLS = &TLS{Certificate: testCert}
				} else {
					s.Spec.TLS = nil
				}
			})
		},
		"tlsOption": func(t *rapid.T) {
			if m.site(t).Spec.TLS == nil {
				t.Skip("no tls")
			}
			option := rapid.SampledFrom([]string{"hsts", "http3", "keep", "modern"}).Draw(t, "option")
			m.edit(func(s *Site) {
				switch option {
				case "hsts":
					s.Spec.TLS.HSTS = !s.Spec.TLS.HSTS
				case "http3":
					s.Spec.TLS.HTTP3 = !s.Spec.TLS.HTTP3
				case "keep":
					s.Spec.TLS.KeepHTTP = !s.Spec.TLS.KeepHTTP
				case "modern":
					if s.Spec.TLS.Profile == "" {
						s.Spec.TLS.Profile = "modern"
					} else {
						s.Spec.TLS.Profile = ""
					}
				}
			})
		},
		"alias": func(t *rapid.T) {
			m.edit(func(s *Site) {
				if len(s.Spec.Domains) > 1 {
					s.Spec.Domains = s.Spec.Domains[:1]
					s.Spec.Canonical = ""
					return
				}
				s.Spec.Domains = append(s.Spec.Domains, "www.example.com")
				s.Spec.Canonical = "example.com"
			})
		},
		"addRoute": func(t *rapid.T) {
			path := "/" + m.next("r") + "/"
			kind := rapid.SampledFrom([]string{"proxy", "https", "fastcgi"}).Draw(t, "kind")
			m.edit(func(s *Site) {
				loc := Location{Path: path, Action: "proxy", Upstream: "app", ProxyTuning: ProxyTuning{ReadTimeout: 30}}
				switch kind {
				case "https":
					loc = Location{Path: path, Action: "proxy", Upstream: "app", HTTPS: true, Host: "api.example.com", StripPrefix: true}
				case "fastcgi":
					loc = Location{Path: path, Action: "fastcgi", Upstream: "app"}
				}
				s.Spec.Locations = append(s.Spec.Locations, loc)
			})
		},
		"regexRoute": func(t *rapid.T) {
			path := `\.` + m.next("x") + `$`
			m.edit(func(s *Site) {
				s.Spec.Locations = append(s.Spec.Locations, Location{Path: path, Match: "regex", Action: "fastcgi", Upstream: "app"})
			})
		},
		"protectedRoute": func(t *rapid.T) {
			path := "/" + m.next("p") + "/"
			m.edit(func(s *Site) {
				s.Spec.Locations = append(s.Spec.Locations, Location{Path: path, Action: "inherit", Access: &Access{Rules: []AccessRule{{Action: "deny", Source: "all"}}}})
			})
		},
		"routeAction": func(t *rapid.T) {
			var prefix []int
			for i, l := range m.site(t).Spec.Locations {
				if l.Match == "" || l.Match == "prefix" {
					prefix = append(prefix, i)
				}
			}
			if len(prefix) == 0 {
				t.Skip("no path routes")
			}
			i := rapid.SampledFrom(prefix).Draw(t, "route")
			m.edit(func(s *Site) {
				l := &s.Spec.Locations[i]
				if l.Action == "inherit" {
					*l = Location{Path: l.Path, Action: "proxy", Upstream: "app"}
					return
				}
				*l = Location{Path: l.Path, Action: "inherit"}
			})
		},
		"handRoute": func(t *rapid.T) {
			var paths []string
			for _, l := range m.site(t).Spec.Locations {
				if l.Match == "" || l.Match == "prefix" {
					paths = append(paths, l.Path)
				}
			}
			if len(paths) == 0 {
				t.Skip("no path routes")
			}
			p := rapid.SampledFrom(paths).Draw(t, "route")
			content := m.c.config(m.id).Content
			head := "    location " + p + " {\n"
			if !strings.Contains(content, head) {
				head = "        location " + p + " {\n"
			}
			if !strings.Contains(content, head) || strings.Contains(content, "# own "+p) {
				t.Skip("no block or already edited")
			}
			m.c.hand(m.id, head, head+"        # own "+p+"\n        add_header X-Own-"+strings.Trim(p, "/")+" 1;\n")
			if m.edited == nil {
				m.edited = map[string]bool{}
			}
			m.edited[p] = true
		},
		"routeAccess": func(t *rapid.T) {
			var prefix []int
			for i, l := range m.site(t).Spec.Locations {
				if (l.Match == "" || l.Match == "prefix") && l.Action == "inherit" {
					prefix = append(prefix, i)
				}
			}
			if len(prefix) == 0 {
				t.Skip("no inherit routes")
			}
			i := rapid.SampledFrom(prefix).Draw(t, "route")
			m.edit(func(s *Site) {
				if s.Spec.Locations[i].Access != nil {
					s.Spec.Locations[i].Access = nil
					return
				}
				s.Spec.Locations[i].Access = &Access{Rules: []AccessRule{{Action: "allow", Source: "10.0.0.0/8"}, {Action: "deny", Source: "all"}}}
			})
		},
		"dropRoute": func(t *rapid.T) {
			n := len(m.site(t).Spec.Locations)
			if n == 0 {
				t.Skip("no routes")
			}
			i := rapid.IntRange(0, n-1).Draw(t, "route")
			if m.edited[m.site(t).Spec.Locations[i].Path] {
				t.Skip("the route block holds a hand edit")
			}
			m.edit(func(s *Site) { s.Spec.Locations = slices.Delete(s.Spec.Locations, i, i+1) })
		},
		"compression": func(t *rapid.T) {
			m.edit(func(s *Site) { s.Spec.Compression = !s.Spec.Compression })
		},
		"bodySize": func(t *rapid.T) {
			size := rapid.SampledFrom([]string{"", "20m", "1g"}).Draw(t, "size")
			m.edit(func(s *Site) { s.Spec.MaxBodySize = size })
		},
		"cache": func(t *rapid.T) {
			m.edit(func(s *Site) {
				if s.Spec.Cache == nil {
					s.Spec.Cache = &Cache{TTL: 60, StatusHeader: true}
				} else {
					s.Spec.Cache = nil
				}
			})
		},
		"access": func(t *rapid.T) {
			m.edit(func(s *Site) {
				if s.Spec.Access == nil {
					s.Spec.Access = &Access{Rules: []AccessRule{{Action: "deny", Source: "10.99.0.0/16"}}}
				} else {
					s.Spec.Access = nil
				}
			})
		},
		"accessRules": func(t *rapid.T) {
			rules := rapid.Permutation([]AccessRule{{Action: "allow", Source: "10.0.0.0/8"}, {Action: "deny", Source: "10.99.0.0/16"}, {Action: "deny", Source: "10.98.0.0/16"}}).Draw(t, "rules")
			n := rapid.IntRange(1, len(rules)).Draw(t, "count")
			m.edit(func(s *Site) {
				s.Spec.Access = &Access{Rules: append(rules[:n:n], AccessRule{Action: "deny", Source: "all"})}
			})
		},
		"swapRegexRoutes": func(t *rapid.T) {
			var regex []int
			for i, l := range m.site(t).Spec.Locations {
				if l.Match == "regex" {
					regex = append(regex, i)
				}
			}
			if len(regex) < 2 {
				t.Skip("fewer than two regex routes")
			}
			a, b := regex[0], regex[len(regex)-1]
			m.edit(func(s *Site) { s.Spec.Locations[a], s.Spec.Locations[b] = s.Spec.Locations[b], s.Spec.Locations[a] })
		},
		"security": func(t *rapid.T) {
			m.edit(func(s *Site) {
				if len(s.Spec.Security) == 0 {
					s.Spec.Security = []string{"nosniff", "csp"}
				} else {
					s.Spec.Security = nil
				}
			})
		},
		"requestHeaders": func(t *rapid.T) {
			name := rapid.SampledFrom([]string{"", "X-Trace-Id"}).Draw(t, "name")
			country := rapid.Bool().Draw(t, "country")
			m.edit(func(s *Site) {
				s.Spec.Request = nil
				if name != "" || country {
					s.Spec.Request = []RequestHeader{{Kind: "request_id", Name: name}}
				}
				if country {
					s.Spec.Request = append(s.Spec.Request, RequestHeader{Kind: "country"})
				}
			})
		},
		"realIP": func(t *rapid.T) {
			if m.stream != "" {
				t.Skip("real ip cannot be combined with SNI passthrough")
			}
			m.edit(func(s *Site) {
				if s.Spec.RealIP == nil {
					s.Spec.RealIP = &RealIP{Source: "custom", Ranges: []string{"10.0.0.0/8"}}
				} else {
					s.Spec.RealIP = nil
				}
			})
		},
		"logs": func(t *rapid.T) {
			file := rapid.SampledFrom([]string{"", "json", "combined"}).Draw(t, "file")
			skip := rapid.Bool().Draw(t, "skip")
			m.edit(func(s *Site) {
				s.Spec.Logs = nil
				if file != "" || skip {
					s.Spec.Logs = &SiteLogs{File: file, SkipStatic: skip}
				}
			})
		},
		"maintenance": func(t *rapid.T) {
			if len(m.edited) > 0 {
				t.Skip("a route block holds a hand edit")
			}
			m.edit(func(s *Site) { s.Spec.Maintenance = !s.Spec.Maintenance })
		},
		"ownErrors": func(t *rapid.T) {
			m.edit(func(s *Site) { s.Spec.OwnErrors = !s.Spec.OwnErrors })
		},
		"enabled": func(t *rapid.T) {
			m.edit(func(s *Site) { s.Enabled = !s.Enabled })
		},
		"unchangedSave": func(t *rapid.T) {
			before := m.c.file(m.id).Conf
			m.edit(func(*Site) {})
			if after := m.c.file(m.id).Conf; after != before {
				t.Fatalf("save without changes rewrote the file:\n%s\n---\n%s", before, after)
			}
		},
		"reviewedSave": func(t *rapid.T) {
			site, file := m.site(t), m.c.file(m.id).Conf
			generator := rapid.Bool().Draw(t, "generator")
			name := m.next("X-D")
			run := func(o Options) (*Result, error) {
				if generator {
					return m.c.svc.ApplyGenerator(m.c.ctx, m.id, o)
				}
				next := *site
				next.Spec.Headers = append(slices.Clone(site.Spec.Headers), Header{Name: name, Value: "1"})
				return m.c.svc.Update(m.c.ctx, m.id, next, o)
			}
			dry, err := run(Options{Actor: "test", DryRun: true, Base: site.UpdatedAt})
			if err != nil {
				t.Fatalf("dry run: %v", err)
			}
			after := m.site(t)
			if !dry.Site.UpdatedAt.Equal(site.UpdatedAt) || !after.UpdatedAt.Equal(site.UpdatedAt) || m.c.file(m.id).Conf != file {
				t.Fatalf("dry run replied %v, stored %v -> %v, file kept %v", dry.Site.UpdatedAt, site.UpdatedAt, after.UpdatedAt, m.c.file(m.id).Conf == file)
			}
			if _, err := run(Options{Actor: "test", Base: dry.Site.UpdatedAt}); err != nil {
				t.Fatalf("save with the dry run's updated_at: %v", err)
			}
		},
		"restart": func(t *rapid.T) {
			before := m.c.file(m.id).Conf
			if err := m.c.svc.Rebase(m.c.ctx); err != nil {
				t.Fatal(err)
			}
			if after := m.c.file(m.id).Conf; after != before {
				t.Fatalf("restart rewrote the file:\n%s\n---\n%s", before, after)
			}
		},
		"passthrough": func(t *rapid.T) {
			if m.stream != "" {
				if _, err := m.c.svc.Delete(m.c.ctx, m.stream, sudoOpts); err != nil {
					t.Fatal(err)
				}
				m.stream = ""
				return
			}
			if m.c.spec(m.id).RealIP != nil {
				t.Skip("real ip cannot be combined with SNI passthrough")
			}
			m.stream = m.c.create(Site{Name: "git", Type: TypeStream, Enabled: true, Spec: Spec{
				Domains:   []string{"git.example.com"},
				Upstreams: []Upstream{{Name: "b", Servers: []Server{{Address: "10.0.0.2:443"}}}},
				Stream:    &Stream{Passthrough: true, Upstream: "b"},
			}})
		},
		"rollback": func(t *rapid.T) {
			rows, err := m.c.svc.edge.Versions(m.c.ctx, "", 100)
			if err != nil {
				t.Fatal(err)
			}
			last := slices.IndexFunc(rows, func(r db.ListConfigVersionsRow) bool { return r.ID == m.hand })
			if last < 1 {
				t.Skip("no older version with the hand edit")
			}
			id := rows[rapid.IntRange(1, last).Draw(t, "version")].ID
			dry, err := m.c.svc.Rollback(m.c.ctx, id, Options{Actor: "test", Sudo: true, DryRun: true})
			if err != nil {
				t.Fatalf("dry run %s: %v", id, err)
			}
			res, err := m.c.svc.Rollback(m.c.ctx, id, sudoOpts)
			if err != nil {
				t.Fatalf("rollback %s: %v", id, err)
			}
			for _, notes := range [][]string{dry.Notes, res.Notes} {
				if slices.ContainsFunc(notes, func(n string) bool { return strings.Contains(n, "main configuration was kept") }) {
					t.Fatalf("rollback %s kept the main configuration: %v", id, notes)
				}
			}
			m.stream = ""
			list, err := m.c.svc.List(m.c.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if i := slices.IndexFunc(list, func(s Site) bool { return s.Name == "git" }); i >= 0 {
				m.stream = list[i].ID
			}
		},
		"": func(t *rapid.T) {
			m.c.checkHand(m.id, "app")
			site, content := *m.site(t), m.c.config(m.id).Content
			checkGuardedPaths(t, site, content)
			checkRuleOrder(t, site, content)
			if _, ok := unguardedFastCGI("app", content); !ok {
				t.Fatalf("a FastCGI route runs PHP from upload folders:\n%s", content)
			}
			for _, l := range site.Spec.Locations {
				if h := "add_header X-Own-" + strings.Trim(l.Path, "/") + " 1;"; strings.Count(content, "# own "+l.Path) != strings.Count(content, h) || strings.Count(content, h) > 1 {
					t.Fatalf("hand edit of %s lost or doubled:\n%s", l.Path, content)
				}
			}
			m.c.checkMain(m.stream != "")
		},
	}
}

func checkRuleOrder(t *rapid.T, site Site, content string) {
	t.Helper()
	f := parsed(t, content)
	var rules, want, regex, routes []string
	for _, n := range serverBlock(f) {
		switch {
		case n.Name == "allow" || n.Name == "deny":
			rules = append(rules, n.Name+" "+arg(n))
		case regexLocation(n):
			regex = append(regex, n.Values()[1])
		}
	}
	if site.Spec.Access != nil {
		for _, r := range site.Spec.Access.Rules {
			want = append(want, r.Action+" "+r.Source)
		}
	}
	if !slices.Equal(rules, want) {
		t.Fatalf("access rules %v, settings %v:\n%s", rules, want, content)
	}
	for _, l := range site.Spec.Locations {
		if l.Match == "regex" && !site.Spec.Maintenance {
			routes = append(routes, l.Path)
		}
	}
	if !slices.Equal(regex, routes) {
		t.Fatalf("regex routes %v, settings %v:\n%s", regex, routes, content)
	}
}

func TestConfRandomEdits(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		c := newScene(t)
		c.t = rt
		id := c.create(proxySite("app", "example.com"))
		c.hand(id, "    server_name example.com;\n", "    server_name example.com;\n"+handEdit)
		c.checkHand(id, "app")
		m := &editMachine{c: c, id: id, hand: c.svc.edge.CurrentVersion()}
		rt.Repeat(m.actions())
	})
}
