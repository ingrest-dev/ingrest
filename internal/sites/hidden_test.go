package sites

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const hiddenGuard = "if ($ingrest_hidden) {"

func dropGuard(text string) string {
	lines := strings.Split(text, "\n")
	out := lines[:0]
	for i := 0; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == hiddenGuard {
			i += 2
			continue
		}
		out = append(out, lines[i])
	}
	return strings.Join(out, "\n")
}

func TestHiddenGuardOnGeneratedServers(t *testing.T) {
	c := newScene(t)
	proxy := proxySite("app", "app.example.com")
	proxy.Spec.TLS = &TLS{Certificate: testCert}
	c.create(proxy)
	c.create(Site{Name: "docs", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"docs.example.com"}, Static: &Static{}, OwnErrors: true}})
	down := proxySite("down", "down.example.com")
	down.Spec.Maintenance = true
	c.create(down)
	own := proxySite("own", "own.example.com")
	own.Spec.Custom = "server {\n    listen 80;\n    server_name own.example.com;\n    set $ingrest_site own;\n    location / {\n        proxy_pass http://own_app;\n    }\n}"
	c.create(own)
	for _, name := range []string{"app", "docs", "down"} {
		d := c.disk(name)
		if strings.Count(d, hiddenGuard) != 1 {
			t.Fatalf("%s: want one guard in the main server:\n%s", name, d)
		}
		s := serverWith(t, d, "set")
		if !strings.Contains(d[s.Start:s.End], hiddenGuard) {
			t.Fatalf("%s: guard outside the main server:\n%s", name, d)
		}
	}
	if strings.Contains(c.disk("own"), hiddenGuard) {
		t.Fatal("custom server got the guard")
	}
	common := c.common()
	for _, want := range []string{`map "$ingrest_hidden_plain:$uri" $ingrest_hidden {`, `"~(?s)^/\.(?!well-known/|ingrest/)|./\." 1;`, "disable_symlinks if_not_owner from=$document_root;"} {
		if !strings.Contains(common, want) {
			t.Fatalf("common file has no %q:\n%s", want, common)
		}
	}
}

func TestHiddenEditSequence(t *testing.T) {
	c := newScene(t)
	id := c.create(proxySite("app", "example.com"))
	c.hand(id, "    server_name example.com;\n", "    server_name example.com;\n"+handEdit)
	files := func(f edge.EdgeFiles) {
		if _, err := c.svc.edge.SetFiles(c.ctx, f, edge.Meta{Actor: "test"}, false); err != nil {
			t.Fatal(err)
		}
		c.mustUpdate(id, func(s *Site) { s.Spec.MaxBodySize = map[string]string{"": "2m"}[s.Spec.MaxBodySize] })
	}
	steps := []struct {
		name string
		do   func()
		want []string
		not  []string
	}{
		{"site off", func() { c.mustUpdateSudo(id, func(s *Site) { s.Spec.Hidden = &SiteHidden{Off: true} }) }, []string{`"~^1:app:" 0;`, `map "$ingrest_hidden_plain:$uri" $ingrest_deny {`}, nil},
		{"site allow", func() {
			c.mustUpdateSudo(id, func(s *Site) { s.Spec.Hidden = &SiteHidden{Allow: []string{"env.local", "/.well-known/x/"}} })
		}, []string{`"~(?is)^1:app:.*?/env\.local(?:$|;|/(?:$|;))" 0;`, `"~(?is)^1:app:/\.well-known/x/" 0;`}, []string{`"~^1:app:" 0;`}},
		{"site default", func() { c.mustUpdate(id, func(s *Site) { s.Spec.Hidden = nil }) }, []string{`map "$ingrest_hidden_plain:$uri" $ingrest_hidden {`}, []string{"$ingrest_deny"}},
		{"groups", func() {
			files(edge.EdgeFiles{Hidden: edge.EdgeHidden{Groups: map[string]bool{"dotfiles": false, "sourcemaps": true}, Extra: []string{"/quarantine/"}}})
		}, []string{"quarantine/", "envrc"}, []string{`(?s)^/\.`}},
		{"strict links", func() { files(edge.EdgeFiles{Symlinks: edge.SymlinksStrict}) }, []string{"disable_symlinks on from=$document_root;"}, []string{"quarantine/", "envrc"}},
		{"links off", func() { files(edge.EdgeFiles{Symlinks: edge.SymlinksOff}) }, nil, []string{"disable_symlinks"}},
		{"all off", func() { files(edge.EdgeFiles{Hidden: edge.EdgeHidden{Off: true}}) }, []string{"map $uri $ingrest_hidden {\n    volatile;\n    default 0;\n}"}, []string{`"~(?`}},
		{"defaults", func() { files(edge.EdgeFiles{Symlinks: edge.SymlinksOwner}) }, []string{`"~(?s)^/\.`, "disable_symlinks if_not_owner"}, nil},
	}
	for _, st := range steps {
		st.do()
		c.checkHand(id, "app")
		if !strings.Contains(c.disk("app"), hiddenGuard) {
			t.Fatalf("%s: guard lost", st.name)
		}
		common := c.common()
		for _, w := range st.want {
			if !strings.Contains(common, w) {
				t.Fatalf("%s: common file has no %q:\n%s", st.name, w, common)
			}
		}
		for _, w := range st.not {
			if strings.Contains(common, w) {
				t.Fatalf("%s: common file still has %q:\n%s", st.name, w, common)
			}
		}
	}
	if err := c.update(id, plainOpts, func(s *Site) { s.Spec.Hidden = &SiteHidden{Allow: []string{"a*b"}} }); err == nil || !strings.Contains(err.Error(), "spec.hidden.allow[0]") {
		t.Fatalf("bad pattern: %v", err)
	}
}

func TestHiddenGuardUpgrade(t *testing.T) {
	c := newScene(t)
	site := proxySite("app", "example.com")
	site.Spec.TLS = &TLS{Certificate: testCert}
	id := c.create(site)
	c.hand(id, "    set $ingrest_site app;\n", "    set $ingrest_site app;\n"+handEdit)
	cur := c.file(id)
	old := db.UpsertSiteFileParams{SiteID: id, Conf: dropGuard(cur.Conf), Base: dropGuard(cur.Base), Gen: dropGuard(cur.Gen), GenFrom: cur.GenFrom}
	if strings.Contains(old.Conf+old.Base+old.Gen, hiddenGuard) {
		t.Fatal("guard not dropped")
	}
	up := upgradeFile(db.SiteFile{SiteID: id, Conf: old.Conf, Base: old.Base, Gen: old.Gen, GenFrom: old.GenFrom})
	if up.Conf != cur.Conf || up.Base != cur.Base || up.Gen != old.Gen {
		t.Fatalf("upgrade differs from the render:\n--- want\n%s\n--- got\n%s", cur.Base, up.Base)
	}
	if again := upgradeFile(db.SiteFile{SiteID: id, Conf: up.Conf, Base: up.Base, Gen: up.Gen}); again.Conf != up.Conf || again.Base != up.Base {
		t.Fatal("second upgrade changed the file")
	}
	if removed := upgradeFile(db.SiteFile{SiteID: id, Conf: old.Conf, Base: up.Base, Gen: up.Gen}); removed.Conf != old.Conf {
		t.Fatal("hand-removed guard came back")
	}
	custom := db.SiteFile{Conf: old.Conf, Base: "# field: spec.custom\n" + old.Base, Gen: old.Gen}
	if got := upgradeFile(custom); got.Conf != custom.Conf {
		t.Fatal("custom file changed")
	}
	if err := c.svc.st.Q.UpsertSiteFile(c.ctx, old); err != nil {
		t.Fatal(err)
	}
	if err := c.svc.Rebase(c.ctx); err != nil {
		t.Fatal(err)
	}
	c.checkHand(id, "app")
	if got := c.file(id); got.Conf != cur.Conf || got.GenFrom != "" {
		t.Fatalf("after start:\n%s", got.Conf)
	}
}

func TestHiddenGuardUpgradeWithPendingGenerator(t *testing.T) {
	c := newScene(t)
	site := proxySite("app", "example.com")
	site.Spec.TLS = &TLS{Certificate: testCert}
	id := c.create(site)
	c.hand(id, "    set $ingrest_site app;\n", "    set $ingrest_site app;\n"+handEdit)
	cur := c.file(id)
	const anchor, oldLine = "    server_name example.com;\n", "    old_generator_line on;\n"
	if !strings.Contains(cur.Conf, anchor) || !strings.Contains(cur.Base, anchor) {
		t.Fatal("anchor missing")
	}
	withOld := func(s string) string { return strings.Replace(dropGuard(s), anchor, anchor+oldLine, 1) }
	old := db.UpsertSiteFileParams{SiteID: id, Conf: withOld(cur.Conf), Base: dropGuard(cur.Base), Gen: cur.Gen, GenFrom: withOld(cur.Base)}
	if err := c.svc.st.Q.UpsertSiteFile(c.ctx, old); err != nil {
		t.Fatal(err)
	}
	check := func(step string, f SiteFile, pending bool) {
		t.Helper()
		if f.Gen != cur.Gen {
			t.Fatalf("%s: gen %q, want %q", step, f.Gen, cur.Gen)
		}
		if n := strings.Count(f.Base, hiddenGuard); n != strings.Count(cur.Base, hiddenGuard) {
			t.Fatalf("%s: base has %d guards", step, n)
		}
		if pending != (f.GenFrom != "") {
			t.Fatalf("%s: pending %v, gen_from %q", step, pending, f.GenFrom)
		}
		if pending && strings.Count(f.GenFrom, hiddenGuard) != strings.Count(cur.Base, hiddenGuard) {
			t.Fatalf("%s: gen_from lacks the guard:\n%s", step, f.GenFrom)
		}
	}
	if err := c.svc.Rebase(c.ctx); err != nil {
		t.Fatal(err)
	}
	check("rebased", c.file(id), true)
	if cfg := c.config(id); !cfg.GeneratorUpdate {
		t.Fatal("generator update lost")
	}
	if err := c.svc.Rebase(c.ctx); err != nil {
		t.Fatal(err)
	}
	check("rebased twice", c.file(id), true)
	res, err := c.svc.ApplyGenerator(c.ctx, id, plainOpts)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 0 {
		t.Fatalf("conflicts: %+v", res.Files)
	}
	got := c.file(id)
	check("applied", got, false)
	if got.Conf != cur.Conf {
		t.Fatalf("applied conf:\n--- want\n%s\n--- got\n%s", cur.Conf, got.Conf)
	}
	c.checkHand(id, "app")
}

func TestHiddenExceptionsNeedSudo(t *testing.T) {
	c := newScene(t)
	site := Site{Name: "docs", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"docs.example.com"}, Static: &Static{}}}
	id := c.create(site)
	proxy := c.create(proxySite("app", "app.example.com"))
	allow := func(p ...string) func(*Site) {
		return func(s *Site) { s.Spec.Hidden = &SiteHidden{Allow: p} }
	}
	off := func(s *Site) { s.Spec.Hidden = &SiteHidden{Off: true} }
	for _, st := range []struct {
		name string
		id   string
		edit func(*Site)
		sudo bool
	}{
		{"other settings", id, func(s *Site) { s.Spec.Root, s.Spec.MaxBodySize = "web", "10m" }, false},
		{"empty block", id, func(s *Site) { s.Spec.Hidden = &SiteHidden{} }, false},
		{"new exceptions", id, allow("*.sql", "docs/"), true},
		{"same exceptions, other settings", id, func(s *Site) { s.Spec.MaxBodySize = "20m" }, false},
		{"fewer exceptions", id, allow("*.SQL"), false},
		{"another exception", id, allow("*.sql", "*.bak"), true},
		{"serve all", id, off, true},
		{"serve all, other settings", id, func(s *Site) { s.Spec.MaxBodySize = "30m" }, false},
		{"serve all, another folder", id, func(s *Site) { s.Spec.Root = "." }, true},
		{"exceptions in place of all", id, allow("*.sql"), false},
		{"no exceptions", id, func(s *Site) { s.Spec.Hidden = nil }, false},
		{"proxy site serves all", proxy, off, true},
		{"proxy site turns static", proxy, func(s *Site) { s.Type, s.Spec.Proxy, s.Spec.Static = TypeStatic, nil, &Static{} }, true},
		{"disabled", proxy, func(s *Site) { s.Enabled = false }, false},
		{"enabled again", proxy, func(s *Site) { s.Enabled = true }, false},
	} {
		before := c.spec(st.id)
		err := c.update(st.id, plainOpts, st.edit)
		if st.sudo != errors.Is(err, ErrSudoRequired) || !st.sudo && err != nil {
			t.Fatalf("%s: %v, want sudo %v", st.name, err, st.sudo)
		}
		if !st.sudo {
			continue
		}
		if after := c.spec(st.id); !reflect.DeepEqual(before, after) {
			t.Fatalf("%s: a refused change was saved: %+v", st.name, after)
		}
		if err := c.update(st.id, sudoOpts, st.edit); err != nil {
			t.Fatalf("%s with sudo: %v", st.name, err)
		}
	}
	site.Name, site.Spec.Domains, site.Spec.Hidden = "new", []string{"new.example.com"}, &SiteHidden{Off: true}
	if _, err := c.svc.Create(c.ctx, site, plainOpts); !errors.Is(err, ErrSudoRequired) {
		t.Fatalf("a new site that serves hidden files: %v", err)
	}
}
