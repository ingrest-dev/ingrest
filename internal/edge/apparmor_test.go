package edge

import (
	"flag"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden files in testdata")

func checkGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "apparmor", name+".golden")
	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	wl, gl := strings.Split(string(want), "\n"), strings.Split(got, "\n")
	for i := range max(len(wl), len(gl)) {
		w, g := lineAt(wl, i), lineAt(gl, i)
		if w != g {
			t.Fatalf("%s line %d:\nwant %q\ngot  %q\nrun with -update and review the diff", path, i+1, w, g)
		}
	}
	compiles(t, got)
}

func lineAt(lines []string, i int) string {
	if i < len(lines) {
		return lines[i]
	}
	return "<end>"
}

func compiles(t testing.TB, profile string) {
	t.Helper()
	for i, line := range strings.Split(profile, "\n") {
		if (strings.Count(line, `"`)-strings.Count(line, `\"`))%2 != 0 {
			t.Fatalf("line %d has an open quote: %q", i+1, line)
		}
	}
	if os.Getenv("INGREST_TEST_APPARMOR") == "" {
		return
	}
	bin, err := parser()
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "profile")
	if err := os.WriteFile(f, []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-Q", "-K", f}
	if _, err := os.Stat("/sys/kernel/security/apparmor/features"); err != nil {
		features, err := filepath.Abs(filepath.Join("testdata", "apparmor", "kernel-6.12.features"))
		if err != nil {
			t.Fatal(err)
		}
		args = append([]string{"--kernel-features", features}, args...)
	}
	if out, err := exec.CommandContext(t.Context(), bin, args...).CombinedOutput(); err != nil {
		t.Fatalf("apparmor_parser rejects the profile: %v\n%s", err, out)
	}
}

func testProfileInput(reads ...SiteRead) profileInput {
	links := map[string]string{
		"/srv/sites/app/current":         "releases/12-abc",
		"/srv/sites/lara/public/storage": "../storage/app/public",
		"/srv/sites/lara/public/key.txt": "../secret/key.txt",
	}
	return profileInput{
		paths: Paths{
			Edge: "/opt/ingrest/edge", Conf: "/opt/ingrest/edge/conf", Certs: "/opt/ingrest/edge/certs", ACME: "/opt/ingrest/edge/acme",
			Sites: "/srv/sites", GeoIP: "/opt/ingrest/edge/geoip", Logs: "/opt/ingrest/edge/logs", Cache: "/opt/ingrest/edge/cache",
			Run: "/run/ingrest-edge", Upstreams: "/run/ingrest/upstreams",
		},
		reads: reads,
		readlink: func(path string) (string, error) {
			if t, ok := links[path]; ok {
				return t, nil
			}
			return "", fs.ErrInvalid
		},
		readdir: func(dir string) ([]os.DirEntry, error) {
			var out []os.DirEntry
			for path := range links {
				if filepath.Dir(path) == dir {
					out = append(out, fs.FileInfoToDirEntry(linkInfo(filepath.Base(path))))
				}
			}
			return out, nil
		},
		isDir: func(path string) bool { return !strings.HasSuffix(path, ".txt") },
	}
}

type linkInfo string

func (l linkInfo) Name() string       { return string(l) }
func (l linkInfo) Size() int64        { return 0 }
func (l linkInfo) Mode() fs.FileMode  { return fs.ModeSymlink | 0o777 }
func (l linkInfo) ModTime() time.Time { return time.Time{} }
func (l linkInfo) IsDir() bool        { return false }
func (l linkInfo) Sys() any           { return nil }

func TestProfileSample(t *testing.T) {
	in := testProfileInput(
		SiteRead{Site: "plain", Dirs: []string{"/srv/sites/plain/public", "/srv/sites/plain/robots.txt"}},
		SiteRead{Site: "app", Dirs: []string{"/srv/sites/app/current"}},
		SiteRead{Site: "lara", Dirs: []string{"/srv/sites/lara/public"}, Files: []string{"/srv/sites/lara/.htpasswd"}},
		SiteRead{Site: "open", Dirs: []string{"/srv/sites/open/public"}, Hidden: HiddenSite{Name: "open", Off: true}},
		SiteRead{Site: "ex", Dirs: []string{"/srv/sites/ex/public"}, Hidden: HiddenSite{Name: "ex", Allow: []string{".env.example", "package.json", "/storage/"}}},
		SiteRead{Site: "dyn", Guess: true},
		SiteRead{Site: "nuxt", Dirs: []string{"/srv/sites/nuxt/.output/public"}},
	)
	out := in.render()
	checkGolden(t, "sample", out)
	for _, want := range []string{
		`"/srv/sites/plain/public{,/**}" r,`,
		`"/srv/sites/app/releases/*{,/**}" r,`,
		`"/srv/sites/dyn{,/**}" r,`,
		`"/srv/sites/lara/.htpasswd" r,`,
		"change_profile -> &ingrest-edge-worker,",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in\n%s", want, out)
		}
	}
	if strings.Contains(out, "/srv/sites/open/{") || strings.Contains(out, ",/srv/sites/open,") {
		t.Fatalf("site with hidden off got denies:\n%s", out)
	}
}

type aaRule struct {
	deny bool
	re   *regexp.Regexp
}

func aaGlob(t *testing.T, g string) *regexp.Regexp {
	t.Helper()
	re, err := aaRegexp(g)
	if err != nil {
		t.Fatalf("glob %s: %v", g, err)
	}
	return re
}

var aaLine = regexp.MustCompile(`^(audit deny |deny )?"([^"]+)" (r|rw|rwk),$`)

func workerRules(t *testing.T, profile string) []aaRule {
	t.Helper()
	_, body, ok := strings.Cut(profile, "profile "+WorkerProfileName+" ")
	if !ok {
		t.Fatal("no worker profile")
	}
	var out []aaRule
	for _, l := range strings.Split(body, "\n") {
		m := aaLine.FindStringSubmatch(strings.TrimSpace(l))
		if m == nil || !strings.Contains(m[2], "/srv/sites") {
			continue
		}
		out = append(out, aaRule{deny: m[1] != "", re: aaGlob(t, m[2])})
	}
	return out
}

func readable(rules []aaRule, path string) bool {
	allowed := false
	for _, r := range rules {
		if r.re.MatchString(path) {
			if r.deny {
				return false
			}
			allowed = true
		}
	}
	return allowed
}

func TestProfileReadDecisions(t *testing.T) {
	in := testProfileInput(
		SiteRead{Site: "plain", Dirs: []string{"/srv/sites/plain/public", "/srv/sites/plain/robots.txt"}},
		SiteRead{Site: "app", Dirs: []string{"/srv/sites/app/current"}},
		SiteRead{Site: "lara", Dirs: []string{"/srv/sites/lara/public"}, Files: []string{"/srv/sites/lara/.htpasswd"}},
		SiteRead{Site: "open", Dirs: []string{"/srv/sites/open/public"}, Hidden: HiddenSite{Name: "open", Off: true}},
		SiteRead{Site: "ex", Dirs: []string{"/srv/sites/ex/public"}, Hidden: HiddenSite{Name: "ex", Allow: []string{".env.example", "package.json", "/storage/"}}},
		SiteRead{Site: "dyn", Guess: true},
		SiteRead{Site: "nuxt", Dirs: []string{"/srv/sites/nuxt/.output/public"}},
	)
	rules := workerRules(t, in.render())
	for path, want := range map[string]bool{
		"/srv/sites/plain/public/index.html":               true,
		"/srv/sites/nuxt/.output/public/":                  true,
		"/srv/sites/nuxt/.output/public/_nuxt/app.js":      true,
		"/srv/sites/nuxt/.output/public/composer.json":     false,
		"/srv/sites/nuxt/.output/server/index.mjs":         false,
		"/srv/sites/nuxt/.env":                             false,
		"/srv/sites/plain/public/":                         true,
		"/srv/sites/plain/public/assets/":                  true,
		"/srv/sites/plain/":                                false,
		"/srv/sites/plain/robots.txt":                      true,
		"/srv/sites/plain/robots.txtx":                     false,
		"/srv/sites/plain/publicx/a":                       false,
		"/srv/sites/lara/storage/app/public/":              true,
		"/srv/sites/lara/secret/key.txt":                   false,
		"/srv/sites/lara/storage/app/public/img.png":       true,
		"/srv/sites/lara/storage/app/public/.env":          false,
		"/srv/sites/lara/storage/logs/laravel.log":         false,
		"/srv/sites/plain/public/assets/app.js":            true,
		"/srv/sites/plain/public/.well-known/security.txt": true,
		"/srv/sites/plain/public/.ingrest/x":               true,
		"/srv/sites/plain/public/.env":                     false,
		"/srv/sites/plain/public/.ENV.local":               false,
		"/srv/sites/plain/public/sub/.git/config":          false,
		"/srv/sites/plain/public/.wellx":                   false,
		"/srv/sites/plain/public/.well-knownx/a":           false,
		"/srv/sites/plain/public/composer.json":            false,
		"/srv/sites/plain/public/backup.zip":               false,
		"/srv/sites/plain/public/sub/backup.zip":           true,
		"/srv/sites/plain/public/app.SQL":                  false,
		"/srv/sites/plain/public/node_modules/x/index.js":  false,
		"/srv/sites/plain/public/storage/logs/laravel.txt": false,
		"/srv/sites/plain/public/config/master.key":        false,
		"/srv/sites/plain/public/my.local/notes":           false,
		"/srv/sites/plain/secret.txt":                      false,
		"/srv/sites/plain/.env":                            false,
		"/srv/sites/app/releases/12-abc/index.html":        true,
		"/srv/sites/app/releases/13-new/index.html":        true,
		"/srv/sites/app/releases/12-abc/.env":              false,
		"/srv/sites/app/shared/.env":                       false,
		"/srv/sites/lara/.htpasswd":                        true,
		"/srv/sites/lara/public/.env":                      false,
		"/srv/sites/open/public/.env":                      true,
		"/srv/sites/ex/public/.env.example":                true,
		"/srv/sites/ex/public/.env":                        false,
		"/srv/sites/ex/public/package.json":                true,
		"/srv/sites/ex/public/composer.json":               false,
		"/srv/sites/ex/public/storage/x":                   true,
		"/srv/sites/dyn/anything.txt":                      true,
		"/srv/sites/dyn/.env":                              false,
		"/srv/sites/other/public/index.html":               false,
		"/srv/sites/plain-copy/public/index.html":          false,
	} {
		if got := readable(rules, path); got != want {
			t.Errorf("%s readable %v, want %v", path, got, want)
		}
	}
}

func TestProfileEditSequence(t *testing.T) {
	sites := map[string]*SiteRead{}
	hidden := EdgeHidden{}
	check := func(step string) {
		t.Helper()
		in := testProfileInput()
		in.hidden = hidden
		for _, s := range sites {
			in.reads = append(in.reads, *s)
		}
		profile := in.render()
		compiles(t, profile)
		rules := workerRules(t, profile)
		for name, s := range sites {
			hiddenOn := !hidden.Off && !s.Hidden.Off
			dirs := s.Dirs
			if s.Whole {
				dirs = []string{"/srv/sites/" + name}
			}
			for _, d := range dirs {
				if !readable(rules, d+"/index.html") {
					t.Fatalf("%s: %s/index.html not readable", step, d)
				}
				env := d + "/.env"
				if got := readable(rules, env); got == hiddenOn && !slices.Contains(s.Hidden.Allow, ".env") {
					t.Fatalf("%s: %s readable %v with hidden files on %v", step, env, got, hiddenOn)
				}
				manifests := hidden.on(*hiddenGroup("manifests"))
				if got := readable(rules, d+"/composer.json"); got == (hiddenOn && manifests) {
					t.Fatalf("%s: composer.json readable %v, manifests hidden %v", step, got, hiddenOn && manifests)
				}
				for _, x := range hidden.Extra {
					if got := readable(rules, d+"/"+x); got == hiddenOn {
						t.Fatalf("%s: extra %s readable %v", step, x, got)
					}
				}
			}
			if !s.Whole && readable(rules, "/srv/sites/"+name+"/outside.txt") {
				t.Fatalf("%s: a file outside the roots of %s is readable", step, name)
			}
		}
		for _, gone := range []string{"/srv/sites/gone/public/index.html", "/srv/sites/x/index.html"} {
			if readable(rules, gone) {
				t.Fatalf("%s: %s readable", step, gone)
			}
		}
	}
	steps := []struct {
		name string
		do   func()
	}{
		{"add static site", func() { sites["a"] = &SiteRead{Site: "a", Dirs: []string{"/srv/sites/a/public"}} }},
		{"add second site", func() { sites["b"] = &SiteRead{Site: "b", Dirs: []string{"/srv/sites/b/public"}} }},
		{"change root", func() { sites["a"].Dirs = []string{"/srv/sites/a/dist"} }},
		{"raw alias", func() { sites["a"].Dirs = append(sites["a"].Dirs, "/srv/sites/a/media") }},
		{"extra hidden pattern", func() { hidden.Extra = []string{"secret.txt"} }},
		{"site allow .env", func() { sites["b"].Hidden = HiddenSite{Name: "b", Allow: []string{".env"}} }},
		{"manifests off", func() { hidden.Groups = map[string]bool{"manifests": false} }},
		{"site hidden off", func() { sites["b"].Hidden = HiddenSite{Name: "b", Off: true} }},
		{"whole folder", func() { sites["a"].Whole = true }},
		{"hidden off globally", func() { hidden.Off = true }},
		{"hidden on again", func() { hidden.Off = false }},
		{"site exceptions cleared", func() { sites["b"].Hidden = HiddenSite{} }},
		{"whole folder off", func() { sites["a"].Whole = false }},
		{"remove site", func() { delete(sites, "b") }},
		{"manifests on", func() { hidden.Groups = nil }},
	}
	for _, s := range steps {
		s.do()
		check(s.name)
	}
}

func TestProfileGoldenHidden(t *testing.T) {
	site := func(name string, h HiddenSite) SiteRead {
		h.Name = name
		return SiteRead{Site: name, Dirs: []string{"/srv/sites/" + name + "/public"}, Hidden: h}
	}
	cases := []struct {
		name   string
		hidden EdgeHidden
		reads  []SiteRead
	}{
		{
			"hidden-custom",
			EdgeHidden{Extra: []string{"secret.txt", "*.bak", "/private/", "dump*", "cache/"}, Groups: map[string]bool{"manifests": false}},
			[]SiteRead{site("a", HiddenSite{}), site("b", HiddenSite{Allow: []string{"dump.sql", "/private/"}})},
		},
		{"hidden-off", EdgeHidden{Off: true}, []SiteRead{site("a", HiddenSite{}), {Site: "w", Whole: true}}},
		{"odd-paths", EdgeHidden{}, []SiteRead{
			{Site: "s", Dirs: []string{"/srv/sites/s/my site/public", "/srv/sites/s/a{b},c", "/srv/sites/s/q\"x[1]^@"}},
			{Site: "u", Dirs: []string{"/srv/sites/u/ünï/çødé"}, Files: []string{"/srv/sites/u/.htpasswd"}},
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := testProfileInput(c.reads...)
			in.hidden = c.hidden
			checkGolden(t, c.name, in.render())
		})
	}
}

func FuzzProfilePaths(f *testing.F) {
	for _, s := range [][3]string{
		{"public", ".env", ".env"},
		{"my site/public", "*.bak", "package.json"},
		{"a{b}/c,d", "/private/", "/private/"},
		{"x\"y/[z]", "dump*", "dump.sql"},
		{"ünï/çødé", "secret.txt", ""},
		{"@at/^caret", "node_modules/", "node_modules/"},
		{"new\nline", "cache/", ""},
	} {
		f.Add(s[0], s[1], s[2])
	}
	f.Fuzz(func(t *testing.T, root, pattern, allow string) {
		if strings.ContainsRune(root, 0) || ParseHidden(pattern) != nil || allow != "" && ParseHidden(allow) != nil {
			t.Skip()
		}
		h := HiddenSite{Name: "f"}
		if allow != "" {
			h.Allow = []string{allow}
		}
		in := testProfileInput(
			SiteRead{Site: "f", Dirs: []string{"/srv/sites/f/" + root}, Hidden: h},
			SiteRead{Site: "g", Dirs: []string{"/srv/sites/g/public"}},
		)
		in.hidden = EdgeHidden{Extra: []string{pattern}}
		profile := in.render()
		compiles(t, profile)
		if !readable(workerRules(t, profile), "/srv/sites/g/public/index.html") {
			t.Fatalf("site g lost its root:\n%s", profile)
		}
	})
}

func TestProfileStartsContainersOfThePreviousPanel(t *testing.T) {
	_, master, _ := strings.Cut(testProfileInput().render(), "profile "+ProfileName+" ")
	master, _, _ = strings.Cut(master, "profile ")
	for _, exec := range []string{NginxBinary + " mrix,", "/usr/bin/rm mrix,"} {
		if !strings.Contains(master, exec) {
			t.Fatalf("master profile lacks %q: an edge created with `sh -c \"rm ... && exec nginx\"` cannot start after an upgrade", exec)
		}
	}
}
