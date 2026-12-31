package edge

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func TestHiddenPatternGrammar(t *testing.T) {
	ok := []string{"CLAUDE.md", "vendor/", "id_rsa*", "*.sql", "*.local/", "/backup.zip", "/old/", "/tmp*", "config/master.key", ".env*", "*~", "a+b=c,d@e"}
	for _, p := range ok {
		if err := ParseHidden(p); err != nil {
			t.Errorf("%q: %v", p, err)
		}
	}
	bad := []string{"", "*", "/*", "**", "a*b", "*a*", "/*.sql", "*a/b", "a*/", "a//b", "../x", "a/./b", "a b", "a$", "(x)", "[a]", "a?", "a{2}", "a|b", `a\b`, strings.Repeat("a", 129)}
	for _, p := range bad {
		if err := ParseHidden(p); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
}

func TestHiddenGroupsCompile(t *testing.T) {
	seen := map[string]string{}
	for _, g := range HiddenGroups {
		for _, p := range slices.Concat(g.Patterns, g.Web) {
			if k, ok := seen[strings.ToLower(p)]; ok {
				t.Errorf("%s %q repeats a pattern of %s", g.Key, p, k)
			}
			seen[strings.ToLower(p)] = g.Key
			if err := ParseHidden(p); err != nil {
				t.Errorf("%s %q: %v", g.Key, p, err)
			}
		}
	}
	if hiddenGroup("dotfiles") == nil || !hiddenGroup("dotfiles").Dots {
		t.Fatal("dotfiles group is missing")
	}
}

var quantifierRe = regexp.MustCompile(`[*+{]|\?[^:i]`)

func TestHiddenRegexesHaveNoQuantifiers(t *testing.T) {
	all := map[string]bool{}
	for _, g := range HiddenGroups {
		all[g.Key] = true
	}
	for _, h := range []EdgeHidden{{}, {Groups: all}, {Groups: map[string]bool{"dotfiles": false}, Extra: []string{"x*", "*.y", "/z/", "a/b/c"}}} {
		for _, re := range h.Regexes() {
			if re == dotsRule {
				continue
			}
			body := regexp.MustCompile(`\\.`).ReplaceAllString(re, "")
			body = strings.NewReplacer("(?:", "(", "(?i)", "").Replace(body)
			if quantifierRe.MatchString(body) {
				t.Errorf("quantifier in %s", re)
			}
		}
	}
}

func hiddenMatcher(t interface{ Helper() }, h EdgeHidden) func(string) bool {
	t.Helper()
	var res []*regexp.Regexp
	for _, re := range h.Regexes() {
		if re == dotsRule {
			continue
		}
		res = append(res, regexp.MustCompile(re))
	}
	return func(uri string) bool {
		for _, re := range res {
			if re.MatchString(uri) {
				return true
			}
		}
		return false
	}
}

func TestHiddenGroupListPatterns(t *testing.T) {
	for i, g := range HiddenGroupList() {
		if g.Patterns == nil {
			t.Errorf("group %s: patterns is null in the API", g.Key)
		}
		want := len(HiddenGroups[i].Patterns) + len(HiddenGroups[i].Web)
		if len(g.Patterns) != want {
			t.Errorf("group %s: %d patterns, want %d", g.Key, len(g.Patterns), want)
		}
	}
}

func TestHiddenWebOnlyDefaults(t *testing.T) {
	match := hiddenMatcher(t, EdgeHidden{})
	deny := []string{
		"/wp-config.txt", "/blog/wp-config.inc", "/db.inc", "/includes/config.INC", "/php.ini", "/my.cnf",
		"/wg0.conf", "/etc/nginx.conf", "/web.config", "/htaccess.txt", "/app/etc/local.xml", "/config/database.yml", "/phinx.yml",
		"/sftp-config.json", "/.vscode-x/sftp.json", "/filezilla.xml", "/system/storage/session/sess_a1b2c3", "/secring.gpg",
		"/AuthKey_ABC.p8", "/google-api-private-key.json", "/backup.tar.zst", "/wwwroot.zip", "/htdocs.tar.gz", "/db_backup.sql",
		"/db.sql.tgz", "/dump.rdb", "/shop.mdb", "/index.php.bk", "/config.php.txt", "/x.php_bak", "/settings.bkp",
		"/var/log/app.log.1", "/logs/error.log.gz", "/nohup.out", "/heapdump.hprof", "/_ignition/execute-solution",
		"/_profiler/phpinfo", "/app_dev.php", "/elmah.axd", "/trace.axd", "/WEB-INF/web.xml", "/api/actuator/env",
		"/actuator/heapdump", "/debug/pprof/goroutine", "/server-info", "/nginx_status", "/balancer-manager", "/occ",
		"/core/shipped.json", "/wp-admin/includes/file.php", "/wp-includes/theme-compat/header.php", "/storage/debugbar/x.json",
		"/var/cache/prod/x.php", "/var/sessions/sess_x", "/Gruntfile.js", "/pom.xml", "/schema.prisma", "/wp-cli.yml",
		"/media/downloadable/files/links/a/b/book.pdf", "/pub/media/customer/a/b/id.jpg", "/media/import/products.csv",
		"/system/storage/download/x.zip", "/var/export/customers.csv", "/var/report/123456", "/var/backups/1_filesystem.tgz",
		"/sites/default/files/private/report.pdf", "/wp-config.old", "/blog/wp-config.php.swp", "/wp-config.txt.gz",
		"/Dockerfile", "/Dockerfile-dev", "/Dockerfile_production", "/Dockerfile-base.alpine", "/wp-config-backup.txt", "/wp-config_old.txt", "/wp-config-old", "/wp-config", "/blog/wp-config-bak.php.txt", "/wp-config-copy.zip",
		"/images/deleted/a/b/x.png", "/images/avatars/upload/x_1.jpg", "/actuator/env/spring.datasource.password",
		"/app/actuator/jolokia/exec/x", "/actuator/heapdump/", "/elmah.axd/download", "/trace.axd/x", "/app_dev.php/admin",
		"/index_dev.php/x", "/debug/pprof", "/debug/pprof/", "/pub/media/import/x.csv",
		"/shop/media/downloadable/files/links/a/b/x.pdf", "/shop/pub/media/customer/a/b/id.jpg", "/store/media/custom_options/quote/x",
		"/media/customer/a/b/id.jpg", "/actuator/env/", "/actuator/env.json", "/app/actuator/configprops.json", "/actuator/heapdump.hprof",
	}
	for _, u := range deny {
		if !match(u) {
			t.Errorf("%s is served", u)
		}
	}
	allow := []string{
		"/graphql", "/install.sh", "/openapi.yaml", "/latest.yml", "/config.json", "/env.js", "/keycloak.json", "/download/app.zip",
		"/install/", "/data/report.json", "/storage/img.png", "/storage/app/public/x.png", "/media/catalog/product/a/b/x.jpg",
		"/core/misc/drupal.js", "/core", "/files/doc.pdf", "/images/logo.png", "/var/www/x", "/actuator/health", "/metrics",
		"/xmlrpc.php", "/wp-admin/upload.php", "/wp-includes/js/jquery/jquery.min.js", "/info.json", "/backup/", "/config/",
		"/conference", "/settings.conference/x", "/media/customers", "/sessions/1", "/inc/", "/index.copy.html",
		"/storage/download/manual.pdf", "/blog/media/customer/x.jpg", "/actuator/info", "/debug/vars", "/app_dev.phpx",
		"/blog/debug/pprof-tutorial/", "/index.php/apps/files_trashbin/preview", "/apps/files_versions/img/app.svg",
		"/index.php/apps/files_versions/preview", "/wp-config-php-guide/", "/wp-content/plugins/wp-config-file-editor/x.js",
		"/wp-config-sample.php", "/assets/dockerfile-c55b64af.js", "/tools/dockerfile-linter/",
		"/lib/codemirror/mode/dockerfile/dockerfile.js", "/js/languages/dockerfile.min.js", "/assets/dockerfile.3f2a1b9c.js",
		"/Dockerfile.prod", "/docker/app.dockerfile",
		"/docs/actuator/env-variables.html", "/elmah.axd-guide", "/media/customers/x.jpg",
	}
	for _, u := range allow {
		if match(u) {
			t.Errorf("%s is hidden", u)
		}
	}
	armored := EdgeHidden{}.armorPatterns()
	for _, g := range HiddenGroups {
		for _, p := range g.Web {
			if slices.Contains(armored, p) {
				t.Errorf("web-only pattern %q reaches the AppArmor profile", p)
			}
		}
	}
}

func TestHiddenDefaultsMatch(t *testing.T) {
	match := hiddenMatcher(t, EdgeHidden{})
	deny := []string{
		"/env.local", "/app/ENV.PRODUCTION", "/prod.env", "/CLAUDE.md", "/docs/agents.md", "/a/composer.lock", "/composer.json;x",
		"/db.sql.gz", "/dump.SQL", "/x/id_rsa.pub", "/node_modules/a.js", "/Dockerfile", "/terraform.tfstate", "/error.log",
		"/backup.zip", "/www.tar.gz", "/config/master.key", "/storage/logs/laravel.log", "/a/notes.local.md", "/x.local/y",
		"/site/wp-config.php.bak", "/index.php~", "/x/__pycache__/a.pyc", "/key.pem", "/vault.kdbx",
		"/artisan", "/app/Makefile", "/appsettings.Production.json", "/serviceAccountKey.json", "/x/client_secret_1.apps.googleusercontent.com.json",
		"/client_secrets.json", "/wp-content/ai1wm-backups/site-20261208-101010-x7k2p9.wpress", "/old.WPRESS",
		"/wp-content/updraft/backup_2026-12-08-1010_Site_0a1b2c3d4e5f-db.gz", "/blog/wp-content/updraft/backup-uploads.zip",
		"/wp-content/backups-dup-lite/site_0a1b_archive.zip", "/wp-content/backups-dup-pro/a.daf", "/wp-content/backup-db/x.gz",
		"/wp-snapshots/site_installer.php", "/wp-content/uploads/backwpup-0a1b2c-backups/b.tar.gz", "/wp-content/uploads/backwpup-0a1b2c-logs/l.html",
		"/wp-content/uploads/backupbuddy_backups/backup-site.zip",
	}
	for _, u := range deny {
		if !match(u) {
			t.Errorf("%s is served", u)
		}
	}
	allow := []string{
		"/", "/index.html", "/robots.txt", "/manifest.json", "/site.webmanifest", "/_next/static/a.js", "/_nuxt/a.js", "/env.js",
		"/environment/", "/claude.md.html", "/blog/composer", "/assets/app.js.map", "/README.md", "/sub/backup.zip", "/sql/",
		"/a/package.jsonx", "/keys/", "/logs/", "/vendor/jquery.js", "/x/.well-known",
		"/artisan/42", "/shop/makefile/x", "/service-accounts", "/service-accounts/1", "/appsettings", "/kubeconfig/x", "/htpasswd/new",
		"/composer.json/x", "/updraft/", "/blog/updraft-review", "/wp-content/uploads/2026/12/updraft.png", "/wpress", "/wp-content/uploads/backwpup.png",
	}
	for _, u := range allow {
		if match(u) {
			t.Errorf("%s is hidden", u)
		}
	}
	maps := EdgeHidden{Groups: map[string]bool{"sourcemaps": true, "docs": true, "agents": false}, Extra: []string{"/private/"}}
	match = hiddenMatcher(t, maps)
	for u, want := range map[string]bool{"/a.js.map": true, "/README.md": true, "/CLAUDE.md": false, "/private/x": true, "/a/private/x": false} {
		if match(u) != want {
			t.Errorf("%s: hidden %v, want %v", u, !want, want)
		}
	}
	match = hiddenMatcher(t, EdgeHidden{Extra: []string{"/.well-known/private/", ".ingrest/x", ".env"}})
	for u, want := range map[string]bool{"/.well-known/private/a": true, "/.ingrest/x": true, "/.well-known/security.txt": false, "/.well-known/acme-challenge/t": false} {
		if match(u) != want {
			t.Errorf("%s: hidden %v, want %v", u, !want, want)
		}
	}
	if match = hiddenMatcher(t, EdgeHidden{}); match("/.well-known/security.txt") {
		t.Error("well-known hidden by default")
	}
	match = hiddenMatcher(t, EdgeHidden{Groups: map[string]bool{"dotfiles": false}})
	for u, want := range map[string]bool{"/.git": true, "/.git/config": true, "/a/.svn/entries": true, "/.env.local": true, "/.claude/x": true, "/.clinerules/a.md": true, "/.gitignore": false, "/.github/x": false} {
		if match(u) != want {
			t.Errorf("no dotfiles %s: hidden %v, want %v", u, !want, want)
		}
	}
	if (EdgeHidden{Off: true}).Regexes() != nil {
		t.Fatal("off still hides")
	}
}

func TestHiddenKeepsPanelPathsOpen(t *testing.T) {
	h := EdgeHidden{Extra: []string{".well-known/", "a*", "pow", "challenge", "*-challenge/", "/.ingrest/", "*.sql", "*.js"}}
	m := h.Map(nil)
	type entry struct {
		re    *regexp.Regexp
		value string
	}
	var entries []entry
	plain, _, _ := strings.Cut(m, "\n}\n")
	for _, l := range strings.Split(plain, "\n") {
		body, ok := strings.CutPrefix(strings.TrimSpace(l), `"~`)
		if !ok {
			continue
		}
		re, value, _ := strings.Cut(body, `" `)
		if re == dotsRule {
			continue
		}
		entries = append(entries, entry{regexp.MustCompile(re), strings.TrimSuffix(value, ";")})
	}
	first := func(uri string) string {
		for _, e := range entries {
			if e.re.MatchString(uri) {
				return e.value
			}
		}
		return "0"
	}
	for uri, want := range map[string]string{
		"/.well-known/acme-challenge/abc": "0", "/.well-known/acme-challenge/ingrest-dns-0a1b": "0", "/.ingrest/pow": "0", "/.ingrest/challenge": "0",
		"/.well-known/private/x": "1", "/a.txt": "1", "/x/pow": "1", "/acme-challenge/a": "1", "/.ingrest/a.js": "1", "/.ingrest/db.sql": "1",
		"/.ingrest/pow/x": "1", "/.well-known/acme-challenge/db.sql": "1", "/.well-known/acme-challenge/x/a.js": "1",
	} {
		if got := first(uri); got != want {
			t.Errorf("%s: %s, want %s", uri, got, want)
		}
	}
	if m := (EdgeHidden{Off: true}).Map(nil); strings.Contains(m, openRule) {
		t.Fatalf("off map keeps the open rule:\n%s", m)
	}
}

func TestHiddenSiteExceptions(t *testing.T) {
	h := EdgeHidden{}
	m := h.Map([]HiddenSite{{Name: "shop", Allow: []string{"env.local", "/.well-known/x/", "*.map"}}, {Name: "blog", Off: true}})
	if !strings.Contains(m, "map $uri $ingrest_hidden_plain {") || !strings.Contains(m, `map "$ingrest_hidden_plain:$uri" $ingrest_deny {`) ||
		!strings.Contains(m, `map "$ingrest_deny:$ingrest_site:$uri" $ingrest_hidden {`) {
		t.Fatalf("no chain:\n%s", m)
	}
	var exc []*regexp.Regexp
	for _, l := range strings.Split(m[strings.Index(m, "$ingrest_hidden {"):], "\n") {
		if re, ok := strings.CutPrefix(strings.TrimSpace(l), `"~`); ok {
			exc = append(exc, regexp.MustCompile(strings.TrimSuffix(re, `" 0;`)))
		}
	}
	allowed := func(key string) bool {
		for _, re := range exc {
			if re.MatchString(key) {
				return true
			}
		}
		return false
	}
	for key, want := range map[string]bool{
		"1:shop:/a/env.local": true, "1:shop:/.well-known/x/y": true, "1:shop:/app.js.map": true, "1:shop:/.env": false,
		"1:shopx:/env.local": false, "1:blog:/.env": true, "0:blog:/x": false, "1::/env.local": false,
	} {
		if allowed(key) != want {
			t.Errorf("%s: allowed %v, want %v", key, !want, want)
		}
	}
	if m := h.Map(nil); strings.Contains(m, denyVar) || !strings.Contains(m, `map "$ingrest_hidden_plain:$uri" $ingrest_hidden {`) {
		t.Fatalf("no exceptions need no chain:\n%s", m)
	}
	if m := (EdgeHidden{Off: true}).Map([]HiddenSite{{Name: "blog", Off: true}}); m != "map $uri $ingrest_hidden {\n    volatile;\n    default 0;\n}\n" {
		t.Fatalf("off:\n%s", m)
	}
}

func TestHiddenSettingsValidate(t *testing.T) {
	var fe *fielderr.Error
	for in, field := range map[*Settings]string{
		{Hidden: EdgeHidden{Groups: map[string]bool{"nope": true}}}: "hidden.groups.nope",
		{Hidden: EdgeHidden{Extra: []string{"ok.txt", "a*b"}}}:      "hidden.extra[1]",
		{Symlinks: "maybe"}: "symlinks",
		{Hidden: EdgeHidden{Extra: []string{".well-known/", "a*", "pow"}}}: "",
	} {
		if field == "" {
			if err := in.Validate(); err != nil {
				t.Errorf("%+v: %v", in, err)
			}
			continue
		}
		err := in.Validate()
		if !errors.As(err, &fe) || fe.Field != field || !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", in, err)
		}
	}
	extra := make([]string, maxHiddenExtra+1)
	for i := range extra {
		extra[i] = "x"
	}
	if err := (&Settings{Hidden: EdgeHidden{Extra: extra}}).Validate(); err == nil {
		t.Fatal("too many patterns accepted")
	}
	if err := (&Settings{Hidden: EdgeHidden{Groups: map[string]bool{"docs": true}, Extra: []string{"*.map"}}, Symlinks: SymlinksStrict}).Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestSymlinksLine(t *testing.T) {
	for v, want := range map[string]string{"": "disable_symlinks if_not_owner from=$document_root;", SymlinksOwner: "disable_symlinks if_not_owner from=$document_root;", SymlinksStrict: "disable_symlinks on from=$document_root;", SymlinksOff: ""} {
		if got := SymlinksLine(v); got != want {
			t.Errorf("%q: %q", v, got)
		}
	}
}

func TestHiddenRegexesFollowEverySettingsEdit(t *testing.T) {
	fresh := func(h EdgeHidden) []string {
		if h.Off {
			return nil
		}
		return newHiddenSet(h.dots(), h.patterns()).regexes()
	}
	steps := []struct {
		name string
		edit func(*EdgeHidden)
	}{
		{"defaults", func(*EdgeHidden) {}},
		{"own pattern", func(h *EdgeHidden) { h.Extra = append(h.Extra, "backup.tar") }},
		{"second pattern", func(h *EdgeHidden) { h.Extra = append(h.Extra, "/private*") }},
		{"dotfiles off", func(h *EdgeHidden) { h.Groups = map[string]bool{"dotfiles": false} }},
		{"secrets off", func(h *EdgeHidden) { h.Groups["secrets"] = false }},
		{"everything served", func(h *EdgeHidden) { h.Off = true }},
		{"hidden again", func(h *EdgeHidden) { h.Off = false }},
		{"pattern dropped", func(h *EdgeHidden) { h.Extra = h.Extra[:1] }},
		{"groups back", func(h *EdgeHidden) { h.Groups = nil }},
		{"no own patterns", func(h *EdgeHidden) { h.Extra = nil }},
	}
	var h EdgeHidden
	for _, s := range steps {
		s.edit(&h)
		want := fresh(h)
		got := h.Regexes()
		if !slices.Equal(got, want) {
			t.Fatalf("%s: %q, want %q", s.name, got, want)
		}
		if len(got) > 0 {
			got[0] = "changed by the caller"
		}
		if again := h.Regexes(); !slices.Equal(again, want) {
			t.Fatalf("%s: a caller's change leaked into the next call: %q", s.name, again)
		}
	}
}

func TestHiddenMapsSurviveInternalRedirects(t *testing.T) {
	h := EdgeHidden{}
	for _, m := range []string{h.Map(nil), h.Map([]HiddenSite{{Name: "shop", Allow: []string{"env.local"}}})} {
		for _, b := range strings.Split(m, "map ")[1:] {
			if !strings.Contains(b, "{\n    volatile;\n") {
				t.Fatalf("map caches its value, so an X-Accel-Redirect to a hidden file skips the guard:\nmap %s", b)
			}
		}
	}
}

func TestFilesPolicyOpens(t *testing.T) {
	on := EdgeFiles{Hidden: EdgeHidden{Groups: map[string]bool{"docs": true}, Extra: []string{"*.map", "notes/"}}}
	for name, tc := range map[string]struct {
		old, next EdgeFiles
		want      bool
	}{
		"same":                 {on, on, false},
		"explicit default":     {on, EdgeFiles{Hidden: on.Hidden, Symlinks: SymlinksOwner}, false},
		"more patterns":        {on, EdgeFiles{Hidden: EdgeHidden{Groups: map[string]bool{"docs": true}, Extra: []string{"NOTES/", "*.map", "*.tmp"}}}, false},
		"more groups":          {EdgeFiles{}, on, false},
		"strict links":         {on, EdgeFiles{Hidden: on.Hidden, Symlinks: SymlinksStrict}, false},
		"list on again":        {EdgeFiles{Hidden: EdgeHidden{Off: true}}, EdgeFiles{}, false},
		"list stays off":       {EdgeFiles{Hidden: EdgeHidden{Off: true}}, EdgeFiles{Hidden: EdgeHidden{Off: true, Extra: []string{"x"}}}, false},
		"list off":             {on, EdgeFiles{Hidden: EdgeHidden{Off: true}}, true},
		"fewer patterns":       {on, EdgeFiles{Hidden: EdgeHidden{Groups: map[string]bool{"docs": true}, Extra: []string{"*.map"}}}, true},
		"own group off":        {on, EdgeFiles{Hidden: EdgeHidden{Extra: []string{"*.map", "notes/"}}}, true},
		"default group off":    {EdgeFiles{}, EdgeFiles{Hidden: EdgeHidden{Groups: map[string]bool{HiddenGroups[0].Key: false}}}, true},
		"links are followed":   {on, EdgeFiles{Hidden: on.Hidden, Symlinks: SymlinksOff}, true},
		"strict to same owner": {EdgeFiles{Symlinks: SymlinksStrict}, EdgeFiles{}, true},
	} {
		if got := tc.next.opens(tc.old); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
