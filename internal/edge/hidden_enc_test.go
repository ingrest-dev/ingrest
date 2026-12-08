package edge

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

var hiddenSamples = []string{
	"/CLAUDE.md", "/docs/AGENTS.md", "/AGENTS.override.md", "/CRUSH.md", "/WARP.md", "/crush.json", "/memory-bank/activeContext.md",
	"/composer.json", "/a/composer.lock", "/artisan", "/storage/logs/laravel.log", "/storage/framework/sessions/x", "/storage/app/private/a.pdf",
	"/vendor/phpunit/phpunit/src/Util/PHP/eval-stdin.php", "/vendor/composer/installed.json", "/env.local", "/prod.env", "/dump.SQL",
	"/backup.zip", "/x/id_rsa.pub", "/README.md", "/a.js.map", "/private/x", "/a/private/x", "/tmp1/x", "/server-status",
	"/index.html", "/env.js", "/artisan/42", "/composer.json/x", "/vendor/jquery.js", "/storage/app/public/a.png", "/memory-bank",
	"/img/https:/example.com/a.png", "/100%",
}

var extraPool = []string{"/private/", "tmp*", "*.bak2", "secret.txt", "a/b/", "/server-status", "notes"}

func twoStage(t interface{ Fatalf(string, ...any) }, plain, enc []string) func(string) bool {
	p, e := compileAll(t, plain), compileAll(t, enc)
	return func(uri string) bool {
		if matchAny(p, uri) {
			return true
		}
		return strings.Contains(uri, "%") && matchAny(e, "0:"+uri)
	}
}

func stagedMatcher(t interface{ Fatalf(string, ...any) }, h EdgeHidden) func(string) bool {
	plain, enc := h.compiled()
	return twoStage(t, plain, enc)
}

func encodeAt(p string, i int, upper bool) string {
	hex := fmt.Sprintf("%%%02x", p[i])
	if upper {
		hex = strings.ToUpper(hex)
	}
	return p[:i] + hex + p[i+1:]
}

func TestHiddenEncodedSameAsPlain(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		h := EdgeHidden{Groups: map[string]bool{}}
		keys := make([]string, 0, len(HiddenGroups))
		for _, g := range HiddenGroups {
			keys = append(keys, g.Key)
		}
		for step := range rapid.IntRange(1, 6).Draw(t, "steps") {
			switch rapid.IntRange(0, 2).Draw(t, fmt.Sprintf("op%d", step)) {
			case 0:
				k := rapid.SampledFrom(keys).Draw(t, "group")
				h.Groups[k] = rapid.Bool().Draw(t, "on")
			case 1:
				h.Extra = rapid.SliceOfDistinct(rapid.SampledFrom(extraPool), func(s string) string { return s }).Draw(t, "extra")
			case 2:
				delete(h.Groups, rapid.SampledFrom(keys).Draw(t, "reset"))
			}
			match := stagedMatcher(t, h)
			for _, p := range hiddenSamples {
				plain := match(p)
				for i := 1; i < len(p); i++ {
					if p[i] == '%' {
						continue
					}
					for _, upper := range []bool{false, true} {
						if v := encodeAt(p, i, upper); plain && !match(v) {
							t.Fatalf("%+v: %s is hidden, %s is served", h, p, v)
						}
					}
				}
				if !plain {
					continue
				}
				variants := []string{p + ";x", p + "%3bx", "/%2F" + p[1:], "/x\n/%2e%2e" + encodeAt(p, 1, false), "/" + strings.ReplaceAll(p[1:], "/", "%2f%2F/")}
				if strings.Contains(path.Base(p), ".") {
					variants = append(variants, p+"/", p+"%2f", p+"/;x", p+"%2f%2f", p+"/%2e", p+"%2f%2e%2f")
				}
				for _, v := range variants {
					if !match(v) {
						t.Fatalf("%+v: %s is hidden, %s is served", h, p, v)
					}
				}
			}
		}
	})
}

func TestHiddenDoubleEncodedRequests(t *testing.T) {
	match := stagedMatcher(t, EdgeHidden{})
	for _, u := range []string{
		"/%43LAUDE.md", "/CLAUDE%2emd", "/claude%2EMD", "/storage%2flogs/laravel.log", "/docs%2fAGENTS.md", "/composer.json%2f", "/CRUSH.md/", "/%2Fbackup.zip", "/%2fserver-status",
		"/x\n/CLAUDE%2emd", "/x/%2e%2e/backup.zip", "/htpasswd/", "/a/kubeconfig%2f%2f", "/composer.json%2f%2f", "/storage%2f%2fframework/sessions/abc", "/CLAUDE.md/%2e",
	} {
		if !match(u) {
			t.Errorf("%s is served", u)
		}
	}
	for _, u := range []string{
		"/img/https%3A%2F%2Fexample.com%2Fa.png", "/100%25", "/search/a%2Fb", "/artisan/42", "/composer.json/x", "/vendor/jquery.js",
		"/artisan/", "/Makefile/", "/htpasswd/new", "/kubeconfig/x", "/site.old/x.html", "/CLAUDE.md.", "/v1.2/",
	} {
		if match(u) {
			t.Errorf("%s is hidden", u)
		}
	}
	if !slices.Contains(HiddenGroups[2].Patterns, "AGENTS.override.md") {
		t.Error("agents group lost AGENTS.override.md")
	}
}

func compileAll(t interface{ Fatalf(string, ...any) }, list []string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(list))
	for _, re := range list {
		if re == dotsRule || re == dotsEnc {
			continue
		}
		rx, err := regexp.Compile(re)
		if err != nil {
			t.Fatalf("%v", err)
		}
		out = append(out, rx)
	}
	return out
}

func matchAny(list []*regexp.Regexp, uri string) bool {
	return slices.ContainsFunc(list, func(rx *regexp.Regexp) bool { return rx.MatchString(uri) })
}

func TestHiddenChunksFitNginxAndMatchTheSame(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		word := rapid.StringMatching(`[a-z0-9][a-z0-9._-]{0,126}`)
		pattern := rapid.Custom(func(t *rapid.T) string {
			w := word.Draw(t, "word")
			switch rapid.IntRange(0, 4).Draw(t, "shape") {
			case 1:
				return w + "*"
			case 2:
				return "*" + w
			case 3:
				return "/" + w
			case 4:
				return w + "/"
			}
			return w
		})
		var extra []string
		for _, p := range rapid.SliceOfN(pattern, 0, maxHiddenExtra).Draw(t, "extra") {
			if ParseHidden(p) == nil {
				extra = append(extra, p)
			}
		}
		h := EdgeHidden{Extra: extra}
		set := newHiddenSet(h.dots(), h.patterns())
		whole := func(enc bool) []string {
			anywhere, root := set.bodies(enc, 1<<30)
			head := map[bool]string{false: "(?i)", true: "(?is)^0:.*?"}[enc]
			rootHead := map[bool]string{false: "(?i)^", true: "(?is)^0:.*?"}[enc]
			var out []string
			for _, re := range anywhere {
				out = append(out, head+re)
			}
			for _, re := range root {
				out = append(out, rootHead+re)
			}
			return out
		}
		allow := newHiddenSet(false, extra).allowRegexes("1:" + strings.Repeat("s", 63) + ":")
		m := EdgeHidden{Extra: extra}.Map([]HiddenSite{{Name: strings.Repeat("s", 63), Allow: extra[:min(len(extra), MaxHiddenAllow)]}})
		for line := range strings.SplitSeq(m, "\n") {
			if len(strings.TrimSpace(line)) > 4096 {
				t.Fatalf("map line of %d bytes", len(line))
			}
		}
		for _, re := range slices.Concat(set.regexes(), set.encodedRegexes(), allow) {
			if len(re) > maxRegex {
				t.Fatalf("regex of %d bytes", len(re))
			}
		}
		a := twoStage(t, set.regexes(), set.encodedRegexes())
		b := twoStage(t, whole(false), whole(true))
		samples := slices.Clone(hiddenSamples)
		for _, p := range extra {
			name := strings.Trim(strings.ReplaceAll(p, "*", "x"), "/")
			samples = append(samples, "/"+name, "/a/"+name+"/b", "/"+encodeAt(name, 0, true), "/a/%2f"+name)
		}
		for _, u := range samples {
			if a(u) != b(u) {
				t.Fatalf("%s: chunked %v, whole %v", u, a(u), b(u))
			}
		}
	})
}

type mapBlock struct {
	key, target, def string
	rules            []*regexp.Regexp
	values           []string
}

func parseMaps(t interface{ Helper() }, conf string) []mapBlock {
	t.Helper()
	var out []mapBlock
	for _, block := range strings.Split(conf, "\n}\n") {
		lines := strings.Split(strings.TrimSpace(block), "\n")
		head, ok := strings.CutPrefix(lines[0], "map ")
		if !ok {
			continue
		}
		f := strings.Fields(strings.TrimSuffix(head, " {"))
		b := mapBlock{key: strings.Trim(f[0], `"`), target: f[1]}
		for _, l := range lines[1:] {
			l = strings.TrimSuffix(strings.TrimSpace(l), ";")
			if v, ok := strings.CutPrefix(l, "default "); ok {
				b.def = v
				continue
			}
			body, ok := strings.CutPrefix(l, `"~`)
			if !ok {
				continue
			}
			re, value, _ := strings.Cut(body, `" `)
			if re == dotsRule || re == dotsEnc {
				continue
			}
			b.rules = append(b.rules, regexp.MustCompile(re))
			b.values = append(b.values, value)
		}
		out = append(out, b)
	}
	return out
}

func runMaps(blocks []mapBlock, uri, site string) string {
	vars := map[string]string{"$uri": uri, "$ingrest_site": site}
	var last string
	for _, b := range blocks {
		key := b.key
		for _, name := range []string{"$ingrest_hidden_plain", "$ingrest_deny", "$ingrest_site", "$uri"} {
			key = strings.ReplaceAll(key, name, vars[name])
		}
		val := b.def
		for i, re := range b.rules {
			if re.MatchString(key) {
				val = b.values[i]
				break
			}
		}
		if v, ok := vars[val]; ok {
			val = v
		}
		vars[b.target] = val
		last = val
	}
	return last
}

func TestHiddenMapStagesAsNginx(t *testing.T) {
	sites := []HiddenSite{{Name: "shop", Allow: []string{"env.local"}}, {Name: "blog", Off: true}}
	blocks := parseMaps(t, EdgeHidden{}.Map(sites))
	for _, c := range []struct {
		uri, site, want string
	}{
		{"/CLAUDE.md", "app", "1"},
		{"/%43LAUDE.md", "app", "1"},
		{"/CLAUDE.md/", "app", "1"},
		{"/index.html", "app", "0"},
		{"/img/https%3A%2F%2Fx.com%2Fa.png", "app", "0"},
		{"/100%", "app", "0"},
		{"/.well-known/acme-challenge/tok", "app", "0"},
		{"/env.local", "shop", "0"},
		{"/env.local", "app", "1"},
		{"/env%2elocal", "app", "1"},
		{"/CLAUDE.md", "blog", "0"},
	} {
		if got := runMaps(blocks, c.uri, c.site); got != c.want {
			t.Errorf("%s on %s: %s, want %s", c.uri, c.site, got, c.want)
		}
	}
}

func TestHiddenAllowKeepsEncodedTraversalHidden(t *testing.T) {
	h := EdgeHidden{Extra: []string{"secret.txt"}}
	blocks := parseMaps(t, h.Map([]HiddenSite{{Name: "shop", Allow: []string{"docs/", "env.local"}}, {Name: "blog", Off: true}}))
	for _, c := range []struct {
		uri, site, want string
	}{
		{"/docs/CLAUDE.md", "shop", "0"},
		{"/docs/secret.txt", "shop", "0"},
		{"/env.local", "shop", "0"},
		{"/docs/%2e%2e/CLAUDE.md", "shop", "1"},
		{"/docs/%2E%2E/secret.txt", "shop", "1"},
		{"/docs%2f..%2fCLAUDE.md", "shop", "1"},
		{"/docs/a%2fb/CLAUDE.md", "shop", "1"},
		{"/docs/100%25/CLAUDE.md", "shop", "0"},
		{"/x\n/docs/%2e%2e/CLAUDE.md", "shop", "1"},
		{"/x\n/docs/CLAUDE.md", "shop", "0"},
		{"/docs/%2e%2e/CLAUDE.md", "blog", "0"},
		{"/docs/%2e%2e/index.html", "shop", "0"},
	} {
		if got := runMaps(blocks, c.uri, c.site); got != c.want {
			t.Errorf("%s on %s: %s, want %s", c.uri, c.site, got, c.want)
		}
	}
}

func TestHiddenAllowRandomEdits(t *testing.T) {
	allowPool := []string{"docs/", "env.local", "*.bak2", "/private/", "CLAUDE.md", "a/b/", "notes"}
	segPool := []string{"docs", "private", "a", "b", "CLAUDE.md", "env.local", "x.bak2", "notes", "index.html", "%2e%2e", "%2E", "a%2fb", "%2F", "100%25", "..", "x\n", "\n"}
	rapid.Check(t, func(t *rapid.T) {
		h := EdgeHidden{Extra: rapid.SliceOfDistinct(rapid.SampledFrom(extraPool), rapid.ID).Draw(t, "extra")}
		var allow []string
		for step := range rapid.IntRange(1, 6).Draw(t, "steps") {
			if rapid.Bool().Draw(t, fmt.Sprint("add", step)) || len(allow) == 0 {
				allow = append(allow, rapid.SampledFrom(allowPool).Draw(t, fmt.Sprint("allow", step)))
			} else {
				allow = slices.Delete(allow, 0, 1)
			}
			allow = slices.Compact(slices.Sorted(slices.Values(allow)))
			with := parseMaps(t, h.Map([]HiddenSite{{Name: "shop", Allow: allow}}))
			without := parseMaps(t, h.Map(nil))
			segs := rapid.SliceOfN(rapid.SampledFrom(segPool), 1, 5).Draw(t, fmt.Sprint("uri", step))
			uri := "/" + strings.Join(segs, "/")
			got, base := runMaps(with, uri, "shop"), runMaps(without, uri, "shop")
			if strings.Contains(strings.ToLower(uri), "%2e") || strings.Contains(strings.ToLower(uri), "%2f") {
				if got != base {
					t.Fatalf("allow %v: %s gives %s, without exceptions %s", allow, uri, got, base)
				}
			}
			if base == "0" && got != "0" {
				t.Fatalf("allow %v hid %s", allow, uri)
			}
		}
	})
}
