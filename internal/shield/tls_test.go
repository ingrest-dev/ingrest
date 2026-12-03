package shield

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/sites"
)

const (
	chromeUA  = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36"
	firefoxUA = "Mozilla/5.0 (X11; Linux x86_64; rv:153.0) Gecko/20100101 Firefox/153.0"
	safariUA  = "Mozilla/5.0 (Macintosh; Intel Mac OS X 15_6) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.1 Safari/605.1.15"
	iosUA     = "Mozilla/5.0 (iPhone; CPU iPhone OS 26_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/158.0 Mobile/15E148 Safari/604.1"

	chromeJA4 = "t13d1514h2_8daaf6152771_f87c85e88c23"
	curlJA4   = "t13d3013h2_1d37bd780c83_8537cf56674e"
)

func TestTLSFamilyOfHarvestedClients(t *testing.T) {
	for ja4, want := range map[string]string{
		chromeJA4:                              "chromium",
		"t13d1516h2_8daaf6152771_02713d6af862": "chromium",
		"q13d0309h3_55b375c5d22e_b38c0b1a492c": "chromium",
		"t13d1617h2_86a278354501_3cbfd9057e0d": "firefox",
		"t13d1715h2_5b57614c22b0_3d5424432f57": "firefox",
		"t13d2014h2_a09f3c656075_14788d8d241b": "safari",
		curlJA4:                                "openssl",
		"t13d3012h1_1d37bd780c83_882d495ac381": "openssl",
		"q13d0312h3_55b375c5d22e_e01b5de7605b": "openssl",
		"t13d1713h1_ab0a1bf427ad_8537cf56674e": "python",
		"t13d171200_ab0a1bf427ad_ecd0401ec68b": "python",
		"t13d291200_723694b0fccc_40d4a5c725d6": "gnutls",
		"t13d1312h2_f57a46bbacb6_ab7e3b40a677": "go",
		"t13d3112h2_1d947a95fc68_92851bcf5a44": "java",
		"t13d5212h1_b262b3658495_8e6e362c5eac": "node",
		"t13d681100_13e0e9e1c501_8e6e362c5eac": "php",
		"q13d0310h3_55b375c5d22e_000000000000": TLSUnknown,
		"t13d1516h2_000000000000_02713d6af862": TLSUnknown,
		"":                                     "",
	} {
		if got := TLSFamily(ja4); got != want {
			t.Errorf("%q: %q, want %q", ja4, got, want)
		}
	}
}

func TestUAFamily(t *testing.T) {
	for ua, want := range map[string]string{
		chromeUA:  "chromium",
		firefoxUA: "firefox",
		safariUA:  "safari",
		iosUA:     "safari",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36 Edg/158.0.0.0": "chromium",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 26_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) FxiOS/153.0 Mobile/15E148":     "safari",
		"curl/8.14.1": "",
		"":            "",
	} {
		if got := UAFamily(ua); got != want {
			t.Errorf("%q: %q, want %q", ua, got, want)
		}
	}
}

func TestClassifySpoofed(t *testing.T) {
	ip := netip.MustParseAddr("203.0.113.9")
	cases := []struct{ ua, ja4, want string }{
		{chromeUA, curlJA4, BotSpoofed},
		{iosUA, "t13d1312h2_f57a46bbacb6_ab7e3b40a677", BotSpoofed},
		{chromeUA, chromeJA4, ""},
		{firefoxUA, chromeJA4, ""},
		{chromeUA, "", ""},
		{chromeUA, "t13d1516h2_000000000000_02713d6af862", ""},
		{"curl/8.14.1", curlJA4, "tool"},
		{"Mozilla/5.0 (Linux; Android 6.0.1) Chrome/158.0 Mobile Safari/537.36 (compatible; Googlebot/2.1)", curlJA4, "search fake"},
	}
	for _, c := range cases {
		if got := ClassifyBot(c.ua, c.ja4, ip, map[string][]netip.Prefix{"google": {netip.MustParsePrefix("66.249.64.0/27")}}); got != c.want {
			t.Errorf("%q with %q: %q, want %q", c.ua, c.ja4, got, c.want)
		}
	}
}

func TestFingerprintConditionValues(t *testing.T) {
	ok := []ShieldCondition{
		{Field: "ja4", Op: "in", Values: []string{" T13D1516H2_8daaf6152771_02713d6af862 "}},
		{Field: "ja4", Op: "starts", Values: []string{"q13"}},
		{Field: "ja4", Op: "contains", Values: []string{"_8daaf6152771_"}},
		{Field: "ja4", Op: "matches", Values: []string{`^t13d\d{4}h2_`}},
		{Field: "tls", Op: "in", Values: []string{"OpenSSL", "none", "unknown"}},
		{Field: "bot", Op: "in", Values: []string{"spoofed"}},
	}
	for i := range ok {
		if err := validateCondition("c", &ok[i]); err != nil {
			t.Fatalf("%+v: %v", ok[i], err)
		}
	}
	if ok[0].Values[0] != "t13d1516h2_8daaf6152771_02713d6af862" || strings.Join(ok[4].Values, ",") != "none,openssl,unknown" {
		t.Fatalf("not normalized: %v %v", ok[0].Values, ok[4].Values)
	}
	bad := []ShieldCondition{
		{Field: "ja4", Op: "in", Values: []string{"t13d1516h2_8daaf6152771"}},
		{Field: "ja4", Op: "eq", Values: []string{chromeJA4}},
		{Field: "ja4", Op: "starts", Values: []string{"t13 d"}},
		{Field: "ja4", Op: "contains", Values: []string{`"x`}},
		{Field: "tls", Op: "in", Values: []string{"chrome"}},
		{Field: "tls", Op: "starts", Values: []string{"open"}},
	}
	for i := range bad {
		if err := validateCondition("c", &bad[i]); err == nil {
			t.Fatalf("accepted %+v", bad[i])
		}
	}
	r := ShieldRule{Name: "x", Action: ActionLimit, Limit: &ShieldLimit{Requests: 5, Per: "second", Key: "ja4", Header: "x-a"}, Conditions: []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/"}}}}
	if err := validateRule("r", &r, nil); err != nil || r.Limit.Header != "" {
		t.Fatalf("ja4 limit key: %v %+v", err, r.Limit)
	}
}

func fingerprintRules() []ShieldRule {
	return []ShieldRule{
		{ID: "r-tls", Name: "libraries", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "tls", Op: "in", Values: []string{"none", "openssl"}}}},
		{ID: "r-ja4", Name: "one client", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "ja4", Op: "in", Values: []string{curlJA4}}}},
		{ID: "r-spoof", Name: "spoofed", Action: ActionChallenge, Conditions: []ShieldCondition{{Field: "bot", Op: "in", Values: []string{BotSpoofed}}}},
		{ID: "r-lim", Name: "per stack", Action: ActionLimit, Limit: &ShieldLimit{Requests: 50, Per: "second", Key: "ja4"}, Conditions: []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/api/"}}}},
		{ID: "r-bot", Name: "fake", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "bot", Op: "in", Values: []string{BotFake}}}},
	}
}

func TestFingerprintRender(t *testing.T) {
	cfg := Config{Rules: fingerprintRules(), Sites: map[string]string{"s1": ModeOn}, Fingerprints: true}
	list := []sites.Site{site("s1", "shop")}
	g := NewGuard(cfg, Env{})
	out := g.HTTP(list)
	for _, want := range []string{
		"map $sh_ja4 $sh_tls {\n    default unknown;\n    \"\" \"\";\n    \"~^t[0-9a-z]{9}_8daaf6152771_\" chromium;",
		"map $http_user_agent $sh_ua_family {",
		"map $sh_tls $sh_tls_lib {\n    default \"\";\n    \"~^(openssl|python|gnutls|go|java|node|php)$\" $1;\n}",
		"map \"$sh_ua_family:$sh_tls_lib\" $sh_spoof {\n    default 0;\n    \"~^[a-z]+:[a-z]+$\" 1;\n}",
		"map \"$sh_bot_ua|$sh_bot_net|$sh_spoof\" $sh_bot {",
		`"~^\\|[^|]*\\|1$" spoofed;`,
		"map $sh_tls $sh_rrtlsc0 {\n    default 0;\n    \"\" 1;\n    \"~^(openssl)$\" 1;\n}",
		"map $sh_ja4 $sh_rrja4c0 {\n    default 0;\n    \"~*^(" + regexp.QuoteMeta(curlJA4) + ")$\" 1;\n}",
		"map $sh_ja4 $sh_kjrlim {\n    \"\" \"c$sh_client\";\n    default \"j$sh_ja4\";\n}",
		"\"r-lim:limit\" $sh_kjrlim;",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in\n%s", want, out)
		}
	}
	if strings.Count(out, "map $sh_ja4 $sh_tls {") != 1 {
		t.Fatalf("family map rendered twice\n%s", out)
	}
	for _, r := range cfg.Rules {
		if g.Inactive(r) != "" {
			t.Fatalf("%s inactive while on: %s", r.ID, g.Inactive(r))
		}
	}

	cfg.Fingerprints = false
	g = NewGuard(cfg, Env{})
	out = g.HTTP(list)
	for _, gone := range []string{"$sh_tls", "$sh_spoof", "$sh_ua_family", "r-tls", "r-ja4", "r-spoof", "spoofed"} {
		if strings.Contains(out, gone) {
			t.Fatalf("%q rendered while off\n%s", gone, out)
		}
	}
	for _, want := range []string{"map \"$sh_bot_ua|$sh_bot_net|0\" $sh_bot {", "$sh_kjrlim", "r-bot:block"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q while off\n%s", want, out)
		}
	}
	for _, r := range cfg.Rules {
		want := map[string]string{"r-tls": "fingerprints", "r-ja4": "fingerprints", "r-spoof": "fingerprints"}[r.ID]
		if got := g.Inactive(r); got != want {
			t.Fatalf("%s: inactive %q, want %q", r.ID, got, want)
		}
	}
}

func TestFingerprintRuleSequence(t *testing.T) {
	svc, fs := newService(t, site("s1", "shop"), site("s2", "blog"))
	ctx := t.Context()
	last := func() string { return fs.applied[len(fs.applied)-1] }
	if _, err := svc.SetSiteMode(ctx, Options{}, "s1", ModeOn); err != nil {
		t.Fatal(err)
	}
	check := func(step string, on, ruled bool) {
		t.Helper()
		st, err := svc.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conf := last()
		if st.Fingerprints != on || strings.Contains(conf, ja4Line) != on {
			t.Fatalf("%s: state %v, fingerprint line %v, want %v", step, st.Fingerprints, strings.Contains(conf, ja4Line), on)
		}
		var inactive string
		for _, r := range st.Rules {
			if r.Name == "libraries" {
				inactive = r.Inactive
			}
		}
		rendered := strings.Contains(conf, "map $sh_tls ")
		switch {
		case ruled && on && (inactive != "" || !rendered || !strings.Contains(conf, "map $sh_ja4 $sh_tls {")):
			t.Fatalf("%s: rule not rendered (inactive %q)\n%s", step, inactive, conf)
		case ruled && !on && (inactive != "fingerprints" || rendered):
			t.Fatalf("%s: rule must be inactive (%q)\n%s", step, inactive, conf)
		case !ruled && strings.Contains(conf, "$sh_tls"):
			t.Fatalf("%s: family map without rules\n%s", step, conf)
		}
	}
	if _, err := svc.SetFingerprints(ctx, Options{}, true); err != nil {
		t.Fatal(err)
	}
	check("on", true, false)
	res, err := svc.CreateRule(ctx, Options{}, ShieldRule{Name: "libraries", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "tls", Op: "in", Values: []string{"openssl"}}}})
	if err != nil {
		t.Fatal(err)
	}
	check("rule added", true, true)
	if _, err := svc.SetFingerprints(ctx, Options{}, false); err != nil {
		t.Fatal(err)
	}
	check("off", false, true)
	r := *res.Rule
	r.Conditions = append(r.Conditions, ShieldCondition{Field: "path", Op: "starts", Values: []string{"/api/"}})
	if _, err := svc.UpdateRule(ctx, Options{}, r.ID, r); err != nil {
		t.Fatal(err)
	}
	check("edited while off", false, true)
	if _, err := svc.SetFingerprints(ctx, Options{}, true); err != nil {
		t.Fatal(err)
	}
	check("on again", true, true)
	if _, err := svc.DeleteRule(ctx, Options{}, r.ID); err != nil {
		t.Fatal(err)
	}
	check("rule deleted", true, false)
}

func TestFingerprintPreview(t *testing.T) {
	m := newMonitor(t)
	m.deps.AccessLog = filepath.Join(t.TempDir(), "access.log")
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	var log strings.Builder
	for i, c := range []struct{ ua, ja4 string }{{chromeUA, chromeJA4}, {chromeUA, curlJA4}, {"curl/8.14.1", curlJA4}, {firefoxUA, ""}} {
		fmt.Fprintf(&log, `{"time":%q,"remote_addr":"198.51.100.%d","host":"shop.test","method":"GET","uri":"/","status":200,"user_agent":%q,"site":"shop","shield":"","ja4":%q}`+"\n",
			now.Add(-time.Minute).Format(time.RFC3339), i+1, c.ua, c.ja4)
	}
	if err := os.WriteFile(m.deps.AccessLog, []byte(log.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		cond ShieldCondition
		want int64
	}{
		{ShieldCondition{Field: "tls", Op: "in", Values: []string{"openssl"}}, 2},
		{ShieldCondition{Field: "tls", Op: "in", Values: []string{"none"}}, 1},
		{ShieldCondition{Field: "tls", Op: "not_in", Values: []string{"chromium"}}, 3},
		{ShieldCondition{Field: "ja4", Op: "in", Values: []string{curlJA4}}, 2},
		{ShieldCondition{Field: "ja4", Op: "starts", Values: []string{"t13d15"}}, 1},
		{ShieldCondition{Field: "bot", Op: "in", Values: []string{BotSpoofed}}, 1},
		{ShieldCondition{Field: "bot", Op: "in", Values: []string{BotHuman}}, 2},
	} {
		p, err := m.Preview(t.Context(), PreviewRequest{Rule: ShieldRule{Conditions: []ShieldCondition{c.cond}}, Hours: 1})
		if err != nil {
			t.Fatal(err)
		}
		if p.Matched != c.want || len(p.Approximate) != 0 {
			t.Fatalf("%+v: matched %d, want %d", c.cond, p.Matched, c.want)
		}
		if c.cond.Field == "ja4" && p.Samples[0].JA4 != curlJA4 && p.Samples[0].JA4 != chromeJA4 {
			t.Fatalf("sample without ja4: %+v", p.Samples[0])
		}
	}
}

func TestChallengeBindsLibraryStack(t *testing.T) {
	list := []sites.Site{site("s1", "shop"), site("s2", "blog")}
	for _, c := range []struct {
		name string
		cfg  Config
		want bool
	}{
		{"challenge mode", Config{Sites: map[string]string{"s1": ModeChallenge}, Fingerprints: true}, true},
		{"challenge rule", Config{Sites: map[string]string{"s2": ModeOn}, Fingerprints: true, Rules: []ShieldRule{{ID: "r-c", Name: "c", Action: ActionChallenge, Conditions: []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/"}}}}}}, true},
		{"fingerprints off", Config{Sites: map[string]string{"s1": ModeChallenge}}, false},
		{"no challenge", Config{Sites: map[string]string{"s1": ModeOn}, Fingerprints: true}, false},
	} {
		out := NewGuard(c.cfg, Env{PowKey: "k"}).HTTP(list)
		if got := strings.Contains(out, "map $sh_tls $sh_tls_lib {"); got != c.want {
			t.Fatalf("%s: library stack map %v, want %v\n%s", c.name, got, c.want, out)
		}
	}
}
