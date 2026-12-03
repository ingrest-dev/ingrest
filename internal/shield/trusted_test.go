package shield

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/sites"
)

type fataler interface {
	Helper()
	Fatalf(format string, args ...any)
}

func siteMap(t fataler, http, name string) (keys string, lines [][2]string, fallback string) {
	t.Helper()
	head := regexp.MustCompile(`(?m)^map "([^"]*)" \$sh_s_` + strings.ReplaceAll(name, "-", "_") + ` \{\n`)
	loc := head.FindStringSubmatchIndex(http)
	if loc == nil {
		t.Fatalf("no map for %s:\n%s", name, http)
	}
	keys = http[loc[2]:loc[3]]
	body := http[loc[1]:]
	body = body[:strings.Index(body, "\n}")]
	entry := regexp.MustCompile(`^\s+("[^"]*"|\S+) ("[^"]*"|\S+);$`)
	for l := range strings.SplitSeq(body, "\n") {
		m := entry.FindStringSubmatch(l)
		if m == nil {
			t.Fatalf("map line %q", l)
		}
		k, v := strings.Trim(m[1], `"`), strings.Trim(m[2], `"`)
		if k == "default" {
			fallback = v
			continue
		}
		lines = append(lines, [2]string{k, v})
	}
	return keys, lines, fallback
}

func mapValue(t fataler, lines [][2]string, fallback, key string) string {
	t.Helper()
	for _, l := range lines {
		re, ok := strings.CutPrefix(l[0], "~")
		if !ok {
			if l[0] == key {
				return l[1]
			}
			continue
		}
		if regexp.MustCompile(re).MatchString(key) {
			return l[1]
		}
	}
	return fallback
}

func TestTrustedBotsRender(t *testing.T) {
	shop, blog := site("s1", "shop"), site("s2", "blog")
	cfg := Config{
		Rules: []ShieldRule{
			{ID: "r1", Name: "only xa", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "country", Op: "not_in", Values: []string{"XA"}}}},
			{ID: "r2", Name: "net", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "asn", Op: "in", Values: []string{"64500"}}}},
		},
		Sites: map[string]string{"s1": ModeOn, "s2": ModeChallenge},
	}
	cfg.normalize()
	list := []sites.Site{shop, blog}
	env := powEnv()
	env.Country, env.ASN = "/geo/country.mmdb", "/geo/asn.mmdb"
	env.Bots.Trusted = []string{"66.249.64.0/27", "2001:db8:b07::/48"}

	for _, tc := range []struct {
		name   string
		on     bool
		ranges []string
	}{{"on", true, env.Bots.Trusted}, {"off", false, env.Bots.Trusted}, {"no ranges", true, nil}} {
		e := env
		e.TrustedBots, e.Bots.Trusted = tc.on, tc.ranges
		http := NewGuard(cfg, e).HTTP(list)
		if http != NewGuard(cfg, e).HTTP(list) {
			t.Fatalf("%s: render is not stable", tc.name)
		}
		live := tc.on && len(tc.ranges) > 0
		for _, want := range []string{
			"geo $sh_tbot {\n    default 0;\n    66.249.64.0/27 1;\n    2001:db8:b07::/48 1;\n}",
			"map $sh_tbot $sh_country {\n    1 \"\";\n    default $ingrest_country;\n}",
			"map $sh_tbot $sh_asn {\n    1 \"\";\n    default $ingrest_asn;\n}",
			"map $sh_country $sh_rr1c0 {",
			"map $sh_asn $sh_rr2c0 {",
		} {
			if strings.Contains(http, want) != live {
				t.Fatalf("%s: %q rendered %v:\n%s", tc.name, want, !live, http)
			}
		}
		if !live && (!strings.Contains(http, "map $ingrest_country $sh_rr1c0 {") || strings.Contains(http, "$sh_tbot")) {
			t.Fatalf("%s: conditions must read GeoIP directly:\n%s", tc.name, http)
		}

		keys, lines, fallback := siteMap(t, http, "shop")
		if strings.Contains(keys, "$sh_tbot") || fallback != `""` && fallback != "" {
			t.Fatalf("%s: a site without challenge mode carries the bot key: %s %q", tc.name, keys, fallback)
		}
		if got := mapValue(t, lines, fallback, "001"); got != "r2:block" {
			t.Fatalf("%s: shop rule 2 gives %q", tc.name, got)
		}

		keys, lines, fallback = siteMap(t, http, "blog")
		if strings.Contains(keys, "$sh_tbot") != live {
			t.Fatalf("%s: blog keys %s", tc.name, keys)
		}
		bot := "0"
		if live {
			bot = "1"
		}
		key := func(trust, bot, rules string) string {
			if !live {
				return trust + rules
			}
			return trust + bot + rules
		}
		for _, c := range []struct{ trust, rules, want string }{
			{"1", "11", ""},
			{"0", "10", "r1:block"},
			{"0", "01", "r2:block"},
			{"0", "00", map[bool]string{true: "", false: "challenge:challenge"}[live]},
		} {
			if got := mapValue(t, lines, fallback, key(c.trust, bot, c.rules)); got != c.want {
				t.Fatalf("%s: blog trust %s bot %s rules %s gives %q, want %q", tc.name, c.trust, bot, c.rules, got, c.want)
			}
			if got := mapValue(t, lines, fallback, key(c.trust, "0", c.rules)); c.trust == "0" && c.rules == "00" && got != "challenge:challenge" {
				t.Fatalf("%s: a visitor that is not a bot skips the challenge: %q", tc.name, got)
			}
		}
	}
}

func TestTrustedBotsAskForRanges(t *testing.T) {
	s, fs := newService(t, site("s1", "shop"))
	s.deps.BotsFile = filepath.Join(t.TempDir(), "bots.json")
	asked := 0
	s.deps.BotsNow = func() { asked++ }
	on := true
	s.deps.TrustedBots = func(context.Context) bool { return on }
	ctx := t.Context()
	rule := ShieldRule{Name: "xa", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "country", Op: "in", Values: []string{"XA"}}}}
	if _, err := s.CreateRule(ctx, Options{Actor: "test", DryRun: true}, rule); err != nil || asked != 0 {
		t.Fatalf("dry run: %v, asked %d", err, asked)
	}
	if _, err := s.CreateRule(ctx, Options{Actor: "test"}, rule); err != nil || asked != 1 {
		t.Fatalf("first country rule: %v, asked %d", err, asked)
	}
	rule.Name = "xa 2"
	if _, err := s.CreateRule(ctx, Options{Actor: "test"}, rule); err != nil || asked != 1 {
		t.Fatalf("second country rule: %v, asked %d", err, asked)
	}
	refreshed := fs.refreshes
	on = false
	if err := s.TrustedBotsChanged(ctx); err != nil || asked != 1 || fs.refreshes != refreshed+1 {
		t.Fatalf("switch off: %v, asked %d, refreshes %d", err, asked, fs.refreshes-refreshed)
	}
	on = true
	if err := s.TrustedBotsChanged(ctx); err != nil || asked != 2 {
		t.Fatalf("switch on without ranges: %v, asked %d", err, asked)
	}
	if got := s.BotsEvery(); got != botsRetry {
		t.Fatalf("missing ranges retry every %s", got)
	}
	on = false
	if got := s.BotsEvery(); got != botsEvery {
		t.Fatalf("switch off still retries: %s", got)
	}
	on = true
	if err := os.WriteFile(s.deps.BotsFile, []byte(`{"providers":{},"trusted":["66.249.64.0/27"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.BotsEvery(); got != botsEvery {
		t.Fatalf("loaded ranges still retry: %s", got)
	}
}

func TestTrustedBotsFeedKeepsEveryRange(t *testing.T) {
	feed, srv := serveBotFeed(t, map[string][]string{"google": {"google-crawler"}})
	file := filepath.Join(t.TempDir(), "bots.json")
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	feed.publish(now, map[string][]string{"google-crawler": {"66.249.64.0/27"}, "uptime-monitor": {"203.0.113.0/28", "66.249.64.0/27"}})
	if _, err := UpdateBots(t.Context(), file, srv.Client(), now); err != nil {
		t.Fatal(err)
	}
	if got := LoadBots(file).Trusted; !slices.Equal(got, []string{"203.0.113.0/28", "66.249.64.0/27"}) {
		t.Fatalf("trusted ranges %v", got)
	}
	feed.fail = true
	if changed, err := UpdateBots(t.Context(), file, srv.Client(), now.Add(time.Hour)); err == nil || changed {
		t.Fatalf("failed download: changed %v, %v", changed, err)
	}
	if got := LoadBots(file).Trusted; len(got) != 2 {
		t.Fatalf("a failed download dropped the trusted ranges: %v", got)
	}
	feed.fail = false
	feed.publish(now.Add(2*time.Hour), map[string][]string{"google-crawler": {"66.249.64.0/27"}})
	if changed, err := UpdateBots(t.Context(), file, srv.Client(), now.Add(2*time.Hour)); err != nil || !changed {
		t.Fatalf("a smaller list is a change: %v %v", changed, err)
	}
}
