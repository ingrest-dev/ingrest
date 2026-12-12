package app

import (
	"errors"
	"net/netip"
	"slices"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/ingrest-dev/ingrest/internal/apps"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/sites"
)

func proxySite(domains ...string) sites.Site {
	return sites.Site{Name: "shop", Type: sites.TypeProxy, Spec: sites.Spec{
		Domains:   domains,
		Upstreams: []sites.Upstream{{Name: "app", Servers: []sites.Server{{Address: "127.0.0.1:1"}}}},
		Proxy:     &sites.Proxy{Upstream: "app"},
	}}
}

func TestApplyAppRefSequence(t *testing.T) {
	site := proxySite("a.example.com", "alias.example.com")
	check := func(step, addr string, domains ...string) {
		t.Helper()
		if !slices.Equal(site.Spec.Domains, domains) {
			t.Fatalf("%s: domains %v", step, site.Spec.Domains)
		}
		if got := site.Spec.Upstreams[0].Servers; len(got) != 1 || got[0].Address != addr {
			t.Fatalf("%s: servers %+v", step, got)
		}
	}
	applyAppRef(&site, apps.SiteRef{Domain: "a.example.com", Address: "127.0.0.1:2"})
	check("same domain", "127.0.0.1:2", "a.example.com", "alias.example.com")
	applyAppRef(&site, apps.SiteRef{Domain: "b.example.com", Address: "127.0.0.1:3"})
	check("new domain replaces the old one", "127.0.0.1:3", "b.example.com", "alias.example.com")
	applyAppRef(&site, apps.SiteRef{Address: "127.0.0.1:4"})
	check("domain cleared, upstream still follows", "127.0.0.1:4", "b.example.com", "alias.example.com")
	applyAppRef(&site, apps.SiteRef{Domain: "alias.example.com", Address: "127.0.0.1:5"})
	check("existing alias stays where it is", "127.0.0.1:5", "b.example.com", "alias.example.com")
}

func TestAppSiteShape(t *testing.T) {
	proxy := apps.SiteRef{App: "shop", Address: "127.0.0.1:2"}
	static := apps.SiteRef{App: "shop", Static: "current"}
	if !appSiteShape(proxySite("a"), proxy) {
		t.Fatal("a left behind app site must be adopted")
	}
	if appSiteShape(proxySite("a"), static) {
		t.Fatal("a proxy site is no static app site")
	}
	other := proxySite("a")
	other.Spec.Proxy.Upstream = "backend"
	if appSiteShape(other, proxy) {
		t.Fatal("a hand-made proxy site must not be taken over")
	}
	files := sites.Site{Type: sites.TypeStatic, Spec: sites.Spec{Root: "public"}}
	if appSiteShape(files, static) {
		t.Fatal("a static site with another root must not be taken over")
	}
	files.Spec.Root = "current"
	if !appSiteShape(files, static) {
		t.Fatal("a left behind static app site must be adopted")
	}
}

func TestRetargetSite(t *testing.T) {
	site := &sites.Site{}
	site.Spec.Upstreams = []sites.Upstream{{Name: "app", Servers: []sites.Server{{Address: "127.0.0.1:8080"}}}, {Name: "other", Discovery: true}}
	before := site.Spec.Upstreams
	moved := sites.Upstream{Name: "app", Servers: []sites.Server{{Address: "127.0.0.1:8081"}}}
	if !retargetSite(site, moved) {
		t.Fatal("a changed address must retarget the site")
	}
	if got := site.Spec.Upstreams[0].Servers[0].Address; got != "127.0.0.1:8081" {
		t.Fatal(got)
	}
	if before[0].Servers[0].Address != "127.0.0.1:8080" {
		t.Fatal("the old spec was changed in place")
	}
	if retargetSite(site, moved) {
		t.Fatal("no change must not retarget")
	}
	if !retargetSite(site, sites.Upstream{Name: "app", Discovery: true}) || !site.Spec.Upstreams[0].Discovery || len(site.Spec.Upstreams[0].Servers) != 0 {
		t.Fatalf("%+v", site.Spec.Upstreams[0])
	}
	if retargetSite(site, sites.Upstream{Name: "missing", Discovery: true}) {
		t.Fatal("a site without the upstream stays as it is")
	}
}

func TestApplyAppRoutesSequence(t *testing.T) {
	site := proxySite("a.example.com")
	site.Spec.Upstreams = append(site.Spec.Upstreams, sites.Upstream{Name: "legacy", Servers: []sites.Server{{Address: "127.0.0.1:9"}}})
	site.Spec.Locations = []sites.Location{{Path: "/old/", Action: "proxy", Upstream: "legacy"}, {Path: "/files/", Action: "inherit"}}
	check := func(step string, routes ...apps.SiteRoute) {
		t.Helper()
		var got []apps.SiteRoute
		for _, l := range site.Spec.Locations {
			if l.Upstream == "" || l.Upstream == "legacy" {
				continue
			}
			i := slices.IndexFunc(site.Spec.Upstreams, func(u sites.Upstream) bool { return u.Name == l.Upstream })
			if i < 0 || !l.NoBuffering {
				t.Fatalf("%s: location %+v has no upstream or buffers", step, l)
			}
			got = append(got, apps.SiteRoute{Path: l.Path, Address: site.Spec.Upstreams[i].Servers[0].Address})
		}
		if !slices.Equal(got, routes) {
			t.Fatalf("%s: routes %v, want %v", step, got, routes)
		}
		if site.Spec.Upstreams[0].Name != "app" || !slices.ContainsFunc(site.Spec.Upstreams, func(u sites.Upstream) bool { return u.Name == "legacy" }) {
			t.Fatalf("%s: upstreams %+v", step, site.Spec.Upstreams)
		}
		if !slices.ContainsFunc(site.Spec.Locations, func(l sites.Location) bool { return l.Path == "/old/" }) || !slices.ContainsFunc(site.Spec.Locations, func(l sites.Location) bool { return l.Path == "/files/" }) {
			t.Fatalf("%s: own locations lost: %+v", step, site.Spec.Locations)
		}
		owned := 0
		for _, u := range site.Spec.Upstreams {
			if u.Name != "app" && u.Name != "legacy" {
				owned++
			}
		}
		if owned != len(routes) {
			t.Fatalf("%s: %d app upstreams for %d routes", step, owned, len(routes))
		}
	}
	api, admin := apps.SiteRoute{Path: "/api/", Address: "127.0.0.1:20"}, apps.SiteRoute{Path: "/_/", Address: "127.0.0.1:21"}
	applyAppRef(&site, apps.SiteRef{Address: "127.0.0.1:2", Routes: []apps.SiteRoute{api, admin}})
	check("two routes", api, admin)
	api.Address = "127.0.0.1:30"
	applyAppRef(&site, apps.SiteRef{Address: "127.0.0.1:3", Routes: []apps.SiteRoute{api, admin}})
	check("new ports", api, admin)
	applyAppRef(&site, apps.SiteRef{Address: "127.0.0.1:4", Routes: []apps.SiteRoute{admin}})
	check("one route removed", admin)
	applyAppRef(&site, apps.SiteRef{Address: "127.0.0.1:5"})
	check("no routes")
	applyAppRef(&site, apps.SiteRef{Address: "127.0.0.1:6", Routes: []apps.SiteRoute{api}})
	check("route back", api)
}

func TestApplyAppRoutesKeepsSimilarNames(t *testing.T) {
	site := proxySite("a.example.com")
	site.Spec.Upstreams[0].Name = "app-r1"
	site.Spec.Proxy.Upstream = "app-r1"
	site.Spec.Upstreams = append(site.Spec.Upstreams, sites.Upstream{Name: "app-redis", Servers: []sites.Server{{Address: "127.0.0.1:9"}}})
	site.Spec.Locations = []sites.Location{{Path: "/cache/", Action: "proxy", Upstream: "app-redis"}}
	api := apps.SiteRoute{Path: "/api/", Address: "127.0.0.1:20"}
	for i, routes := range [][]apps.SiteRoute{{api}, {api}, nil, {api}} {
		applyAppRef(&site, apps.SiteRef{Address: "127.0.0.1:2", Routes: routes})
		names := map[string]int{}
		for _, u := range site.Spec.Upstreams {
			names[u.Name]++
		}
		if names["app-r1"] != 1 || names["app-redis"] != 1 || site.Spec.Proxy.Upstream != "app-r1" {
			t.Fatalf("step %d: upstreams %+v", i, site.Spec.Upstreams)
		}
		if !slices.ContainsFunc(site.Spec.Locations, func(l sites.Location) bool { return l.Upstream == "app-redis" }) {
			t.Fatalf("step %d: own location lost: %+v", i, site.Spec.Locations)
		}
		routed := 0
		for _, l := range site.Spec.Locations {
			if l.Path == "/api/" {
				routed++
				if l.Upstream == "app-r1" {
					t.Fatalf("step %d: route uses the main upstream", i)
				}
			}
		}
		if routed != len(routes) || len(names) != 2+len(routes) {
			t.Fatalf("step %d: %d routes for %v, upstreams %v", i, routed, routes, names)
		}
	}
}

func TestPreviewSiteAccessSequence(t *testing.T) {
	const hash = "$2a$04$abcdefghijklmnopqrstuuMYpEUpGBYBDm5d1MBtpYfmCz6T6eqMW"
	var users []sites.AuthUser
	for i, s := range []struct {
		name    string
		acc     apps.SiteAccess
		rules   []string
		auth    bool
		satisfy string
	}{
		{"open", apps.SiteAccess{}, nil, false, ""},
		{"allow list", apps.SiteAccess{Allow: []string{"203.0.113.7", "198.51.100.0/24"}}, []string{"allow 203.0.113.7", "allow 198.51.100.0/24", "deny all"}, false, ""},
		{"allow list and password", apps.SiteAccess{Allow: []string{"203.0.113.7"}, User: "preview", Password: "first-secret"}, []string{"allow 203.0.113.7", "deny all"}, true, "any"},
		{"password only", apps.SiteAccess{User: "preview", Password: "first-secret"}, nil, true, ""},
		{"open again", apps.SiteAccess{}, nil, false, ""},
	} {
		acc, out := previewSiteAccess(users, s.acc)
		if (acc == nil) != (len(s.rules) == 0 && !s.auth) {
			t.Fatalf("step %d %s: access %+v", i, s.name, acc)
		}
		var rules []string
		if acc != nil {
			for _, r := range acc.Rules {
				rules = append(rules, r.Action+" "+r.Source)
			}
			if acc.Auth != s.auth || acc.Satisfy != s.satisfy {
				t.Fatalf("step %d %s: %+v", i, s.name, acc)
			}
		}
		if !slices.Equal(rules, s.rules) {
			t.Fatalf("step %d %s: rules %v", i, s.name, rules)
		}
		if s.auth != (len(out) == 1 && out[0].Name == "preview") {
			t.Fatalf("step %d %s: users %+v", i, s.name, out)
		}
		users = out
	}
	kept, out := previewSiteAccess([]sites.AuthUser{{Name: "preview", Password: hash}}, apps.SiteAccess{User: "preview", Password: "first-secret"})
	if kept == nil || out[0].Password == hash {
		t.Fatalf("a hash of another password was kept: %+v", out)
	}
	real := sitesHash(t, "first-secret")
	if _, out := previewSiteAccess([]sites.AuthUser{{Name: "preview", Password: real}}, apps.SiteAccess{User: "preview", Password: "first-secret"}); out[0].Password != real {
		t.Fatalf("the matching hash was not kept, the site would change on every deploy: %+v", out)
	}
}

func sitesHash(t *testing.T, pw string) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(pw), 4)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
}

func TestReservedSiteNamesFailBeforeSites(t *testing.T) {
	a, _ := newTestApp(t)
	ctx := t.Context()
	var fe *fielderr.Error
	for _, name := range []string{"ingrest", "ingrest-site", "00-x"} {
		if err := a.checkAppSite(ctx, apps.SiteRef{App: name, Domain: "a.example.com", Static: "current"}); !errors.As(err, &fe) || fe.Field != "name" || !errors.Is(err, apps.ErrInvalid) {
			t.Fatalf("app %s: %v", name, err)
		}
		if err := a.checkAppSite(ctx, apps.SiteRef{App: name, Static: "current"}); err != nil {
			t.Fatalf("app %s without a domain: %v", name, err)
		}
		if err := a.librarySiteFree(ctx, name); !errors.As(err, &fe) || fe.Field != "name" {
			t.Fatalf("library %s: %v", name, err)
		}
	}
	for _, name := range []string{"landing", "my-ingrest-site"} {
		if err := a.checkAppSite(ctx, apps.SiteRef{App: name, Domain: "a.example.com", Static: "current"}); err != nil {
			t.Fatalf("app %s: %v", name, err)
		}
		if err := a.librarySiteFree(ctx, name); err != nil {
			t.Fatalf("library %s: %v", name, err)
		}
	}
	if list, err := a.Sites.List(ctx); err != nil || slices.ContainsFunc(list, func(s sites.Site) bool { return !sites.IsPanelSite(s.Name) }) {
		t.Fatalf("sites %v %v", list, err)
	}
}

func TestProxyRangesAreProtected(t *testing.T) {
	cf := proxySite("a.example.com")
	cf.Spec.RealIP = &sites.RealIP{Source: "cloudflare"}
	cf2 := cf
	custom := proxySite("b.example.com")
	custom.Spec.RealIP = &sites.RealIP{Source: "custom", Ranges: []string{"192.0.2.10", "10.0.0.0/8", "2001:db8::/32"}}
	got := proxyRanges([]sites.Site{proxySite("c.example.com"), cf, custom, cf2})
	for _, want := range []string{"192.0.2.10/32", "10.0.0.0/8", "2001:db8::/32", "173.245.48.0/20"} {
		if !slices.Contains(got, netip.MustParsePrefix(want)) {
			t.Fatalf("trusted proxy %s must never be banned: %v", want, got)
		}
	}
	if len(got) != len(sites.CloudflareRanges)+3 {
		t.Fatalf("each proxy range once: %v", got)
	}
	wide := proxySite("w.example.com")
	wide.Spec.RealIP = &sites.RealIP{Source: "custom", Ranges: []string{"0.0.0.0/0", "::/0", "0.0.0.0/1", "8.0.0.0/5", "2000::/3", "2001::/15", "10.0.0.0/8", "2001:db8::/16"}}
	if got := proxyRanges([]sites.Site{wide}); !slices.Equal(got, []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("2001::/16")}) {
		t.Fatalf("a range wider than /8 or /16 is no proxy network and must not shield every address from bans: %v", got)
	}
}

func TestProxiedSitesWithoutBanScope(t *testing.T) {
	cf := proxySite("a.example.com")
	cf.Spec.RealIP = &sites.RealIP{Source: "cloudflare"}
	realIP := proxySite("b.example.com")
	realIP.Spec.RealIP = &sites.RealIP{Source: "cloudflare", Header: "X-Real-IP"}
	direct := proxySite("d.example.com")
	cf.Name, realIP.Name, direct.Name = "cf", "real", "direct"
	got := siteScopes([]sites.Site{cf, realIP, direct})
	if got[cf.Name] != sites.BanScope(cf.Spec.RealIP) || got[cf.Name] == "" {
		t.Fatalf("a site with a ban scope keeps it: %v", got)
	}
	if got[realIP.Name] != "-" {
		t.Fatalf("a proxied site without a ban scope must never ban header addresses in the firewall: %v", got)
	}
	if _, ok := got[direct.Name]; ok || len(got) != 2 {
		t.Fatalf("sites without trusted proxies have no scope: %v", got)
	}
}
