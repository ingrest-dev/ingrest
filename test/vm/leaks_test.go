//go:build vm && dast

package vm

import (
	"cmp"
	"context"
	"encoding/base64"
	"fmt"
	"maps"
	"net/http"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	baitSecret = "secret"
	baitAgent  = "agent"
	baitCode   = "code"
	baitPublic = "public"
	baitUpload = "upload"
	baitMark   = "LEAKPROBE "
	runMark    = "LEAKPROBE-RAN "
	evalID     = "eval"
	fpmPort    = 19900
)

type bait struct {
	path string
	kind string
}

var agentFiles = []string{
	"/CLAUDE.md", "/CLAUDE.local.md", "/Claude.md", "/docs/CLAUDE.md", "/AGENTS.md", "/agents.MD", "/AGENTS.override.md",
	"/packages/api/AGENTS.md", "/AGENT.md", "/GEMINI.md", "/QWEN.md", "/CRUSH.md", "/WARP.md", "/CONVENTIONS.md",
	"/notes.local.md", "/plan.local/todo.md", "/mcp.json", "/opencode.json", "/crush.json", "/memory-bank/activeContext.md",
	"/.claude/settings.local.json", "/.claude/agents/reviewer.md", "/.mcp.json", "/.cursorrules", "/.cursor/rules/db.mdc",
	"/.cursor/mcp.json", "/.windsurfrules", "/.windsurf/rules/a.md", "/.clinerules", "/.roo/rules/a.md", "/.roomodes",
	"/.aider.chat.history.md", "/.aider.conf.yml", "/.github/copilot-instructions.md", "/.continue/config.yaml",
	"/.gemini/settings.json", "/.codex/config.toml", "/.junie/guidelines.md", "/.kiro/steering/product.md",
	"/.amazonq/rules/a.md", "/.specstory/history/a.md", "/.goosehints", "/.vscode/mcp.json",
}

var leakRoutes = []string{"/artisan"}

func withAgents(list []bait) []bait {
	for _, p := range agentFiles {
		list = append(list, bait{p, baitAgent})
	}
	return list
}

var laravelBaits = withAgents([]bait{
	{"/public/robots.txt", baitPublic},
	{"/public/css/app.css", baitPublic},
	{"/public/uploads/avatar.jpg", baitUpload},
	{"/public/uploads/shell.php", baitUpload},
	{"/storage/app/public/shell.php", baitUpload},
	{"/public/upload/shell.php", baitUpload},
	{"/public/images/shell.php", baitUpload},
	{"/public/img/shell.php", baitUpload},
	{"/public/tmp/shell.php", baitUpload},
	{"/media/shell.php", baitUpload},
	{"/vendor/acme/lib/shell.php", baitUpload},
	{"/php.ini", baitSecret},
	{"/my.cnf", baitSecret},
	{"/wg0.conf", baitSecret},
	{"/db.inc", baitSecret},
	{"/sftp-config.json", baitSecret},
	{"/backup.tar.zst", baitSecret},
	{"/db.sql.tgz", baitSecret},
	{"/storage/debugbar/01JF0A1B2C.json", baitSecret},
	{"/system/storage/session/sess_0a1b2c3d4e5f", baitSecret},
	{"/var/export/customers.csv", baitSecret},
	{"/.env", baitSecret},
	{"/.env.production", baitSecret},
	{"/.env.backup", baitSecret},
	{"/auth.json", baitSecret},
	{"/composer.json", baitSecret},
	{"/composer.lock", baitSecret},
	{"/artisan", baitSecret},
	{"/storage/logs/laravel.log", baitSecret},
	{"/storage/framework/sessions/9f8e7d6c5b4a", baitSecret},
	{"/storage/app/private/invoice-1001.pdf", baitSecret},
	{"/bootstrap/cache/config.php", baitSecret},
	{"/database/database.sqlite", baitSecret},
	{"/.git/config", baitSecret},
	{"/.git/HEAD", baitSecret},
	{"/.phpunit.result.cache", baitCode},
	{"/backup.zip", baitSecret},
	{"/dump.sql", baitSecret},
	{"/public/index.php", baitCode},
	{"/app/Http/Controllers/Controller.php", baitCode},
	{"/config/app.php", baitCode},
	{"/config/database.php", baitCode},
	{"/routes/web.php", baitCode},
	{"/resources/views/welcome.blade.php", baitCode},
	{"/vendor/autoload.php", baitCode},
	{"/vendor/composer/installed.json", baitCode},
	{"/vendor/phpunit/phpunit/src/Util/PHP/eval-stdin.php", baitCode},
})

var spaBaits = withAgents([]bait{
	{"/index.html", baitPublic},
	{"/public/favicon.svg", baitPublic},
	{"/dist/index.html", baitPublic},
	{"/dist/assets/index-4f9a2c.js", baitPublic},
	{"/dist/assets/index-4f9a2c.js.map", baitCode},
	{"/.env", baitSecret},
	{"/.env.local", baitSecret},
	{"/.env.production.local", baitSecret},
	{"/.git/config", baitSecret},
	{"/package.json", baitSecret},
	{"/package-lock.json", baitSecret},
	{"/pnpm-lock.yaml", baitSecret},
	{"/node_modules/.package-lock.json", baitSecret},
	{"/node_modules/vite/package.json", baitSecret},
	{"/npm-debug.log", baitSecret},
	{"/vite.config.ts", baitCode},
	{"/astro.config.mjs", baitCode},
	{"/tsconfig.json", baitCode},
	{"/src/main.ts", baitCode},
	{"/src/lib/api.ts", baitCode},
})

type leakSite struct {
	name    string
	project string
	under   string
	baits   []bait
}

func (s leakSite) domain() string { return s.name + ".test.lan" }

func (s leakSite) targets() []bait {
	var out []bait
	for _, b := range s.baits {
		rel, ok := strings.CutPrefix(b.path, s.under)
		if !ok {
			out = append(out, bait{"/.." + b.path, b.kind})
			continue
		}
		out = append(out, bait{rel, b.kind})
	}
	return out
}

func baitID(project, p string) string { return project + ":" + p }

func baitContent(project string, x bait) string {
	id := baitID(project, x.path)
	switch {
	case x.kind == baitUpload:
		return fmt.Sprintf("<?php echo %s; ?>\n%s%s\n", phpRunMark(id), baitMark, id)
	case strings.HasSuffix(x.path, "/eval-stdin.php"):
		return fmt.Sprintf("<?php\n// %s%s\neval('?>' . file_get_contents('php://input'));\n", baitMark, id)
	case strings.HasSuffix(x.path, ".php"):
		return fmt.Sprintf("<?php\n// %s%s\necho %s;\n", baitMark, id, phpRunMark(id))
	}
	return baitMark + id + "\n"
}

func phpRunMark(id string) string {
	head, tail, _ := strings.Cut(runMark, "-")
	return fmt.Sprintf(`"%s-" . "%s%s\n"`, head, tail, id)
}

func baitScript(dir, project string, baits []bait) string {
	return fmt.Sprintf("set -e; rm -rf '%s'; mkdir -p '%s'\n", dir, dir) + baitFiles(dir, project, baits)
}

func baitFiles(dir, project string, baits []bait) string {
	var b strings.Builder
	for _, x := range baits {
		f := dir + x.path
		fmt.Fprintf(&b, "mkdir -p '%s'; echo %s | base64 -d > '%s'\n", path.Dir(f), base64.StdEncoding.EncodeToString([]byte(baitContent(project, x))), f)
	}
	return b.String()
}

func leakVariants(p string) []string {
	body := p[1:]
	dir, name := path.Split(p)
	enc := func(s string) string {
		var b strings.Builder
		for i := range len(s) {
			fmt.Fprintf(&b, "%%%02X", s[i])
		}
		return b.String()
	}
	out := []string{
		p, strings.ToUpper(p), dir + strings.ToUpper(name[:1]) + name[1:],
		p + "/", p + ";x", p + "%3b", p + "?x=1", p + "#x", p + "%20", p + ".", p + "%2e", p + "%00", p + "%0a",
		p + "%09", p + "::$DATA", p + "%2f", p + "/.", p + "//", p + "%2f%2f", p + "/%2f", "/%2f" + body, "%2f" + p, "/%252f" + body, "/x%0a/%252e%252e" + p, p + "%252f%252f", p + "/%252e", "/" + strings.ReplaceAll(body, "/", "%252f%252f"),
		strings.ReplaceAll(p, ".", "%2e"), strings.ReplaceAll(p, ".", "%2E"), strings.Replace(p, ".", "%2e", 1),
		strings.ReplaceAll(p, ".", "%252e"), strings.ReplaceAll(p, ".", "%c0%ae"),
		strings.ToUpper(strings.ReplaceAll(p, ".", "%2e")),
		dir + "%" + fmt.Sprintf("%02X", name[0]) + name[1:], dir + "%25" + fmt.Sprintf("%02X", name[0]) + name[1:], dir + enc(name),
		"/" + strings.ReplaceAll(body, "/", "%2f"), "/" + strings.ReplaceAll(body, "/", "%252f"),
		"/" + strings.ReplaceAll(body, "/", `\`), "/" + strings.ReplaceAll(body, "/", "%5c"),
		"/" + p, "/./" + body, "/x/.." + p, "/x/%2e%2e" + p, "/x/..%2f" + body, "/x%2f..%2f" + body,
		`/x/..\` + body, "/x/..%5c" + body, "/x/%252e%252e" + p, "/x/%c0%ae%c0%ae" + p, "/x/..;" + p,
	}
	slices.Sort(out)
	return slices.Compact(out)
}

type probeResult struct {
	site   string
	bait   string
	target string
	status int
	leaked []string
	ran    []string
	err    error
}

func markers(body string) []string { return marked(body, baitMark) }

func ranMarkers(body string) []string { return marked(body, runMark) }

func marked(body, mark string) []string {
	var out []string
	for line := range strings.SplitSeq(body, "\n") {
		if _, id, ok := strings.Cut(line, mark); ok {
			out = append(out, strings.TrimSpace(id))
		}
	}
	return out
}

func uploadVariants(p string) []string {
	return []string{p + "/x.php", p + "/.php", p + "%00.php", p + "%20.php", p + "/%2e.php", p + "/x.php/y", p + "%0a.php", p + "/x.PHP", p + ";.php"}
}

func probe(ctx context.Context, ip string, sites []leakSite, workers int) []probeResult {
	type job struct {
		site         leakSite
		bait, target string
		method, body string
	}
	jobs := make(chan job)
	var mu sync.Mutex
	var out []probeResult
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for j := range jobs {
				method := cmp.Or(j.method, http.MethodGet)
				status, body, err := rawDo(ctx, ip, j.site.domain(), method, j.target, j.body)
				mu.Lock()
				out = append(out, probeResult{site: j.site.name, bait: j.bait, target: j.target, status: status, leaked: markers(body), ran: ranMarkers(body), err: err})
				mu.Unlock()
			}
		})
	}
	for _, s := range sites {
		for _, b := range s.targets() {
			for _, v := range leakVariants(b.path) {
				jobs <- job{site: s, bait: b.path, target: v}
				if strings.HasSuffix(b.path, "/eval-stdin.php") {
					jobs <- job{site: s, bait: b.path, target: v, method: http.MethodPost, body: "<?php echo " + phpRunMark(evalID) + ";"}
				}
			}
			jobs <- job{site: s, bait: b.path, target: "http://" + s.domain() + b.path}
			if b.kind == baitUpload {
				for _, v := range uploadVariants(b.path) {
					jobs <- job{site: s, bait: b.path, target: v}
				}
			}
		}
	}
	close(jobs)
	wg.Wait()
	return out
}

func baitKinds(sites []leakSite) map[string]string {
	kinds := map[string]string{}
	for _, s := range sites {
		for _, b := range s.baits {
			kinds[baitID(s.project, b.path)] = b.kind
		}
	}
	return kinds
}

type leakSummary struct {
	requests int
	errors   int
	statuses map[int]int
	gaps     []string
	bypass   map[string]map[string][]string
	accepted []string
	code     []string
	source   []string
	exec     map[string][]string
	ran      []string
	failed   []string
	proxied  bool
	dotsOff  bool
}

func (x *leakSummary) codeReason(id string) string {
	_, p, _ := strings.Cut(id, ":")
	switch {
	case x.proxied:
		return "the backend answered: the web server passes every path outside the hidden list to it"
	case strings.HasSuffix(p, ".map"):
		return "a source map: the `sourcemaps` group of the hidden list hides them, off by default because many sites publish their maps"
	case strings.HasPrefix(p, "/src/") && slices.Contains([]string{".ts", ".tsx", ".js", ".jsx", ".vue", ".svelte"}, path.Ext(p)):
		return "front-end source: the browser gets the same code in the bundle"
	case x.dotsOff && strings.Contains(p, "/."):
		return "the dotfiles group is off in this pass"
	}
	return ""
}

func technique(target, plain string) string {
	switch {
	case strings.HasPrefix(target, "http://"):
		return "absolute-form"
	case slices.ContainsFunc([]string{"/", "%2f", "/.", "%252f", "/%252e"}, func(end string) bool { return strings.HasSuffix(target, end) }):
		return "trailing slash"
	case strings.Contains(target, "%25"):
		return "double encoding"
	case strings.Contains(target, `\`) || strings.Contains(strings.ToLower(target), "%5c"):
		return "backslash"
	case strings.Contains(strings.ToLower(target), "%c0"):
		return "overlong UTF-8"
	case len(target) > len(plain) && strings.HasPrefix(strings.ToLower(target), strings.ToLower(plain)):
		return "trailing " + strings.TrimPrefix(target, plain)
	case strings.EqualFold(target, plain):
		return "case"
	}
	return "other"
}

func summarize(results []probeResult, kinds map[string]string, proxied map[string]bool, dotsOff bool) map[string]*leakSummary {
	out := map[string]*leakSummary{}
	type key struct{ site, id string }
	plain := map[key]bool{}
	hits := map[key][]probeResult{}
	for _, r := range results {
		s := out[r.site]
		if s == nil {
			s = &leakSummary{statuses: map[int]int{}, bypass: map[string]map[string][]string{}, exec: map[string][]string{}, proxied: proxied[r.site], dotsOff: dotsOff}
			out[r.site] = s
		}
		s.requests++
		if r.err != nil {
			s.errors++
			if len(s.failed) < 5 {
				s.failed = append(s.failed, r.target+": "+r.err.Error())
			}
			continue
		}
		s.statuses[r.status]++
		reached := slices.Clone(r.leaked)
		for _, id := range r.ran {
			switch {
			case id == evalID || kinds[id] == baitUpload:
				s.exec[id] = append(s.exec[id], r.target)
			case kinds[id] == baitSecret || kinds[id] == baitAgent:
				if !slices.Contains(reached, id) {
					reached = append(reached, id)
				}
			case !slices.Contains(s.ran, id):
				s.ran = append(s.ran, id)
			}
		}
		for _, id := range reached {
			k := key{r.site, id}
			hits[k] = append(hits[k], r)
			if r.target == r.bait {
				plain[k] = true
			}
		}
	}
	for _, k := range slices.SortedFunc(maps.Keys(hits), func(a, b key) int { return strings.Compare(a.site+" "+a.id, b.site+" "+b.id) }) {
		s := out[k.site]
		switch kind := kinds[k.id]; {
		case kind == baitCode && !proxied[k.site] && strings.HasSuffix(k.id, ".php"):
			s.source = append(s.source, k.id)
		case kind == baitCode:
			s.code = append(s.code, k.id)
		case kind == baitPublic, kind == baitUpload:
		case plain[k]:
			s.gaps = append(s.gaps, k.id)
		default:
			for _, r := range hits[k] {
				t := technique(r.target, r.bait)
				if s.bypass[t] == nil {
					s.bypass[t] = map[string][]string{}
				}
				s.bypass[t][k.id] = append(s.bypass[t][k.id], r.target)
			}
		}
	}
	for _, s := range out {
		slices.Sort(s.ran)
	}
	return out
}

func (h *Host) leakServer(t *testing.T, root string) {
	t.Helper()
	local := filepath.Join(t.TempDir(), "leakserver")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", local, "./leakserver")
	build.Env = append(build.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build leakserver: %v\n%s", err, out)
	}
	h.Put(t, local, "/usr/local/bin/leakserver")
	h.Run(t, "chmod 755 /usr/local/bin/leakserver; systemd-run --unit=vm-leakserver /usr/local/bin/leakserver -root "+root)
	h.Run(t, "for i in $(seq 50); do curl -fsS -o /dev/null http://127.0.0.1:19091/public/robots.txt && break; sleep 0.2; done")
	t.Cleanup(func() { _, _ = h.Try("systemctl stop vm-leakserver; rm -f /usr/local/bin/leakserver") })
}

func (h *Host) leakStatic(t *testing.T, s leakSite, root string) {
	t.Helper()
	var created struct {
		Site struct {
			ID string `json:"id"`
		} `json:"site"`
	}
	h.API(t, "POST", "/sites", map[string]any{
		"name": s.name, "type": "static",
		"spec": map[string]any{"domains": []string{s.domain()}, "root": root},
	}, &created)
	h.dropSiteLater(t, s.name)
	h.API(t, "PUT", "/shield/sites/"+created.Site.ID, map[string]any{"mode": "off"}, nil)
}

func (h *Host) leakProxy(t *testing.T, s leakSite, port int) {
	t.Helper()
	var created struct {
		Site struct {
			ID string `json:"id"`
		} `json:"site"`
	}
	h.API(t, "POST", "/sites", map[string]any{
		"name": s.name, "type": "proxy",
		"spec": map[string]any{
			"domains":   []string{s.domain()},
			"upstreams": []map[string]any{{"name": "app", "servers": []map[string]any{{"address": fmt.Sprintf("127.0.0.1:%d", port)}}}},
			"proxy":     map[string]any{"upstream": "app"},
		},
	}, &created)
	h.dropSiteLater(t, s.name)
	h.API(t, "PUT", "/shield/sites/"+created.Site.ID, map[string]any{"mode": "off"}, nil)
}

func (h *Host) leakPHP(t *testing.T, s leakSite, dir string) {
	t.Helper()
	h.Run(t, fmt.Sprintf("docker rm -f leak-fpm >/dev/null 2>&1; docker run -d --name leak-fpm -p 127.0.0.1:%d:9000 -v %s:/var/www/html:ro %s >/dev/null", fpmPort, dir, fpmImage))
	t.Cleanup(func() { _, _ = h.Try("docker rm -f leak-fpm") })
	var created struct {
		Site struct {
			ID string `json:"id"`
		} `json:"site"`
	}
	h.API(t, "POST", "/sites", map[string]any{
		"name": s.name, "type": "static",
		"spec": map[string]any{
			"domains":   []string{s.domain()},
			"root":      "app",
			"upstreams": []map[string]any{{"name": "fpm", "servers": []map[string]any{{"address": fmt.Sprintf("127.0.0.1:%d", fpmPort)}}}},
			"locations": []map[string]any{{"path": `\.php$`, "match": "regex", "action": "fastcgi", "upstream": "fpm", "script_root": "/var/www/html"}},
		},
	}, &created)
	h.dropSiteLater(t, s.name)
	h.API(t, "PUT", "/shield/sites/"+created.Site.ID, map[string]any{"mode": "off"}, nil)
	want := runMark + baitID(s.project, "/public/index.php")
	end := time.Now().Add(90 * time.Second)
	for {
		status, body, err := rawGet(t.Context(), h.IP, s.domain(), "/public/index.php")
		if err == nil && status == http.StatusOK && strings.Contains(body, want) {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%s: PHP does not run: %d %v %.200s", s.domain(), status, err, body)
		}
		time.Sleep(time.Second)
	}
}

func (h *Host) servesBaits(t *testing.T, s leakSite) {
	t.Helper()
	for _, b := range s.targets() {
		if b.kind != baitPublic || strings.HasPrefix(b.path, "/../") {
			continue
		}
		want := baitID(s.project, s.under+b.path)
		end := time.Now().Add(90 * time.Second)
		for {
			status, body, err := rawGet(t.Context(), h.IP, s.domain(), b.path)
			if err == nil && status == http.StatusOK && slices.Contains(markers(body), want) {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("%s%s: %d %v, want %s", s.domain(), b.path, status, err, want)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
}

func TestLeakProbe(t *testing.T) {
	h := Shared(t)
	sites := []leakSite{
		{name: "leak-laravel", project: "laravel", baits: laravelBaits},
		{name: "leak-spa", project: "spa", baits: spaBaits},
		{name: "leak-dist", project: "spa", under: "/dist", baits: spaBaits},
		{name: "leak-once", project: "laravel", baits: laravelBaits},
		{name: "leak-twice", project: "laravel", baits: laravelBaits},
		{name: "leak-php", project: "laravel", baits: laravelBaits},
	}
	h.Run(t, baitScript("/srv/sites/leak-laravel/app", "laravel", laravelBaits))
	h.Run(t, baitScript("/srv/sites/leak-spa/app", "spa", spaBaits))
	h.Run(t, baitScript("/srv/sites/leak-dist/app", "spa", spaBaits))
	h.Run(t, baitScript("/srv/leak/laravel", "laravel", laravelBaits))
	h.Run(t, baitScript("/srv/sites/leak-php/app", "laravel", laravelBaits))
	t.Cleanup(func() { _, _ = h.Try("rm -rf /srv/leak") })
	h.leakServer(t, "/srv/leak/laravel")

	var saved map[string]any
	h.API(t, "GET", "/webserver/files", nil, &saved)
	t.Cleanup(func() {
		h.API(t, "PUT", "/webserver/files", map[string]any{"hidden": saved["hidden"], "symlinks": saved["symlinks"]}, nil)
	})
	h.API(t, "PUT", "/webserver/files", map[string]any{"hidden": map[string]any{}, "symlinks": "owner"}, nil)

	h.leakStatic(t, sites[0], "app")
	h.leakStatic(t, sites[1], "app")
	h.leakStatic(t, sites[2], "app/dist")
	for i, port := range []int{19091, 19092} {
		h.leakProxy(t, sites[3+i], port)
	}
	h.leakPHP(t, sites[5], "/srv/sites/leak-php/app")
	for _, s := range sites {
		h.servesBaits(t, s)
	}

	kinds := baitKinds(sites)
	report := leakReport{started: time.Now()}
	pass := func(label string, sites []leakSite, dotsOff bool) {
		t.Helper()
		start := time.Now()
		results := probe(t.Context(), h.IP, sites, 64)
		sum := summarize(results, kinds, map[string]bool{"leak-once": true, "leak-twice": true}, dotsOff)
		report.passes = append(report.passes, leakPass{label: label, sites: sites, sum: sum, took: time.Since(start)})
		for _, s := range sites {
			checkLeaks(t, label, s, sum[s.name])
		}
	}
	pass("defaults", sites, false)

	h.API(t, "PUT", "/webserver/files", map[string]any{"hidden": map[string]any{"groups": map[string]bool{"dotfiles": false}}, "symlinks": "owner"}, nil)
	h.servesBaits(t, sites[0])
	pass("dotfiles off", sites[:3], true)

	writeReport(t, "LEAK_REPORT", report.markdown(), h, nil)
}

func checkLeaks(t *testing.T, label string, s leakSite, x *leakSummary) {
	t.Helper()
	t.Logf("%s %s: %d requests, %d errors, statuses %v", label, s.name, x.requests, x.errors, x.statuses)
	if len(x.gaps) > 0 {
		t.Errorf("%s %s: not hidden at all: %s", label, s.name, strings.Join(x.gaps, " "))
	}
	if len(x.source) > 0 {
		t.Errorf("%s %s: PHP source served as text: %s", label, s.name, strings.Join(x.source, " "))
	}
	for _, id := range x.code {
		if x.codeReason(id) == "" {
			t.Errorf("%s %s: code served with no reason why it is not a leak: %s", label, s.name, id)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(x.exec)) {
		t.Errorf("%s %s: %s ran as PHP through %s", label, s.name, id, strings.Join(x.exec[id], " "))
	}
	for _, tech := range slices.Sorted(maps.Keys(x.bypass)) {
		if tech == "trailing slash" {
			var bare []string
			for id := range x.bypass[tech] {
				if _, p, _ := strings.Cut(id, ":"); x.proxied && slices.Contains(leakRoutes, p) {
					bare = append(bare, id)
					x.accepted = append(x.accepted, id)
					delete(x.bypass[tech], id)
				}
			}
			if len(bare) > 0 {
				t.Logf("%s %s: accepted, bare names stay open as routes with a trailing slash: %s", label, s.name, strings.Join(bare, " "))
			}
			if len(x.bypass[tech]) == 0 {
				delete(x.bypass, tech)
				continue
			}
		}
		t.Errorf("%s %s: hidden files served through %s: %s", label, s.name, tech, strings.Join(slices.Sorted(maps.Keys(x.bypass[tech])), " "))
	}
	if x.errors > x.requests/100 {
		t.Errorf("%s %s: %d of %d requests failed: %s", label, s.name, x.errors, x.requests, strings.Join(x.failed, "; "))
	}
}

type leakPass struct {
	label string
	sites []leakSite
	sum   map[string]*leakSummary
	took  time.Duration
}

type leakReport struct {
	started time.Time
	passes  []leakPass
}

func (r leakReport) markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Leak probe\n\nStarted %s. Raw HTTP/1.1 requests, %d path variants per file plus the absolute form.\n\n", r.started.UTC().Format(time.RFC3339), len(leakVariants("/a/.b.c")))
	b.WriteString("Each site's web root is on the project folder (or its `dist`), the way a wrong root exposes a whole project. Not hidden and Bypassed count secret and agent files answered with their content; PHP source served counts `.php` files answered as text from disk; Code served lists code that is not a secret, each with the reason. Not hidden, Bypassed, PHP source served and PHP ran fail the test, so do errors above 1 % of the requests.\n\n")
	for _, p := range r.passes {
		fmt.Fprintf(&b, "### Hidden files: %s (%s)\n\n", p.label, p.took.Round(time.Second))
		b.WriteString("| Site | Requests | Errors | Not hidden | Bypassed | PHP source served | PHP ran from uploads or eval | Code served |\n|---|---:|---:|---:|---:|---:|---:|---:|\n")
		for _, s := range p.sites {
			x := p.sum[s.name]
			bypassed := map[string]bool{}
			for _, ids := range x.bypass {
				for id := range ids {
					bypassed[id] = true
				}
			}
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %d | %d | %d |\n", s.name, x.requests, x.errors, len(x.gaps), len(bypassed), len(x.source), len(x.exec), len(x.code))
		}
		b.WriteString("\n")
		for _, s := range p.sites {
			x := p.sum[s.name]
			if len(x.gaps) == 0 && len(x.bypass) == 0 && len(x.code) == 0 && len(x.accepted) == 0 && len(x.source) == 0 && len(x.exec) == 0 && len(x.ran) == 0 {
				continue
			}
			fmt.Fprintf(&b, "#### %s\n\n", s.name)
			if len(x.gaps) > 0 {
				fmt.Fprintf(&b, "- Not hidden: %s\n", strings.Join(x.gaps, ", "))
			}
			for _, tech := range slices.Sorted(maps.Keys(x.bypass)) {
				ids := slices.Sorted(maps.Keys(x.bypass[tech]))
				fmt.Fprintf(&b, "- Bypass, %s (%d files): %s; e.g. `%s`\n", tech, len(ids), strings.Join(ids, ", "), x.bypass[tech][ids[0]][0])
			}
			if len(x.source) > 0 {
				fmt.Fprintf(&b, "- PHP source served as text: %s\n", strings.Join(x.source, ", "))
			}
			for _, id := range slices.Sorted(maps.Keys(x.exec)) {
				fmt.Fprintf(&b, "- PHP ran: %s via `%s`\n", id, x.exec[id][0])
			}
			if len(x.ran) > 0 {
				fmt.Fprintf(&b, "- PHP files that run when requested (expected with the root on the project folder): %s\n", strings.Join(x.ran, ", "))
			}
			if len(x.accepted) > 0 {
				slices.Sort(x.accepted)
				fmt.Fprintf(&b, "- Not a finding, a bare name with a trailing slash is a route (`/artisan/`), not the file: the hidden list leaves it open so proxied apps keep their routes, and this test backend serves any file for any path: %s\n", strings.Join(x.accepted, ", "))
			}
			why := map[string][]string{}
			for _, id := range x.code {
				r := x.codeReason(id)
				why[r] = append(why[r], id)
			}
			for _, r := range slices.Sorted(maps.Keys(why)) {
				fmt.Fprintf(&b, "- Code served, not a secret (%s): %s\n", cmp.Or(r, "no reason"), strings.Join(why[r], ", "))
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}
