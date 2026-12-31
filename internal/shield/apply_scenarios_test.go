package shield

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type noCerts struct{}

func (noCerts) Files(string) (string, string, bool)          { return "", "", false }
func (noCerts) Exists(context.Context, string) (bool, error) { return false, nil }

type scene struct {
	t     *testing.T
	ctx   context.Context
	sites *sites.Service
	sh    *Service
	st    *store.Store
	conf  string
}

func newScene(t *testing.T) *scene {
	t.Helper()
	root := t.TempDir()
	st := storetest.OpenAt(t, filepath.Join(root, "db"))
	run := filepath.Join(root, "run")
	paths := edge.Paths{
		Conf: filepath.Join(root, "conf"), Certs: filepath.Join(root, "certs"), ACME: filepath.Join(root, "acme"),
		Sites: filepath.Join(root, "sites"), GeoIP: filepath.Join(root, "geoip"), Logs: filepath.Join(root, "logs"),
		Cache: filepath.Join(root, "cache"), Run: run, Upstreams: filepath.Join(run, "upstreams"), Listen: filepath.Join(run, "listen"),
		APISocket: filepath.Join(run, "api", "api.sock"),
	}
	svc := sites.NewService(st, edge.NewManager(paths, st, nil, edge.OSHost{}), noCerts{})
	sh := NewService(st, Deps{Sites: svc})
	svc.SetGuard(sh.SitesGuard)
	return &scene{t: t, ctx: t.Context(), sites: svc, sh: sh, st: st, conf: paths.Conf}
}

var (
	sudo = sites.Options{Actor: "test", Sudo: true}
	ui   = Options{Actor: "test"}
)

func (c *scene) site(name string) string {
	c.t.Helper()
	res, err := c.sites.Create(c.ctx, sites.Site{Name: name, Type: sites.TypeProxy, Enabled: true, Spec: sites.Spec{
		Domains:   []string{name + ".example.com"},
		Upstreams: []sites.Upstream{{Name: "app", Servers: []sites.Server{{Address: "127.0.0.1:8080"}}}},
		Proxy:     &sites.Proxy{Upstream: "app"},
	}}, sudo)
	if err != nil {
		c.t.Fatal(err)
	}
	return res.Site.ID
}

func (c *scene) disk(name string) string {
	c.t.Helper()
	b, err := os.ReadFile(filepath.Join(c.conf, "current", "http.d", name+".conf"))
	if err != nil {
		c.t.Fatal(err)
	}
	return string(b)
}

func (c *scene) guardFile() string {
	c.t.Helper()
	b, err := os.ReadFile(filepath.Join(c.conf, "current", sites.GuardFile))
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if err != nil {
		c.t.Fatal(err)
	}
	return string(b)
}

func (c *scene) hand(id, from, to string) {
	c.t.Helper()
	cfg, err := c.sites.Config(c.ctx, id)
	if err != nil {
		c.t.Fatal(err)
	}
	if !strings.Contains(cfg.Content, from) {
		c.t.Fatalf("%q not in\n%s", from, cfg.Content)
	}
	if _, err := c.sites.SetConf(c.ctx, id, strings.Replace(cfg.Content, from, to, 1), sudo); err != nil {
		c.t.Fatal(err)
	}
}

func (c *scene) conflict(id string) bool {
	c.t.Helper()
	st, err := c.sh.State(c.ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	i := slices.IndexFunc(st.Sites, func(s ShieldSiteItem) bool { return s.ID == id })
	return st.Sites[i].Conflict
}

func limitRule(name string, sitesIDs ...string) ShieldRule {
	return ShieldRule{Name: name, Action: ActionLimit, Sites: sitesIDs, Limit: &ShieldLimit{Requests: 5, Per: "second"}, Conditions: []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/" + name}}}}
}

var zoneRe = regexp.MustCompile(`limit_req zone=(sh_\w+) burst=(\d+)`)

func (c *scene) zones(name string) map[string]string {
	c.t.Helper()
	out := map[string]string{}
	for _, m := range zoneRe.FindAllStringSubmatch(c.disk(name), -1) {
		out[m[1]] = m[2]
	}
	return out
}

func (c *scene) zonesBound(name string) {
	c.t.Helper()
	declared := c.guardFile()
	for z := range c.zones(name) {
		if !strings.Contains(declared, "zone="+z+":") {
			c.t.Fatalf("zone %s has no declaration in\n%s", z, declared)
		}
	}
}

func TestDetachedSiteTakesNoShield(t *testing.T) {
	c := newScene(t)
	c.site("plain")
	res, err := c.sites.Create(c.ctx, sites.Site{Name: "raw", Type: sites.TypeProxy, Enabled: true, Spec: sites.Spec{
		Domains:   []string{"raw.example.com"},
		Upstreams: []sites.Upstream{{Name: "app", Servers: []sites.Server{{Address: "127.0.0.1:8080"}}}},
		Proxy:     &sites.Proxy{Upstream: "app"},
		Custom:    "server {\n    listen 80;\n    server_name raw.example.com;\n}\n",
	}}, sudo)
	if err != nil {
		t.Fatal(err)
	}
	id := res.Site.ID
	var fe *fielderr.Error
	if _, err := c.sh.SetSiteMode(c.ctx, ui, id, ModeOn); !errors.As(err, &fe) {
		t.Fatalf("mode on a detached site: %v", err)
	}
	if _, err := c.sh.SetSiteMode(c.ctx, ui, id, ModeOff); err != nil {
		t.Fatalf("off must stay possible: %v", err)
	}
	cfg := Config{Sites: map[string]string{id: ModeOn}, WAF: WAFConfig{Sites: map[string]WAFSite{id: {Mode: WAFBlock, Paranoia: 1, Inbound: 5, Outbound: 4}}}}
	g := NewGuard(cfg, Env{WAFModule: true, CRS: "/crs", WAFRules: "/w"})
	list := []sites.Site{*res.Site}
	if conf := g.HTTP(list); strings.Contains(conf, "$sh_s_") || strings.Contains(conf, "modsecurity") {
		t.Fatalf("detached site in the guard file:\n%s", conf)
	}
	if g.Extra(list) != nil {
		t.Fatal("WAF rules emitted for a detached site")
	}
	if err := c.st.Tx(c.ctx, func(q *db.Queries) error { return save(c.ctx, q, cfg) }); err != nil {
		t.Fatal(err)
	}
	st, err := c.sh.State(c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(st.Sites, func(s ShieldSiteItem) bool { return s.ID == id })
	if st.Sites[i].Inactive != "custom" {
		t.Fatalf("%+v", st.Sites[i])
	}
}

func TestGuardConflictIsReportedAndRetried(t *testing.T) {
	c := newScene(t)
	id := c.site("app")
	other := c.site("other")
	if _, err := c.sh.CreateRule(c.ctx, ui, limitRule("api")); err != nil {
		t.Fatal(err)
	}
	c.hand(id, `set $shield "";`, `set $shield "test";`)

	steps := []struct {
		name string
		mode string
		want string
	}{
		{"on", ModeOn, "set $shield $sh_s_app;"},
		{"log", ModeLog, "set $shield $sh_s_app;"},
	}
	for _, s := range steps {
		res, err := c.sh.SetSiteMode(c.ctx, ui, id, s.mode)
		if err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		if len(res.Files) != 1 || res.Files[0].SiteID != id {
			t.Fatalf("%s: conflict not reported: %+v", s.name, res.Files)
		}
		if !c.conflict(id) {
			t.Fatalf("%s: shield status does not show the conflict", s.name)
		}
		if c.conflict(other) {
			t.Fatalf("%s: another site reported", s.name)
		}
		if strings.Contains(c.disk("app"), s.want) {
			t.Fatalf("%s: the hand edit must stay", s.name)
		}
		if !strings.Contains(c.disk("app"), `set $shield "test";`) {
			t.Fatalf("%s: hand edit lost:\n%s", s.name, c.disk("app"))
		}
	}
	if _, err := c.sh.SetSiteMode(c.ctx, ui, other, ModeOn); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.disk("other"), "set $shield $sh_s_other;") {
		t.Fatal("a hand edit in one site held back another")
	}
	c.hand(id, `set $shield "test";`, `set $shield "";`)
	if !strings.Contains(c.disk("app"), "set $shield $sh_s_app;") {
		t.Fatalf("mode never reached the file after the hand edit was removed:\n%s", c.disk("app"))
	}
	if c.conflict(id) {
		t.Fatal("conflict stayed after the file was fixed")
	}
	res, err := c.sh.SetSiteMode(c.ctx, ui, id, ModeOn)
	if err != nil || len(res.Files) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if !strings.Contains(c.disk("app"), `":block$"`) {
		t.Fatalf("mode on not rendered:\n%s", c.disk("app"))
	}
}

func TestRemovedGuardLineIsReported(t *testing.T) {
	c := newScene(t)
	id := c.site("app")
	if _, err := c.sh.CreateRule(c.ctx, ui, limitRule("api")); err != nil {
		t.Fatal(err)
	}
	c.hand(id, `set $shield "";`+"\n", "\n")
	res, err := c.sh.SetSiteMode(c.ctx, ui, id, ModeOn)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 1 {
		t.Fatalf("removed line must be a conflict: %+v", res.Files)
	}
	res, err = c.sh.SetSiteMode(c.ctx, ui, id, ModeOff)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 0 || c.conflict(id) {
		t.Fatalf("turning Shield off leaves nothing to report: %+v", res.Files)
	}
}

func TestZonesFollowTheRule(t *testing.T) {
	c := newScene(t)
	id := c.site("app")
	if _, err := c.sh.SetSiteMode(c.ctx, ui, id, ModeOn); err != nil {
		t.Fatal(err)
	}
	var rules []*ShieldRule
	for _, n := range []string{"a", "b", "c"} {
		res, err := c.sh.CreateRule(c.ctx, ui, limitRule(n))
		if err != nil {
			t.Fatal(err)
		}
		rules = append(rules, res.Rule)
		c.zonesBound("app")
	}
	zone := func(r *ShieldRule) string { return zoneName(ruleKey(r.ID)) }
	before := c.zones("app")
	for _, r := range rules {
		if before[zone(r)] != "5" {
			t.Fatalf("zone of %s missing: %v", r.Name, before)
		}
	}
	c.hand(id, "limit_req zone="+zone(rules[1])+" burst=5", "limit_req zone="+zone(rules[1])+" burst=50")
	if _, err := c.sh.OrderRules(c.ctx, ui, []string{rules[2].ID, rules[0].ID, rules[1].ID}); err != nil {
		t.Fatal(err)
	}
	if got := c.zones("app"); got[zone(rules[1])] != "50" || got[zone(rules[0])] != "5" {
		t.Fatalf("reorder moved a hand edit to another rule: %v", got)
	}
	c.zonesBound("app")
	if _, err := c.sh.DeleteRule(c.ctx, ui, rules[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.zones("app")[zone(rules[0])]; ok {
		t.Fatal("deleted rule kept its zone line")
	}
	var conflict *sites.ConflictError
	if _, err := c.sh.DeleteRule(c.ctx, ui, rules[1].ID); !errors.As(err, &conflict) || conflict.Site != "app" {
		t.Fatalf("deleting a rule with a hand-edited limit must name the site: %v", err)
	}
	if !strings.Contains(c.guardFile(), "zone="+zone(rules[1])+":") {
		t.Fatal("a refused delete changed the guard file")
	}
	cfg, _ := c.sh.Config(c.ctx)
	if _, r := cfg.rule(rules[1].ID); r == nil {
		t.Fatal("a refused delete changed the config")
	}
}

func TestFailedCommitKeepsConfigAndFiles(t *testing.T) {
	c := newScene(t)
	id := c.site("app")
	if _, err := c.sh.SetSiteMode(c.ctx, ui, id, ModeOn); err != nil {
		t.Fatal(err)
	}
	cur, _ := c.sh.Config(c.ctx)
	disk := c.disk("app")
	boom := errors.New("write failed")
	g, err := c.sh.Guard(c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	next := cur
	next.Rules = append(slices.Clone(cur.Rules), limitRule("x"))
	next.Rules[len(next.Rules)-1].ID = NewID()
	_, err = c.sites.ApplyGuard(c.ctx, ui, "x", func(context.Context) (sites.Guard, error) { return NewGuard(next, g.env), nil }, func(ctx context.Context, q *db.Queries) error {
		if err := save(ctx, q, next); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
	if got, _ := c.sh.Config(c.ctx); len(got.Rules) != len(cur.Rules) {
		t.Fatalf("config survived a failed commit: %+v", got.Rules)
	}
	if c.disk("app") != disk {
		t.Fatal("live file changed by a failed commit")
	}
}

func TestRuleOfDeletedSitesStaysOff(t *testing.T) {
	c := newScene(t)
	a, b := c.site("a"), c.site("b")
	if _, err := c.sh.SetSiteMode(c.ctx, ui, b, ModeOn); err != nil {
		t.Fatal(err)
	}
	rule := limitRule("admin", a)
	res, err := c.sh.CreateRule(c.ctx, ui, rule)
	if err != nil {
		t.Fatal(err)
	}
	id := res.Rule.ID
	if _, err := c.sites.Delete(c.ctx, a, sudo); err != nil {
		t.Fatal(err)
	}
	if _, err := c.sh.CreateRule(c.ctx, ui, limitRule("other", b)); err != nil {
		t.Fatal(err)
	}
	cfg, _ := c.sh.Config(c.ctx)
	_, cur := cfg.rule(id)
	if !cur.Disabled || !cur.Orphaned {
		t.Fatalf("%+v", cur)
	}
	assertOff := func(step string) {
		t.Helper()
		if strings.Contains(c.guardFile(), `"`+id+`:`) {
			t.Fatalf("%s: rule reached other sites:\n%s", step, c.guardFile())
		}
	}
	assertOff("deleted")
	var fe *fielderr.Error
	if _, err := c.sh.SetRuleEnabled(c.ctx, ui, id, true); !errors.As(err, &fe) {
		t.Fatalf("toggle: %v", err)
	}
	assertOff("toggle")
	spec := limitRule("admin")
	if _, err := c.sh.UpdateRule(c.ctx, ui, id, spec); !errors.As(err, &fe) {
		t.Fatalf("edit without sites: %v", err)
	}
	assertOff("edit")
	spec.Disabled = true
	if _, err := c.sh.UpdateRule(c.ctx, ui, id, spec); err != nil {
		t.Fatal(err)
	}
	if _, err := c.sh.SetRuleEnabled(c.ctx, ui, id, true); !errors.As(err, &fe) {
		t.Fatalf("marker lost on a save: %v", err)
	}
	st, err := c.sh.State(c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(st.Rules, func(r ShieldRuleItem) bool { return r.ID == id })
	if st.Rules[i].Inactive != "orphaned" {
		t.Fatalf("%+v", st.Rules[i])
	}
	spec = limitRule("admin", b)
	if _, err := c.sh.UpdateRule(c.ctx, ui, id, spec); err != nil {
		t.Fatal(err)
	}
	cfg, _ = c.sh.Config(c.ctx)
	if _, cur := cfg.rule(id); cur.Orphaned || cur.Disabled {
		t.Fatalf("%+v", cur)
	}
	if !strings.Contains(c.guardFile(), `"`+id+`:limit"`) {
		t.Fatal("rule with a new site is not rendered")
	}
}

func TestPresetOfDeletedSitesTurnsOnForNewSites(t *testing.T) {
	c := newScene(t)
	a, b := c.site("a"), c.site("b")
	for _, id := range []string{a, b} {
		if _, err := c.sh.SetSiteMode(c.ctx, ui, id, ModeOn); err != nil {
			t.Fatal(err)
		}
	}
	rule := func(step string) ShieldRule {
		t.Helper()
		cfg, err := c.sh.Config(c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(cfg.Rules, func(r ShieldRule) bool { return r.Managed == "wordpress-probes/paths" })
		if i < 0 {
			t.Fatalf("%s: preset rule is missing", step)
		}
		return cfg.Rules[i]
	}
	if _, err := c.sh.SetPreset(c.ctx, sudo, "wordpress-probes", true, PresetScope{Sites: []string{a}}); err != nil {
		t.Fatal(err)
	}
	first := rule("enabled")
	if _, err := c.sites.Delete(c.ctx, a, sudo); err != nil {
		t.Fatal(err)
	}
	if _, err := c.sh.CreateRule(c.ctx, ui, limitRule("other", b)); err != nil {
		t.Fatal(err)
	}
	if r := rule("site deleted"); !r.Orphaned || !r.Disabled {
		t.Fatalf("site deleted: %+v", r)
	}
	if _, err := c.sh.SetPreset(c.ctx, sudo, "wordpress-probes", true, PresetScope{Sites: []string{b}}); err != nil {
		t.Fatal(err)
	}
	r := rule("new site")
	if r.Orphaned || r.Disabled || r.ID != first.ID || !slices.Equal(r.Sites, []string{b}) {
		t.Fatalf("new site: %+v", r)
	}
	if !strings.Contains(c.guardFile(), `"`+r.ID+`:`) {
		t.Fatal("preset rule for the new site is not rendered")
	}
	if _, err := c.sh.SetRuleEnabled(c.ctx, ui, r.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.sh.SetPreset(c.ctx, sudo, "wordpress-probes", true, PresetScope{All: true}); err != nil {
		t.Fatal(err)
	}
	if r := rule("owner disabled, then all sites"); !r.Disabled || r.Orphaned || len(r.Sites) != 0 {
		t.Fatalf("owner disabled, then all sites: %+v", r)
	}
}
