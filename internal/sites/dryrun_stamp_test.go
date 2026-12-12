package sites

import (
	"fmt"
	"strings"
	"testing"
)

func TestDryRunKeepsStamp(t *testing.T) {
	c := newScene(t)
	id := c.create(proxySite("app", "example.com"))
	c.mustUpdate(id, func(s *Site) {
		s.Spec.Locations = []Location{{Path: "/api/", Action: "proxy", Upstream: "app"}}
	})
	get := func() *Site {
		t.Helper()
		site, err := c.svc.Get(c.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return site
	}
	n := 0
	next := func() string { n++; return fmt.Sprint(n) }
	type op func(Options) (*Result, error)
	steps := []struct {
		name    string
		prepare func() op
	}{
		{"update", func() op {
			site := get()
			site.Spec.Headers = append(site.Spec.Headers, Header{Name: "X-U" + next(), Value: "1"})
			return func(o Options) (*Result, error) { return c.svc.Update(c.ctx, id, *site, o) }
		}},
		{"conf", func() op {
			line := "    server_name example.com;\n"
			conf := strings.Replace(c.config(id).Content, line, line+`    add_header X-C`+next()+` "1";`+"\n", 1)
			return func(o Options) (*Result, error) { return c.svc.SetConf(c.ctx, id, conf, o) }
		}},
		{"route text", func() op {
			text := strings.Replace(c.config(id).Routes[0].Text, "{", "{\n    add_header X-R"+next()+` "1";`, 1)
			return func(o Options) (*Result, error) {
				return c.svc.SetRouteText(c.ctx, id, Location{Path: "/api/"}, text, o)
			}
		}},
		{"generator", func() op {
			return func(o Options) (*Result, error) { return c.svc.ApplyGenerator(c.ctx, id, o) }
		}},
	}
	for round := range 2 {
		for _, step := range steps {
			name := fmt.Sprintf("round %d %s", round, step.name)
			stored, file := get(), c.file(id).Conf
			run := step.prepare()
			dry, err := run(Options{Actor: "test", Sudo: true, DryRun: true, Base: stored.UpdatedAt})
			if err != nil {
				t.Fatalf("%s: dry run: %v", name, err)
			}
			if !dry.Site.UpdatedAt.Equal(stored.UpdatedAt) {
				t.Fatalf("%s: dry run replied updated_at %v, stored %v", name, dry.Site.UpdatedAt, stored.UpdatedAt)
			}
			if after := get(); !after.UpdatedAt.Equal(stored.UpdatedAt) {
				t.Fatalf("%s: dry run moved the stored updated_at to %v", name, after.UpdatedAt)
			}
			if c.file(id).Conf != file {
				t.Fatalf("%s: dry run rewrote the site file", name)
			}
			res, err := run(Options{Actor: "test", Sudo: true, Base: dry.Site.UpdatedAt})
			if err != nil {
				t.Fatalf("%s: save with the dry run's updated_at: %v", name, err)
			}
			saved := get()
			if !saved.UpdatedAt.After(stored.UpdatedAt) || !res.Site.UpdatedAt.Equal(saved.UpdatedAt) {
				t.Fatalf("%s: saved updated_at %v, replied %v, before %v", name, saved.UpdatedAt, res.Site.UpdatedAt, stored.UpdatedAt)
			}
			if _, err := run(Options{Actor: "test", Sudo: true, DryRun: true, Base: stored.UpdatedAt}); err == nil {
				t.Fatalf("%s: dry run with an old updated_at passed", name)
			}
		}
	}
}
