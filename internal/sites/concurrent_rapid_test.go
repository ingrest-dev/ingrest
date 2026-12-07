package sites

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/ingrest-dev/ingrest/internal/racetest"
)

type siteEdit struct {
	id, marker string
	based      bool
	err        error
}

func headerNames(s *Site) []string {
	var out []string
	for _, h := range s.Spec.Headers {
		out = append(out, h.Name)
	}
	return out
}

func TestSitesConcurrentEdits(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		c := newScene(t)
		c.t = rt
		ids := []string{c.create(proxySite("app", "example.com")), c.create(proxySite("shop", "shop.example.com")), c.create(proxySite("blog", "blog.example.com"))}
		c.hand(ids[0], "    server_name example.com;\n", "    server_name example.com;\n"+handEdit)
		n := 0
		for step := range rapid.IntRange(2, 4).Draw(rt, "batches") {
			var edits []*siteEdit
			var fns []func()
			for _, id := range ids {
				cur, err := c.svc.Get(c.ctx, id)
				if err != nil {
					rt.Fatal(err)
				}
				k := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("edits %d %s", step, cur.Name))
				for range k {
					n++
					e := &siteEdit{id: id, marker: fmt.Sprintf("X-E%d", n), based: k > 1}
					next := *cur
					next.Spec.Headers = append(slices.Clone(cur.Spec.Headers), Header{Name: e.marker, Value: "1"})
					if rapid.Bool().Draw(rt, "compression") {
						next.Spec.Compression = !cur.Spec.Compression
					}
					opts := Options{Actor: "test"}
					if e.based {
						opts.Base = cur.UpdatedAt
					}
					edits = append(edits, e)
					fns = append(fns, func() { _, e.err = c.svc.Update(c.ctx, id, next, opts) })
				}
			}
			racetest.Together(fns...)
			for _, id := range ids {
				site, err := c.svc.Get(c.ctx, id)
				if err != nil {
					rt.Fatal(err)
				}
				names := headerNames(site)
				won := 0
				for _, e := range edits {
					if e.id != id {
						continue
					}
					switch {
					case e.err == nil:
						won++
						if !slices.Contains(names, e.marker) {
							rt.Fatalf("site %s: accepted edit %s is lost, headers %v", site.Name, e.marker, names)
						}
					case e.based && errors.Is(e.err, ErrStale):
						if slices.Contains(names, e.marker) {
							rt.Fatalf("site %s: refused edit %s is saved", site.Name, e.marker)
						}
					default:
						rt.Fatalf("site %s: edit %s: %v", site.Name, e.marker, e.err)
					}
				}
				based := slices.ContainsFunc(edits, func(e *siteEdit) bool { return e.id == id && e.based })
				if based && won != 1 {
					rt.Fatalf("site %s: %d edits on one base were accepted", site.Name, won)
				}
				if !site.UpdatedAt.Before(time.Now().Add(time.Hour)) {
					rt.Fatalf("site %s stamp runs ahead: %v", site.Name, site.UpdatedAt)
				}
			}
			c.checkHand(ids[0], "app")
			c.checkMain(false)
			res, err := c.svc.ApplyGuard(c.ctx, Options{Actor: "test", DryRun: true}, "check", nil, nil)
			if err != nil {
				rt.Fatal(err)
			}
			if res.Changed {
				rt.Fatalf("files differ from a render of the saved sites:\n%s", res.Diff)
			}
		}
	})
}
