package shield

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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

type fakeSites struct {
	list       []sites.Site
	applied    []string
	fail       error
	refreshErr error
	refreshes  int
	st         *store.Store
	files      []sites.FileConflict
}

func (f *fakeSites) List(context.Context) ([]sites.Site, error) { return f.list, nil }

func (f *fakeSites) ApplyGuard(ctx context.Context, opts sites.Options, message string, build func(context.Context) (sites.Guard, error), commit edge.Commit) (*sites.Result, error) {
	g, err := build(ctx)
	if err != nil {
		return nil, err
	}
	conf := g.HTTP(f.list)
	for _, s := range f.list {
		conf += strings.Join(g.Server(s), "\n")
	}
	if opts.DryRun {
		return &sites.Result{Diff: conf, Changed: true}, nil
	}
	if f.fail != nil {
		return nil, f.fail
	}
	f.applied = append(f.applied, conf)
	return &sites.Result{Version: "v1", Changed: true}, f.st.Tx(ctx, func(q *db.Queries) error { return commit(ctx, q) })
}

func (f *fakeSites) Refresh(ctx context.Context, _ string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	f.refreshes++
	return f.refreshErr
}

func (f *fakeSites) GuardConflicts(context.Context, sites.Guard) ([]sites.FileConflict, error) {
	return f.files, nil
}

func site(id, name string) sites.Site {
	return sites.Site{ID: id, Name: name, Type: sites.TypeProxy, Enabled: true, Spec: sites.Spec{Domains: []string{name + ".example.com"}}}
}

func newService(t *testing.T, list ...sites.Site) (*Service, *fakeSites) {
	t.Helper()
	st := storetest.Open(t)
	fs := &fakeSites{list: list, st: st}
	return NewService(st, Deps{
		Sites:     fs,
		Allowlist: func(context.Context) ([]string, error) { return []string{"192.0.2.10"}, nil },
		GeoIP:     func(context.Context) (string, string) { return "/geo/country.mmdb", "" },
	}), fs
}

func blockPath(name string, values ...string) ShieldRule {
	return ShieldRule{Name: name, Action: ActionBlock, Conditions: []ShieldCondition{{Field: "path", Op: "starts", Values: values}}}
}

func TestValidateRule(t *testing.T) {
	known := map[string]bool{"s1": true}
	cases := []struct {
		name  string
		rule  ShieldRule
		field string
	}{
		{"no name", ShieldRule{Action: ActionBlock, Conditions: []ShieldCondition{{Field: "path", Op: "eq", Values: []string{"/a"}}}}, "r.name"},
		{"no conditions", ShieldRule{Name: "x", Action: ActionBlock}, "r.conditions"},
		{"bad op", ShieldRule{Name: "x", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "ip", Op: "contains", Values: []string{"1.2.3.4"}}}}, "r.conditions[0].op"},
		{"bad ip", ShieldRule{Name: "x", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "ip", Op: "in", Values: []string{"1.2.3.4/8"}}}}, "r.conditions[0].values[0]"},
		{"overlap", ShieldRule{Name: "x", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "ip", Op: "in", Values: []string{"10.0.0.0/8", "10.1.0.0/16"}}}}, "r.conditions[0].values[1]"},
		{"bad regex", ShieldRule{Name: "x", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "path", Op: "matches", Values: []string{"(a"}}}}, "r.conditions[0].values[0]"},
		{"two regexes", ShieldRule{Name: "x", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "path", Op: "matches", Values: []string{"a", "b"}}}}, "r.conditions[0].values"},
		{"relative path", ShieldRule{Name: "x", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "path", Op: "eq", Values: []string{"admin"}}}}, "r.conditions[0].values[0]"},
		{"header name", ShieldRule{Name: "x", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "header", Header: "x y", Op: "eq", Values: []string{"1"}}}}, "r.conditions[0].header"},
		{"limit missing", ShieldRule{Name: "x", Action: ActionLimit, Conditions: []ShieldCondition{{Field: "path", Op: "eq", Values: []string{"/a"}}}}, "r.limit.requests"},
		{"unknown site", ShieldRule{Name: "x", Action: ActionBlock, Sites: []string{"nope"}, Conditions: []ShieldCondition{{Field: "path", Op: "eq", Values: []string{"/a"}}}}, "r.sites[0]"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var fe *fielderr.Error
			if err := validateRule("r", &c.rule, known); !errors.As(err, &fe) || fe.Field != c.field {
				t.Fatalf("want %s, got %v", c.field, err)
			}
		})
	}
	r := ShieldRule{Name: " ok ", Action: ActionAllow, Ban: true, Conditions: []ShieldCondition{
		{Field: "ip", Op: "in", Values: []string{"::ffff:198.51.100.1", "203.0.113.0/24"}},
		{Field: "country", Op: "not_in", Values: []string{"xe", "xd"}},
		{Field: "asn", Op: "in", Values: []string{"AS13335"}},
		{Field: "method", Op: "in", Values: []string{"post", "POST"}},
		{Field: "header", Header: "X-Api-Key", Op: "eq", Values: []string{"abc"}},
	}}
	if err := validateRule("r", &r, known); err != nil {
		t.Fatal(err)
	}
	c := r.Conditions
	if r.Name != "ok" || r.Ban || c[0].Values[0] != "198.51.100.1/32" || c[1].Values[0] != "XD" || c[2].Values[0] != "13335" || len(c[3].Values) != 1 || c[4].Header != "x-api-key" {
		t.Fatalf("normalized: %+v", r)
	}
}

func TestRender(t *testing.T) {
	cfg := Config{
		Sites: map[string]string{"s1": ModeOn, "s2": ModeLog},
		Rules: []ShieldRule{
			{ID: "r-allow", Name: "office", Action: ActionAllow, Conditions: []ShieldCondition{{Field: "ip", Op: "in", Values: []string{"203.0.113.0/24"}}}},
			{ID: "r-env", Name: "env", Action: ActionBlock, Ban: true, Conditions: []ShieldCondition{{Field: "path", Op: "contains", Values: []string{"/.env", `a"b\c`}}}},
			{ID: "r-geo", Name: "geo admin", Action: ActionBlock, Conditions: []ShieldCondition{
				{Field: "path", Op: "starts", Values: []string{"/admin"}},
				{Field: "country", Op: "not_in", Values: []string{"XD", "XE"}},
			}},
			{ID: "r-login", Name: "login", Action: ActionLimit, Limit: &ShieldLimit{Requests: 10, Per: "minute"}, Sites: []string{"s1"}, Conditions: []ShieldCondition{
				{Field: "method", Op: "in", Values: []string{"POST"}},
			}},
			{ID: "r-asn", Name: "asn", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "asn", Op: "in", Values: []string{"64500"}}}},
			{ID: "r-off", Name: "off", Disabled: true, Action: ActionBlock, Conditions: []ShieldCondition{{Field: "user_agent", Op: "eq", Values: []string{""}}}},
			{ID: "r-log", Name: "log", LogOnly: true, Action: ActionBlock, Conditions: []ShieldCondition{{Field: "user_agent", Op: "eq", Values: []string{""}}}},
		},
	}
	g := NewGuard(cfg, Env{Trusted: []string{"192.0.2.10"}, Country: "/geo/country.mmdb"})
	list := []sites.Site{site("s1", "shop"), site("s2", "blog"), site("s3", "docs")}
	conf := g.HTTP(list)
	for _, want := range []string{
		"    192.0.2.10 1;",
		"map \"$sh_trust_ip:$http_x_ingrest_scan\" $sh_trust {\n    default 0;\n    \"1:\" 1;\n}",
		"geo $sh_rrallowc0 {\n    default 0;\n    203.0.113.0/24 1;\n}",
		"map $uri $sh_rrenvc0 {\n    default 0;\n    \"~(/\\\\.env)\" 1;\n    \"~(a\\\"b\\\\\\\\c)\" 1;\n}",
		"map $ingrest_country $sh_rrgeoc1 {\n    default 1;\n    \"\" 0;\n    \"~^(XD|XE)$\" 0;\n}",
		"map \"$sh_rrgeoc0$sh_rrgeoc1\" $sh_rrgeo {\n    default 0;\n    \"11\" 1;\n}",
		"map $request_method $sh_rrloginc0 {\n    default 0;\n    \"~^(POST)$\" 1;\n}",
		"map $shield $sh_krlogin {\n    default \"\";\n    \"r-login:limit\" $sh_client;\n    \"r-login:limit:pow\" $sh_client;\n}",
		"limit_req_zone $sh_krlogin zone=sh_rlogin:5m rate=10r/m;",
		"map \"$sh_trust$sh_rrallowc0$sh_rrenvc0$sh_rrgeo$sh_rrloginc0$sh_rrlogc0\" $sh_s_shop {",
		"map $http_sec_fetch_site $sh_ban {\n    default ban;\n    cross-site block;\n}",
		"    \"~^0{2}1\" \"r-env:$sh_ban\";",
		"    \"~^0{3}1\" \"r-geo:block\";",
		"    \"~^0{4}1\" \"r-login:limit\";",
		"    \"~^0{5}1\" \"r-log:block:log\";",
		"map \"$sh_trust$sh_rrallowc0$sh_rrenvc0$sh_rrgeo$sh_rrlogc0\" $sh_s_blog {",
		"    \"~^0{2}1\" \"r-env:ban:log\";",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("missing %q in\n%s", want, conf)
		}
	}
	for _, unwanted := range []string{"sh_rrasn", "sh_rroff", "sh_s_docs", "$ingrest_asn"} {
		if strings.Contains(conf, unwanted) {
			t.Errorf("unexpected %q", unwanted)
		}
	}
	if g.Inactive(cfg.Rules[4]) != "geoip" || g.Inactive(cfg.Rules[2]) != "" {
		t.Fatal("inactive reasons")
	}
	shop := strings.Join(g.Server(list[0]), "\n")
	for _, want := range []string{"set $shield $sh_s_shop;", `if ($shield ~ ":block$") { return 403; }`, "limit_req zone=sh_rlogin burst=10 nodelay;", "limit_req_status 429;"} {
		if !strings.Contains(shop, want) {
			t.Errorf("shop server missing %q:\n%s", want, shop)
		}
	}
	if blog := g.Server(list[1]); len(blog) != 1 || blog[0] != "set $shield $sh_s_blog;" {
		t.Errorf("log mode server: %v", blog)
	}
	if docs := g.Server(list[2]); docs != nil {
		t.Errorf("off site: %v", docs)
	}
}

func TestBanMapOnlyWhenUsed(t *testing.T) {
	block := blockPath("admin", "/admin")
	block.ID = "r1"
	for name, c := range map[string]struct {
		mode string
		edit func(*ShieldRule)
		want bool
	}{
		"block":         {ModeOn, func(*ShieldRule) {}, false},
		"ban":           {ModeOn, func(r *ShieldRule) { r.Ban = true }, true},
		"ban, disabled": {ModeOn, func(r *ShieldRule) { r.Ban, r.Disabled = true, true }, false},
		"ban, log only": {ModeOn, func(r *ShieldRule) { r.Ban, r.LogOnly = true, true }, false},
		"ban, log mode": {ModeLog, func(r *ShieldRule) { r.Ban = true }, false},
	} {
		r := block
		c.edit(&r)
		conf := NewGuard(Config{Sites: map[string]string{"s1": c.mode}, Rules: []ShieldRule{r}}, Env{}).HTTP([]sites.Site{site("s1", "shop")})
		if strings.Contains(conf, "map $http_sec_fetch_site ") != c.want || strings.Contains(conf, "r1:$sh_ban") != c.want {
			t.Errorf("%s:\n%s", name, conf)
		}
	}
}

func TestServiceRules(t *testing.T) {
	s, fs := newService(t, site("01900000-0000-7000-8000-000000000001", "shop"))
	ctx := t.Context()
	siteID := fs.list[0].ID

	if _, err := s.SetSiteMode(ctx, Options{}, siteID, ModeOn); err != nil {
		t.Fatal(err)
	}
	res, err := s.CreateRule(ctx, Options{Actor: "admin"}, blockPath("admin", "/admin"))
	if err != nil {
		t.Fatal(err)
	}
	id := res.Rule.ID
	if id == "" || !strings.Contains(fs.applied[len(fs.applied)-1], `"`+id+`:block"`) {
		t.Fatalf("rule not rendered: %+v\n%s", res.Rule, fs.applied[len(fs.applied)-1])
	}

	var fe *fielderr.Error
	bad := blockPath("bad", "nope")
	if _, err := s.CreateRule(ctx, Options{}, bad); !errors.As(err, &fe) || fe.Field != "conditions[0].values[0]" {
		t.Fatalf("relative field error: %v", err)
	}

	dry, err := s.CreateRule(ctx, Options{DryRun: true}, blockPath("dry", "/dry"))
	if err != nil || dry.Diff == "" {
		t.Fatalf("dry run: %v %+v", err, dry)
	}
	if cfg, _ := s.Config(ctx); len(cfg.Rules) != 1 {
		t.Fatalf("dry run saved: %d rules", len(cfg.Rules))
	}

	if _, err := s.SetPreset(ctx, Options{Sudo: true}, "generic", true, PresetScope{All: true}); err != nil {
		t.Fatal(err)
	}
	cfg, _ := s.Config(ctx)
	if len(cfg.Rules) != 3 || cfg.Rules[0].Managed != "generic/secrets" || cfg.Rules[2].ID != id || len(cfg.Presets) != 1 {
		t.Fatalf("preset rules: %+v", cfg)
	}
	managed := cfg.Rules[0]
	if _, err := s.DeleteRule(ctx, Options{}, managed.ID); !errors.Is(err, ErrManaged) {
		t.Fatalf("delete managed: %v", err)
	}
	upd := blockPath("hijack", "/x")
	upd.LogOnly = true
	res, err = s.UpdateRule(ctx, Options{}, managed.ID, upd)
	if err != nil {
		t.Fatal(err)
	}
	if res.Rule.Name != managed.Name || !res.Rule.LogOnly || res.Rule.Conditions[0].Field != "file" || res.Rule.Conditions[0].Op != "in" {
		t.Fatalf("managed update: %+v", res.Rule)
	}

	ids := []string{id, cfg.Rules[1].ID, managed.ID}
	if _, err := s.OrderRules(ctx, Options{}, ids[:2]); !errors.As(err, &fe) {
		t.Fatalf("partial order: %v", err)
	}
	if _, err := s.OrderRules(ctx, Options{Sudo: true}, ids); err != nil {
		t.Fatal(err)
	}
	if cfg, _ = s.Config(ctx); cfg.Rules[0].ID != id {
		t.Fatalf("order: %+v", cfg.Rules)
	}

	if _, err := s.SetPreset(ctx, Options{}, "generic", false, PresetScope{}); err != nil {
		t.Fatal(err)
	}
	if cfg, _ = s.Config(ctx); len(cfg.Rules) != 1 || len(cfg.Presets) != 0 {
		t.Fatalf("preset removed: %+v", cfg)
	}
	if _, err := s.SetPreset(ctx, Options{}, "nope", true, PresetScope{All: true}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown preset: %v", err)
	}
	if _, err := s.DeleteRule(ctx, Options{}, id); err != nil {
		t.Fatal(err)
	}

	fs.fail = errors.New("edge test failed")
	if _, err := s.CreateRule(ctx, Options{}, blockPath("x", "/x")); err == nil {
		t.Fatal("failed apply accepted")
	}
	if cfg, _ = s.Config(ctx); len(cfg.Rules) != 0 {
		t.Fatal("config saved after failed apply")
	}

	if _, err := s.SetSiteMode(ctx, Options{}, "missing", ModeOn); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown site: %v", err)
	}
	st, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Sites) != 1 || st.Sites[0].Mode != ModeOn || !st.GeoIP.Country || st.GeoIP.ASN || len(st.Presets) != len(Presets) {
		t.Fatalf("state: %+v", st)
	}
}

func TestPresetsValid(t *testing.T) {
	for _, p := range Presets {
		for _, r := range p.Rules {
			r.Conditions = append([]ShieldCondition(nil), r.Conditions...)
			if err := validateRule(r.Managed, &r, nil); err != nil {
				t.Errorf("%s: %v", r.Managed, err)
			}
			if PresetOf(r.Managed) != p.Key {
				t.Errorf("%s does not belong to %s", r.Managed, p.Key)
			}
		}
	}
}

func TestUpdateBotsUnused(t *testing.T) {
	s, _ := newService(t)
	s.deps.BotsFile = filepath.Join(t.TempDir(), "bots.json")
	if err := s.UpdateBots(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.deps.BotsFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ranges downloaded without a bot rule: %v", err)
	}
}

func TestRenderLimitKeys(t *testing.T) {
	cond := []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/api"}}}
	rules := []ShieldRule{
		{ID: "r-ip", Name: "ip", Action: ActionLimit, Limit: &ShieldLimit{Requests: 5, Per: "second"}, Conditions: cond},
		{ID: "r-path", Name: "path", Action: ActionLimit, Limit: &ShieldLimit{Requests: 5, Per: "second", Key: "ip_path"}, Conditions: cond},
		{ID: "r-key", Name: "key", Action: ActionLimit, Limit: &ShieldLimit{Requests: 5, Per: "second", Key: "header", Header: "X-Api-Key"}, Conditions: cond},
	}
	known := map[string]bool{}
	for i := range rules {
		if err := validateRule("r", &rules[i], known); err != nil {
			t.Fatal(err)
		}
	}
	if rules[0].Limit.Key != "ip" || rules[2].Limit.Header != "x-api-key" {
		t.Fatalf("normalized: %+v %+v", rules[0].Limit, rules[2].Limit)
	}
	bad := ShieldRule{Name: "bad", Action: ActionLimit, Limit: &ShieldLimit{Requests: 5, Per: "second", Key: "header", Header: "x y"}, Conditions: cond}
	if err := validateRule("r", &bad, known); err == nil {
		t.Fatal("bad header accepted")
	}
	g := NewGuard(Config{Sites: map[string]string{"s1": ModeOn}, Rules: rules}, Env{})
	conf := g.HTTP([]sites.Site{site("s1", "shop")})
	for _, want := range []string{
		"\"r-ip:limit\" $sh_client;",
		"\"r-path:limit\" \"$sh_client$uri\";",
		"map $http_x_api_key $sh_khrkey {\n    \"\" \"c$sh_client\";\n    default \"h$http_x_api_key\";\n}",
		"\"r-key:limit\" $sh_khrkey;",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("missing %q", want)
		}
	}
	server := strings.Join(g.Server(site("s1", "shop")), "\n")
	if !strings.Contains(server, "set_by_lua_block $sh_client {") || strings.Index(server, "set_by_lua_block") > strings.Index(server, "limit_req zone=sh_rip") {
		t.Error(server)
	}
	logOnly := NewGuard(Config{Sites: map[string]string{"s1": ModeLog}, Rules: rules}, Env{})
	if c := logOnly.HTTP([]sites.Site{site("s1", "shop")}); strings.Contains(c, "limit_req_zone") || strings.Contains(c, "$sh_client") {
		t.Error("log-only site renders limit zones")
	}
	if t.Failed() {
		t.Log(conf)
	}
}

func TestPresetScopeAndUnknownPresets(t *testing.T) {
	cfg := Config{Presets: []string{"laravel", "generic", "static"}, Rules: []ShieldRule{
		{ID: "a", Managed: "laravel/login"},
		{ID: "b", Managed: "static/methods"},
		{ID: "c", Managed: "generic/secrets"},
		{ID: "d"},
	}}
	cfg.normalize()
	if len(cfg.Presets) != 1 || cfg.Presets[0] != "generic" || len(cfg.Rules) != 2 || cfg.Rules[0].ID != "c" || cfg.Rules[1].ID != "d" {
		t.Fatalf("unknown presets stay: %+v", cfg)
	}

	s, list := newService(t, sites.Site{ID: "s1", Name: "one", Type: sites.TypeStatic}, sites.Site{ID: "s2", Name: "two", Type: sites.TypeStatic})
	ctx := t.Context()
	var fe *fielderr.Error
	if _, err := s.SetPreset(ctx, Options{}, "api", true, PresetScope{}); !errors.As(err, &fe) || fe.Field != "sites" {
		t.Fatalf("no scope: %v", err)
	}
	if _, err := s.SetPreset(ctx, Options{}, "api", true, PresetScope{Sites: []string{"nope"}}); !errors.As(err, &fe) || fe.Field != "sites" {
		t.Fatalf("unknown site: %v", err)
	}
	id := list.list[0].ID
	if _, err := s.SetPreset(ctx, Options{}, "api", true, PresetScope{Sites: []string{id}}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Config(ctx)
	if len(got.Rules) != 1 || len(got.Rules[0].Sites) != 1 || got.Rules[0].Sites[0] != id {
		t.Fatalf("scope lost: %+v", got.Rules)
	}

	list.list = list.list[1:]
	if _, err := s.SetPreset(ctx, Options{Sudo: true}, "generic", true, PresetScope{All: true}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Config(ctx)
	for _, r := range got.Rules {
		if r.Managed == "api/limit" && !r.Disabled {
			t.Fatalf("rule of a deleted site became global: %+v", r)
		}
	}
}

func TestRuleToggleSequence(t *testing.T) {
	ctx := context.Background()
	s, fs := newService(t, site("s1", "a"))
	if _, err := s.SetSiteMode(ctx, Options{}, "s1", ModeOn); err != nil {
		t.Fatal(err)
	}
	res, err := s.CreateRule(ctx, Options{}, blockPath("first", "/zz-probe"))
	if err != nil {
		t.Fatal(err)
	}
	id := res.Rule.ID
	rule := func() ShieldRule {
		t.Helper()
		cfg, err := s.Config(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, r := cfg.rule(id)
		if r == nil {
			t.Fatal("rule is gone")
		}
		return *r
	}
	want := func(name string, disabled bool) {
		t.Helper()
		r := rule()
		if r.Name != name || r.Disabled != disabled {
			t.Fatalf("got %q disabled=%v, want %q disabled=%v", r.Name, r.Disabled, name, disabled)
		}
		if got := strings.Contains(fs.applied[len(fs.applied)-1], "/zz-probe"); got == disabled {
			t.Fatalf("rendered=%v with disabled=%v", got, disabled)
		}
	}
	want("first", false)

	stale := rule()
	if _, err := s.UpdateRule(ctx, Options{}, id, blockPath("renamed", "/zz-probe")); err != nil {
		t.Fatal(err)
	}
	if stale.Name != "first" {
		t.Fatal(stale.Name)
	}
	if _, err := s.SetRuleEnabled(ctx, Options{}, id, false); err != nil {
		t.Fatal(err)
	}
	want("renamed", true)

	applied := len(fs.applied)
	if _, err := s.SetRuleEnabled(ctx, Options{DryRun: true}, id, true); err != nil {
		t.Fatal(err)
	}
	if len(fs.applied) != applied || !rule().Disabled {
		t.Fatal("dry run persisted")
	}

	if _, err := s.SetRuleEnabled(ctx, Options{}, id, true); err != nil {
		t.Fatal(err)
	}
	want("renamed", false)
	if _, err := s.SetRuleEnabled(ctx, Options{}, id, true); err != nil {
		t.Fatal(err)
	}
	want("renamed", false)

	if _, err := s.SetRuleEnabled(ctx, Options{}, "missing", false); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	fs.fail = errors.New("nginx -t failed")
	if _, err := s.SetRuleEnabled(ctx, Options{}, id, false); err == nil {
		t.Fatal("apply failure was lost")
	}
	if rule().Disabled {
		t.Fatal("failed apply persisted")
	}
}

func TestPresetScopeKeepsRuleFlags(t *testing.T) {
	ctx := t.Context()
	s, _ := newService(t, sites.Site{ID: "s1", Name: "one", Type: sites.TypeStatic}, sites.Site{ID: "s2", Name: "two", Type: sites.TypeStatic})
	rule := func() ShieldRule {
		t.Helper()
		cfg, err := s.Config(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range cfg.Rules {
			if r.Managed == "wordpress-probes/paths" {
				return r
			}
		}
		t.Fatal("preset rule is missing")
		return ShieldRule{}
	}
	must := func(_ *Result, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.SetPreset(ctx, Options{Sudo: true}, "wordpress-probes", true, PresetScope{Sites: []string{"s1"}}))
	first := rule()
	must(s.SetRuleEnabled(ctx, Options{}, first.ID, false))
	steps := []struct {
		name     string
		do       func()
		disabled bool
		sites    []string
		sameID   bool
	}{
		{"widen to s2", func() {
			must(s.SetPreset(ctx, Options{Sudo: true}, "wordpress-probes", true, PresetScope{Sites: []string{"s1", "s2"}}))
		}, true, []string{"s1", "s2"}, true},
		{"all sites", func() { must(s.SetPreset(ctx, Options{Sudo: true}, "wordpress-probes", true, PresetScope{All: true})) }, true, nil, true},
		{"enable the rule", func() { must(s.SetRuleEnabled(ctx, Options{Sudo: true}, first.ID, true)) }, false, nil, true},
		{"narrow to s2", func() {
			must(s.SetPreset(ctx, Options{Sudo: true}, "wordpress-probes", true, PresetScope{Sites: []string{"s2"}}))
		}, false, []string{"s2"}, true},
	}
	for _, st := range steps {
		st.do()
		r := rule()
		if r.Disabled != st.disabled || !slices.Equal(r.Sites, st.sites) || (r.ID == first.ID) != st.sameID {
			t.Fatalf("%s: disabled %v sites %v id kept %v", st.name, r.Disabled, r.Sites, r.ID == first.ID)
		}
	}
	must(s.SetPreset(ctx, Options{}, "wordpress-probes", false, PresetScope{}))
	must(s.SetPreset(ctx, Options{Sudo: true}, "wordpress-probes", true, PresetScope{Sites: []string{"s1"}}))
	if r := rule(); r.Disabled || r.ID == first.ID {
		t.Fatalf("a re-enabled preset starts fresh: %+v", r)
	}
}

func TestPresetLimitNeverShadowsRules(t *testing.T) {
	s, _ := newService(t, site("s1", "shop"))
	ctx := t.Context()
	steps := []func() error{
		func() error { _, err := s.CreateRule(ctx, Options{}, blockPath("before", "/a")); return err },
		func() error { _, err := s.SetPreset(ctx, Options{}, "api", true, PresetScope{All: true}); return err },
		func() error { _, err := s.CreateRule(ctx, Options{}, blockPath("after", "/b")); return err },
		func() error {
			_, err := s.SetPreset(ctx, Options{Sudo: true}, "generic", true, PresetScope{All: true})
			return err
		},
		func() error {
			_, err := s.SetPreset(ctx, Options{}, "api", true, PresetScope{Sites: []string{"s1"}})
			return err
		},
	}
	for i, step := range steps {
		if err := step(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		cfg, err := s.Config(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			continue
		}
		if last := cfg.Rules[len(cfg.Rules)-1]; last.Managed != "api/limit" {
			t.Fatalf("step %d: catch-all limit is not last: %+v", i, cfg.Rules)
		}
		g := NewGuard(cfg, Env{})
		idx := g.rulesFor(site("s1", "shop"))
		if r := g.cfg.Rules[idx[len(idx)-1]]; r.Managed != "api/limit" {
			t.Fatalf("step %d: decided last: %s", i, r.Name)
		}
	}
}

func TestRuleNotesFollowSiteModes(t *testing.T) {
	svc, _ := newService(t, site("s1", "shop"), site("s2", "blog"))
	ctx := t.Context()
	notes := func(step string, res *Result, err error, want ...string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if len(res.Notes) != len(want) {
			t.Fatalf("%s: notes %q, want %q", step, res.Notes, want)
		}
		for i, w := range want {
			if !strings.Contains(res.Notes[i], w) {
				t.Fatalf("%s: note %q, want %q", step, res.Notes[i], w)
			}
		}
	}
	shopRule := blockPath("admin", "/admin")
	shopRule.Sites = []string{"s1"}
	res, err := svc.CreateRule(ctx, Options{DryRun: true}, shopRule)
	notes("dry run on an off site", res, err, "Shield is off on shop")
	res, err = svc.CreateRule(ctx, Options{}, shopRule)
	notes("created on an off site", res, err, "Shield is off on shop")
	id := res.Rule.ID
	res, err = svc.CreateRule(ctx, Options{}, blockPath("everywhere", "/x"))
	notes("no sites while every site is off", res, err, "every site")
	everywhere := res.Rule.ID

	if _, err := svc.SetSiteMode(ctx, Options{}, "s1", ModeOn); err != nil {
		t.Fatal(err)
	}
	res, err = svc.UpdateRule(ctx, Options{}, id, shopRule)
	notes("site on", res, err)
	both := shopRule
	both.Sites = []string{"s1", "s2"}
	res, err = svc.UpdateRule(ctx, Options{}, id, both)
	notes("one of two sites off", res, err, "Shield is off on blog")
	all := blockPath("everywhere", "/x")
	res, err = svc.UpdateRule(ctx, Options{}, everywhere, all)
	notes("no sites while one site is on", res, err)

	if _, err := svc.SetSiteMode(ctx, Options{}, "s1", ModeLog); err != nil {
		t.Fatal(err)
	}
	res, err = svc.UpdateRule(ctx, Options{}, id, shopRule)
	notes("site logs only", res, err, "only logs on shop")
	allow := shopRule
	allow.Action = ActionAllow
	res, err = svc.UpdateRule(ctx, Options{}, id, allow)
	notes("allow rule on a logging site", res, err)
	off := shopRule
	off.Disabled = true
	res, err = svc.UpdateRule(ctx, Options{}, id, off)
	notes("disabled rule", res, err)
}
