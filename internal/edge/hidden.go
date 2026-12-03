package edge

import (
	"fmt"
	"maps"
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
}

const (
	SymlinksOwner  = "owner"
	SymlinksStrict = "strict"
	SymlinksOff    = "off"

	maxHiddenExtra   = 200
	MaxHiddenAllow   = 50
	maxHiddenPattern = 128

	HiddenVar = "$ingrest_hidden"
	denyVar   = "$ingrest_deny"
	dotsRule  = `(?s)^/\.(?!well-known/|ingrest/)|./\.`
)

var hiddenCharsRe = regexp.MustCompile(`^[A-Za-z0-9._~@+=,/-]+$`)

func archives() []string {
	var out []string
	for _, n := range []string{"backup", "backups", "site", "www", "public_html", "db", "dump", "database", "html", "web"} {
		for _, e := range []string{"zip", "tar", "tar.gz", "tgz", "gz", "7z", "rar", "bz2", "xz"} {
			out = append(out, "/"+n+"."+e)
		}
	}
	return out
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
	}},
	{Key: "agents", On: true, Patterns: []string{
		"CLAUDE.md", "CLAUDE.local.md", "AGENTS.md", "AGENT.md", "GEMINI.md", "QWEN.md", "CONVENTIONS.md", "*.local.md", "*.local/",
		"mcp.json", "opencode.json", "copilot-instructions.md", ".claude/", ".cursor/", ".cursorrules", ".mcp.json", ".windsurf*",
		".clinerules", ".clinerules/", ".roo*", ".aider*", ".continue/", ".gemini/", ".codex/", ".junie/", ".kiro/", ".amazonq/", ".specstory/",
		".goosehints",
	}},
	{Key: "manifests", On: true, Patterns: []string{
		"composer.json", "composer.lock", "package.json", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml",
		"pnpm-workspace.yaml", "bun.lock", "bun.lockb", "Gemfile", "Gemfile.lock", "poetry.lock", "Pipfile*", "requirements.txt",
		"pyproject.toml", "uv.lock", "go.mod", "go.sum", "Cargo.toml", "Cargo.lock", "mix.lock", "pubspec.lock", "gradle.lockfile",
		"packages.lock.json", "node_modules/",
	}},
	{Key: "dev", On: true, Patterns: []string{
		"Dockerfile*", "Containerfile", "docker-compose*", "compose.yml", "compose.yaml", "compose.override.yml", "compose.override.yaml",
		"Makefile", "Procfile", "Vagrantfile", "Jenkinsfile", "bitbucket-pipelines.yml", "azure-pipelines.yml", "buildspec.yml",
		"appspec.yml", "*.tfstate", "*.tfstate.backup", "*.tfvars", "ansible.cfg", "vault.yml", "serverless.yml", "kustomization.yaml",
		"phpunit.xml", "phpunit.xml.dist", "artisan", "storage/logs/", "bootstrap/cache/", "CVS/", "_darcs/", "__pycache__/", "*.pyc",
		"__MACOSX/", "desktop.ini", "*.sublime-project", "*.sublime-workspace", "*.code-workspace", "nbproject/",
		".git", ".git/", ".svn/", ".hg/", ".bzr/", ".gitlab-ci.yml", ".idea/", ".vscode/", ".DS_Store", "phpinfo.php", "/server-status",
	}},
	{Key: "backups", On: true, Patterns: append([]string{
		"*.sql", "*.sql.gz", "*.sql.zip", "*.sql.bz2", "*.sql.xz", "*.sql.7z", "*.sql.tar.gz", "*.dump", "*.sqlite", "*.sqlite3", "*.db",
		"*.bak", "*.backup", "*.old", "*.orig", "*.rej", "*.save", "*.swp", "*.swo", "*.tmp", "*~",
	}, archives()...)},
	{Key: "logs", On: true, Patterns: []string{"*.log", "npm-debug.log*", "error_log", "access_log"}},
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
)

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
		e.lit, e.term = lit, termEnd
	case star > 0:
		e.lit = "/" + lit
	case dir:
		e.lit = "/" + lit + "/"
	case e.root:
		e.lit, e.term = "/"+lit, termSegment
	default:
		e.lit, e.term = "/"+lit, termEnd
	}
	return e, nil
}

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

func quoteChar(c byte) string {
	if strings.IndexByte(`.+?*()[]{}|\^$`, c) >= 0 {
		return `\` + string(c)
	}
	return string(c)
}

func (n *trieNode) regex(cut bool) string {
	if cut && n.end {
		return ""
	}
	keys := slices.Sorted(maps.Keys(n.next))
	alts := make([]string, 0, len(keys)+1)
	for _, k := range keys {
		alts = append(alts, quoteChar(k)+n.next[k].regex(cut))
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

var hiddenTerms = []string{termSegment, termEnd, ""}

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

func (s hiddenSet) class(c hiddenClass) string {
	var parts []string
	for _, term := range hiddenTerms {
		if t := s.tries[c][term]; t != nil {
			parts = append(parts, t.regex(term == "")+term)
		}
	}
	lead := "/"
	if c == classSuffix {
		lead = ""
	}
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return lead + parts[0]
	}
	return lead + "(?:" + strings.Join(parts, "|") + ")"
}

func (s hiddenSet) anywhere() string {
	var parts []string
	for _, c := range []hiddenClass{classSegment, classSuffix} {
		if re := s.class(c); re != "" {
			parts = append(parts, re)
		}
	}
	return strings.Join(parts, "|")
}

func (s hiddenSet) regexes() []string {
	var out []string
	if s.dots {
		out = append(out, dotsRule)
	}
	if re := s.anywhere(); re != "" {
		out = append(out, "(?i)"+re)
	}
	if re := s.class(classRoot); re != "" {
		out = append(out, "(?i)^"+re)
	}
	return out
}

func (s hiddenSet) allowRegex(prefix string) string {
	var alts []string
	if re := s.anywhere(); re != "" {
		alts = append(alts, ".*?(?:"+re+")")
	}
	if re := s.class(classRoot); re != "" {
		alts = append(alts, re)
	}
	if len(alts) == 0 {
		return ""
	}
	return "(?is)^" + prefix + "(?:" + strings.Join(alts, "|") + ")"
}

func (h EdgeHidden) patterns() []string {
	var out []string
	for _, g := range HiddenGroups {
		if h.on(g) {
			out = append(out, g.Patterns...)
		}
	}
	return append(out, h.Extra...)
}

func (h EdgeHidden) dots() bool {
	return h.on(*hiddenGroup("dotfiles"))
}

var lastHidden struct {
	sync.Mutex
	key string
	out []string
}

func (h EdgeHidden) Regexes() []string {
	if h.Off {
		return nil
	}
	dots, patterns := h.dots(), h.patterns()
	key := fmt.Sprint(dots) + "\x00" + strings.Join(patterns, "\x00")
	lastHidden.Lock()
	defer lastHidden.Unlock()
	if lastHidden.out == nil || lastHidden.key != key {
		lastHidden.key, lastHidden.out = key, newHiddenSet(dots, patterns).regexes()
	}
	return slices.Clone(lastHidden.out)
}

type HiddenSite struct {
	Name  string
	Off   bool
	Allow []string
}

func (h EdgeHidden) Map(sites []HiddenSite) string {
	rules := h.Regexes()
	var exc []string
	if len(rules) > 0 {
		sites = slices.SortedFunc(slices.Values(sites), func(a, b HiddenSite) int { return strings.Compare(a.Name, b.Name) })
		for _, s := range sites {
			prefix := "1:" + regexp.QuoteMeta(s.Name) + ":"
			switch {
			case s.Off:
				exc = append(exc, "^"+prefix)
			case len(s.Allow) > 0:
				if re := newHiddenSet(false, s.Allow).allowRegex(prefix); re != "" {
					exc = append(exc, re)
				}
			}
		}
	}
	target := HiddenVar
	if len(exc) > 0 {
		target = denyVar
	}
	var b strings.Builder
	fmt.Fprintf(&b, "map $uri %s {\n    volatile;\n    default 0;\n", target)
	if len(rules) > 0 {
		fmt.Fprintf(&b, "    \"~%s\" 0;\n", openRule)
	}
	for _, re := range rules {
		fmt.Fprintf(&b, "    \"~%s\" 1;\n", re)
	}
	b.WriteString("}\n")
	if len(exc) > 0 {
		fmt.Fprintf(&b, "map \"%s:$ingrest_site:$uri\" %s {\n    volatile;\n    default %s;\n", denyVar, HiddenVar, denyVar)
		for _, re := range exc {
			fmt.Fprintf(&b, "    \"~%s\" 0;\n", re)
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
