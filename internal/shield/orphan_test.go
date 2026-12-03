package shield

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func TestRuleSitesFollowDeletedSites(t *testing.T) {
	c := newScene(t)
	app, shop := c.site("app"), c.site("shop")
	for _, id := range []string{app, shop} {
		if _, err := c.sh.SetSiteMode(c.ctx, ui, id, ModeOn); err != nil {
			t.Fatal(err)
		}
	}
	rule := func(sites ...string) ShieldRule {
		r := blockPath("probe", "/zz-probe")
		r.Sites = sites
		return r
	}
	refused := func(step, field string, err error) {
		t.Helper()
		var fe *fielderr.Error
		if !errors.As(err, &fe) || fe.Field != field {
			t.Fatalf("%s: %v, want a %s field error", step, err, field)
		}
	}
	state := func(step, id string, rendered bool, sites ...string) {
		t.Helper()
		cfg, err := c.sh.Config(c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, r := cfg.rule(id)
		if r == nil || !slices.Equal(r.Sites, sites) && len(r.Sites)+len(sites) > 0 {
			t.Fatalf("%s: rule %+v, want sites %v", step, r, sites)
		}
		if got := strings.Contains(c.guardFile(), id+":"); got != rendered {
			t.Fatalf("%s: rendered %v, want %v", step, got, rendered)
		}
	}
	const gone = "01a16e00-0000-7000-8000-00000000dead"

	_, err := c.sh.CreateRule(c.ctx, ui, rule(gone))
	refused("create for an unknown site", "sites[0]", err)
	res, err := c.sh.CreateRule(c.ctx, ui, rule(app))
	if err != nil {
		t.Fatal(err)
	}
	id := res.Rule.ID
	state("created for app", id, true, app)
	_, err = c.sh.UpdateRule(c.ctx, ui, id, rule(app, gone))
	refused("update with an unknown site", "sites[1]", err)
	state("after the refused update", id, true, app)

	if _, err := c.sites.Delete(c.ctx, app, sudo); err != nil {
		t.Fatal(err)
	}
	state("app deleted", id, false, app)
	_, err = c.sh.UpdateRule(c.ctx, ui, id, rule())
	refused("turn the orphaned rule on for every site", "disabled", err)
	state("after the refused widening", id, false, app)
	off := rule()
	off.Disabled = true
	if _, err := c.sh.UpdateRule(c.ctx, ui, id, off); err != nil {
		t.Fatal(err)
	}
	cfg, _ := c.sh.Config(c.ctx)
	if _, r := cfg.rule(id); !r.Orphaned || !r.Disabled {
		t.Fatalf("an edit of an orphaned rule without sites keeps it orphaned: %+v", r)
	}
	if _, err := c.sh.UpdateRule(c.ctx, ui, id, rule(shop)); err != nil {
		t.Fatal(err)
	}
	cfg, _ = c.sh.Config(c.ctx)
	if _, r := cfg.rule(id); r.Orphaned || r.Disabled {
		t.Fatalf("a rule with sites again is on: %+v", r)
	}
	state("moved to shop", id, true, shop)
}
