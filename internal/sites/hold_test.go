package sites

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestHoldSites(t *testing.T) {
	from, to := newScene(t), newScene(t)
	shop := exported(t, from, from.create(proxySite("shop", "shop.example.com", "www.shop.example.com")))
	blog := to.create(proxySite("blog", "blog.example.com"))
	names := func(step string, want ...string) {
		t.Helper()
		list, err := to.svc.List(to.ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, s := range list {
			got = append(got, s.Name)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s: sites %v, want %v", step, got, want)
		}
	}
	refused := func(step string, err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v, want %q", step, err, want)
		}
		names(step, "blog")
	}

	_, err := to.svc.Hold(to.ctx, "blog", nil)
	if !errors.Is(err, ErrNameTaken) {
		t.Fatalf("hold of a taken name: %v", err)
	}
	_, err = to.svc.Hold(to.ctx, "news", []string{"blog.example.com"})
	refused("hold of a used domain", err, "used by site blog")

	release, err := to.svc.Hold(to.ctx, "shop", []string{"shop.example.com", "www.shop.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = to.svc.Hold(to.ctx, "shop", nil)
	refused("second hold", err, "being moved here")
	_, err = to.svc.Hold(to.ctx, "news", []string{"www.shop.example.com"})
	refused("hold of a held domain", err, "being moved here with site shop")
	_, err = to.svc.Create(to.ctx, proxySite("shop", "other.example.com"), sudoOpts)
	refused("create with the held name", err, "being moved here")
	_, err = to.svc.Create(to.ctx, proxySite("news", "www.shop.example.com"), sudoOpts)
	refused("create with a held domain", err, "being moved here with site shop")
	_, err = to.svc.Create(to.ctx, proxySite("shop", "other.example.com"), Options{Actor: "test", Sudo: true, DryRun: true})
	refused("dry run with the held name", err, "being moved here")
	err = to.update(blog, sudoOpts, func(s *Site) { s.Spec.Domains = append(s.Spec.Domains, "shop.example.com") })
	refused("update to a held domain", err, "being moved here with site shop")
	if err := to.update(blog, sudoOpts, func(s *Site) { s.Enabled = !s.Enabled }); err != nil {
		t.Fatalf("other changes while a site is held: %v", err)
	}

	if _, err := to.svc.Import(to.ctx, shop, t.TempDir(), sudoOpts); err != nil {
		t.Fatalf("import of the held site: %v", err)
	}
	names("import", "blog", "shop")
	release()
	release()
	if len(to.svc.holds) != 0 {
		t.Fatalf("holds after release: %d", len(to.svc.holds))
	}

	release, err = to.svc.Hold(to.ctx, "news", []string{"news.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := to.svc.Hold(to.ctx, "wiki", []string{"wiki.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	release()
	to.create(proxySite("news", "news.example.com"))
	_, err = to.svc.Create(to.ctx, proxySite("wiki", "wiki.example.com"), sudoOpts)
	if err == nil || !strings.Contains(err.Error(), "being moved here") {
		t.Fatalf("release lifted another hold: %v", err)
	}
	other()
	to.create(proxySite("wiki", "wiki.example.com"))
	names("released", "blog", "news", "shop", "wiki")
}
