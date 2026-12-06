package shield

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/minisign"
	"github.com/ingrest-dev/ingrest/internal/sites"
)

func TestClassifyBot(t *testing.T) {
	nets := map[string][]netip.Prefix{"google": {netip.MustParsePrefix("66.249.64.0/27")}}
	cases := []struct {
		ua, ip, want string
	}{
		{"Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)", "66.249.64.5", "search verified"},
		{"Mozilla/5.0 (compatible; Googlebot/2.1)", "203.0.113.9", "search fake"},
		{"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; GPTBot/1.2)", "203.0.113.9", "ai"},
		{"Mozilla/5.0 (compatible; AhrefsBot/7.0)", "203.0.113.9", "seo"},
		{"curl/8.5.0", "203.0.113.9", "tool"},
		{"Mozilla/5.0 (X11; Linux x86_64) Firefox/140.0", "203.0.113.9", ""},
	}
	for _, c := range cases {
		if got := ClassifyBot(c.ua, "", netip.MustParseAddr(c.ip), nets); got != c.want {
			t.Errorf("%q from %s: %q, want %q", c.ua, c.ip, got, c.want)
		}
	}
	if !botMatches("", []string{BotHuman}) || botMatches("search verified", []string{BotFake}) || !botMatches("search fake", []string{"ai", BotFake}) {
		t.Fatal("botMatches")
	}
}

func TestClassifyVerifiesEveryProviderWithRanges(t *testing.T) {
	nets := map[string][]netip.Prefix{
		"anthropic":   {netip.MustParsePrefix("216.73.216.0/22")},
		"commoncrawl": {netip.MustParsePrefix("2600:1f28:365:8000::/56")},
		"duckduckgo":  {netip.MustParsePrefix("20.191.45.212/32")},
	}
	cases := []struct {
		ua, ip, want string
	}{
		{"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; ClaudeBot/1.0; +claudebot@anthropic.com)", "216.73.216.9", "ai verified"},
		{"Mozilla/5.0 (compatible; Claude-SearchBot/1.0; +searchbot@anthropic.com)", "203.0.113.9", "ai fake"},
		{"Claude-User (claude-code/2.1; +https://support.anthropic.com/)", "203.0.113.9", "ai"},
		{"Claude-User (claude-code/2.1; +https://support.anthropic.com/)", "216.73.216.9", "ai"},
		{"CCBot/2.0 (https://commoncrawl.org/faq/)", "2600:1f28:365:80b0::1", "ai verified"},
		{"CCBot/2.0 (https://commoncrawl.org/faq/)", "203.0.113.9", "ai fake"},
		{"DuckDuckBot/1.1; (+http://duckduckgo.com/duckduckbot.html)", "20.191.45.212", "search verified"},
		{"Mozilla/5.0 (compatible; DuckAssistBot/1.2; +http://duckduckgo.com/duckassistbot.html)", "203.0.113.9", "search fake"},
		{"Mozilla/5.0 (compatible; YandexBot/3.0; +http://yandex.com/bots)", "5.255.231.20", "search"},
		{"Mozilla/5.0 (compatible; YandexBot/3.0; +http://yandex.com/bots)", "2a02:6b8:c0e:500:1::1", "search"},
		{"Mozilla/5.0 (compatible; YandexMetrika/2.0; +http://yandex.com/bots)", "203.0.113.9", "search"},
		{"Mozilla/5.0 (compatible; YandexImages/3.0; +http://yandex.com/bots)", "203.0.113.9", "search"},
		{"Mozilla/5.0 (compatible; YandexMobileBot/3.0; +http://yandex.com/bots)", "203.0.113.9", "search"},
		{"Mozilla/5.0 (compatible; SeznamBot/4.0; +https://o-seznam.cz/)", "203.0.113.9", "search"},
		{"Mozilla/5.0 (compatible; Amazonbot/0.1)", "203.0.113.9", "ai"},
	}
	for _, c := range cases {
		if got := ClassifyBot(c.ua, "", netip.MustParseAddr(c.ip), nets); got != c.want {
			t.Errorf("%q from %s: %q, want %q", c.ua, c.ip, got, c.want)
		}
	}
	for p := range nets {
		if _, ok := BotProviders[p]; !ok {
			t.Errorf("%s has no feed ids", p)
		}
	}
	for _, s := range botSigs {
		if _, ok := BotProviders[s.Provider]; ok != s.Verify {
			t.Errorf("%s: verify %t but feed ids %t", s.Provider, s.Verify, ok)
		}
	}
	r := ShieldRule{ID: "r-bot", Name: "fake crawlers", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "bot", Op: "in", Values: []string{BotFake}}}}
	providers := map[string][]string{}
	for p, list := range nets {
		providers[p] = []string{list[0].String()}
	}
	now := time.Now().UTC()
	out := NewGuard(Config{Rules: []ShieldRule{r}, Sites: map[string]string{"s1": ModeOn}}, Env{Bots: BotRanges{UpdatedAt: &now, Providers: providers}}).
		HTTP([]sites.Site{{ID: "s1", Name: "shop", Enabled: true}})
	for _, want := range []string{
		`"~*(yandex[a-z]*bot|yandexmetrika|yandeximages)" "yandex:search:0";`,
		`"~*(duckduckbot|duckassistbot)" "duckduckgo:search:1";`,
		`"~^anthropic:([a-z]+):1\\|anthropic\\|" "$1 verified";`,
		`"~^commoncrawl:([a-z]+):1\\|" "$1 fake";`,
		"2600:1f28:365:8000::/56 commoncrawl;",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "yandex:search:1") || strings.Contains(out, `"~^yandex:`) {
		t.Fatalf("yandex is verified:\n%s", out)
	}
}

func TestBotRender(t *testing.T) {
	r := ShieldRule{ID: "r-bot", Name: "fake crawlers", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "bot", Op: "in", Values: []string{"FAKE", "human", "ai"}}}}
	if err := validateRule("rules[0]", &r, map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(r.Conditions[0].Values, ",") != "ai,fake,human" {
		t.Fatalf("values %v", r.Conditions[0].Values)
	}
	for n, ok := range map[int]bool{80: true, 81: false} {
		named := ShieldRule{Name: strings.Repeat("ш", n), Action: ActionBlock, Conditions: []ShieldCondition{{Field: "bot", Op: "in", Values: []string{"ai"}}}}
		if err := validateRule("rules[0]", &named, map[string]bool{}); (err == nil) != ok {
			t.Fatalf("a %d-letter name: %v", n, err)
		}
	}
	bad := ShieldRule{Name: "x", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "bot", Op: "in", Values: []string{"robots"}}}}
	if err := validateRule("rules[0]", &bad, map[string]bool{}); err == nil {
		t.Fatal("unknown bot value accepted")
	}
	cfg := Config{Rules: []ShieldRule{r}, Sites: map[string]string{"s1": ModeOn}}
	now := time.Now().UTC()
	g := NewGuard(cfg, Env{Bots: BotRanges{UpdatedAt: &now, Providers: map[string][]string{"google": {"66.249.64.0/27"}}}})
	out := g.HTTP([]sites.Site{{ID: "s1", Name: "shop", Enabled: true}})
	for _, want := range []string{
		`map $http_user_agent $sh_bot_ua {`,
		`"~*(googlebot|google-inspectiontool|googleother|storebot-google|adsbot-google|mediapartners-google|google-safety)" "google:search:1";`,
		"geo $sh_bot_net {\n    default \"\";\n    66.249.64.0/27 google;\n}",
		`"~^google:([a-z]+):1\\|google\\|" "$1 verified";`,
		`"~^[a-z]+:([a-z]+):0\\|" "$1";`,
		"map $sh_bot $sh_rrbotc0 {\n    default 0;\n    \"\" 1;\n    \"~(^| )(ai|fake)( |$)\" 1;\n}",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in\n%s", want, out)
		}
	}
	if out2 := NewGuard(Config{Sites: map[string]string{"s1": ModeOn}}, Env{}).HTTP([]sites.Site{{ID: "s1", Name: "shop", Enabled: true}}); strings.Contains(out2, "sh_bot") {
		t.Fatal("bot maps rendered without bot rules")
	}
}

func TestBotsWithoutRangesAreNotFake(t *testing.T) {
	googlebot := "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)"
	if got := ClassifyBot(googlebot, "", netip.MustParseAddr("66.249.64.5"), nil); got != "search" {
		t.Fatalf("Googlebot without google ranges: %q, want search", got)
	}
	r := ShieldRule{ID: "r-bot", Name: "fake crawlers", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "bot", Op: "in", Values: []string{BotFake}}}}
	cfg := Config{Rules: []ShieldRule{r}, Sites: map[string]string{"s1": ModeOn}}
	now := time.Now().UTC()
	for _, env := range []Env{{}, {Bots: BotRanges{UpdatedAt: &now, Providers: map[string][]string{"bing": {"157.55.39.0/24"}, "google": nil}}}} {
		out := NewGuard(cfg, env).HTTP([]sites.Site{{ID: "s1", Name: "shop", Enabled: true}})
		if !strings.Contains(out, `"google:search:0";`) || strings.Contains(out, `"~^google:`) {
			t.Fatalf("google without ranges is verified:\n%s", out)
		}
		if len(env.Bots.Providers) > 0 && !strings.Contains(out, `"bing:search:1";`) {
			t.Fatalf("bing with ranges is not verified:\n%s", out)
		}
	}
}

func TestPreview(t *testing.T) {
	m := newMonitor(t)
	dir := t.TempDir()
	m.deps.AccessLog = filepath.Join(dir, "access.log")
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	line := func(at time.Time, ip, uri, ua, site string, status int) string {
		return fmt.Sprintf(`{"time":%q,"remote_addr":%q,"host":"shop.test","method":"GET","uri":%q,"status":%d,"user_agent":%q,"site":%q,"shield":""}`+"\n",
			at.Format(time.RFC3339), ip, uri, status, ua, site)
	}
	old := line(now.Add(-30*time.Hour), "198.51.100.1", "/.env", "curl/8", "shop", 404)
	rotated := line(now.Add(-2*time.Hour), "198.51.100.1", "/.env?x=1", "curl/8", "shop", 404) + line(now.Add(-time.Hour), "127.0.0.1", "/.env", "curl/8", "shop", 404)
	current := line(now.Add(-time.Minute), "198.51.100.2", "/wp%2Dlogin.php", "Mozilla/5.0", "shop", 200) +
		line(now.Add(-time.Minute), "198.51.100.3", "/.env", "Mozilla/5.0", "blog", 403) + "garbage\n"
	if err := os.WriteFile(m.deps.AccessLog+".1", []byte(old+rotated), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.deps.AccessLog, []byte(current), 0o600); err != nil {
		t.Fatal(err)
	}
	r := ShieldRule{Name: "p", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "path", Op: "matches", Values: []string{`^/(\.env|wp-login\.php)`}}}}
	if err := validateRule("rule", &r, map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	p, err := m.Preview(t.Context(), PreviewRequest{Rule: r, Hours: 24})
	if err != nil {
		t.Fatal(err)
	}
	if p.Scanned != 3 || p.Matched != 3 || p.IPs != 3 || p.Success != 1 || len(p.TopSites) != 2 || p.TopSites[0].Key != "shop" || p.TopIPs[0].Country != "NL" {
		t.Fatalf("preview: %+v", p)
	}
	p, _ = m.Preview(t.Context(), PreviewRequest{Rule: ShieldRule{Conditions: []ShieldCondition{{Field: "bot", Op: "in", Values: []string{"tool"}}}}, Sites: []string{"shop"}, Hours: 24})
	if p.Matched != 1 || p.Scanned != 2 {
		t.Fatalf("bot preview: %+v", p)
	}
	p, _ = m.Preview(t.Context(), PreviewRequest{Rule: ShieldRule{Conditions: []ShieldCondition{{Field: "header", Header: "x-a", Op: "eq", Values: []string{"1"}}}}, Hours: 24})
	if p.Matched != 3 || len(p.Approximate) != 1 {
		t.Fatalf("header preview: %+v", p)
	}
}

type testBotFeed struct {
	t    *testing.T
	sk   *minisign.SecretKey
	fail bool
	body string
	sig  string
}

func serveBotFeed(t *testing.T, providers map[string][]string) (*testBotFeed, *httptest.Server) {
	t.Helper()
	pk, sk, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	f := &testBotFeed{t: t, sk: sk}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.fail {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		if strings.HasSuffix(r.URL.Path, ".minisig") {
			_, _ = w.Write([]byte(f.sig))
			return
		}
		_, _ = w.Write([]byte(f.body))
	}))
	t.Cleanup(srv.Close)
	savedURL, savedKey, savedProviders := botsURL, botsKey, BotProviders
	botsURL, botsKey, BotProviders = srv.URL+"/bots/trusted-bots.json", strings.TrimSpace(pk.String()), providers
	t.Cleanup(func() { botsURL, botsKey, BotProviders = savedURL, savedKey, savedProviders })
	return f, srv
}

func (f *testBotFeed) publish(at time.Time, bots map[string][]string) {
	f.t.Helper()
	doc := map[string]map[string]map[string][]string{"bots": {}}
	for id, list := range bots {
		doc["bots"][id] = map[string][]string{"prefixes": list}
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		f.t.Fatal(err)
	}
	f.body = string(raw)
	f.sig = f.sk.Sign(raw, fmt.Sprintf("timestamp:%d\tfile:trusted-bots.json", at.Unix()))
}

func TestFailedBotDownloadsAreNotAnUpdate(t *testing.T) {
	feed, srv := serveBotFeed(t, map[string][]string{"google": {"google-crawler"}, "bing": {"bing-crawler"}})
	file := filepath.Join(t.TempDir(), "bots.json")
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	feed.publish(now, map[string][]string{"google-crawler": {"66.249.64.0/27"}, "bing-crawler": {"157.55.39.0/24"}})
	feed.fail = true

	changed, err := UpdateBots(t.Context(), file, srv.Client(), now)
	if err == nil || changed {
		t.Fatalf("all sources down: changed %v, err %v", changed, err)
	}
	if b := LoadBots(file); b.UpdatedAt != nil || len(b.Providers) != 0 {
		t.Fatalf("all sources down recorded as an update: %+v", b)
	}

	feed.fail = false
	changed, err = UpdateBots(t.Context(), file, srv.Client(), now.Add(time.Hour))
	if err != nil || !changed {
		t.Fatalf("sources up: changed %v, err %v", changed, err)
	}
	if b := LoadBots(file); b.UpdatedAt == nil || !b.UpdatedAt.Equal(now.Add(time.Hour)) || len(b.Providers["google"]) != 1 || b.Signed != now.Unix() {
		t.Fatalf("after a good download: %+v", b)
	}

	feed.fail = true
	changed, err = UpdateBots(t.Context(), file, srv.Client(), now.Add(2*time.Hour))
	if err == nil || changed {
		t.Fatalf("down again: changed %v, err %v", changed, err)
	}
	if b := LoadBots(file); !b.UpdatedAt.Equal(now.Add(time.Hour)) || len(b.Providers["google"]) != 1 {
		t.Fatalf("a failed run replaced the last good ranges: %+v", b)
	}
}

func TestBotFeedIsSignedAndComplete(t *testing.T) {
	feed, srv := serveBotFeed(t, map[string][]string{"google": {"google-crawler", "google-adsbot"}, "bing": {"bing-crawler"}})
	file := filepath.Join(t.TempDir(), "bots.json")
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	good := map[string][]string{"google-crawler": {"66.249.64.0/27"}, "google-adsbot": {"66.249.90.0/27", "66.249.64.0/27"}, "bing-crawler": {"157.55.39.0/24"}}
	update := func(at time.Time) error {
		_, err := UpdateBots(t.Context(), file, srv.Client(), at)
		return err
	}
	check := func(step, wantErr string, google int, signed int64) {
		t.Helper()
		b := LoadBots(file)
		if len(b.Providers["google"]) != google || b.Signed != signed {
			t.Fatalf("%s: google %v, signed %d, want %d prefixes signed %d", step, b.Providers["google"], b.Signed, google, signed)
		}
		if wantErr != "" && !strings.Contains(b.Errors["google"], wantErr) {
			t.Fatalf("%s: google error %q, want %q", step, b.Errors["google"], wantErr)
		}
	}

	feed.publish(now, good)
	if err := update(now); err != nil {
		t.Fatal(err)
	}
	check("first", "", 2, now.Unix())

	feed.publish(now.Add(time.Hour), map[string][]string{"google-crawler": {"66.249.64.0/27"}, "bing-crawler": {"157.55.39.0/24"}})
	if err := update(now.Add(time.Hour)); err == nil || !strings.Contains(err.Error(), "no google-adsbot") {
		t.Fatalf("a bot missing from the list: %v", err)
	}
	check("bot missing", "no google-adsbot", 2, now.Add(time.Hour).Unix())
	if b := LoadBots(file); len(b.Errors) != 1 || len(b.Providers["bing"]) != 1 {
		t.Fatalf("a missing google bot touched bing: %+v", b)
	}

	feed.publish(now.Add(2*time.Hour), map[string][]string{"google-crawler": {"10.0.0.0/8"}, "google-adsbot": {"10.0.0.0/8"}, "bing-crawler": {"10.0.0.0/8"}})
	feed.body = strings.Replace(feed.body, "10.0.0.0/8", "11.0.0.0/8", 1)
	if err := update(now.Add(2 * time.Hour)); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("a changed body passed: %v", err)
	}
	check("tampered", "signature", 2, now.Add(time.Hour).Unix())

	feed.publish(now, map[string][]string{"google-crawler": {"10.0.0.0/8"}, "google-adsbot": {"10.0.0.0/8"}, "bing-crawler": {"10.0.0.0/8"}})
	if err := update(now.Add(3 * time.Hour)); err == nil || !strings.Contains(err.Error(), "older than the one in use") {
		t.Fatalf("an older signed copy replayed: %v", err)
	}
	check("replayed", "older", 2, now.Add(time.Hour).Unix())

	feed.publish(now.Add(4*time.Hour), good)
	feed.sig = strings.Replace(feed.sig, "file:trusted-bots.json", "file:trusted-bots.txt", 1)
	if err := update(now.Add(4 * time.Hour)); err == nil {
		t.Fatal("a signature for another file passed")
	}

	feed.publish(now.Add(5*time.Hour), good)
	if err := update(now.Add(15 * 24 * time.Hour)); err == nil || !strings.Contains(err.Error(), "more than 14 days old") {
		t.Fatalf("a list the publisher stopped updating: %v", err)
	}

	feed.publish(now.Add(5*time.Hour), good)
	if err := update(now.Add(6 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	check("recovered", "", 2, now.Add(5*time.Hour).Unix())
	if b := LoadBots(file); b.Errors != nil {
		t.Fatalf("errors kept after a good run: %v", b.Errors)
	}
}

func TestFirstBotRuleAsksForRanges(t *testing.T) {
	s, _ := newService(t, site("s1", "shop"))
	s.deps.BotsFile = filepath.Join(t.TempDir(), "bots.json")
	asked := 0
	s.deps.BotsNow = func() { asked++ }
	ctx := t.Context()
	rule := ShieldRule{Name: "fake", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "bot", Op: "in", Values: []string{BotFake}}}}
	if _, err := s.CreateRule(ctx, Options{Actor: "test", DryRun: true}, rule); err != nil || asked != 0 {
		t.Fatalf("dry run: %v, asked %d", err, asked)
	}
	if _, err := s.CreateRule(ctx, Options{Actor: "test"}, rule); err != nil || asked != 1 {
		t.Fatalf("first bot rule: %v, asked %d", err, asked)
	}
	rule.Name = "fake 2"
	if _, err := s.CreateRule(ctx, Options{Actor: "test"}, rule); err != nil || asked != 1 {
		t.Fatalf("second bot rule: %v, asked %d", err, asked)
	}
	if _, err := os.Stat(s.deps.BotsFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ranges downloaded outside the task: %v", err)
	}
}

func TestBotRangesRenderAgainAfterAFailedRefresh(t *testing.T) {
	feed, _ := serveBotFeed(t, map[string][]string{"google": {"google-crawler"}})
	s, fs := newService(t, site("s1", "shop"))
	feed.publish(s.deps.Now(), map[string][]string{"google-crawler": {"66.249.64.0/27"}})
	s.deps.BotsFile = filepath.Join(t.TempDir(), "bots.json")
	ctx := t.Context()
	rule := ShieldRule{Name: "fake", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "bot", Op: "in", Values: []string{BotFake}}}}
	if _, err := s.CreateRule(ctx, Options{Actor: "test"}, rule); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.deps.BotsFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}

	fs.refreshErr = errors.New("nginx -t failed")
	if err := s.UpdateBots(ctx, false); err == nil {
		t.Fatal("a failed render is not reported")
	}
	fs.refreshErr = nil
	before := fs.refreshes
	if err := s.UpdateBots(ctx, false); err != nil {
		t.Fatal(err)
	}
	if fs.refreshes != before+1 {
		t.Fatalf("ranges kept after a failed render were not rendered on the next run (refreshes %d → %d)", before, fs.refreshes)
	}
	if err := s.UpdateBots(ctx, false); err != nil || fs.refreshes != before+1 {
		t.Fatalf("unchanged ranges rendered again: %v, refreshes %d", err, fs.refreshes)
	}
}
