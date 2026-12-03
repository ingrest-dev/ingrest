package sites

import (
	"slices"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/edge"
)

func TestBundleReads(t *testing.T) {
	r := Renderer{Paths: testPaths("/x")}
	static := Site{Name: "docs", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"docs.example.com"}, Root: "current", Static: &Static{}}}
	proxy := proxySite("app", "app.example.com")
	proxy.Spec.Raw = "location /media/ {\n    alias /x/sites/app/storage/media/;\n}\nlocation /var/ {\n    root /x/sites/app/$host;\n}"
	proxy.Spec.Hidden = &SiteHidden{Allow: []string{".env.example"}}
	plain := proxySite("api", "api.example.com")
	inc := proxySite("inc", "inc.example.com")
	inc.Spec.Raw = "include /x/sites/inc/nginx.conf;"
	extra := proxySite("extra", "extra.example.com")
	extra.Spec.Read = []string{"storage/app/public", "uploads"}
	all := proxySite("all", "all.example.com")
	all.Spec.ReadAll = true
	redirect := Site{Name: "go", Type: TypeRedirect, Enabled: true, Spec: Spec{Domains: []string{"go.example.com"}, Redirect: &Redirect{URL: "https://docs.example.com"}, Read: []string{"uploads"}, ReadAll: true}}
	off := Site{Name: "off", Type: TypeStatic, Spec: Spec{Domains: []string{"off.example.com"}}}
	stream := Site{Name: "pg", Type: TypeStream, Enabled: true, Spec: Spec{Stream: &Stream{Port: 6432, Upstream: "db"}, Upstreams: []Upstream{{Name: "db", Servers: []Server{{Address: "127.0.0.1:5432"}}}}}}
	b := r.Bundle([]Site{static, proxy, plain, inc, extra, all, redirect, off, stream})
	got := map[string]edge.SiteRead{}
	for _, s := range b.Reads {
		got[s.Site] = s
	}
	if len(got) != 7 {
		t.Fatalf("reads for %d sites, want the seven enabled http sites: %+v", len(got), b.Reads)
	}
	if g := got["go"]; g.Whole || len(g.Dirs) != 0 {
		t.Fatalf("a redirect site keeps read folders left from its old type: %+v", g)
	}
	if e := got["extra"]; !slices.Equal(e.Dirs, []string{"/x/sites/extra/storage/app/public", "/x/sites/extra/uploads"}) || e.Whole {
		t.Fatalf("extra read folders: %+v", e)
	}
	if a := got["all"]; !a.Whole {
		t.Fatalf("read_all: %+v", a)
	}
	if i := got["inc"]; !i.Guess {
		t.Fatalf("a site that includes its own file is not read as a whole: %+v", i)
	}
	if d := got["docs"]; !slices.Equal(d.Dirs, []string{"/x/sites/docs/current"}) || d.Guess || d.Whole {
		t.Fatalf("static site reads %+v", d)
	}
	if a := got["app"]; !slices.Equal(a.Dirs, []string{"/x/sites/app/storage/media", "/x/sites/app"}) || !a.Guess || !slices.Equal(a.Hidden.Allow, []string{".env.example"}) {
		t.Fatalf("proxy site with raw alias and a variable root: %+v", a)
	}
	if a := got["api"]; len(a.Dirs) != 0 || len(a.Files) != 0 || a.Guess {
		t.Fatalf("plain proxy site reads files: %+v", a)
	}
}
