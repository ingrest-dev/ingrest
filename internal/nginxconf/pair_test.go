package nginxconf

import (
	"strings"
	"testing"
)

type pairSite struct {
	domain     string
	https, def bool
	body       string
}

func (s pairSite) render(in string) string {
	var b strings.Builder
	w := func(lines ...string) {
		for _, l := range lines {
			b.WriteString(in + l + "\n")
		}
	}
	d := ""
	if s.def {
		d = " default_server"
	}
	w("server {")
	if s.https {
		w("    listen 443 ssl"+d+";", "    listen [::]:443 ssl"+d+";")
	} else {
		w("    listen 80" + d + ";")
	}
	w("    # field: spec.domains", "    server_name "+s.domain+";")
	w("    # field: spec.max_body", "    client_max_body_size "+s.body+";")
	w("    set $ingrest_site app;", "    access_log /var/log/app.log;", "    add_header X-Site app;")
	w("    # field: spec.proxy", "    location / {", "        proxy_pass http://app;", "    }", "}")
	if s.https {
		w("# field: spec.tls", "server {", "    listen 80;", "    server_name "+s.domain+";", "    location / {",
			"        return 301 https://$host$request_uri;", "    }", "}")
	}
	return b.String()
}

func indented(text, in string) string {
	lines := strings.SplitAfter(text, "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = in + l
		}
	}
	return strings.Join(lines, "")
}

type ownLayout struct {
	own    string
	before bool
	nested bool
}

func (l ownLayout) indent() string {
	if l.nested {
		return "    "
	}
	return ""
}

func (l ownLayout) wrap(s pairSite) string {
	body := s.render(l.indent())
	if l.nested {
		return "http {\n" + body + "}\n"
	}
	return body
}

func (l ownLayout) start(s pairSite) string {
	own, body := indented(l.own, l.indent()), StripMarkers(s.render(l.indent()))
	if l.before {
		body = own + body
	} else {
		body += own
	}
	if l.nested {
		return "http {\n" + body + "}\n"
	}
	return body
}

const (
	ownTwin    = "server {\n    listen 8081;\n    location / {\n        proxy_pass http://app;\n    }\n}\n"
	ownCopy    = "server {\n    listen 80;\n    server_name a.test;\n    client_max_body_size 1k;\n    location / {\n        proxy_pass http://app;\n    }\n}\n"
	ownDefault = "server {\n    listen 8443 default_server;\n    return 444;\n}\n"
)

func checkOwn(t *testing.T, step string, l ownLayout, conf *File, base string) {
	t.Helper()
	own := indented(l.own, l.indent())
	got := conf.String()
	if strings.Count(got, own) != 1 {
		t.Fatalf("%s: own server changed\n%s", step, got)
	}
	bf := mustParse(t, base)
	if !Same(strings.Replace(got, own, "", 1), base) {
		t.Fatalf("%s: file does not follow the render\n%s\n--- render\n%s", step, got, StripMarkers(base))
	}
	if d := Drift(conf, bf); len(d) > 0 {
		t.Fatalf("%s: drift %v\n%s", step, d, got)
	}
	extra := Extra(conf, bf)
	if len(extra) != 1 || !strings.HasPrefix(extra[0].Text, "server") {
		t.Fatalf("%s: extra %v, want the own server once\n%s", step, extra, got)
	}
	var ownNode, name *Node
	Walk(conf.Nodes, func(n *Node) bool {
		switch {
		case !isServer(n):
			return true
		case strings.Contains(own, conf.Text(n)):
			ownNode = Find(n.Block, "listen")
		case Find(n.Block, "client_max_body_size") != nil:
			name = Find(n.Block, "server_name")
		}
		return false
	})
	if b := BaseOf(conf, bf, ownNode); b != nil {
		t.Fatalf("%s: own server line maps to %q", step, bf.Text(b))
	}
	if b := BaseOf(conf, bf, name); b == nil || bf.Tag(b) != "spec.domains" {
		t.Fatalf("%s: generated server_name maps to %v", step, b)
	}
	rebased, err := Rebase(conf, bf, func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if rebased.String() != got {
		t.Fatalf("%s: rebase onto the same render changed the file\n%s\n---\n%s", step, got, rebased)
	}
}

func TestPatchOwnServer(t *testing.T) {
	chain := []struct {
		step string
		edit func(*pairSite)
	}{
		{"body", func(s *pairSite) { s.body = "20m" }},
		{"domain", func(s *pairSite) { s.domain = "b.test" }},
		{"https on", func(s *pairSite) { s.https = true }},
		{"domain and body", func(s *pairSite) { s.domain, s.body = "c.test", "30m" }},
		{"default server on", func(s *pairSite) { s.def = true }},
		{"https off", func(s *pairSite) { s.https = false }},
		{"https on again", func(s *pairSite) { s.https = true }},
		{"default off, first domain", func(s *pairSite) { s.def, s.https, s.domain = false, false, "a.test" }},
		{"body back", func(s *pairSite) { s.body = "10m" }},
	}
	owns := map[string]string{"twin": ownTwin, "copy": ownCopy, "default": ownDefault}
	for name, own := range owns {
		for _, before := range []bool{true, false} {
			for _, nested := range []bool{false, true} {
				l := ownLayout{own: own, before: before, nested: nested}
				t.Run(name+map[bool]string{true: "/before", false: "/after"}[before]+map[bool]string{true: "/http", false: "/top"}[nested], func(t *testing.T) {
					s := pairSite{domain: "a.test", body: "10m"}
					base := l.wrap(s)
					conf := mustParse(t, l.start(s))
					checkOwn(t, "start", l, conf, base)
					for _, c := range chain {
						c.edit(&s)
						next := l.wrap(s)
						res, err := PatchHold(conf, mustParse(t, base), mustParse(t, next), false)
						if err != nil {
							t.Fatal(err)
						}
						if len(res.Conflicts) > 0 {
							t.Fatalf("%s: conflicts %v\n%s", c.step, res.Conflicts, res.File)
						}
						if res.Base.String() != next {
							t.Fatalf("%s: base kept unapplied lines\n%s", c.step, res.Base)
						}
						conf, base = mustParse(t, res.File.String()), next
						checkOwn(t, c.step, l, conf, base)
					}
				})
			}
		}
	}
}

func TestPatchFindsHandEditedServer(t *testing.T) {
	s := pairSite{domain: "a.test", body: "10m"}
	cases := []struct {
		name, from, to string
		edit           func(*pairSite)
		want           []string
	}{
		{
			"reuseport", "listen 80;", "listen 80 reuseport;", func(s *pairSite) { s.domain = "b.test" },
			[]string{"listen 80 reuseport;", "server_name b.test;"},
		},
		{
			"listen", "listen 80;", "listen 8080;", func(s *pairSite) { s.body = "20m" },
			[]string{"listen 8080;", "client_max_body_size 20m;"},
		},
		{
			"server_name", "server_name a.test;", "server_name a.test www.a.test;", func(s *pairSite) { s.body = "20m" },
			[]string{"server_name a.test www.a.test;", "client_max_body_size 20m;"},
		},
	}
	for _, c := range cases {
		for _, before := range []bool{true, false} {
			t.Run(c.name+map[bool]string{true: "/before", false: "/after"}[before], func(t *testing.T) {
				gen := strings.Replace(StripMarkers(s.render("")), c.from, c.to, 1)
				conf := gen + ownTwin
				if before {
					conf = ownTwin + gen
				}
				n := s
				c.edit(&n)
				res := patch(t, conf, s.render(""), n.render(""), false)
				got := res.File.String()
				if len(res.Conflicts) > 0 {
					t.Fatalf("conflicts %v\n%s", res.Conflicts, got)
				}
				if !strings.Contains(got, ownTwin) {
					t.Fatalf("own server changed\n%s", got)
				}
				for _, w := range c.want {
					if !strings.Contains(strings.Replace(got, ownTwin, "", 1), w) {
						t.Fatalf("missing %q in the generated server\n%s", w, got)
					}
				}
			})
		}
	}
}

func TestPatchPairingAfterIdentChange(t *testing.T) {
	base := "server {\n    listen 80;\n    server_name a.test;\n    gzip on;\n}\n"
	next := "server {\n    listen 443 ssl;\n    listen [::]:443 ssl;\n    server_name b.test;\n    gzip off;\n    http2 on;\n}\n"
	own := "server {\n    listen 81;\n    server_name a.test;\n    gzip on;\n}\n"
	for _, conf := range []string{own + base, base + own} {
		res := patch(t, conf, base, next, false)
		if len(res.Conflicts) > 0 || !Same(strings.Replace(res.File.String(), own, "", 1), next) || !strings.Contains(res.File.String(), own) {
			t.Fatalf("conflicts %v\n%s", res.Conflicts, res.File)
		}
	}
}

func TestPatchGeneratedServerDeletedByHand(t *testing.T) {
	const own = "server {\n    listen 8081;\n    server_name own.test;\n    location / {\n        return 200;\n    }\n}\n"
	s := pairSite{domain: "a.test", body: "10m"}
	steps := []func(*pairSite){
		func(s *pairSite) { s.body, s.domain = "20m", "b.test" },
		func(s *pairSite) { s.domain = "c.test" },
		func(s *pairSite) { s.https = true },
		func(s *pairSite) { s.def = true },
	}
	for _, force := range []bool{false, true} {
		conf, base := own, s.render("")
		n := s
		for i, edit := range steps {
			edit(&n)
			next := n.render("")
			res := patch(t, conf, base, next, force)
			got := res.File.String()
			if strings.Count(got, own) != 1 {
				t.Fatalf("force %v step %d: own server changed\n%s", force, i, got)
			}
			if !force {
				if !strings.HasPrefix(got, own) {
					t.Fatalf("step %d: conflicts %v\n%s", i, res.Conflicts, got)
				}
				continue
			}
			if len(res.Conflicts) > 0 || !Same(strings.Replace(got, own, "", 1), next) {
				t.Fatalf("step %d: conflicts %v, file does not follow the render\n%s\n--- render\n%s", i, res.Conflicts, got, StripMarkers(next))
			}
			conf, base = got, next
		}
	}
}

func TestPatchDefaultServerClash(t *testing.T) {
	const own = "server {\n    listen 80 default_server;\n    return 404;\n}\n"
	s := pairSite{domain: "a.test", body: "10m"}
	n := s
	n.def = true
	for _, conf := range []string{own + StripMarkers(s.render("")), StripMarkers(s.render("")) + own} {
		for _, hold := range []bool{false, true} {
			patchFn := Patch
			if hold {
				patchFn = PatchHold
			}
			res, err := patchFn(mustParse(t, conf), mustParse(t, s.render("")), mustParse(t, n.render("")), false)
			if err != nil {
				t.Fatal(err)
			}
			got := res.File.String()
			if len(res.Conflicts) == 0 || got != conf {
				t.Fatalf("hold %v: conflicts %v, want the file kept\n%s", hold, res.Conflicts, got)
			}
			if hold && !Same(res.Base.String(), s.render("")) {
				t.Fatalf("held base moved on\n%s", res.Base)
			}
		}
	}
}

func TestRebaseOwnServer(t *testing.T) {
	s := pairSite{domain: "a.test", body: "10m"}
	n := s
	n.domain, n.body, n.https = "b.test", "20m", true
	for _, before := range []bool{true, false} {
		l := ownLayout{own: ownTwin, before: before}
		out, err := Rebase(mustParse(t, l.start(s)), mustParse(t, n.render("")), func(string) bool { return true })
		if err != nil {
			t.Fatal(err)
		}
		got := out.String()
		if strings.Count(got, ownTwin) != 1 {
			t.Fatalf("own server changed\n%s", got)
		}
		if d := Drift(out, mustParse(t, n.render(""))); len(d) > 0 {
			t.Fatalf("drift %v\n%s", d, got)
		}
	}
}
