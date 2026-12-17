package hints

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/sites"
)

const (
	KeyCompression  = "compression"
	KeyReadyCopies  = "ready_copies"
	KeyAssetCache   = "asset_cache"
	KeyHTTP3        = "http3"
	KeyHTTP1        = "http1"
	KeyProxyCache   = "proxy_cache"
	KeyCacheLow     = "cache_low"
	KeyShieldProbes = "shield_probes"
	KeyImages       = "images"
	KeySlowUpstream = "slow_upstream"

	FixCompression = "compression"
	FixImmutable   = "browser_immutable"
	FixHTTP3       = "http3"
	FixProxyCache  = "proxy_cache"
	FixPreset      = "shield_preset"

	MinRequests = 500
)

var staticKeys = []string{KeyReadyCopies, KeyAssetCache, KeyImages, KeyCacheLow}

func unchecked(site sites.Site) []string {
	if l := site.Spec.Logs; l != nil && l.SkipStatic {
		return staticKeys
	}
	return nil
}

var Keys = []string{KeyCompression, KeyReadyCopies, KeyAssetCache, KeyHTTP3, KeyHTTP1, KeyProxyCache, KeyCacheLow, KeyShieldProbes, KeyImages, KeySlowUpstream}

type SiteRecommendation struct {
	Key      string             `json:"key" enum:"compression,ready_copies,asset_cache,http3,http1,proxy_cache,cache_low,shield_probes,images,slow_upstream"`
	Severity string             `json:"severity" enum:"info,warn"`
	Numbers  map[string]float64 `json:"numbers" doc:"Values for the text of the recommendation: requests, bytes, percents, milliseconds"`
	Paths    []string           `json:"paths,omitempty" doc:"Up to five paths behind the recommendation, the largest first"`
	Section  string             `json:"section,omitempty" doc:"Site editor section where the change is made"`
	Fix      string             `json:"fix,omitempty" enum:"compression,browser_immutable,http3,proxy_cache,shield_preset" doc:"Change the panel can prepare; absent for advice only"`
	Preset   string             `json:"preset,omitempty" doc:"Shield preset key for shield_preset"`
}

type ShieldView struct {
	On      bool
	Presets map[string]bool
	Custom  map[string]bool
}

type Input struct {
	Site    sites.Site
	Traffic *Traffic
	Shield  ShieldView
	QUIC    bool
}

func Recommend(in Input) []SiteRecommendation {
	t, sp := in.Traffic, in.Site.Spec
	if t == nil || t.Requests < MinRequests || in.Site.Type == sites.TypeStream || in.Site.Type == sites.TypeRedirect {
		return []SiteRecommendation{}
	}
	custom := sp.Custom != ""
	skipped := unchecked(in.Site)
	out := []SiteRecommendation{}
	add := func(r SiteRecommendation) {
		if slices.Contains(skipped, r.Key) {
			return
		}
		if custom {
			r.Fix, r.Preset = "", ""
		}
		if r.Numbers == nil {
			r.Numbers = map[string]float64{}
		}
		out = append(out, r)
	}
	tls := sp.TLS != nil

	if !sp.Compression && t.PlainCount >= 200 && t.PlainBytes >= 5<<20 {
		add(SiteRecommendation{
			Key: KeyCompression, Severity: "warn", Section: "performance", Fix: FixCompression,
			Numbers: map[string]float64{"requests": float64(t.PlainCount), "bytes": float64(t.PlainBytes), "saved": float64(t.PlainBytes) * 0.7},
		})
	}
	if sp.Compression && in.Site.Dir != "" {
		bytes, paths := readyCopies(in.Site, t.DiskText)
		if bytes >= 50<<20 {
			add(SiteRecommendation{
				Key: KeyReadyCopies, Severity: "info", Paths: paths,
				Numbers: map[string]float64{"bytes": float64(bytes)},
			})
		}
	}
	if short := t.HashedDiskShort + t.HashedProxyShort; short >= 100 {
		r := SiteRecommendation{
			Key: KeyAssetCache, Severity: "info", Section: "performance", Paths: t.HashedPaths.top(5),
			Numbers: map[string]float64{"requests": float64(short), "share": pct(short, t.HashedDisk+t.HashedProxy)},
		}
		if t.UnhashedDisk > 0 {
			r.Numbers["unhashed"] = float64(t.UnhashedDisk)
		} else if t.HashedDiskShort >= t.HashedProxyShort && (sp.Browser == nil || !sp.Browser.Immutable || !longTerm(sp.Browser.Assets)) {
			r.Fix = FixImmutable
		}
		if r.Fix != "" || t.HashedProxyShort > 0 || t.UnhashedDisk > 0 {
			add(r)
		}
	}
	if tls && !sp.TLS.HTTP3 && sp.Private == "" && len(sp.Listen) == 0 && t.Browser >= 1000 {
		r := SiteRecommendation{
			Key: KeyHTTP3, Severity: "info", Section: "tls", Fix: FixHTTP3,
			Numbers: map[string]float64{"requests": float64(t.Browser)},
		}
		if !in.QUIC {
			r.Fix = ""
		}
		add(r)
	}
	if tls && t.Browser >= 1000 {
		var all int64
		for _, n := range t.Proto {
			all += n
		}
		h1 := t.Proto["HTTP/1.1"] + t.Proto["HTTP/1.0"]
		if share := pct(h1, all); share >= 30 {
			add(SiteRecommendation{Key: KeyHTTP1, Severity: "info", Numbers: map[string]float64{"requests": float64(h1), "share": share}})
		}
	}
	if sp.Cache == nil && in.Site.Type == sites.TypeProxy {
		for _, p := range t.Cacheable.top(20) {
			n := t.Cacheable[p]
			if n < 1000 {
				break
			}
			if avg := float64(t.CacheableTime[p]) / float64(n); avg >= 100 {
				add(SiteRecommendation{
					Key: KeyProxyCache, Severity: "info", Section: "performance", Fix: FixProxyCache, Paths: []string{p},
					Numbers: map[string]float64{"requests": float64(n), "ms": avg},
				})
				break
			}
		}
	}
	if sp.Cache != nil && t.CacheLookups >= 1000 {
		if ratio := pct(t.CacheHits, t.CacheLookups); ratio < 20 {
			add(SiteRecommendation{
				Key: KeyCacheLow, Severity: "warn", Section: "performance",
				Numbers: map[string]float64{"lookups": float64(t.CacheLookups), "share": ratio},
			})
		}
	}
	for _, key := range sortedKeys(t.Probes) {
		n := t.Probes[key]
		if n < 100 || in.Shield.Presets[key] || t.ProbeServed[key] > 0 {
			continue
		}
		r := SiteRecommendation{
			Key: KeyShieldProbes, Severity: "warn", Section: "security", Fix: FixPreset, Preset: key, Paths: t.ProbePaths[key].top(5),
			Numbers: map[string]float64{"requests": float64(n)},
		}
		if !in.Shield.On {
			r.Numbers["shield_off"] = 1
		}
		if in.Shield.Custom[key] {
			r.Fix = ""
			r.Numbers["preset_custom"] = 1
		}
		add(r)
		break
	}
	if t.ImageBytes >= 100<<20 {
		add(SiteRecommendation{
			Key: KeyImages, Severity: "info", Paths: t.ImagePaths.top(5),
			Numbers: map[string]float64{"requests": float64(t.ImageCount), "bytes": float64(t.ImageBytes)},
		})
	}
	if t.Proxied >= MinRequests {
		if p95 := t.P95(); p95 >= 1000 {
			add(SiteRecommendation{
				Key: KeySlowUpstream, Severity: "warn", Section: "backend",
				Numbers: map[string]float64{"requests": float64(t.Proxied), "ms": p95},
			})
		}
	}
	return out
}

func sortedKeys(m map[string]int64) []string {
	c := counts(m)
	return c.top(len(c))
}

var termSeconds = map[byte]int64{'s': 1, 'm': 60, 'h': 3600, 'd': 86400, 'w': 7 * 86400, 'M': 30 * 86400, 'y': 365 * 86400}

func longTerm(v string) bool {
	if v == "max" {
		return true
	}
	if len(v) < 2 {
		return false
	}
	n, err := strconv.ParseInt(v[:len(v)-1], 10, 64)
	return err == nil && n*termSeconds[v[len(v)-1]] >= 7*86400
}

func pct(a, b int64) float64 {
	if b == 0 {
		return 0
	}
	return float64(a) * 100 / float64(b)
}

func readyCopies(site sites.Site, text counts) (int64, []string) {
	root, err := os.OpenRoot(site.Dir)
	if err != nil {
		return 0, nil
	}
	defer func() { _ = root.Close() }()
	public := filepath.Clean(cmp.Or(site.Spec.Root, "public"))
	var bytes int64
	var paths []string
	for _, p := range text.top(200) {
		if missingCopies(root, public, p) {
			bytes += text[p]
			if len(paths) < 5 {
				paths = append(paths, p)
			}
		}
	}
	return bytes, paths
}

func missingCopies(root *os.Root, public, uri string) bool {
	rel := strings.TrimPrefix(uri, "/")
	if rel == "" || strings.HasSuffix(rel, "/") {
		rel += "index.html"
	}
	rel = filepath.Clean(filepath.FromSlash(rel))
	if !filepath.IsLocal(rel) {
		return false
	}
	name := filepath.Join(public, rel)
	st, err := root.Stat(name)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	for _, ext := range []string{".br", ".gz", ".zst"} {
		if _, err := root.Stat(name + ext); err == nil {
			return false
		}
	}
	return true
}
