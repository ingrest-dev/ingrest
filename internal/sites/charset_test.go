package sites

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
)

var staticCharset = regexp.MustCompile(`(\n    root [^\n]*;)\n    charset utf-8;`)

func args(n *nginxconf.Node) string {
	vs := make([]string, 0, len(n.Args))
	for _, a := range n.Args {
		vs = append(vs, a.Value)
	}
	return strings.Join(vs, " ")
}

func (c *confScene) charsets(id string) []string {
	c.t.Helper()
	f, err := nginxconf.ParseString(c.config(id).Content)
	if err != nil {
		c.t.Fatal(err)
	}
	var out []string
	var walk func(where string, nodes []*nginxconf.Node)
	walk = func(where string, nodes []*nginxconf.Node) {
		for _, n := range nodes {
			switch {
			case n.Name == "charset":
				out = append(out, where+"="+args(n))
			case n.Name == "location":
				walk(args(n), n.Block)
			case n.HasBlock:
				walk(n.Name, n.Block)
			}
		}
	}
	walk("", f.Nodes)
	slices.Sort(out)
	return out
}

func staticDocs() Site {
	return Site{Name: "docs", Type: TypeStatic, Enabled: true, Spec: Spec{
		Domains:   []string{"docs.test"},
		Root:      "public",
		Upstreams: []Upstream{{Name: "api", Servers: []Server{{Address: "127.0.0.1:9000"}}}},
		Locations: []Location{{Path: "/api/", Action: "proxy", Upstream: "api"}},
	}}
}

func TestStaticSitesSendUTF8(t *testing.T) {
	c := newScene(t)
	static := c.create(staticDocs())
	proxy := c.create(proxySite("app", "app.test"))
	want := func(step, id string, values ...string) {
		t.Helper()
		if got := c.charsets(id); strings.Join(got, "|") != strings.Join(values, "|") {
			t.Fatalf("%s: charset %q, want %q\n%s", step, got, values, c.config(id).Content)
		}
	}
	sudoForce := Options{Actor: "test", Sudo: true, Force: true}
	raw := func(opts Options, text string) func() {
		return func() {
			if err := c.update(static, opts, func(s *Site) { s.Spec.Raw = text }); err != nil {
				t.Fatal(err)
			}
		}
	}
	steps := []struct {
		name string
		do   func()
		want []string
	}{
		{"created", func() {}, []string{"/api/=off", "server=utf-8"}},
		{"compression", func() { c.mustUpdate(static, func(s *Site) { s.Spec.Compression = true }) }, []string{"/api/=off", "server=utf-8"}},
		{"inherit location", func() {
			c.mustUpdate(static, func(s *Site) {
				s.Spec.Locations = append(s.Spec.Locations, Location{Path: "/files/", Action: "inherit"}, Location{Path: "/php/", Action: "fastcgi", Upstream: "api"})
			})
		}, []string{"/api/=off", "/php/=off", "server=utf-8"}},
		{"listing", func() { c.mustUpdate(static, func(s *Site) { s.Spec.Static = &Static{Listing: true} }) }, []string{"/api/=off", "/php/=off", "server=utf-8"}},
		{"raw charset", raw(sudoOpts, "charset koi8-r;"), []string{"server=koi8-r"}},
		{"raw location only", raw(sudoOpts, "location /x/ {\n    charset windows-1251;\n}"), []string{"/api/=off", "/php/=off", "/x/=windows-1251", "server=utf-8"}},
		{"raw proxy location", raw(sudoOpts, "location /legacy/ {\n    proxy_pass http://127.0.0.1:9000;\n}"), nil},
		{"raw nested fastcgi", raw(sudoOpts, "location /old/ {\n    charset off;\n    location ~ \\.php$ {\n        fastcgi_pass 127.0.0.1:9001;\n    }\n}"), []string{"/api/=off", "/old/=off", "/php/=off", "server=utf-8"}},
		{"raw grpc", raw(sudoOpts, "location /grpc/ {\n    grpc_pass grpc://127.0.0.1:9002;\n}"), nil},
		{"raw passes with charset", raw(sudoOpts, "location /legacy/ {\n    charset off;\n    proxy_pass http://127.0.0.1:9000;\n}"), []string{"/api/=off", "/legacy/=off", "/php/=off", "server=utf-8"}},
		{"raw cleared", raw(sudoOpts, ""), []string{"/api/=off", "/php/=off", "server=utf-8"}},
		{"inherit dropped", func() { c.mustUpdate(static, func(s *Site) { s.Spec.Locations = s.Spec.Locations[:1] }) }, []string{"/api/=off", "server=utf-8"}},
		{"hand edit", func() { c.hand(static, "    charset utf-8;\n", "    charset koi8-r;\n") }, []string{"/api/=off", "server=koi8-r"}},
		{"update keeps hand edit", func() { c.mustUpdate(static, func(s *Site) { s.Spec.Static = &Static{SPA: true} }) }, []string{"/api/=off", "server=koi8-r"}},
		{"force keeps hand edit", func() {
			if err := c.update(static, forceOpts, func(s *Site) { s.Spec.Static = &Static{} }); err != nil {
				t.Fatal(err)
			}
		}, []string{"/api/=off", "server=koi8-r"}},
		{"raw over hand edit conflicts", func() {
			var ce *ConflictError
			if err := c.update(static, sudoOpts, func(s *Site) { s.Spec.Raw = "charset windows-1251;" }); !errors.As(err, &ce) {
				t.Fatalf("no conflict: %v", err)
			}
		}, []string{"/api/=off", "server=koi8-r"}},
		{"raw over hand edit forced", raw(sudoForce, "charset windows-1251;"), []string{"server=windows-1251"}},
		{"raw cleared again", raw(sudoOpts, ""), []string{"/api/=off", "server=utf-8"}},
		{"hand delete", func() { c.hand(static, "    charset utf-8;\n", "") }, []string{"/api/=off"}},
		{"update keeps it deleted", func() { c.mustUpdate(static, func(s *Site) { s.Spec.Compression = false }) }, []string{"/api/=off"}},
	}
	for _, st := range steps {
		st.do()
		want(st.name, static, st.want...)
		c.mustUpdate(proxy, func(s *Site) { s.Spec.Compression = !s.Spec.Compression })
		want(st.name+" proxy site", proxy)
	}
}

func TestStaticCharsetReachesOlderFiles(t *testing.T) {
	c := newScene(t)
	id := c.create(staticDocs())
	hand := c.create(Site{Name: "old", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"old.test"}, Root: "public"}})
	c.hand(hand, "    charset utf-8;\n", "    charset koi8-r;\n")
	for _, q := range []string{
		`UPDATE site_files SET gen = 'old', base = replace(replace(base, '    # field: conf
    charset utf-8;
', ''), '        charset off;
', '')`,
		`UPDATE site_files SET conf = replace(replace(conf, '    charset utf-8;
', ''), '        charset off;
', '')`,
	} {
		if _, err := c.svc.st.DB.ExecContext(c.ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.svc.Rebase(c.ctx); err != nil {
		t.Fatal(err)
	}
	if got := c.charsets(id); len(got) != 0 || !c.config(id).GeneratorUpdate {
		t.Fatalf("older file before an edit: charset %q, generator update %v", got, c.config(id).GeneratorUpdate)
	}
	c.mustUpdate(id, func(s *Site) { s.Spec.Compression = true })
	if got := c.charsets(id); len(got) != 0 || !c.config(id).GeneratorUpdate {
		t.Fatalf("older file after an edit: charset %q, generator update %v", got, c.config(id).GeneratorUpdate)
	}
	if _, err := c.svc.ApplyGenerator(c.ctx, id, plainOpts); err != nil {
		t.Fatal(err)
	}
	if got := c.charsets(id); strings.Join(got, "|") != "/api/=off|server=utf-8" || c.config(id).GeneratorUpdate {
		t.Fatalf("after the generator update: charset %q\n%s", got, c.config(id).Content)
	}
	var ce *ConflictError
	if _, err := c.svc.ApplyGenerator(c.ctx, hand, plainOpts); !errors.As(err, &ce) {
		t.Fatalf("hand charset under a generator update: %v", err)
	}
	if got := c.charsets(hand); strings.Join(got, "|") != "server=koi8-r" || !c.config(hand).GeneratorUpdate {
		t.Fatalf("refused generator update changed the file: charset %q", got)
	}
	if _, err := c.svc.ApplyGenerator(c.ctx, hand, forceOpts); err != nil {
		t.Fatal(err)
	}
	if got := c.charsets(hand); strings.Join(got, "|") != "server=utf-8" || c.config(hand).GeneratorUpdate {
		t.Fatalf("forced generator update: charset %q\n%s", got, c.config(hand).Content)
	}
}
