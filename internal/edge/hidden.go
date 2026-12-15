package edge

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

type EdgeHidden struct {
	Off    bool            `json:"off,omitempty" doc:"Serve every file, the hidden ones included"`
	Groups map[string]bool `json:"groups,omitempty" doc:"Group key to on or off; a missing key keeps the group default"`
	Extra  []string        `json:"extra,omitempty" maxItems:"200" doc:"Own patterns, case-insensitive: name (file name), name/ (folder anywhere in the path), prefix*, *suffix, *suffix/, /path and /prefix* (from the site root)"`
}

type EdgeHiddenGroup struct {
	Key      string   `json:"key"`
	On       bool     `json:"on" doc:"Default state"`
	Dots     bool     `json:"dots,omitempty" doc:"Any path segment that starts with a dot, except /.well-known/ and /.ingrest/ at the root"`
	Patterns []string `json:"patterns"`
	Web      []string `json:"-"`
}

const (
	SymlinksOwner  = "owner"
	SymlinksStrict = "strict"
	SymlinksOff    = "off"

	maxHiddenExtra   = 200
	MaxHiddenAllow   = 50
	maxHiddenPattern = 128

	HiddenVar  = "$ingrest_hidden"
	denyVar    = "$ingrest_deny"
	plainVar   = "$ingrest_hidden_plain"
	dotsRule   = `(?s)^/\.(?!well-known/|ingrest/)|./\.`
	encodedSep = `(?is)^1:[^:]*:.*?%2[ef]`
	dotsEnc    = `(?is)^0:(?:(?:/|%2f)(?:\.|%2e)(?!well-known/|ingrest/)|.*?.(?:/|%2f)(?:\.|%2e))`
)

var hiddenCharsRe = regexp.MustCompile(`^[A-Za-z0-9._~@+=,/-]+$`)

var (
	archiveNames = []string{"backup", "backups", "site", "www", "public_html", "db", "dump", "database", "html", "web"}
	archiveExts  = []string{"zip", "tar", "tar.gz", "tgz", "gz", "7z", "rar", "bz2", "xz"}
	webArchNames = []string{"wwwroot", "htdocs", "website", "sql", "mysql", "dbdump", "db_backup"}
	webArchExts  = []string{"tar.bz2", "tar.xz", "tar.zst", "zst", "lz"}
)

func archives(names, exts []string) []string {
	var out []string
	for _, n := range names {
		for _, e := range exts {
			out = append(out, "/"+n+"."+e)
		}
	}
	return out
}

func dockerfiles() []string {
	var out []string
	for _, sep := range []string{"-", "_"} {
		for _, env := range []string{"dev", "prod", "stag", "test", "local", "ci", "build", "base", "release"} {
			out = append(out, "Dockerfile"+sep+env+"*")
		}
	}
	return out
}

func webArchives() []string {
	return slices.Concat(archives(webArchNames, archiveExts), archives(slices.Concat(archiveNames, webArchNames), webArchExts))
}

var HiddenGroups = []EdgeHiddenGroup{
	{Key: "dotfiles", On: true, Dots: true, Patterns: []string{}},
	{Key: "secrets", On: true, Patterns: []string{
		".env*", ".envrc", "env.local", "env.dev", "env.development", "env.prod", "env.production", "env.staging", "env.test", "*.env",
		"secrets.yml", "secrets.yaml", "secrets.json", "secrets.toml", "appsettings.*", "config/master.key", "config/credentials*",
		"config/database.yml", "local_settings.py", "parameters.yml", "wp-config.php.*", "wp-config.php~",
		"*.pem", "*.key", "*.p12", "*.pfx", "*.jks", "*.keystore", "*.ppk", "*.kdbx", "*.ovpn",
		"id_rsa*", "id_dsa*", "id_ecdsa*", "id_ed25519*", "credentials.json", "client_secret.json", "client_secrets.json", "*.apps.googleusercontent.com.json", "service-account.json",
		"service-account-key.json", "serviceAccountKey.json", "auth.json",
		"htpasswd", ".htpasswd", "kubeconfig", ".npmrc", ".pypirc", ".netrc", ".git-credentials", ".aws/", ".ssh/", ".docker/",
		".kube/", ".s3cfg", ".boto",
	}, Web: []string{
		"database.yml", "databases.yml", "phinx.yml", "phinx.yaml", "user_secrets.yml", "secret_token.rb", "wp-config", "wp-config.*", "wp-config_*", "wp-config-backup*",
		"wp-config-bak*", "wp-config-old*", "wp-config-copy*", "wp-config-orig*", "wp-config-save*", "wp-config-prod*", "wp-config-live*", "app/etc/",
		"*.inc", "*.ini", "*.cnf", "*.conf", "*.config", "htaccess.txt", "sess_*", "sftp-config.json", "sftp.json", "ftp-sync.json",
		"ftpsync.settings", "filezilla.xml", "sitemanager.xml", "recentservers.xml", "serviceAccountCredentials.json",
		"service-account-credentials.json", "google-api-private-key.json", "oauth-credentials.json", "credentials.xml", "secring.*", "*.p8",
	}},
	{Key: "agents", On: true, Patterns: []string{
		"CLAUDE.md", "CLAUDE.local.md", "AGENTS.md", "AGENTS.override.md", "AGENT.md", "GEMINI.md", "QWEN.md", "CRUSH.md", "WARP.md",
		"CONVENTIONS.md", "*.local.md", "*.local/", "memory-bank/", "mcp.json", "opencode.json", "crush.json", "copilot-instructions.md", ".claude/", ".cursor/", ".cursorrules", ".mcp.json", ".windsurf*",
		".clinerules", ".clinerules/", ".roo*", ".aider*", ".continue/", ".gemini/", ".codex/", ".junie/", ".kiro/", ".amazonq/", ".specstory/",
		".goosehints",
	}},
	{Key: "manifests", On: true, Patterns: []string{
		"composer.json", "composer.lock", "package.json", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml",
		"pnpm-workspace.yaml", "bun.lock", "bun.lockb", "Gemfile", "Gemfile.lock", "poetry.lock", "Pipfile*", "requirements.txt",
		"pyproject.toml", "uv.lock", "go.mod", "go.sum", "Cargo.toml", "Cargo.lock", "mix.lock", "pubspec.lock", "gradle.lockfile",
		"packages.lock.json", "node_modules/", "vendor/composer/",
	}},
	{Key: "dev", On: true, Patterns: []string{
		"Dockerfile", "Containerfile", "docker-compose*", "compose.yml", "compose.yaml", "compose.override.yml", "compose.override.yaml",
		"Makefile", "Procfile", "Vagrantfile", "Jenkinsfile", "bitbucket-pipelines.yml", "azure-pipelines.yml", "buildspec.yml",
		"appspec.yml", "*.tfstate", "*.tfstate.backup", "*.tfvars", "ansible.cfg", "vault.yml", "serverless.yml", "kustomization.yaml",
		"phpunit.xml", "phpunit.xml.dist", "artisan", "storage/logs/", "storage/framework/", "storage/app/private/",
		"bootstrap/cache/", "vendor/phpunit/", "vite.config.*", "vitest.config.*", "webpack.config.*", "rollup.config.*",
		"astro.config.*", "svelte.config.*", "nuxt.config.*", "next.config.*", "tailwind.config.*", "postcss.config.*",
		"babel.config.*", "eslint.config.*", "tsconfig.json", "jsconfig.json", "CVS/", "_darcs/", "__pycache__/", "*.pyc",
		"__MACOSX/", "desktop.ini", "*.sublime-project", "*.sublime-workspace", "*.code-workspace", "nbproject/",
		".git", ".git/", ".svn/", ".hg/", ".bzr/", ".gitlab-ci.yml", ".idea/", ".vscode/", ".DS_Store", "phpinfo.php", "/server-status",
	}, Web: append([]string{
		"kustomization.yml", "serverless.yaml", "buildspec.yaml", "appspec.yaml", "Chart.yaml", "*.tfvars.json", "appveyor.yml",
		"Gruntfile.js", "Gulpfile.js", "Rakefile", "Capfile", "Guardfile", "karma.conf.js", "webpack.mix.js", "pom.xml", "build.gradle",
		"build.xml", "phpcs.xml", "phpcs.xml.dist", "phpstan.neon", "psalm.xml", "behat.yml", "codeception.yml", "symfony.lock",
		"bower.json", "schema.prisma", "wp-cli.yml", "_notes/", "*.iml", "jsdeps.json", "composer.json-dist", "storage/debugbar/",
		"storage/clockwork/", "var/cache/", "var/sessions/", "_ignition/", "_profiler/", "app_dev.php", "app_dev.php/", "index_dev.php", "index_dev.php/", "frontend_dev.php",
		"frontend_dev.php/",
		"elmah.axd", "elmah.axd/", "trace.axd", "trace.axd/", "WEB-INF/", "META-INF/", "debug/pprof", "debug/pprof/",
		"actuator/heapdump", "actuator/heapdump/", "actuator/env", "actuator/env/", "actuator/threaddump", "actuator/threaddump/",
		"actuator/configprops", "actuator/configprops/", "actuator/logfile", "actuator/logfile/", "actuator/jolokia", "actuator/jolokia/",
		"actuator/heapdump.*", "actuator/env.*", "actuator/threaddump.*", "actuator/configprops.*", "actuator/logfile.*", "actuator/jolokia.*",
		"wp-admin/includes/", "wp-includes/theme-compat/", "/occ",
		"core/shipped.json", "/server-info", "/nginx_status", "/nginx-status", "/balancer-manager", "/jkstatus",
	}, dockerfiles()...)},
	{Key: "backups", On: true, Patterns: append([]string{
		"*.sql", "*.sql.gz", "*.sql.zip", "*.sql.bz2", "*.sql.xz", "*.sql.7z", "*.sql.tar.gz", "*.dump", "*.sqlite", "*.sqlite3", "*.db",
		"*.bak", "*.backup", "*.old", "*.orig", "*.rej", "*.save", "*.swp", "*.swo", "*.tmp", "*~",
		"*.wpress", "wp-content/ai1wm-backups/", "wp-content/updraft/", "wp-content/backups-dup-lite/", "wp-content/backups-dup-pro/",
		"wp-content/backup-db/", "wp-snapshots/", "uploads/backwpup-*", "uploads/backupbuddy_backups/",
	}, archives(archiveNames, archiveExts)...), Web: append([]string{
		"*.sql.tar", "*.sql.tgz", "*.sql.rar", "*.sql.zst", "*.mysql", "*.pgsql", "*.sqlitedb", "*.db3", "*.rdb", "*.mdb", "*.accdb",
		"*.bk", "*.bkp", "*.bck", "*.copy", "*.sav", "*.swn", "*.php.txt", "*.php.dist", "*.php.new", "*.php_bak", "*_bak",
	}, webArchives()...)},
	{Key: "data", On: true, Patterns: []string{}, Web: []string{
		"media/downloadable/", "media/customer_address/", "media/custom_options/", "pub/media/customer/", "pub/media/import/",
		"/media/customer/", "/media/import/", "system/storage/", "var/report/", "var/export/", "var/backups/", "var/importexport/", "var/import_history/",
		"files/private/", "images/deleted/", "images/avatars/upload/",
	}},
	{Key: "logs", On: true, Patterns: []string{"*.log", "npm-debug.log*", "error_log", "access_log"}, Web: []string{
		"*.log.1", "*.log.gz", "*.log.zip", "*.log.bz2", "nohup.out", "dead.letter", "DEADJOE", "*.hprof",
	}},
	{Key: "sourcemaps", On: false, Patterns: []string{"*.map"}},
	{Key: "docs", On: false, Patterns: []string{"README*", "CHANGELOG*", "CHANGES*", "LICENSE*", "readme.html"}},
}

func hiddenGroup(key string) *EdgeHiddenGroup {
	for i := range HiddenGroups {
		if HiddenGroups[i].Key == key {
			return &HiddenGroups[i]
		}
	}
	return nil
}

func (h EdgeHidden) Full() bool {
	if h.Off {
		return false
	}
	for _, g := range HiddenGroups {
		if g.On && !h.on(g) {
			return false
		}
	}
	return true
}

func (h EdgeHidden) on(g EdgeHiddenGroup) bool {
	if v, ok := h.Groups[g.Key]; ok {
		return v
	}
	return g.On
}

type hiddenEntry struct {
	root bool
	lit  string
	term string
}

const (
	termSegment = "(?:$|[/;])"
	termEnd     = "(?:$|;)"
	termFile    = "(?:$|;|/(?:$|;))"
	slashEnc    = "(?:/|%2f)"
)

var encTerms = map[string]string{
	termSegment: "(?:$|[/;]|%2f|%3b)",
	termEnd:     "(?:$|;|%3b)",
	termFile:    "(?:$|;|%3b|(?:/|%2f)(?:/|%2f|\\.|%2e)*(?:$|;|%3b))",
	"":          "",
}

func ParseHidden(p string) error {
	_, err := parseHidden(p)
	return err
}

func parseHidden(p string) (hiddenEntry, error) {
	switch {
	case p == "":
		return hiddenEntry{}, fmt.Errorf("empty pattern")
	case len(p) > maxHiddenPattern:
		return hiddenEntry{}, fmt.Errorf("at most %d characters", maxHiddenPattern)
	case !hiddenCharsRe.MatchString(strings.ReplaceAll(p, "*", "")) && p != "*":
		return hiddenEntry{}, fmt.Errorf("use letters, digits, . _ ~ @ + = , - and /")
	case strings.Count(p, "*") > 1:
		return hiddenEntry{}, fmt.Errorf("one * at most")
	case strings.Contains(p, "//"):
		return hiddenEntry{}, fmt.Errorf("empty path segment")
	}
	e := hiddenEntry{root: strings.HasPrefix(p, "/")}
	body := strings.TrimPrefix(p, "/")
	dir := strings.HasSuffix(body, "/")
	name := strings.TrimSuffix(body, "/")
	star := strings.Index(name, "*")
	switch {
	case name == "" || name == "*":
		return hiddenEntry{}, fmt.Errorf("the pattern matches every path")
	case slices.Contains(strings.Split(strings.Trim(name, "*"), "/"), "."), slices.Contains(strings.Split(strings.Trim(name, "*"), "/"), ".."):
		return hiddenEntry{}, fmt.Errorf(". and .. are not path segments")
	case star > 0 && star < len(name)-1:
		return hiddenEntry{}, fmt.Errorf("* goes at the start or the end")
	case star == 0 && e.root:
		return hiddenEntry{}, fmt.Errorf("a path from the root cannot start with *")
	case star == 0 && strings.Contains(name, "/"):
		return hiddenEntry{}, fmt.Errorf("*suffix matches one segment")
	case star > 0 && dir:
		return hiddenEntry{}, fmt.Errorf("prefix* already matches folders")
	}
	lit := strings.ToLower(strings.Trim(name, "*"))
	switch {
	case star == 0 && dir:
		e.lit = lit + "/"
	case star == 0:
		e.lit, e.term = lit, fileTerm(lit)
	case star > 0:
		e.lit = "/" + lit
	case dir:
		e.lit = "/" + lit + "/"
	case e.root:
		e.lit, e.term = "/"+lit, termSegment
	default:
		e.lit, e.term = "/"+lit, fileTerm(lit)
	}
	return e, nil
}

func fileTerm(lit string) string {
	if strings.Contains(path.Base(lit), ".") || secretNames()[lit] {
		return termFile
	}
	return termEnd
}

var secretNames = sync.OnceValue(func() map[string]bool {
	out := map[string]bool{}
	for _, p := range slices.Concat(hiddenGroup("secrets").Patterns, hiddenGroup("secrets").Web) {
		if !strings.ContainsAny(p, "*/") {
			out[strings.ToLower(p)] = true
		}
	}
	return out
})

func validHidden(field string, list []string, limit int) error {
	if len(list) > limit {
		return fielderr.New(ErrInvalid, field, "at most %d patterns", limit)
	}
	for i, p := range list {
		if err := ParseHidden(p); err != nil {
			return fielderr.New(ErrInvalid, fmt.Sprintf("%s[%d]", field, i), "%s", err.Error())
		}
	}
	return nil
}

func ValidHiddenAllow(field string, list []string) error {
	return validHidden(field, list, MaxHiddenAllow)
}

func (h EdgeHidden) Validate() error {
	for _, k := range slices.Sorted(maps.Keys(h.Groups)) {
		if hiddenGroup(k) == nil {
			return fielderr.New(ErrInvalid, "hidden.groups."+k, "unknown group")
		}
	}
	return validHidden("hidden.extra", h.Extra, maxHiddenExtra)
}

func ValidSymlinks(v string) error {
	switch v {
	case "", SymlinksOwner, SymlinksStrict, SymlinksOff:
		return nil
	}
	return fielderr.New(ErrInvalid, "symlinks", "use owner, strict or off")
}

type trieNode struct {
	next map[byte]*trieNode
	end  bool
}

func (n *trieNode) add(lit string, cut bool) {
	for i := 0; i < len(lit); i++ {
		if cut && n.end {
			return
		}
		if n.next == nil {
			n.next = map[byte]*trieNode{}
		}
		c := n.next[lit[i]]
		if c == nil {
			c = &trieNode{}
			n.next[lit[i]] = c
		}
		n = c
	}
	n.end = true
	if cut {
		n.next = nil
	}
}

func quoteChar(c byte, enc bool) string {
	lit := string(c)
	if strings.IndexByte(`.+?*()[]{}|\^$`, c) >= 0 {
		lit = `\` + lit
	}
	switch {
	case !enc:
		return lit
	case c == '/':
		return "(?:/|%2f)+"
	}
	alts := fmt.Sprintf("%s|%%%02x", lit, c)
	if lower := c | 0x20; lower >= 'a' && lower <= 'z' {
		alts = fmt.Sprintf("%s|%%%02x|%%%02x", lit, lower, lower&^0x20)
	}
	return "(?:" + alts + ")"
}

func (n *trieNode) regex(cut, enc bool) string {
	if cut && n.end {
		return ""
	}
	keys := slices.Sorted(maps.Keys(n.next))
	alts := make([]string, 0, len(keys)+1)
	for _, k := range keys {
		alts = append(alts, quoteChar(k, enc)+n.next[k].regex(cut, enc))
	}
	if n.end {
		alts = append(alts, "")
	}
	if len(alts) == 1 {
		return alts[0]
	}
	return "(?:" + strings.Join(alts, "|") + ")"
}

type hiddenClass int

const (
	classSegment hiddenClass = iota
	classSuffix
	classRoot
)

var hiddenTerms = []string{termSegment, termEnd, termFile, ""}

type hiddenSet struct {
	dots  bool
	tries map[hiddenClass]map[string]*trieNode
}

func dotsCover(lit string) bool {
	rest, ok := strings.CutPrefix(lit, ".")
	if !ok {
		return false
	}
	for _, x := range []string{"well-known/", "ingrest/"} {
		if strings.HasPrefix(x, rest) || strings.HasPrefix(rest, x) {
			return false
		}
	}
	return true
}

func newHiddenSet(dots bool, patterns []string) hiddenSet {
	s := hiddenSet{dots: dots, tries: map[hiddenClass]map[string]*trieNode{}}
	for _, p := range patterns {
		e, err := parseHidden(p)
		if err != nil {
			continue
		}
		class, lit := classSuffix, e.lit
		if seg, ok := strings.CutPrefix(e.lit, "/"); ok {
			class, lit = classSegment, seg
			if e.root {
				class = classRoot
			}
			if dots && dotsCover(lit) {
				continue
			}
		}
		if s.tries[class] == nil {
			s.tries[class] = map[string]*trieNode{}
		}
		t := s.tries[class][e.term]
		if t == nil {
			t = &trieNode{}
			s.tries[class][e.term] = t
		}
		t.add(lit, e.term == "")
	}
	return s
}

const maxRegex = 4000

func (n *trieNode) fragments(prefix string, cut, enc bool, budget int) []string {
	if whole := prefix + n.regex(cut, enc); len(whole) <= budget {
		return []string{whole}
	}
	var out []string
	if n.end {
		out = append(out, prefix)
	}
	for _, k := range slices.Sorted(maps.Keys(n.next)) {
		out = append(out, n.next[k].fragments(prefix+quoteChar(k, enc), cut, enc, budget)...)
	}
	return out
}

func pack(frags []string, wrap func(string) string, budget int) []string {
	var out, cur []string
	group := func(list []string) string {
		if len(list) == 1 {
			return wrap(list[0])
		}
		return wrap("(?:" + strings.Join(list, "|") + ")")
	}
	for _, f := range frags {
		if len(cur) > 0 && len(group(append(slices.Clone(cur), f))) > budget {
			out = append(out, group(cur))
			cur = nil
		}
		cur = append(cur, f)
	}
	if len(cur) > 0 {
		out = append(out, group(cur))
	}
	return out
}

func (s hiddenSet) class(c hiddenClass, enc bool, budget int) []string {
	lead := "/"
	switch {
	case c == classSuffix:
		lead = ""
	case enc:
		lead = slashEnc
	}
	var out []string
	for _, term := range hiddenTerms {
		t := s.tries[c][term]
		if t == nil {
			continue
		}
		end := term
		if enc {
			end = encTerms[term]
		}
		wrap := func(body string) string { return lead + body + end }
		frags := t.fragments("", term == "", enc, budget-len(wrap("(?:)")))
		out = append(out, pack(frags, wrap, budget)...)
	}
	return out
}

func (s hiddenSet) bodies(enc bool, budget int) (anywhere, root []string) {
	for _, c := range []hiddenClass{classSegment, classSuffix} {
		anywhere = append(anywhere, s.class(c, enc, budget)...)
	}
	return anywhere, s.class(classRoot, enc, budget)
}

func (s hiddenSet) regexes() []string {
	var out []string
	if s.dots {
		out = append(out, dotsRule)
	}
	anywhere, root := s.bodies(false, maxRegex-len("(?i)^"))
	for _, re := range anywhere {
		out = append(out, "(?i)"+re)
	}
	for _, re := range root {
		out = append(out, "(?i)^"+re)
	}
	return out
}

func (s hiddenSet) encodedRegexes() []string {
	var out []string
	if s.dots {
		out = append(out, dotsEnc)
	}
	anywhere, root := s.bodies(true, maxRegex-len("(?is)^0:.*?"))
	for _, re := range slices.Concat(anywhere, root) {
		out = append(out, "(?is)^0:.*?"+re)
	}
	return out
}

func (s hiddenSet) allowRegexes(prefix string) []string {
	head := "(?is)^" + prefix
	anywhere, root := s.bodies(false, maxRegex-len(head)-len(".*?"))
	var out []string
	for _, re := range anywhere {
		out = append(out, head+".*?"+re)
	}
	for _, re := range root {
		out = append(out, head+re)
	}
	return out
}

func (h EdgeHidden) patterns() []string {
	var out []string
	for _, g := range HiddenGroups {
		if h.on(g) {
			out = append(out, g.Patterns...)
			out = append(out, g.Web...)
		}
	}
	return append(out, h.Extra...)
}

func (h EdgeHidden) armorPatterns() []string {
	var out []string
	for _, g := range HiddenGroups {
		if h.on(g) {
			out = append(out, g.Patterns...)
		}
	}
	return append(out, h.Extra...)
}

func HiddenGroupList() []EdgeHiddenGroup {
	out := slices.Clone(HiddenGroups)
	for i := range out {
		out[i].Patterns = append(slices.Clip(out[i].Patterns), out[i].Web...)
	}
	return out
}

func (h EdgeHidden) dots() bool {
	return h.on(*hiddenGroup("dotfiles"))
}

var lastHidden struct {
	sync.Mutex
	key string
	out []string
	enc []string
}

func (h EdgeHidden) compiled() (plain, enc []string) {
	if h.Off {
		return nil, nil
	}
	dots, patterns := h.dots(), h.patterns()
	key := fmt.Sprint(dots) + "\x00" + strings.Join(patterns, "\x00")
	lastHidden.Lock()
	defer lastHidden.Unlock()
	if lastHidden.out == nil || lastHidden.key != key {
		set := newHiddenSet(dots, patterns)
		lastHidden.key, lastHidden.out, lastHidden.enc = key, set.regexes(), set.encodedRegexes()
	}
	return slices.Clone(lastHidden.out), slices.Clone(lastHidden.enc)
}

func (h EdgeHidden) Regexes() []string {
	plain, _ := h.compiled()
	return plain
}

type HiddenSite struct {
	Name  string
	Off   bool
	Allow []string
}

func (h EdgeHidden) Map(sites []HiddenSite) string {
	rules, enc := h.compiled()
	var off, allow []string
	if len(rules) > 0 {
		sites = slices.SortedFunc(slices.Values(sites), func(a, b HiddenSite) int { return strings.Compare(a.Name, b.Name) })
		for _, s := range sites {
			prefix := "1:" + regexp.QuoteMeta(s.Name) + ":"
			switch {
			case s.Off:
				off = append(off, "^"+prefix)
			case len(s.Allow) > 0:
				allow = append(allow, newHiddenSet(false, s.Allow).allowRegexes(prefix)...)
			}
		}
	}
	exc := off
	if len(allow) > 0 {
		exc = slices.Concat(off, []string{encodedSep}, allow)
	}
	target := HiddenVar
	if len(exc) > 0 {
		target = denyVar
	}
	var b strings.Builder
	if len(rules) == 0 {
		fmt.Fprintf(&b, "map $uri %s {\n    volatile;\n    default 0;\n}\n", target)
	} else {
		fmt.Fprintf(&b, "map $uri %s {\n    volatile;\n    default 0;\n    \"~%s\" 0;\n", plainVar, openRule)
		for _, re := range rules {
			fmt.Fprintf(&b, "    \"~%s\" 1;\n", re)
		}
		fmt.Fprintf(&b, "}\nmap \"%s:$uri\" %s {\n    volatile;\n    default 0;\n    \"~^1:\" 1;\n    \"~^0:[^%%]*$\" 0;\n", plainVar, target)
		for _, re := range enc {
			fmt.Fprintf(&b, "    \"~%s\" 1;\n", re)
		}
		b.WriteString("}\n")
	}
	if len(exc) > 0 {
		fmt.Fprintf(&b, "map \"%s:$ingrest_site:$uri\" %s {\n    volatile;\n    default %s;\n", denyVar, HiddenVar, denyVar)
		for _, re := range exc {
			v := 0
			if re == encodedSep {
				v = 1
			}
			fmt.Fprintf(&b, "    \"~%s\" %d;\n", re, v)
		}
		b.WriteString("}\n")
	}
	return b.String()
}

const openRule = `^/\.(?:well-known/acme-challenge/[A-Za-z0-9_-]+|ingrest/(?:pow|challenge))$`

func SymlinksLine(v string) string {
	switch v {
	case SymlinksOff:
		return ""
	case SymlinksStrict:
		return "disable_symlinks on from=$document_root;"
	}
	return "disable_symlinks if_not_owner from=$document_root;"
}
