package sites

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestDefaultSecurityHeaders(t *testing.T) {
	static := Site{Name: "web", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"web.test"}, Static: &Static{}}}
	for _, tc := range []struct {
		name string
		site Site
		want []string
	}{
		{"proxy", proxySite("app", "app.test"), defaultSecurity},
		{"static", static, defaultSecurity},
		{"explicit none", func() Site { s := proxySite("app", "app.test"); s.Spec.Security = []string{}; return s }(), nil},
		{"explicit preset", func() Site { s := proxySite("app", "app.test"); s.Spec.Security = []string{"csp"}; return s }(), []string{"csp"}},
		{"own frame header", func() Site {
			s := proxySite("app", "app.test")
			s.Spec.Headers = []Header{{Name: "x-frame-options", Value: "DENY"}}
			return s
		}(), []string{"nosniff", "referrer"}},
		{"redirect", Site{Name: "r", Type: TypeRedirect, Enabled: true, Spec: Spec{Domains: []string{"r.test"}, Redirect: &Redirect{URL: "https://example.com"}}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newScene(t)
			id := c.create(tc.site)
			got := c.spec(id).Security
			if !slices.Equal(got, tc.want) {
				t.Fatalf("security %v, want %v", got, tc.want)
			}
			if tc.site.Type == TypeRedirect {
				return
			}
			conf := c.config(id).Content
			for _, k := range securityOrder[:4] {
				line := "add_header " + securityPresets[k].Name + " \"" + securityValue(k) + "\" always;"
				if strings.Contains(conf, line) != slices.Contains(tc.want, k) {
					t.Fatalf("%s: line %q present %v\n%s", k, line, !slices.Contains(tc.want, k), conf)
				}
			}
			if cfg := c.config(id); len(cfg.Drift) > 0 || len(cfg.Extra) > 0 {
				t.Fatalf("drift %v extra %v", cfg.Drift, cfg.Extra)
			}
		})
	}
}

func TestDefaultSecurityOnlyOnCreate(t *testing.T) {
	c := newScene(t)
	var body siteBody
	if err := json.Unmarshal([]byte(`{"name":"app","type":"proxy","spec":{"domains":["app.test"],"upstreams":[{"name":"app","servers":[{"address":"127.0.0.1:8080"}]}],"proxy":{"upstream":"app"},"security_headers":[]}}`), &body); err != nil {
		t.Fatal(err)
	}
	none := c.create(body.site())
	if s := c.spec(none).Security; len(s) != 0 {
		t.Fatalf("explicit empty list got %v", s)
	}
	id := c.create(proxySite("web", "web.test"))
	c.mustUpdate(id, func(s *Site) { s.Spec.Security = nil })
	if s := c.spec(id).Security; len(s) != 0 {
		t.Fatalf("update brought defaults back: %v", s)
	}
	if strings.Contains(c.config(id).Content, "$ingrest_sec_") {
		t.Fatal(c.config(id).Content)
	}
}

func TestSecurityHeadersCommonMaps(t *testing.T) {
	c := newScene(t)
	c.create(proxySite("app", "app.test"))
	common := c.common()
	for _, want := range []string{
		"map \"$upstream_http_x_accel_redirect|$upstream_http_x_content_type_options\" $ingrest_sec_nosniff {\n    volatile;\n    \"|\" \"nosniff\";\n    \"~^[^|]\" \"nosniff\";\n    default \"\";\n}",
		"map \"$upstream_http_x_accel_redirect|$upstream_http_x_frame_options\" $ingrest_sec_frame {",
		"map \"$upstream_http_x_accel_redirect|$upstream_http_referrer_policy\" $ingrest_sec_referrer {",
		"map \"$upstream_http_x_accel_redirect|$upstream_http_permissions_policy\" $ingrest_sec_permissions {",
	} {
		if !strings.Contains(common, want) {
			t.Fatalf("no %q in\n%s", want, common)
		}
	}
	if strings.Contains(common, "$ingrest_sec_csp") {
		t.Fatal("csp got a map")
	}
}

func TestSecurityHeadersFromOldGenerator(t *testing.T) {
	c := newScene(t)
	id := c.create(proxySite("app", "app.test"))
	literal := func(col string) string {
		q := col
		for _, k := range defaultSecurity {
			q = "replace(" + q + ", '\"" + securityVar(k) + "\"', '\"" + securityPresets[k].Value + "\"')"
		}
		return q
	}
	if _, err := c.svc.st.DB.ExecContext(c.ctx, "UPDATE site_files SET gen = 'old', conf = "+literal("conf")+", base = "+literal("base")); err != nil {
		t.Fatal(err)
	}
	check := func(step string, want []string, pending, vars bool) {
		t.Helper()
		sp := c.spec(id)
		if !slices.Equal(sp.Security, want) || len(sp.Headers) != 0 {
			t.Fatalf("%s: security %v headers %v", step, sp.Security, sp.Headers)
		}
		cfg := c.config(id)
		drift := slices.DeleteFunc(slices.Clone(cfg.Drift), func(f string) bool { return pending && f == "spec.headers" })
		if cfg.GeneratorUpdate != pending || len(drift) > 0 || len(cfg.Extra) > 0 {
			t.Fatalf("%s: pending %v drift %v extra %v", step, cfg.GeneratorUpdate, cfg.Drift, cfg.Extra)
		}
		for _, k := range defaultSecurity {
			value := securityPresets[k].Value
			if vars {
				value = securityVar(k)
			}
			line := "add_header " + securityPresets[k].Name + " \"" + value + "\" always;"
			if strings.Contains(cfg.Content, line) != slices.Contains(want, k) {
				t.Fatalf("%s: %q present %v\n%s", step, line, !slices.Contains(want, k), cfg.Content)
			}
		}
	}
	if err := c.svc.Rebase(c.ctx); err != nil {
		t.Fatal(err)
	}
	check("upgrade", defaultSecurity, true, false)
	c.mustUpdate(id, func(s *Site) { s.Spec.MaxBodySize = "20m" })
	check("form edit", defaultSecurity, true, false)
	c.hand(id, "client_max_body_size 20m;", "client_max_body_size 30m;")
	check("hand edit", defaultSecurity, true, false)
	if err := c.svc.Rebase(c.ctx); err != nil {
		t.Fatal(err)
	}
	check("restart", defaultSecurity, true, false)
	if _, err := c.svc.ApplyGenerator(c.ctx, id, plainOpts); err != nil {
		t.Fatal(err)
	}
	check("generator applied", defaultSecurity, false, true)
	c.mustUpdate(id, func(s *Site) { s.Spec.Security = []string{"nosniff", "referrer"} })
	check("frame off", []string{"nosniff", "referrer"}, false, true)
	c.mustUpdate(id, func(s *Site) { s.Spec.Security = nil })
	check("all off", nil, false, true)
}
