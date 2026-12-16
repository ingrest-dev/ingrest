package shield

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/sites"
)

var testNow = time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)

func powEnv() Env {
	return Env{PowKey: "k3y", Now: testNow}
}

func TestRenderChallenge(t *testing.T) {
	shop, blog, docs := site("s1", "shop"), site("s2", "blog"), site("s3", "docs")
	cfg := Config{
		Rules: []ShieldRule{
			{ID: "r1", Name: "bots", Action: ActionChallenge, Sites: []string{"s1"}, Conditions: []ShieldCondition{{Field: "user_agent", Op: "contains", Values: []string{"bot"}}}},
			{ID: "r2", Name: "api", Action: ActionLimit, Limit: &ShieldLimit{Requests: 10, Per: "second"}, Conditions: []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/"}}}},
		},
		Sites: map[string]string{"s1": ModeOn, "s2": ModeChallenge},
	}
	cfg.normalize()
	list := []sites.Site{shop, blog, docs}
	g := NewGuard(cfg, powEnv())
	http := g.HTTP(list)
	for _, want := range []string{
		`geo $sh_pow_key { default "k3y"; }`,
		"geo $sh_pow_bits { default 17; }",
		"geo $sh_pow_ttl { default 86400; }",
		"    /.ingrest/pow 1;\n",
		"map \"$sh_exempt_path:$request_method:$http_sec_fetch_dest\" $sh_exempt {\n    default 0;\n    ~^1: 1;\n    manifest:GET:manifest 1;\n}",
		"\"~:(challenge|pow):0$\" 1;",
		"map \"$sh_trust$sh_rr2c0\" $sh_s_blog {\n    default \"challenge:challenge\";\n    ~^1 \"\";\n    \"~^0{1}1\" \"r2:limit:pow\";\n}",
		"\"r2:limit\" $sh_client;\n    \"r2:limit:pow\" $sh_client;",
		"\"~^0{1}1\" \"r1:challenge\";",
	} {
		if !strings.Contains(http, want) {
			t.Fatalf("missing %q in:\n%s", want, http)
		}
	}
	var manifest *regexp.Regexp
	for l := range strings.SplitSeq(http, "\n") {
		if v, ok := strings.CutSuffix(strings.TrimSpace(l), `" manifest;`); ok {
			manifest = regexp.MustCompile("(?i)" + strings.TrimPrefix(v, `"~*`))
		}
	}
	if manifest == nil {
		t.Fatalf("no manifest path in:\n%s", http)
	}
	for path, want := range map[string]bool{
		"/manifest.webmanifest": true, "/app/site.WEBMANIFEST": true, "/manifest.json": true, "/static/manifest.json": true,
		"/manifest.json/x": false, "/mymanifest.json": false, "/manifest.webmanifest.php": false, "/": false, "/api/manifest": false,
	} {
		if manifest.MatchString(path) != want {
			t.Errorf("%s: manifest path %v", path, !want)
		}
	}
	for _, s := range []sites.Site{shop, blog} {
		lines := strings.Join(g.Server(s), "\n")
		if !strings.Contains(lines, "set_by_lua_block $sh_need { return require(\"ingrest.pow\").need() }\nif ($sh_need) { rewrite ^ /.ingrest/challenge last; }") || !strings.Contains(lines, "location = /.ingrest/pow { content_by_lua_block { require(\"ingrest.pow\").verify() } }") {
			t.Fatalf("%s server:\n%s", s.Name, lines)
		}
	}
	if len(g.Server(docs)) != 0 {
		t.Fatal("site with Shield off challenged")
	}
	if g.Extra(list) != nil || g.Inactive(cfg.Rules[0]) != "" {
		t.Fatal("challenge needs no extra files")
	}

	until := testNow.Add(time.Hour)
	cfg.Attack = &until
	g = NewGuard(cfg, powEnv())
	if g.AttackUntil() == nil || !strings.Contains(strings.Join(g.Server(docs), "\n"), "rewrite ^ /.ingrest/challenge") {
		t.Fatal("attack mode does not cover every site")
	}
	past := testNow.Add(-time.Minute)
	cfg.Attack = &past
	if g = NewGuard(cfg, powEnv()); g.AttackUntil() != nil || len(g.Server(docs)) != 0 {
		t.Fatal("expired attack mode rendered")
	}
}

func TestAttackMode(t *testing.T) {
	svc, fs := newService(t, site("s1", "shop"))
	now := testNow
	svc.deps.Now = func() time.Time { return now }
	ctx := t.Context()
	opts := Options{Actor: "test"}
	if _, err := svc.SetAttack(ctx, opts, 60); err != nil {
		t.Fatal(err)
	}
	if last := fs.applied[len(fs.applied)-1]; !strings.Contains(last, "challenge:challenge") {
		t.Fatalf("applied:\n%s", last)
	}
	st, _ := svc.State(ctx)
	if st.Challenge.AttackUntil == nil || !st.Challenge.AttackUntil.Equal(now.Add(time.Hour)) {
		t.Fatalf("state: %+v", st.Challenge)
	}
	key, _ := svc.powKey(ctx)
	if again, _ := svc.powKey(ctx); len(key) != 64 || again != key {
		t.Fatal("pow key not stable")
	}
	n := len(fs.applied)
	if err := svc.expireAttack(ctx); err != nil || len(fs.applied) != n {
		t.Fatalf("expired early: %v", err)
	}
	now = now.Add(61 * time.Minute)
	if err := svc.expireAttack(ctx); err != nil || len(fs.applied) != n+1 || strings.Contains(fs.applied[n], "challenge:challenge") {
		t.Fatalf("expire: %v", err)
	}
	var fe *fielderr.Error
	if _, err := svc.SetChallenge(ctx, opts, Challenge{Bits: 30, TTL: 3600}); !errors.As(err, &fe) || fe.Field != "bits" {
		t.Fatalf("bits: %v", err)
	}
	if _, err := svc.SetChallenge(ctx, opts, Challenge{Bits: 12, TTL: 3600}); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := svc.Config(ctx); cfg.Challenge.Bits != 12 || cfg.Attack != nil {
		t.Fatalf("config: %+v", cfg)
	}
}

func TestMonitorChallenge(t *testing.T) {
	m := newMonitor(t)
	m.handleAccess(access("198.51.100.30", "/catalog", 403, "r1:challenge"))
	m.handleAccess(access("198.51.100.30", "/catalog", 200, "r1:challenge"))
	m.handleAccess(access("198.51.100.31", "/", 403, "challenge:challenge:log"))
	m.handleAccess(access("198.51.100.32", "/api", 403, "r2:limit:pow"))
	m.handleAccess(access("198.51.100.32", "/api", 200, "r2:limit:pow"))
	m.handleAccess([]byte(`{"time":"2026-10-22T12:05:00+00:00","remote_addr":"198.51.100.33","host":"shop.example.com","method":"POST","uri":"/.ingrest/pow","status":403,"site":"shop","shield":"challenge:challenge"}`))
	m.handleAccess([]byte(`{"time":"2026-10-22T12:05:00+00:00","remote_addr":"198.51.100.30","host":"shop.example.com","method":"POST","uri":"/.ingrest/pow","status":204,"site":"shop","shield":""}`))
	bucket := m.stats[time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)]
	if bucket == nil || bucket.challenged != 2 || bucket.passed != 1 || bucket.logged != 1 || bucket.blocked != 0 || bucket.requests != 7 {
		t.Fatalf("stats: %+v", bucket)
	}
	if len(m.pending) != 3 || m.pending[0].Action != ActionChallenge || m.pending[0].LogOnly || !m.pending[1].LogOnly || m.pending[2].RuleID != challengeID || m.pending[2].Action != ActionChallenge {
		t.Fatalf("events: %+v", m.pending)
	}
	if b := drainBans(m); len(b) != 0 {
		t.Fatalf("challenge triggered a ban: %v", b)
	}
}
