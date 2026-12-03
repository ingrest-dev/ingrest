package sites

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/edge"
)

func TestRenderOrderFollowsNames(t *testing.T) {
	c := newScene(t)
	settled := func(step string) {
		t.Helper()
		res, err := c.svc.ApplyGuard(c.ctx, Options{Actor: "test", DryRun: true}, "check", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.Changed {
			t.Fatalf("%s: a render of the saved sites differs from the files:\n%s", step, res.Diff)
		}
		list, err := c.svc.List(c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(c.svc.edge.Paths().Conf, "current", edge.KnownLua))
		if err != nil || string(b) != string(knownUpstreams(list)) {
			t.Fatalf("%s: known.lua %v\n%s", step, err, b)
		}
	}
	shop := c.create(proxySite("shop", "shop.example.com"))
	settled("create shop")
	app := c.create(proxySite("app", "app.example.com"))
	settled("create app after shop")
	c.create(proxySite("blog", "blog.example.com"))
	settled("create blog")
	c.mustUpdate(shop, func(s *Site) { s.Enabled = false })
	settled("disable shop")
	c.mustUpdate(shop, func(s *Site) { s.Enabled = true })
	settled("enable shop")
	if _, err := c.svc.Delete(c.ctx, app, sudoOpts); err != nil {
		t.Fatal(err)
	}
	settled("delete app")
	c.create(proxySite("aaa", "aaa.example.com"))
	settled("create aaa first by name")
}
