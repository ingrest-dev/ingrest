package upstream

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const root = "../.."

var (
	urlRe   = regexp.MustCompile(`https?://([a-zA-Z0-9-]+(?:\.[a-zA-Z0-9-]+)*\.[a-zA-Z]{2,})`)
	imageRe = regexp.MustCompile(`^(?:[a-z0-9-]+\.)+[a-z]{2,}(?::[0-9]+)?/[a-z0-9._/-]+(?::[A-Za-z0-9_][A-Za-z0-9._-]*(?:@sha256:[0-9a-f]{64})?|@sha256:[0-9a-f]{64})$`)
)

var allowed = map[string][]string{
	"internal/apps/github.go":             {"github.com"},
	"internal/apps/lfs.go":                {"git-lfs.github.com"},
	"internal/apps/model.go":              {"github.com"},
	"internal/apps/status.go":             {"bitbucket.org"},
	"internal/backups/model.go":           {"s3.eu-central-1.amazonaws.com"},
	"internal/backups/providers.go":       {"*"},
	"internal/certs/dns.go":               {"go-acme.github.io"},
	"internal/firewall/trusted.go":        {"www.spamhaus.org", "iplists.firehol.org", "check.torproject.org"},
	"internal/notices/notices.go":         {"github.com"},
	"internal/registries/dockerconfig.go": {"index.docker.io"},
	"internal/runtimes/engine.go":         {"mirror.gcr.io"},
	"internal/server/spa.go":              {"github.com"},
	"internal/vulns/osv.go":               {"osv.dev"},
	"internal/vulns/trivy.go":             {"index.docker.io"},
}

func external(s string) []string {
	var hosts []string
	for _, m := range urlRe.FindAllStringSubmatch(s, -1) {
		hosts = append(hosts, strings.ToLower(m[1]))
	}
	if imageRe.MatchString(s) {
		host, _, _ := strings.Cut(s, "/")
		hosts = append(hosts, host)
	}
	out := hosts[:0]
	for _, h := range hosts {
		if h != "example.com" && !strings.HasSuffix(h, ".example.com") && !strings.HasSuffix(h, ".invalid") && !strings.HasSuffix(h, ".test") {
			out = append(out, h)
		}
	}
	return out
}

func literals(t *testing.T, path string) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.Field:
			n.Tag = nil
		case *ast.BasicLit:
			if n.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(n.Value)
			if err != nil {
				t.Fatal(err)
			}
			out[fset.Position(n.Pos()).String()] = s
		}
		return true
	})
	return out
}

func TestExternalAddressesLiveHere(t *testing.T) {
	used := map[string]bool{}
	files := 0
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "testdata" {
				return fs.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if strings.HasPrefix(rel, "internal/upstream/") {
				return nil
			}
			files++
			for pos, s := range literals(t, path) {
				for _, host := range external(s) {
					ok := false
					for _, a := range allowed[rel] {
						if a == "*" || a == host {
							used[rel+" "+a], ok = true, true
						}
					}
					if !ok {
						t.Errorf("%s: %q: keep addresses the panel fetches from in internal/upstream; links and examples go to allowed in this test", strings.TrimPrefix(pos, root+"/"), s)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 100 {
		t.Fatalf("walked only %d files", files)
	}
	for file, hosts := range allowed {
		for _, h := range hosts {
			if !used[file+" "+h] {
				t.Errorf("%s no longer mentions %s, drop it from allowed", file, h)
			}
		}
	}
}

func TestExternalFindsAddresses(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("a", 64)
	for s, want := range map[string]string{
		"https://github.com/a/b":             "github.com",
		"see https://Lists.Blocklist.de/all": "lists.blocklist.de",
		"ghcr.io/a/b:1.2":                    "ghcr.io",
		"quay.io/a/b" + digest:               "quay.io",
		"ghcr.io/a/b:1.2" + digest:           "ghcr.io",
		"https://panel.example.com":          "",
		"http://127.0.0.1:8080/x":            "",
		"http://localhost/x":                 "",
		"application/json":                   "",
		"docker.io/":                         "",
	} {
		if got := strings.Join(external(s), ","); got != want {
			t.Errorf("external(%q) = %q, want %q", s, got, want)
		}
	}
}

func TestInstallScriptUsesTheSameReleases(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(root, "scripts/install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"REPO=\"" + strings.TrimPrefix(PanelRepo, GitHub+"/") + "\"\n",
		"dl=\"" + GitHub + "/$REPO/releases/download\"\n",
		"\"$dl/channels/stable.json\"",
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("scripts/install.sh has no %s", want)
		}
	}
}
