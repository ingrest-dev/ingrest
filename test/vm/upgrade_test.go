//go:build vm

package vm

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
)

func buildAt(t *testing.T, commit string) string {
	t.Helper()
	dir := t.TempDir()
	run := func(where, name string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), name, args...)
		cmd.Dir = where
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
	}
	run("../..", "sh", "-c", "git archive "+commit+" | tar -x -C "+dir)
	run("../..", "cp", "-r", "web/dist/.", filepath.Join(dir, "web/dist"))
	binary := filepath.Join(dir, "ingrest-base")
	run(dir, "go", "build", "-o", binary, "./cmd/ingrest")
	return binary
}

func lastRelease(t *testing.T) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "git", "-C", "../..", "describe", "--tags", "--abbrev=0", "--match", "v[0-9]*", "HEAD^").Output()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && (strings.Contains(string(exit.Stderr), "No tags can describe") || strings.Contains(string(exit.Stderr), "No names found")) {
		t.Skipf("no earlier release to upgrade from: %s", strings.TrimSpace(string(exit.Stderr)))
	}
	if err != nil {
		t.Fatalf("git describe: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func TestUpgrade(t *testing.T) {
	const site = "http://upgrade.test.lan/"
	commit := os.Getenv("VM_BASE_COMMIT")
	if commit == "" {
		commit = lastRelease(t)
	}
	base := buildAt(t, commit)
	h := Ready(t)
	h.InstallBinary(t, base)
	h.Job(t, "POST", "/webserver/deploy", nil)
	var created struct {
		Site struct {
			ID string `json:"id"`
		} `json:"site"`
	}
	h.API(t, "POST", "/sites", map[string]any{
		"name": "upgrade",
		"type": "static",
		"spec": map[string]any{"domains": []string{"upgrade.test.lan"}, "root": "public"},
	}, &created)
	h.WriteFile(t, "/srv/sites/upgrade/public/index.html", "upgrade-ok\n")
	var paused struct {
		Site struct {
			ID string `json:"id"`
		} `json:"site"`
	}
	h.API(t, "POST", "/sites", map[string]any{
		"name": "paused",
		"type": "static",
		"spec": map[string]any{"domains": []string{"paused.test.lan"}, "root": "public", "maintenance": true},
	}, &paused)

	check := func() {
		t.Helper()
		res := h.Outside(t, site)
		if res.Status != http.StatusOK || !strings.Contains(res.Body, "upgrade-ok") {
			t.Fatalf("site: %d %q", res.Status, res.Body)
		}
		missing := h.Outside(t, site+"zz-missing")
		if missing.Status != http.StatusNotFound {
			t.Fatalf("missing page: %d", missing.Status)
		}
		stopped := h.Outside(t, "http://paused.test.lan/")
		if stopped.Status != http.StatusServiceUnavailable || stopped.Body == "" {
			t.Fatalf("maintenance page: %d %q", stopped.Status, stopped.Body)
		}
	}
	check()
	stub := h.Outside(t, site+"zz-missing").Body

	h.Put(t, env(t, "VM_BINARY"), "/root/ingrest")
	h.Run(t, "install -m755 /root/ingrest /opt/ingrest/bin/ingrest && systemctl restart ingrest")
	h.waitAPI(t, 2*time.Minute)
	check()

	want := "0"
	for _, v := range store.Migrations() {
		want += "," + strconv.FormatInt(v, 10)
	}
	if out := h.Run(t, "command -v sqlite3 >/dev/null || { apt-get update -q >/dev/null && DEBIAN_FRONTEND=noninteractive apt-get install -y -q sqlite3 >/dev/null; } && sqlite3 /opt/ingrest/data/ingrest.db 'SELECT group_concat(version_id ORDER BY version_id) FROM goose_db_version'"); strings.TrimSpace(out) != want {
		t.Fatalf("goose versions after the upgrade: %q, want %q", out, want)
	}

	h.pinLocalEdge(t)
	h.Job(t, "POST", "/webserver/deploy", nil)
	check()
	after := h.Outside(t, site+"zz-missing")
	if after.Body == "" || (stub != "" && !strings.Contains(after.Body, "404")) {
		t.Fatalf("stub page after the upgrade: %q", after.Body)
	}

	h.API(t, "PUT", "/shield/sites/"+created.Site.ID, map[string]string{"mode": "on"}, nil)
	check()
	h.Run(t, "ingrest doctor")
}
