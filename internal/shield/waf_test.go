package shield

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/waf"
)

type fakeCRS struct {
	installed bool
	version   string
	ensured   int
	fetchErr  error
}

func (f *fakeCRS) Status(context.Context) (waf.CRSStatus, error) {
	return waf.CRSStatus{Version: f.version, Installed: f.installed}, nil
}

func (f *fakeCRS) Current(context.Context) (string, string, error) {
	if !f.installed {
		return "", f.version, nil
	}
	return "/crs/" + f.version + "/rules", f.version, nil
}

func (f *fakeCRS) Ensure(context.Context) error {
	if f.fetchErr != nil {
		return f.fetchErr
	}
	f.ensured++
	f.installed = true
	return nil
}

func (f *fakeCRS) Latest(context.Context) (string, error) { return "v4.31.0", f.fetchErr }

func (f *fakeCRS) Switch(_ context.Context, v string) (string, error) {
	prev := f.version
	f.version, f.installed = v, true
	return prev, nil
}

func wafEnv() Env {
	return Env{WAFModule: true, CRS: "/crs/v4.30.0/rules", CRSVersion: 4300, WAFRules: "/v/@version@/waf/modsecurity.conf", WAFLog: "/logs/waf.log"}
}

func TestRenderWAF(t *testing.T) {
	shop, blog, off := site("s1", "shop"), site("s2", "blog"), site("s3", "off")
	off.Enabled = false
	cfg := Config{WAF: WAFConfig{
		Sites: map[string]WAFSite{"s1": DefaultWAFSite(WAFBlock), "s2": {Mode: WAFDetect, Paranoia: 2, Inbound: 10, Outbound: 8}, "s3": DefaultWAFSite(WAFBlock)},
		Exclusions: []WAFExclusion{
			{Rule: 942100},
			{Rule: 941100, Target: "ARGS:comment", Path: "/admin", Sites: []string{"s1"}},
			{Rule: 920350, Path: "/health"},
			{Rule: 930100, Sites: []string{"s3"}},
		},
	}}
	cfg.normalize()
	list := []sites.Site{shop, blog, off}
	g := NewGuard(cfg, wafEnv())
	http := g.HTTP(list)
	if !strings.Contains(http, "modsecurity_rules_file /v/@version@/waf/modsecurity.conf;") {
		t.Fatalf("http:\n%s", http)
	}
	if got := strings.Join(g.Server(shop), "\n"); got != "set $shield \"\";\nmodsecurity on;\nmodsecurity_transaction_id \"shop:$request_id:$realip_remote_addr\";" {
		t.Fatalf("server:\n%s", got)
	}
	if len(g.Server(off)) != 0 {
		t.Fatal("disabled site inspected")
	}
	if got := g.Files(shop); len(got) != 1 || got[0] != "modsecurity off;" || len(g.Files(off)) != 0 || len(g.Files(site("s4", "none"))) != 0 {
		t.Fatalf("file handlers: %q", got)
	}
	rules := string(g.Extra(list)[WAFFile])
	for _, want := range []string{
		"SecAuditLog /logs/waf.log\n",
		"setvar:tx.crs_setup_version=4300",
		`SecRule UNIQUE_ID "@beginsWith shop:" "id:10001,phase:1,pass,nolog,t:none,setvar:tx.blocking_paranoia_level=1,setvar:tx.detection_paranoia_level=1,setvar:tx.inbound_anomaly_score_threshold=5,setvar:tx.outbound_anomaly_score_threshold=4"`,
		`setvar:tx.outbound_anomaly_score_threshold=8,ctl:ruleEngine=DetectionOnly"`,
		`SecAction "id:10003,phase:1,pass,nolog,t:none,ctl:ruleRemoveById=942100"`,
		"SecRule UNIQUE_ID \"@beginsWith shop:\" \"id:10004,phase:1,pass,nolog,t:none,chain\"\n    SecRule REQUEST_FILENAME \"@beginsWith /admin\" \"t:none,t:normalizePath,ctl:ruleRemoveTargetById=941100;ARGS:comment\"",
		`SecRule REQUEST_FILENAME "@beginsWith /health" "id:10005,phase:1,pass,nolog,t:none,t:normalizePath,ctl:ruleRemoveById=920350"`,
		"Include /crs/v4.30.0/rules/*.conf\n",
		"SecRequestBodyNoFilesLimit 1048576\n",
		"ctl:requestBodyProcessor=JSON",
		"id:200002,phase:2,deny,status:400,log,auditlog,t:none,msg:'Failed to parse request body',logdata:'%{reqbody_error_msg}',chain\"\n    SecRule REQBODY_PROCESSOR \"!@streq MULTIPART\"",
		"id:200004,phase:2,deny,status:400,log,auditlog,t:none,msg:'Failed to parse request body',logdata:'%{reqbody_error_msg}',chain\"\n    SecRule INBOUND_DATA_ERROR \"@eq 0\"",
		"id:200003,phase:2,deny,status:400,log,auditlog,t:none,msg:'Multipart request body failed strict validation',chain\"\n    SecRule INBOUND_DATA_ERROR \"@eq 0\"",
		`|MULTIPART_INVALID_QUOTING|MULTIPART_INVALID_HEADER_FOLDING|MULTIPART_MISSING_SEMICOLON|MULTIPART_INVALID_PART|MULTIPART_FILE_LIMIT_EXCEEDED|MULTIPART_LF_LINE "!@eq 0" "id:200005,phase:2,deny`,
	} {
		if !strings.Contains(rules, want) {
			t.Fatalf("missing %q in:\n%s", want, rules)
		}
	}
	if strings.Contains(rules, "off:") || strings.Contains(rules, "930100") {
		t.Fatalf("disabled site rendered:\n%s", rules)
	}
	if strings.Index(rules, "Include") < strings.Index(rules, "ruleRemoveById") {
		t.Fatal("exclusions must precede the CRS rules")
	}

	env := wafEnv()
	env.WAFModule = false
	g = NewGuard(cfg, env)
	if g.Extra(list) != nil || strings.Contains(g.HTTP(list), "modsecurity") || g.WAFInactive() != "module" || len(g.Files(shop)) != 0 {
		t.Fatal("WAF rendered without the module")
	}
	env = wafEnv()
	env.CRS = ""
	if g = NewGuard(cfg, env); g.Extra(list) != nil || g.WAFInactive() != "crs" {
		t.Fatal("WAF rendered without the CRS")
	}
	if NewGuard(Config{}, wafEnv()).WAFInactive() != "" {
		t.Fatal("inactive without profiles")
	}
}

func TestSetWAF(t *testing.T) {
	svc, fs := newService(t, site("s1", "shop"), site("s2", "blog"))
	crs := &fakeCRS{version: waf.DefaultCRS, installed: true}
	svc.deps.CRS, svc.deps.WAFModule = crs, func(context.Context) bool { return true }
	svc.deps.WAFRules, svc.deps.WAFLog = "/v/waf/modsecurity.conf", "/logs/waf.log"
	ctx := t.Context()
	opts := Options{Actor: "test"}

	var fe *fielderr.Error
	_, err := svc.SetWAF(ctx, opts, WAFConfig{Sites: map[string]WAFSite{"s1": {Mode: "block", Paranoia: 5, Inbound: 5, Outbound: 4}}})
	if !errors.As(err, &fe) || fe.Field != "sites.s1.paranoia" {
		t.Fatalf("paranoia: %v", err)
	}
	for _, e := range []WAFExclusion{{Rule: 0}, {Rule: 1, Target: "ARGS:a b"}, {Rule: 1, Path: "admin"}, {Rule: 1, Path: `/a"b`}, {Rule: 1, Note: "a\nb"}, {Rule: 1, Note: strings.Repeat("ш", 201)}} {
		if _, err := svc.SetWAF(ctx, opts, WAFConfig{Exclusions: []WAFExclusion{e}}); !errors.As(err, &fe) {
			t.Fatalf("exclusion %+v accepted", e)
		}
	}
	if _, err := svc.SetWAF(ctx, Options{Actor: "test", DryRun: true}, WAFConfig{Exclusions: []WAFExclusion{{Rule: 1, Note: strings.Repeat("ш", 200)}}}); err != nil {
		t.Fatalf("a 200-letter note: %v", err)
	}
	if crs.ensured != 0 {
		t.Fatal("CRS installed for an invalid config")
	}

	res, err := svc.SetWAF(ctx, Options{Actor: "test", DryRun: true}, WAFConfig{Sites: map[string]WAFSite{"s1": DefaultWAFSite(WAFBlock)}})
	if err != nil || crs.ensured != 0 || !strings.Contains(res.Diff, "modsecurity") {
		t.Fatalf("dry run: %v %d %+v", err, crs.ensured, res)
	}
	crs.installed = false
	_, err = svc.SetWAF(ctx, opts, WAFConfig{
		Sites:      map[string]WAFSite{"s1": DefaultWAFSite(WAFBlock), "gone": DefaultWAFSite(WAFBlock)},
		Exclusions: []WAFExclusion{{Rule: 942100, Sites: []string{"s1", "gone"}}, {Rule: 941100, Sites: []string{"gone"}}},
	})
	if err != nil || crs.ensured != 1 {
		t.Fatalf("set: %v %d", err, crs.ensured)
	}
	if !strings.Contains(fs.applied[len(fs.applied)-1], "modsecurity_rules_file /v/waf/modsecurity.conf;") {
		t.Fatalf("applied:\n%s", fs.applied[len(fs.applied)-1])
	}
	cfg, _ := svc.Config(ctx)
	if len(cfg.WAF.Sites) != 1 || len(cfg.WAF.Exclusions) != 1 || cfg.WAF.Exclusions[0].ID == "" || strings.Join(cfg.WAF.Exclusions[0].Sites, ",") != "s1" {
		t.Fatalf("saved: %+v", cfg.WAF)
	}
	st, err := svc.State(ctx)
	if err != nil || st.WAF.CRS == nil || !st.WAF.CRS.Installed || st.WAF.Inactive != "" || len(st.WAF.Sites) != 1 {
		t.Fatalf("state: %v %+v", err, st.WAF)
	}
	if s, err := svc.UpdateCRS(ctx, ""); err != nil || s.Version != "v4.31.0" {
		t.Fatalf("update: %v %+v", err, s)
	}
}

func wafLine(id, ip, uri string, code int, interrupted string, rules ...string) []byte {
	var msgs []string
	for _, r := range rules {
		msgs = append(msgs, fmt.Sprintf(`{"message":"rule %s","details":{"ruleId":"%s","data":"x"}}`, r, r))
	}
	extra := ""
	if interrupted != "" {
		extra = `,"is_interrupted":` + interrupted
	}
	return fmt.Appendf(nil, `{"transaction":{"client_ip":"%s","time_stamp":"Thu Oct 22 12:05:00 2026","unique_id":"%s"%s,"request":{"method":"GET","uri":"%s","headers":{"host":"shop.example.com","user-agent":"curl"}},"response":{"http_code":%d},"messages":[%s]}}`,
		ip, id, extra, uri, code, strings.Join(msgs, ","))
}

func TestMonitorWAF(t *testing.T) {
	m := newMonitor(t)
	m.handleWAF(wafLine("shop:abc", "198.51.100.7", "/?id=1' or 1=1", 403, "true", "942100", "942100", "949110", "980170"))
	m.handleWAF(wafLine("shop:abd", "198.51.100.8", "/?q=<script>", 200, "false", "941100", "949110"))
	m.handleWAF(wafLine("shop:abe", "198.51.100.9", "/", 200, "", "920350"))
	m.handleWAF(wafLine("nosite", "198.51.100.9", "/", 403, "true", "942100"))
	m.handleWAF([]byte("garbage"))

	if len(m.pending) != 2 {
		t.Fatalf("events: %+v", m.pending)
	}
	e := m.pending[0]
	if e.Action != ActionWAF || e.LogOnly || e.Site != "shop" || e.Status != 403 || e.Host != "shop.example.com" || e.UserAgent != "curl" || e.Detail != "942100 rule 942100" || e.Country != "NL" {
		t.Fatalf("blocked event: %+v", e)
	}
	if !e.At.Equal(time.Date(2026, 10, 22, 12, 5, 0, 0, time.UTC)) {
		t.Fatalf("time: %v", e.At)
	}
	if !m.pending[1].LogOnly {
		t.Fatalf("detect event: %+v", m.pending[1])
	}
	bucket := m.stats[time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)]
	if bucket == nil || bucket.blocked != 1 || bucket.logged != 1 || bucket.requests != 0 {
		t.Fatalf("stats: %+v", bucket)
	}
	if m.hits[hitKey{ActionWAF, time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)}] != 2 {
		t.Fatalf("hits: %v", m.hits)
	}
}

func TestSetSiteWAFKeepsOtherSites(t *testing.T) {
	svc, _ := newService(t, site("s1", "shop"), site("s2", "blog"))
	crs := &fakeCRS{version: waf.DefaultCRS, installed: true}
	svc.deps.CRS, svc.deps.WAFModule = crs, func(context.Context) bool { return true }
	svc.deps.WAFRules, svc.deps.WAFLog = "/v/waf/modsecurity.conf", "/logs/waf.log"
	ctx := t.Context()
	opts := Options{Actor: "test"}
	block, detect := DefaultWAFSite(WAFBlock), DefaultWAFSite(WAFDetect)
	if _, err := svc.SetWAF(ctx, opts, WAFConfig{
		Sites: map[string]WAFSite{"s2": detect},
		Exclusions: []WAFExclusion{
			{Rule: 1, Note: "all"},
			{Rule: 2, Sites: []string{"s1", "s2"}, Note: "both"},
			{Rule: 3, Sites: []string{"s2"}, Note: "s2"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	notes := func() map[string]bool {
		cfg, _ := svc.Config(ctx)
		out := map[string]bool{}
		for _, e := range cfg.WAF.Exclusions {
			out[e.Note] = true
		}
		return out
	}
	steps := []struct {
		name    string
		do      func() error
		s1      *WAFSite
		s2      WAFSite
		present []string
		absent  []string
	}{
		{"profile on", func() error {
			_, err := svc.SetSiteWAF(ctx, opts, "s1", SiteWAF{Profile: &block})
			return err
		}, &block, detect, []string{"all", "both", "s2"}, nil},
		{"own exclusion", func() error {
			_, err := svc.SetSiteWAF(ctx, opts, "s1", SiteWAF{Profile: &block, Exclusions: []WAFExclusion{{Rule: 4, Note: "s1"}}})
			return err
		}, &block, detect, []string{"all", "both", "s2", "s1"}, nil},
		{"other site through the full form", func() error {
			cfg, _ := svc.Config(ctx)
			w := cfg.WAF
			w.Sites["s2"] = block
			_, err := svc.SetWAF(ctx, opts, w)
			return err
		}, &block, block, []string{"all", "both", "s2", "s1"}, nil},
		{"exclusion replaced", func() error {
			_, err := svc.SetSiteWAF(ctx, opts, "s1", SiteWAF{Profile: &detect, Exclusions: []WAFExclusion{{Rule: 5, Note: "s1 new"}}})
			return err
		}, &detect, block, []string{"all", "both", "s2", "s1 new"}, []string{"s1"}},
		{"profile off", func() error {
			_, err := svc.SetSiteWAF(ctx, opts, "s1", SiteWAF{})
			return err
		}, nil, block, []string{"all", "both", "s2"}, []string{"s1", "s1 new"}},
	}
	for _, st := range steps {
		if err := st.do(); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		cfg, _ := svc.Config(ctx)
		got, ok := cfg.WAF.Sites["s1"]
		if (st.s1 == nil) == ok || ok && got != *st.s1 {
			t.Fatalf("%s: s1 %+v %v", st.name, got, ok)
		}
		if cfg.WAF.Sites["s2"] != st.s2 {
			t.Fatalf("%s: s2 %+v", st.name, cfg.WAF.Sites["s2"])
		}
		have := notes()
		for _, n := range st.present {
			if !have[n] {
				t.Fatalf("%s: exclusion %q lost: %+v", st.name, n, cfg.WAF.Exclusions)
			}
		}
		for _, n := range st.absent {
			if have[n] {
				t.Fatalf("%s: exclusion %q kept", st.name, n)
			}
		}
	}

	var fe *fielderr.Error
	if _, err := svc.SetSiteWAF(ctx, opts, "s1", SiteWAF{Exclusions: []WAFExclusion{{Rule: 0}}}); !errors.As(err, &fe) || fe.Field != "exclusions[0].rule" {
		t.Fatalf("bad rule: %v", err)
	}
	cfg, _ := svc.Config(ctx)
	other := cfg.WAF.Exclusions[0].ID
	if _, err := svc.SetSiteWAF(ctx, opts, "s1", SiteWAF{Exclusions: []WAFExclusion{{Rule: 7}, {ID: other, Rule: 9}}}); !errors.As(err, &fe) || fe.Field != "exclusions[1].id" {
		t.Fatalf("took over another exclusion id: %v", err)
	}
	many := make([]WAFExclusion, maxExclusions)
	for i := range many {
		many[i] = WAFExclusion{Rule: 10 + i}
	}
	if _, err := svc.SetSiteWAF(ctx, opts, "s2", SiteWAF{Exclusions: many}); !errors.As(err, &fe) || fe.Field != "exclusions" {
		t.Fatalf("too many exclusions in all: %v", err)
	}
	if _, err := svc.SetSiteWAF(ctx, opts, "nope", SiteWAF{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown site: %v", err)
	}
}

func DefaultWAFSite(mode string) WAFSite {
	return WAFSite{Mode: mode, Paranoia: 1, Inbound: 5, Outbound: 4}
}

func TestSiteWAFKeepsMergedIndexesOutOfRequestFields(t *testing.T) {
	err := siteWAFField(&fielderr.Error{Field: "waf.exclusions[205].rule", Msg: "bad"}, "s1")
	var fe *fielderr.Error
	if !errors.As(err, &fe) || fe.Field != "waf.exclusions[205].rule" {
		t.Fatalf("a merged index became a request field: %v", err)
	}
	for in, want := range map[string]string{"waf.exclusions": "exclusions", "waf.sites.s1.paranoia": "profile.paranoia", "waf.sites.s2.paranoia": "waf.sites.s2.paranoia"} {
		if err := siteWAFField(&fielderr.Error{Field: in, Msg: "bad"}, "s1"); !errors.As(err, &fe) || fe.Field != want {
			t.Errorf("%s: %v, want %s", in, err, want)
		}
	}
}

func TestWAFGuardErrorsNameTheBody(t *testing.T) {
	stream := site("s2", "tcp")
	stream.Type = sites.TypeStream
	svc, _ := newService(t, site("s1", "shop"), stream)
	svc.deps.CRS, svc.deps.WAFModule = &fakeCRS{version: waf.DefaultCRS, installed: true}, func(context.Context) bool { return true }
	svc.deps.WAFRules, svc.deps.WAFLog = "/v/waf/modsecurity.conf", "/logs/waf.log"
	ctx, opts := t.Context(), Options{Actor: "test"}
	var fe *fielderr.Error
	if _, err := svc.SetWAF(ctx, opts, WAFConfig{Sites: map[string]WAFSite{"s2": DefaultWAFSite(WAFBlock)}}); !errors.As(err, &fe) || fe.Field != "sites.s2.mode" {
		t.Fatalf("SetWAF on a stream site: %v", err)
	}
	p := DefaultWAFSite(WAFBlock)
	if _, err := svc.SetSiteWAF(ctx, opts, "s2", SiteWAF{Profile: &p}); !errors.As(err, &fe) || fe.Field != "profile.mode" {
		t.Fatalf("SetSiteWAF on a stream site: %v", err)
	}
}
