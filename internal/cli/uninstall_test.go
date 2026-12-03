package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/engine"
)

func TestRemoveExcept(t *testing.T) {
	root := filepath.Join(t.TempDir(), "data")
	files := []string{
		"ingrest.db",
		"tools/restic",
		"postgres/a/dumps/shop.dump",
		"backups/stage/x/manifest.json",
		"backups/safety/config",
		"backups/ingrest-1.tar.gz",
		"sites/web/index.html",
	}
	for _, f := range files {
		p := filepath.Join(root, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keep := []string{
		filepath.Join(root, "postgres"),
		filepath.Join(root, "backups/safety"),
		filepath.Join(root, "backups/ingrest-1.tar.gz"),
		filepath.Join(root, "sites") + "/",
	}
	kept, err := removeExcept(root, keep)
	if err != nil || !kept {
		t.Fatalf("kept=%v err=%v", kept, err)
	}
	var left []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			left = append(left, rel)
		}
		return nil
	})
	slices.Sort(left)
	want := []string{"backups/ingrest-1.tar.gz", "backups/safety/config", "postgres/a/dumps/shop.dump", "sites/web/index.html"}
	if !slices.Equal(left, want) {
		t.Fatalf("left %v, want %v", left, want)
	}
	other := filepath.Join(t.TempDir(), "cache")
	_ = os.MkdirAll(filepath.Join(other, "edge"), 0o700)
	if kept, err := removeExcept(other, keep); err != nil || kept {
		t.Fatalf("kept=%v err=%v", kept, err)
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Fatalf("cache dir still there: %v", err)
	}
}

func TestSafeRoot(t *testing.T) {
	for p, want := range map[string]bool{
		"/opt/ingrest/data": true,
		"/opt/ingrest/etc":  true,
		"/var/lib":          false,
		"/srv":              false,
		"/":                 false,
		"relative/dir":      false,
		"/opt/ingrest/etc/": false,
		"/opt":              false,
		"/opt/ingrest":      true,
	} {
		if got := safeRoot(p); got != want {
			t.Errorf("safeRoot(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestDetachedEdgeText(t *testing.T) {
	edgeBinary := "/opt/ingrest/edge/bin/ingrest"
	unit := []byte("[Service]\nExecStart=/usr/local/bin/ingrest edge-proxy --listen /run/ingrest-edge/docker-ro.sock --upstream /run/docker.sock --gid 989\n")
	got := string(proxyExec.ReplaceAll(unit, []byte("ExecStart="+edgeBinary+" edge-proxy ")))
	if w := (&webEdge{paths: edge.Paths{Edge: "/opt/ingrest/edge"}}); w.binary() != edgeBinary {
		t.Fatal(w.binary())
	}
	if !strings.Contains(got, "ExecStart="+edgeBinary+" edge-proxy --listen /run/ingrest-edge/docker-ro.sock --upstream /run/docker.sock --gid 989") {
		t.Fatal(got)
	}
	w := &webEdge{
		runtime: engine.Docker,
		socket:  "/run/docker.sock",
		paths:   edge.Paths{Edge: "/opt/ingrest/edge", Conf: "/opt/ingrest/edge/conf", Logs: "/opt/ingrest/edge/logs"},
		certs:   []edgeCert{{name: "shop", domains: "shop.example.com", source: "acme", expires: "2026-12-01"}},
	}
	text := edgeReadmeText(w)
	for _, want := range []string{"2026-12-01  shop (acme): shop.example.com", "docker kill -s HUP ingrest-edge", "docker rm -f ingrest-edge", "rm -r /opt/ingrest/edge", "Binary      " + edgeBinary} {
		if !strings.Contains(text, want) {
			t.Fatalf("README lacks %q:\n%s", want, text)
		}
	}
}
