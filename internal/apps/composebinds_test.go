package apps

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/jobs"
)

const bindsYAML = `services:
  web:
    build: .
  api:
    image: ghcr.io/acme/api:1
    volumes:
      - ./data:/data
`

func (r *composeRig) replaceWithLink(t *testing.T, rel string) string {
	t.Helper()
	outside := t.TempDir()
	if err := os.RemoveAll(r.shared(rel)); err != nil {
		t.Error(err)
	}
	if err := os.Symlink(outside, r.shared(rel)); err != nil {
		t.Error(err)
	}
	return outside
}

func (r *composeRig) mounted(source string) bool {
	r.docker.mu.Lock()
	defer r.docker.mu.Unlock()
	for _, c := range r.docker.byID {
		for _, m := range c.Mounts {
			if c.Running && m.Source == source {
				return true
			}
		}
	}
	return false
}

func TestComposeRollbackChecksSharedFolders(t *testing.T) {
	t.Parallel()
	r := newComposeRig(t)
	narrow := r.seedCompose(t, "1-aaaaaaa", map[string]string{"compose.yml": strings.Replace(bindsYAML, "./data:", "./data/sub:", 1), "data/sub/seed": "one"})
	wide := r.seedCompose(t, "2-bbbbbbb", map[string]string{"compose.yml": bindsYAML})

	_, j := r.deployFrom(t, narrow.ID)
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("deploy: %s", r.logs(t, j.ID))
	}
	live := r.row(t).CurrentRelease

	deaf := func(on bool) {
		r.docker.mu.Lock()
		r.docker.deaf = on
		r.docker.mu.Unlock()
	}
	deaf(true)
	_, j = r.deployFrom(t, wide.ID)
	deaf(false)
	if j.Status != jobs.StatusFailed || r.row(t).CurrentRelease != live || !r.mounted(r.shared("data/sub")) {
		t.Fatalf("a failed deploy with plain folders did not roll back: %s", r.logs(t, j.ID))
	}

	deaf(true)
	r.compose.onUp = func() {
		r.compose.onUp = nil
		r.replaceWithLink(t, "data/sub")
	}
	_, j = r.deployFrom(t, wide.ID)
	deaf(false)
	if j.Status != jobs.StatusFailed {
		t.Fatalf("deploy: %s", j.Status)
	}
	if r.mounted(r.shared("data/sub")) || !strings.Contains(r.logs(t, j.ID), "is a symlink") {
		t.Fatalf("the rollback mounted a replaced folder: %s", r.logs(t, j.ID))
	}
	if err := r.svc.restoreLive(t.Context(), cur(t, r, r.row(t))); !errors.Is(err, errBindLink) || r.mounted(r.shared("data/sub")) {
		t.Fatalf("the restore mounted a replaced folder: %v", err)
	}

	if err := os.Remove(r.shared("data/sub")); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.restoreLive(t.Context(), cur(t, r, r.row(t))); err != nil || !r.mounted(r.shared("data/sub")) {
		t.Fatalf("restore after the folder is back: %v", err)
	}
}

func TestComposeDeployStopsWritersFirst(t *testing.T) {
	t.Parallel()
	r := newComposeRig(t)
	wide := r.seedCompose(t, "1-aaaaaaa", map[string]string{"compose.yml": bindsYAML, "data/sub/seed": "one"})
	narrow := r.seedCompose(t, "2-bbbbbbb", map[string]string{"compose.yml": strings.Replace(bindsYAML, "./data:", "./data/sub:", 1)})
	_, j := r.deployFrom(t, wide.ID)
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("deploy: %s", r.logs(t, j.ID))
	}
	live := r.row(t).CurrentRelease

	r.docker.mu.Lock()
	r.docker.onStop = func(string) { r.replaceWithLink(t, "data/sub") }
	r.docker.mu.Unlock()
	_, j = r.deployFrom(t, narrow.ID)
	if j.Status != jobs.StatusFailed || r.mounted(r.shared("data/sub")) {
		t.Fatalf("deploy over a replaced folder: %s %s", j.Status, r.logs(t, j.ID))
	}
	if r.row(t).CurrentRelease != live || !r.mounted(r.shared("data")) {
		t.Fatalf("the live release did not start again: %s", r.logs(t, j.ID))
	}

	var stopped []string
	r.docker.mu.Lock()
	r.docker.onStop = func(name string) { stopped = append(stopped, name) }
	r.docker.mu.Unlock()
	if err := os.Remove(r.shared("data/sub")); err != nil {
		t.Fatal(err)
	}
	_, j = r.deployFrom(t, narrow.ID)
	if j.Status != jobs.StatusSucceeded || !r.mounted(r.shared("data/sub")) {
		t.Fatalf("deploy with a plain folder: %s", r.logs(t, j.ID))
	}
	if len(stopped) != 1 || stopped[0] != "ingrest-app-shop-api-1" {
		t.Fatalf("stopped %v", stopped)
	}
	again := r.seedCompose(t, "3-ccccccc", map[string]string{"compose.yml": strings.Replace(bindsYAML, "./data:", "./data/sub:", 1)})
	_, j = r.deployFrom(t, again.ID)
	if j.Status != jobs.StatusSucceeded || len(stopped) != 1 {
		t.Fatalf("a deploy of the same layout stopped containers: %v %s", stopped, r.logs(t, j.ID))
	}
}

func TestFailedComposeDeployStartsStoppedWriters(t *testing.T) {
	t.Parallel()
	r := newComposeRig(t)
	spec := r.app.Spec
	spec.Run.AutoRollback = false
	if _, err := r.svc.Update(t.Context(), r.app.ID, AppInput{Name: "shop", Spec: spec}); err != nil {
		t.Fatal(err)
	}
	wide := r.seedCompose(t, "1-aaaaaaa", map[string]string{"compose.yml": bindsYAML, "data/sub/seed": "one"})
	narrow := r.seedCompose(t, "2-bbbbbbb", map[string]string{"compose.yml": strings.Replace(bindsYAML, "./data:", "./data/sub:", 1)})
	_, j := r.deployFrom(t, wide.ID)
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("deploy: %s", r.logs(t, j.ID))
	}
	stops := 0
	r.docker.mu.Lock()
	r.docker.onStop = func(string) { stops++ }
	r.docker.mu.Unlock()
	r.compose.upErr = errors.New("compose failed early")
	_, j = r.deployFrom(t, narrow.ID)
	if j.Status != jobs.StatusFailed || stops != 1 {
		t.Fatalf("deploy: %s, %d stops: %s", j.Status, stops, r.logs(t, j.ID))
	}
	if !r.mounted(r.shared("data")) {
		t.Fatalf("a container of the live release stays off after a failed deploy: %s", r.logs(t, j.ID))
	}
}

func TestCheckBinds(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	shared, code := filepath.Join(base, "shared"), filepath.Join(base, "releases", "1")
	for _, d := range []string{filepath.Join(shared, "data", "real"), filepath.Join(code, "conf")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		filepath.Join(shared, "data", "link"): "real",
		filepath.Join(code, "current"):        "conf",
		filepath.Join(code, "away"):           base,
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	file := func(source string) []byte {
		return []byte("services:\n  web:\n    volumes:\n      - type: bind\n        source: " + source + "\n        target: /x\n")
	}
	for source, ok := range map[string]bool{
		filepath.Join(shared, "data", "real"):       true,
		filepath.Join(shared, "data", "new"):        true,
		filepath.Join(shared, "data", "link"):       false,
		filepath.Join(shared, "data", "link", "in"): false,
		filepath.Join(code, "current"):              true,
		filepath.Join(code, "missing"):              true,
		filepath.Join(code, "away"):                 false,
		"/srv/other":                                true,
	} {
		paths, err := bindSources(file(source))
		if err != nil || len(paths) != 1 {
			t.Fatalf("%s: %v %v", source, paths, err)
		}
		if err := checkBinds(shared, code, paths); (err == nil) != ok {
			t.Errorf("%s: ok %v, got %v", source, ok, err)
		}
	}
	paths, err := bindSources([]byte("secrets:\n  a:\n    file: /r/a$$b\nconfigs:\n  c:\n    file: /r/c\nvolumes:\n  v:\n    driver_opts:\n      device: /r/v\nservices:\n  w:\n    label_file: [/r/l]\n"))
	if err != nil || strings.Join(paths, " ") != "/r/a$b /r/c /r/l /r/v" {
		t.Fatalf("%v %v", paths, err)
	}
}
