package sites

import (
	"slices"
	"strings"
	"testing"
)

func (c *confScene) wantOrder(id, step string, order ...string) {
	c.t.Helper()
	content := c.config(id).Content
	rest := content
	for _, l := range order {
		_, after, ok := strings.Cut(rest, l)
		if !ok {
			c.t.Fatalf("%s: want the order %q in\n%s", step, order, content)
		}
		rest = after
	}
	if d := drift(c.file(id)); len(d) > 0 {
		c.t.Fatalf("%s: drift %v", step, d)
	}
}

func (c *confScene) restart() {
	c.t.Helper()
	if err := c.svc.Rebase(c.ctx); err != nil {
		c.t.Fatal(err)
	}
}

func (c *confScene) handSwap(id, a, b string) {
	c.t.Helper()
	text := strings.NewReplacer(a, b, b, a).Replace(c.config(id).Content)
	if _, err := c.svc.SetConf(c.ctx, id, text, sudoOpts); err != nil {
		c.t.Fatal(err)
	}
}

func (c *confScene) mustUpdateSudo(id string, fn func(*Site)) {
	c.t.Helper()
	if err := c.update(id, sudoOpts, fn); err != nil {
		c.t.Fatal(err)
	}
}

func TestAccessOrderReplay(t *testing.T) {
	office, host, all := AccessRule{Action: "allow", Source: "10.0.0.0/8", Note: "office"}, AccessRule{Action: "deny", Source: "10.0.0.66"}, AccessRule{Action: "deny", Source: "all"}
	const officeLine, hostLine, allLine = "allow 10.0.0.0/8; # office", "deny 10.0.0.66;", "deny all;"
	for name, route := range map[string]bool{"site": false, "protected path": true} {
		t.Run(name, func(t *testing.T) {
			c := newScene(t)
			rules := func(s *Site) *[]AccessRule {
				if route {
					return &s.Spec.Locations[0].Access.Rules
				}
				return &s.Spec.Access.Rules
			}
			set := func(id string, r ...AccessRule) { c.mustUpdate(id, func(s *Site) { *rules(s) = r }) }
			check := func(id, step string, want []AccessRule, lines ...string) {
				t.Helper()
				c.wantOrder(id, step, lines...)
				c.restart()
				c.wantOrder(id, step+", restart", lines...)
				if s := c.spec(id); !slices.Equal(*rules(&Site{Spec: s}), want) {
					t.Fatalf("%s: saved rules %+v, want %+v", step, *rules(&Site{Spec: s}), want)
				}
			}
			s := proxySite("app", "example.com")
			if route {
				s.Spec.Locations = []Location{{Path: "/admin/", Match: "prefix", Action: "inherit", Access: &Access{}}}
			} else {
				s.Spec.Access = &Access{}
			}
			*rules(&s) = []AccessRule{office, host, all}
			id := c.create(s)
			set(id, host, office, all)
			check(id, "swap", []AccessRule{host, office, all}, hostLine, officeLine, allLine)
			c.hand(id, "    server_name example.com;\n", "    server_name example.com;\n    # own line\n")
			set(id, office, host, all)
			check(id, "swap after a hand edit", []AccessRule{office, host, all}, "# own line", officeLine, hostLine, allLine)
			c.handSwap(id, officeLine, hostLine)
			check(id, "swap by hand", []AccessRule{host, office, all}, hostLine, officeLine, allLine)
			second := AccessRule{Action: "deny", Source: "10.0.0.67"}
			set(id, office, second, host, all)
			check(id, "swap and add", []AccessRule{office, second, host, all}, officeLine, "deny 10.0.0.67;", hostLine, allLine)
			set(id, host, all)
			check(id, "drop", []AccessRule{host, all}, hostLine, allLine)
		})
	}
}

func TestRegexRouteOrderReplay(t *testing.T) {
	c := newScene(t)
	s := proxySite("app", "example.com")
	open, closed := Location{Path: "^/files/", Match: "regex", Action: "proxy", Upstream: "app"}, Location{Path: `\.key$`, Match: "regex", Action: "inherit", Access: &Access{Rules: []AccessRule{{Action: "deny", Source: "all"}}}}
	s.Spec.Locations = []Location{open, {Path: "/admin/", Match: "prefix", Action: "inherit"}, closed}
	s.Spec.Raw = "location ~ ^/x {\n    return 403;\n}\nlocation ~ ^/x/y {\n    return 404;\n}"
	id := c.create(s)
	openLine, closedLine := `location ~ "^/files/"`, `location ~ "\\.key$"`
	order := func(step string) {
		t.Helper()
		for _, again := range []string{"", ", restart"} {
			f := parsed(t, c.config(id).Content)
			for _, block := range [][]*node{serverBlock(f), locationNode(f, Location{Path: "/admin/"}).Block} {
				var got []string
				for _, n := range block {
					if regexLocation(n) {
						got = append(got, n.Values()[1])
					}
				}
				want := []string{}
				for _, l := range c.spec(id).Locations {
					if l.Match == "regex" {
						want = append(want, l.Path)
					}
				}
				for _, n := range parsed(t, c.spec(id).Raw).Nodes {
					want = append(want, n.Values()[1])
				}
				if !slices.Equal(got, want) {
					t.Fatalf("%s%s: blocks %q, settings %q", step, again, got, want)
				}
			}
			if d := drift(c.file(id)); len(d) > 0 {
				t.Fatalf("%s%s: drift %v", step, again, d)
			}
			c.restart()
		}
	}
	order("create")
	c.mustUpdate(id, func(s *Site) { slices.Reverse(s.Spec.Locations) })
	c.wantOrder(id, "swap routes", closedLine, openLine)
	order("swap routes")
	c.mustUpdateSudo(id, func(s *Site) {
		s.Spec.Raw = "location ~ ^/x/y {\n    return 404;\n}\nlocation ~ ^/x {\n    return 403;\n}"
	})
	c.wantOrder(id, "swap raw blocks", "location ~ ^/x/y {", "location ~ ^/x {")
	order("swap raw blocks")
	c.hand(id, "    location ~ ^/x/y {", "    # own note\n    location ~ ^/x/y {")
	c.mustUpdate(id, func(s *Site) { slices.Reverse(s.Spec.Locations) })
	c.wantOrder(id, "swap routes after a hand edit", openLine, closedLine)
	order("swap routes after a hand edit")
	c.handSwap(id, "location ~ ^/x/y {\n        return 404;", "location ~ ^/x {\n        return 403;")
	order("swap raw blocks by hand")
}
