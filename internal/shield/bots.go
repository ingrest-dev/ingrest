package shield

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/minisign"
)

const (
	BotHuman    = "human"
	BotVerified = "verified"
	BotFake     = "fake"
	BotSpoofed  = "spoofed"

	botsTimeout = 30 * time.Second
	botsEvery   = 24 * time.Hour
	botsRetry   = 15 * time.Minute
	botsMaxBody = 4 << 20
)

var BotCategories = []string{"search", "ai", "seo", "social", "monitor", "tool"}

var BotValues = append(slices.Clone(BotCategories), BotVerified, BotFake, BotSpoofed, BotHuman)

type botSig struct {
	Provider string
	Category string
	UA       string
	Verify   bool
}

var botSigs = []botSig{
	{"google", "search", `googlebot|google-inspectiontool|googleother|storebot-google|adsbot-google|mediapartners-google|google-safety`, true},
	{"bing", "search", `bingbot|bingpreview|msnbot|adidxbot`, true},
	{"apple", "search", `applebot`, true},
	{"openai", "ai", `gptbot|oai-searchbot|chatgpt-user`, true},
	{"perplexity", "ai", `perplexitybot|perplexity-user`, true},
	{"anthropic", "ai", `claudebot|claude-searchbot`, true},
	{"anthropicuser", "ai", `claude-user|anthropic-ai`, false},
	{"commoncrawl", "ai", `ccbot`, true},
	{"bytedance", "ai", `bytespider`, false},
	{"amazon", "ai", `amazonbot`, false},
	{"meta", "ai", `meta-externalagent|meta-externalfetcher|facebookbot`, false},
	{"otherai", "ai", `cohere-ai|diffbot|youbot|timpibot|img2dataset|omgili|ai2bot|imagesiftbot|petalbot`, false},
	{"yandex", "search", `yandex[a-z]*bot|yandexmetrika|yandeximages`, false},
	{"duckduckgo", "search", `duckduckbot|duckassistbot`, true},
	{"othersearch", "search", `baiduspider|seznambot|sogou|qwantbot|mojeekbot|yeti/`, false},
	{"seo", "seo", `ahrefsbot|ahrefssiteaudit|semrushbot|siteauditbot|mj12bot|dotbot|blexbot|dataforseobot|serpstatbot|barkrowler|megaindex|screaming frog`, false},
	{"social", "social", `facebookexternalhit|facebookcatalog|twitterbot|linkedinbot|slackbot|telegrambot|whatsapp|discordbot|pinterestbot|redditbot|skypeuripreview|vkshare|mastodon|bluesky|embedly`, false},
	{"monitor", "monitor", `uptimerobot|pingdom|statuscake|betteruptime|better stack|site24x7|uptime-kuma|uptime kuma|hetrixtools|freshping|updown\.io|newrelicpinger|checkly|gatus`, false},
	{"tool", "tool", `curl/|wget/|python-requests|python-urllib|aiohttp|python-httpx|go-http-client|okhttp|java/|libwww-perl|scrapy|node-fetch|axios/|undici|headlesschrome|phantomjs|guzzlehttp|postmanruntime|insomnia`, false},
}

var botRegexps = func() []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(botSigs))
	for i, s := range botSigs {
		out[i] = regexp.MustCompile(`(?i)(` + s.UA + `)`)
	}
	return out
}()

var BotProviders = map[string][]string{
	"google":      {"google-crawler", "google-inspection-tool", "google-adsbot", "google-adsense", "google-crawler-safety"},
	"bing":        {"bing-crawler", "bing-preview"},
	"apple":       {"apple-crawler"},
	"openai":      {"openai-crawler", "openai-crawler-search", "openai-crawler-user"},
	"perplexity":  {"perplexity-crawler", "perplexity-user"},
	"anthropic":   {"anthropic-crawler", "anthropic-crawler-search"},
	"commoncrawl": {"commoncrawl-crawler"},
	"duckduckgo":  {"duckduckgo-crawler", "duckassist-bot"},
}

var (
	botsURL = minisign.TrustedBotsBase + "trusted-bots.json"
	botsKey = minisign.TrustedBotsKey
)

type BotRanges struct {
	UpdatedAt *time.Time          `json:"updated_at,omitempty"`
	Signed    int64               `json:"signed,omitempty"`
	Providers map[string][]string `json:"providers"`
	Trusted   []string            `json:"trusted,omitempty"`
	Errors    map[string]string   `json:"errors,omitempty"`
}

func (b BotRanges) prefixes() map[string][]netip.Prefix {
	out := map[string][]netip.Prefix{}
	for p, list := range b.Providers {
		for _, s := range list {
			if pfx, err := netip.ParsePrefix(s); err == nil {
				out[p] = append(out[p], pfx.Masked())
			}
		}
	}
	return out
}

func LoadBots(file string) BotRanges {
	out := BotRanges{Providers: map[string][]string{}}
	if file == "" {
		return out
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return out
	}
	if json.Unmarshal(raw, &out) != nil || out.Providers == nil {
		out.Providers = map[string][]string{}
	}
	return out
}

type botFeed struct {
	Bots map[string]struct {
		Prefixes []string `json:"prefixes"`
	} `json:"bots"`
}

func fetchBody(ctx context.Context, hc *http.Client, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, res.Status)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", url, err)
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("%s: larger than %d bytes", url, limit)
	}
	return body, nil
}

func fetchBotFeed(ctx context.Context, hc *http.Client, last int64, now time.Time) (*botFeed, int64, error) {
	body, err := fetchBody(ctx, hc, botsURL, botsMaxBody)
	if err != nil {
		return nil, 0, err
	}
	sig, err := fetchBody(ctx, hc, botsURL+".minisig", minisign.FeedSigMax)
	if err != nil {
		return nil, 0, err
	}
	signed, err := minisign.VerifyFeed(botsKey, botsURL, body, string(sig), last, now)
	if err != nil {
		return nil, 0, err
	}
	var feed botFeed
	if err := json.Unmarshal(body, &feed); err != nil {
		return nil, 0, fmt.Errorf("%s: %w", botsURL, err)
	}
	return &feed, signed, nil
}

func (f *botFeed) all() []string {
	ids := make([]string, 0, len(f.Bots))
	for id := range f.Bots {
		ids = append(ids, id)
	}
	list, _ := f.ranges(ids)
	return list
}

func (f *botFeed) ranges(ids []string) ([]string, error) {
	var out []string
	for _, id := range ids {
		bot, ok := f.Bots[id]
		if !ok {
			return nil, fmt.Errorf("the trusted bots list has no %s", id)
		}
		for _, s := range bot.Prefixes {
			if pfx, err := netip.ParsePrefix(strings.TrimSpace(s)); err == nil {
				out = append(out, pfx.Masked().String())
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no prefixes")
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

func UpdateBots(ctx context.Context, file string, hc *http.Client, now time.Time) (bool, error) {
	if hc == nil {
		hc = &http.Client{Timeout: botsTimeout}
	}
	old := LoadBots(file)
	next := BotRanges{Signed: old.Signed, Providers: map[string][]string{}, Errors: map[string]string{}}
	feed, signed, ferr := fetchBotFeed(ctx, hc, old.Signed, now)
	next.Trusted = old.Trusted
	if ferr == nil {
		next.Signed = signed
		if all := feed.all(); len(all) > 0 {
			next.Trusted = all
		}
	}
	var errs []error
	for provider, ids := range BotProviders {
		list, err := []string(nil), ferr
		if err == nil {
			list, err = feed.ranges(ids)
		}
		if err != nil {
			next.Errors[provider] = err.Error()
			if kept := old.Providers[provider]; kept != nil {
				next.Providers[provider] = kept
			}
			errs = append(errs, fmt.Errorf("%s: %w", provider, err))
			continue
		}
		next.Providers[provider] = list
	}
	if len(next.Errors) == 0 {
		next.Errors = nil
	}
	changed := !sameProviders(old.Providers, next.Providers) || !slices.Equal(old.Trusted, next.Trusted)
	next.UpdatedAt = &now
	if len(errs) == len(BotProviders) || !changed && len(errs) > 0 {
		next.UpdatedAt = old.UpdatedAt
	}
	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
		return false, err
	}
	if err := fsutil.WriteFileAtomic(file, raw, 0o600); err != nil {
		return false, err
	}
	if ferr != nil {
		return changed, ferr
	}
	return changed, errors.Join(errs...)
}

func sameProviders(a, b map[string][]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if !slices.Equal(v, b[k]) {
			return false
		}
	}
	return true
}

func ClassifyBot(ua, ja4 string, ip netip.Addr, nets map[string][]netip.Prefix) string {
	if ua == "" {
		return ""
	}
	for i, sig := range botSigs {
		if !botRegexps[i].MatchString(ua) {
			continue
		}
		if !sig.Verify || len(nets[sig.Provider]) == 0 {
			return sig.Category
		}
		for _, p := range nets[sig.Provider] {
			if p.Contains(ip) {
				return sig.Category + " " + BotVerified
			}
		}
		return sig.Category + " " + BotFake
	}
	if Spoofed(ua, ja4) {
		return BotSpoofed
	}
	return ""
}

func botMatches(class string, values []string) bool {
	words := strings.Fields(class)
	for _, v := range values {
		if v == BotHuman && class == "" || slices.Contains(words, v) {
			return true
		}
	}
	return false
}

func (g *Guard) botsHTTP(line func(int, string, ...any)) {
	nets := g.env.Bots.prefixes()
	line(0, "map $http_user_agent $sh_bot_ua {")
	line(1, "default \"\";")
	for _, s := range botSigs {
		verify := "0"
		if s.Verify && len(nets[s.Provider]) > 0 {
			verify = "1"
		}
		line(1, "%s %s;", quote("~*("+s.UA+")"), quote(s.Provider+":"+s.Category+":"+verify))
	}
	line(0, "}")
	line(0, "geo $sh_bot_net {")
	line(1, "default \"\";")
	var providers []string
	for p := range nets {
		providers = append(providers, p)
	}
	slices.Sort(providers)
	for _, p := range providers {
		for _, pfx := range nets[p] {
			line(1, "%s %s;", pfx, p)
		}
	}
	line(0, "}")
	spoof := "0"
	if g.cfg.Fingerprints {
		g.spoofHTTP(line)
		spoof = "$sh_spoof"
	}
	line(0, "map \"$sh_bot_ua|$sh_bot_net|%s\" $sh_bot {", spoof)
	line(1, "default \"\";")
	for _, s := range botSigs {
		if !s.Verify || len(nets[s.Provider]) == 0 {
			continue
		}
		line(1, "%s %s;", quote(`~^`+s.Provider+`:([a-z]+):1\|`+s.Provider+`\|`), quote("$1 "+BotVerified))
		line(1, "%s %s;", quote(`~^`+s.Provider+`:([a-z]+):1\|`), quote("$1 "+BotFake))
	}
	line(1, "%s %s;", quote(`~^[a-z]+:([a-z]+):0\|`), quote("$1"))
	if g.cfg.Fingerprints {
		line(1, "%s %s;", quote(`~^\|[^|]*\|1$`), BotSpoofed)
	}
	line(0, "}")
}

func botPattern(values []string) (pattern string, human bool) {
	var words []string
	for _, v := range values {
		if v == BotHuman {
			human = true
			continue
		}
		words = append(words, v)
	}
	if len(words) == 0 {
		return "", human
	}
	return "~(^| )(" + strings.Join(words, "|") + ")( |$)", human
}
