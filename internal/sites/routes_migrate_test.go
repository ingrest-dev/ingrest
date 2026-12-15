package sites

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

type legacyFixture struct {
	Spec    json.RawMessage `json:"spec"`
	Conf    string          `json:"conf"`
	Base    string          `json:"base"`
	Gen     string          `json:"gen"`
	Content string          `json:"content"`
}

const legacyRoot = "/tmp/TestZZLegacyDump2770045708/001"

var acmeRootRe = regexp.MustCompile(`root (\S+)/acme;`)

func TestLegacyRoutesMoveToRaw(t *testing.T) {
	data, err := os.ReadFile("testdata/legacy_routes.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures map[string]legacyFixture
	if err := json.Unmarshal(data, &fixtures); err != nil {
		t.Fatal(err)
	}
	c := newScene(t)
	web := Site{Name: "web", Type: TypeStatic, Enabled: true, Spec: Spec{
		Domains: []string{"web.test"}, Static: &Static{},
		AuthUsers: []AuthUser{{Name: "admin", Password: "$2a$10$abcdefghijklmnopqrstuvABCDEFGHIJKLMNOPQRSTUVWXYZ01234"}},
	}}
	rl := backendSite("rl")
	rl.Spec.Domains = []string{"rl.test"}
	ids := map[string]string{"web": c.create(web), "rl": c.create(rl)}
	root := acmeRootRe.FindStringSubmatch(c.config(ids["web"]).Content)[1]
	local := func(s string) string { return strings.ReplaceAll(s, legacyRoot, root) }
	for name, id := range ids {
		f := fixtures[name]
		if _, err := c.svc.st.DB.ExecContext(c.ctx, "UPDATE sites SET spec = ? WHERE id = ?", local(string(f.Spec)), id); err != nil {
			t.Fatal(err)
		}
		if _, err := c.svc.st.DB.ExecContext(c.ctx, "UPDATE site_files SET conf = ?, base = ?, gen = ? WHERE site_id = ?", local(f.Conf), local(f.Base), f.Gen, id); err != nil {
			t.Fatal(err)
		}
	}
	routes := func(id string) []string {
		var out []string
		for _, l := range c.spec(id).Locations {
			out = append(out, l.Path)
		}
		return out
	}
	check := func(step string) {
		t.Helper()
		for name, id := range ids {
			cfg := c.config(id)
			if len(cfg.Drift) != 0 || len(cfg.Extra) != 0 {
				t.Fatalf("%s %s: drift %v extra %v\n%s", step, name, cfg.Drift, cfg.Extra, cfg.Content)
			}
			guard := func(s string) string {
				return addPHPGuard(addBanGuard(addHiddenGuard(s)), staticHeads(fixtures[name].Base))
			}
			site, err := c.svc.Get(c.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			wrapped := wrapFile(SiteFile{Conf: guard(fixtures[name].Content), Base: guard(fixtures[name].Base)}, shellRoutes(*site))
			want := dematerialize(local(wrapped.Conf))
			got := staticCharset.ReplaceAllString(dematerialize(strings.TrimSpace(cfg.Content)), "$1")
			if step == "migrated" && got != want {
				t.Fatalf("%s %s: file changed\n--- want\n%s\n--- got\n%s", step, name, want, got)
			}
		}
		if got := routes(ids["web"]); !slices.Equal(got, []string{"/admin/"}) {
			t.Fatalf("%s web routes %v", step, got)
		}
		if got := routes(ids["rl"]); !slices.Equal(got, []string{"/fast/", "/live/"}) {
			t.Fatalf("%s rl routes %v", step, got)
		}
		raw := c.spec(ids["web"]).Raw
		for _, want := range []string{"location /new/ {", "return 200 raw-hand;", "location = /gone {", "add_header X-Own 1;"} {
			if !strings.Contains(raw, want) {
				t.Fatalf("%s web raw has no %q:\n%s", step, want, raw)
			}
		}
		if i, j := strings.Index(raw, "/new/"), strings.Index(raw, "/gone"); i > j {
			t.Fatalf("%s web raw out of file order:\n%s", step, raw)
		}
		if raw := c.spec(ids["rl"]).Raw; !strings.HasPrefix(raw, "location /img/ {") || !strings.Contains(raw, "expires 7d;") {
			t.Fatalf("%s rl raw:\n%s", step, raw)
		}
	}
	if err := c.svc.Rebase(c.ctx); err != nil {
		t.Fatal(err)
	}
	check("migrated")
	before := c.spec(ids["web"])
	if err := c.svc.Rebase(c.ctx); err != nil {
		t.Fatal(err)
	}
	if after := c.spec(ids["web"]); after.Raw != before.Raw || len(after.Locations) != len(before.Locations) {
		t.Fatalf("second start changed the spec:\n%s\n%s", before.Raw, after.Raw)
	}
	check("second start")
	c.mustUpdate(ids["web"], func(s *Site) { s.Spec.MaxBodySize = "5m" })
	c.mustUpdate(ids["rl"], func(s *Site) { s.Spec.Locations[0].ReadTimeout = 30 })
	check("form save")
	c.wantLines(ids["web"], "client_max_body_size 5m;", "return 200 raw-hand;")
	content := c.config(ids["web"]).Content
	if i, j := strings.Index(content, "location /new/ {"), strings.Index(content, "location ^~ /admin/ {"); i < 0 || i > j {
		t.Fatalf("form save moved raw blocks after the routes:\n%s", content)
	}
}

func TestLegacyRoutesWithoutBlocksKeepTheirText(t *testing.T) {
	c := newScene(t)
	site := backendSite("m")
	site.Spec.Maintenance = true
	id := c.create(site)
	sp, err := json.Marshal(site.Spec)
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	if err := json.Unmarshal(sp, &spec); err != nil {
		t.Fatal(err)
	}
	spec["locations"] = []map[string]any{
		{"path": "/files/", "action": "static", "root": "files", "spa": true},
		{"path": "/old/", "action": "redirect", "url": "https://example.test/new", "status": 302},
		{"path": "/health", "match": "exact", "action": "return", "status": 200, "body": "ok"},
		{"path": "/hdr/", "action": "proxy", "upstream": "app", "headers": []map[string]string{{"name": "X-A", "value": "1"}}},
		{"path": "/private/", "action": "proxy", "upstream": "app", "access": map[string]any{"rules": []map[string]string{{"action": "allow", "source": "10.0.0.0/8"}, {"action": "deny", "source": "all"}}}},
		{"path": "/c/", "action": "custom", "raw": "return 204;"},
		{"path": "/api/", "action": "proxy", "upstream": "app"},
	}
	b, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.svc.st.DB.ExecContext(c.ctx, "UPDATE sites SET spec = ? WHERE id = ?", string(b), id); err != nil {
		t.Fatal(err)
	}
	if err := c.svc.migrateRoutes(c.ctx); err != nil {
		t.Fatal(err)
	}
	got := c.spec(id)
	if len(got.Locations) != 1 || got.Locations[0].Path != "/api/" {
		t.Fatalf("routes %+v", got.Locations)
	}
	want := []string{
		"location /files/ {", "/m/files;", "try_files $uri $uri/ /index.html;",
		"location /old/ {", `return 302 "https://example.test/new";`,
		"location = /health {", `return 200 "ok";`,
		"location /hdr/ {", `add_header X-A "1" always;`,
		"location /private/ {", "allow 10.0.0.0/8;", "deny all;",
		"location /c/ {", "return 204;",
	}
	for _, w := range want {
		if !strings.Contains(got.Raw, w) {
			t.Fatalf("raw has no %q:\n%s", w, got.Raw)
		}
	}
	if strings.Index(got.Raw, "/files/") > strings.Index(got.Raw, "/c/") {
		t.Fatalf("raw lost the route order:\n%s", got.Raw)
	}
	if err := c.svc.migrateRoutes(c.ctx); err != nil || c.spec(id).Raw != got.Raw {
		t.Fatalf("second run changed raw: %v\n%s", err, c.spec(id).Raw)
	}
	c.mustUpdate(id, func(s *Site) { s.Spec.Maintenance = false })
	cfg := c.config(id)
	if len(cfg.Drift) != 0 || len(cfg.Extra) != 0 {
		t.Fatalf("drift %v extra %v\n%s", cfg.Drift, cfg.Extra, cfg.Content)
	}
	for _, w := range want {
		if !strings.Contains(cfg.Content, w) {
			t.Fatalf("file has no %q:\n%s", w, cfg.Content)
		}
	}
}

func TestLegacyTextHeadersAndOrder(t *testing.T) {
	r := Renderer{}
	s := Site{Name: "a", Type: TypeProxy, Spec: Spec{Headers: []Header{{Name: "Content-Security-Policy", Value: "default-src 'self'"}}}}
	l := legacyLocation{
		Location: Location{Path: "/x/", Action: "proxy", Upstream: "app", Cache: &Cache{StatusHeader: true}},
		Headers:  []Header{{Name: "Content-Security-Policy", Value: "default-src 'none'"}},
	}
	text := r.legacyText(s, l)
	if strings.Count(text, "add_header Content-Security-Policy") != 1 || !strings.Contains(text, `set $ingrest_csp "default-src 'none'";`) ||
		!strings.Contains(text, `add_header X-Cache-Status "$upstream_cache_status" always;`) {
		t.Fatal(text)
	}
	spec := `{"locations":[{"path":"/a/","action":"redirect","url":"https://a.test"},{"path":"/b/","action":"redirect","url":"https://b.test"},{"path":"/c/","action":"redirect","url":"https://c.test"}]}`
	conf := "server {\n    location /a/ {\n        return 301 a;\n    }\n    location /c/ {\n        return 301 c;\n    }\n}\n"
	got, _, ok, err := legacyRoutes([]byte(spec), "", func(_ Spec, l legacyLocation) string { return "location " + l.Path + " {\n}" })
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if a, b, c := strings.Index(got.Raw, "/a/"), strings.Index(got.Raw, "/b/"), strings.Index(got.Raw, "/c/"); a > b || b > c {
		t.Fatalf("route order lost:\n%s", got.Raw)
	}
	main := strings.Replace(conf, "server {\n", "server {\n    set $ingrest_site a;\n", 1)
	got, moved, ok, err := legacyRoutes([]byte(spec), main, func(_ Spec, l legacyLocation) string { return "location " + l.Path + " {\n}" })
	if err != nil || !ok || len(moved) != 2 || strings.Contains(got.Raw, "/b/") || !strings.Contains(got.Raw, "/c/") {
		t.Fatalf("a block removed by hand from a live file came back: %v %v\n%s", ok, err, got.Raw)
	}
}

func TestLegacyTextKeepsGuardLinesOut(t *testing.T) {
	on := true
	r := Renderer{Guard: switchGuard{on: &on}}
	s := Site{Name: "a", Type: TypeStatic, Spec: Spec{Static: &Static{}}}
	text := r.legacyText(s, legacyLocation{Location: Location{Path: "/x/", Action: "inherit"}})
	if !strings.Contains(text, "try_files $uri $uri/ =404;") || strings.Contains(text, "modsecurity") {
		t.Fatal(text)
	}
}
