package apps

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/distribution/reference"
	"go.yaml.in/yaml/v3"

	"github.com/ingrest-dev/ingrest/internal/compose"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type fakeComposeService struct {
	Image         string            `yaml:"image"`
	ContainerName string            `yaml:"container_name"`
	Labels        map[string]string `yaml:"labels"`
	Environment   map[string]string `yaml:"environment"`
	Ports         []struct {
		HostIP    string `yaml:"host_ip"`
		Published string `yaml:"published"`
		Target    int    `yaml:"target"`
	} `yaml:"ports"`
	Volumes []struct {
		Type     string `yaml:"type"`
		Source   string `yaml:"source"`
		Target   string `yaml:"target"`
		ReadOnly bool   `yaml:"read_only"`
	} `yaml:"volumes"`
}

type fakeComposeFile struct {
	Services map[string]fakeComposeService `yaml:"services"`
}

type fakeCompose struct {
	upErr error
	d     *fakeDocker
	mu    sync.Mutex
	calls []string
	last  map[string][]byte
	onUp  func()
}

func (c *fakeCompose) Run(_ context.Context, inv compose.Invocation) error {
	c.mu.Lock()
	c.calls = append(c.calls, strings.Join(inv.Args, " "))
	if c.last == nil {
		c.last = map[string][]byte{}
	}
	c.mu.Unlock()
	switch inv.Args[0] {
	case "up":
		c.mu.Lock()
		c.last[inv.Project] = inv.Stdin
		c.mu.Unlock()
		var f fakeComposeFile
		if err := yaml.Unmarshal(inv.Stdin, &f); err != nil {
			return err
		}
		if name := c.d.leftover(inv.Project); name != "" {
			return fmt.Errorf("container %s of an interrupted recreate holds the service", name)
		}
		if err := c.upErr; err != nil {
			c.upErr = nil
			return err
		}
		if err := c.d.composeUp(inv.Project, f); err != nil {
			return err
		}
		if c.onUp != nil {
			c.onUp()
		}
		return nil
	case "down":
		return c.d.composeUp(inv.Project, fakeComposeFile{})
	case "logs":
		_, _ = fmt.Fprintln(inv.Out, "web-1 | boom")
		return nil
	}
	return fmt.Errorf("unexpected compose call %v", inv.Args)
}

func (c *fakeCompose) count(prefix string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, call := range c.calls {
		if strings.HasPrefix(call, prefix) {
			n++
		}
	}
	return n
}

const composeProjectLabel = "com.docker.compose.project"

var recreateCopy = regexp.MustCompile(`^[0-9a-f]{12}_`)

func (f *fakeDocker) leftover(project string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.byID {
		if c.Labels[composeProjectLabel] == project && recreateCopy.MatchString(c.Name) {
			return c.Name
		}
	}
	return ""
}

func (f *fakeDocker) interruptRecreate(t *testing.T, project, service string, keepOld bool) string {
	t.Helper()
	orig := project + "-" + service + "-1"
	old := f.get(orig)
	if old == nil {
		t.Fatalf("no %s to recreate", orig)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if old.ln != nil {
		_ = old.ln.Close()
		old.ln = nil
	}
	old.Running = false
	if !keepOld {
		delete(f.byID, old.ID)
	}
	f.seq++
	name := fmt.Sprintf("%012x_%s", f.seq, orig)
	labels := maps.Clone(old.Labels)
	labels[compose.LabelReplace] = orig
	f.byID[fmt.Sprintf("c%04d", f.seq)] = &fakeContainer{ID: fmt.Sprintf("c%04d", f.seq), Name: name, Labels: labels, Created: true, Born: time.Now().Add(-time.Hour).Unix(), Image: old.Image}
	return name
}

func (f *fakeDocker) composeUp(project string, file fakeComposeFile) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	want := map[string]bool{}
	for _, name := range slices.Sorted(mapsKeys(file.Services)) {
		svc := file.Services[name]
		cname := svc.ContainerName
		if cname == "" {
			cname = project + "-" + name + "-1"
		}
		want[cname] = true
		raw, _ := yaml.Marshal(svc)
		if old := f.find(cname); old != nil {
			if old.Config == string(raw) && old.Running {
				continue
			}
			if old.ln != nil {
				_ = old.ln.Close()
			}
			delete(f.byID, old.ID)
			f.removed = append(f.removed, old.Name)
		}
		f.seq++
		labels := map[string]string{composeProjectLabel: project, "com.docker.compose.service": name, compose.LabelNumber: "1"}
		for k, v := range svc.Labels {
			labels[k] = v
		}
		c := &fakeContainer{ID: fmt.Sprintf("c%04d", f.seq), Name: cname, Labels: labels, Running: true, Image: svc.Image, Config: string(raw)}
		for _, v := range svc.Volumes {
			c.Mounts = append(c.Mounts, fakeMount{Type: v.Type, Source: v.Source, Target: v.Target, ReadOnly: v.ReadOnly})
		}
		if len(svc.Ports) > 0 {
			c.Port, _ = strconv.Atoi(svc.Ports[0].Published)
			if err := f.listen(c); err != nil {
				return err
			}
		}
		f.byID[c.ID] = c
	}
	for id, c := range f.byID {
		if c.Labels[composeProjectLabel] == project && !want[c.Name] {
			if c.ln != nil {
				_ = c.ln.Close()
			}
			delete(f.byID, id)
			f.removed = append(f.removed, c.Name)
		}
	}
	return nil
}

func mapsKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func (f *fakeDocker) stopAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.byID {
		c.Running = false
		if c.ln != nil {
			_ = c.ln.Close()
			c.ln = nil
		}
	}
}

const composeYAML = `services:
  web:
    build: .
    user: "1000:1000"
    volumes:
      - .:/app:ro
      - ./conf:/conf:ro
  api:
    image: ghcr.io/acme/api:1
    environment:
      MODE: ${MODE}
      PRICE: $$5
    volumes:
      - ./data:/data
  dev:
    image: ghcr.io/acme/dev:1
    profiles: [dev]
`

type composeRig struct {
	*deployRig
	compose *fakeCompose
	routes  []SiteRoute
}

func newComposeRig(t *testing.T) *composeRig {
	t.Helper()
	r := &composeRig{}
	r.deployRig = newDeployRig(t, func(sp *AppSpec) {
		sp.Build = AppBuild{Builder: BuilderCompose, Compose: "compose.yml"}
		sp.Run = AppRun{Service: "web", Port: 8080, Domain: "shop.example.com", Keep: 2, HealthTimeout: 1, AutoRollback: true, Routes: []AppRoute{{Path: "/api/", Service: "api", Port: 9000}}}
	})
	r.compose = &fakeCompose{d: r.docker}
	r.svc.deps.Compose = r.compose
	r.svc.deps.AppsRoot = filepath.Join(t.TempDir(), "apps")
	r.svc.deps.EnsureSite = func(_ context.Context, _ string, ref SiteRef) (string, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.siteErr != nil {
			return "", r.siteErr
		}
		r.site, r.routes = ref.Address, ref.Routes
		return "site-1", nil
	}
	value := "prod"
	if _, err := r.svc.Update(t.Context(), r.app.ID, AppInput{Name: "shop", Spec: r.app.Spec, Env: []AppEnvInput{{Key: "MODE", Value: &value, Scope: "both"}}}); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *composeRig) seedCompose(t *testing.T, tag string, files map[string]string) db.AppRelease {
	t.Helper()
	code := filepath.Join(r.svc.deps.AppsRoot, "shop", "releases", tag)
	for name, body := range files {
		p := filepath.Join(code, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	source := filepath.Join(r.svc.deps.Data, "apps", r.app.ID, "source", tag)
	var all []string
	for name := range files {
		all = append(all, filepath.Join(code, name))
	}
	if err := snapshotSource(code, source, all); err != nil {
		t.Fatal(err)
	}
	web := "ingrest-app/shop-web:" + tag
	r.docker.mu.Lock()
	if r.docker.refs == nil {
		r.docker.refs = map[string]bool{}
	}
	r.docker.refs[web] = true
	r.docker.mu.Unlock()
	m := composeMeta{Project: ComposeProject("shop"), Code: code, Source: source, Dir: code, File: "compose.yml", Images: map[string]string{"web": web, "api": "ghcr.io/acme/api@sha256:" + strings.Repeat("a", 64), "dev": "ghcr.io/acme/dev@sha256:" + strings.Repeat("b", 64)}, Built: []string{web}}
	dir := filepath.Join(r.svc.deps.Data, "apps", r.app.ID, "compose", "seed-"+tag)
	if err := writeComposeRelease(dir, m, nil); err != nil {
		t.Fatal(err)
	}
	return r.seedRelease(t, "", dir)
}

func (r *composeRig) deployFrom(t *testing.T, from string) (db.AppRelease, *jobs.Job) {
	t.Helper()
	r.seed = from
	rel, j := r.deploy(t)
	got, err := r.svc.deps.Store.Q.GetAppRelease(t.Context(), rel.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got, j
}

func (r *composeRig) shared(rel string) string {
	return filepath.Join(r.svc.deps.AppsRoot, "shop", "shared", rel)
}

func (r *composeRig) check(t *testing.T, step string) {
	t.Helper()
	ctx := t.Context()
	a := r.row(t)
	rels, err := r.svc.deps.Store.Q.ListAppReleases(ctx, db.ListAppReleasesParams{AppID: a.ID, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range rels {
		if activeStatus(rel.Status) {
			t.Fatalf("%s: release #%d is stuck in %s", step, rel.Seq, rel.Status)
		}
		if rel.Pruned != 0 && rel.Path != "" && strings.Contains(rel.Path, string(os.PathSeparator)+"compose"+string(os.PathSeparator)) {
			if _, err := os.Stat(rel.Path); err == nil && rel.Path != cur(t, r, a).Path {
				t.Fatalf("%s: pruned release #%d kept %s", step, rel.Seq, rel.Path)
			}
		}
	}
	running := r.docker.running(a.ID)
	slices.Sort(running)
	want := []string{"ingrest-app-shop-api-1", "ingrest-app-shop-web-1"}
	if !slices.Equal(running, want) {
		t.Fatalf("%s: running %v", step, running)
	}
	c := cur(t, r, a)
	if c.Status != "succeeded" || c.Container != "ingrest-app-shop-web-1" {
		t.Fatalf("%s: live release #%d %s %s", step, c.Seq, c.Status, c.Container)
	}
	m, file, err := readComposeMeta(c.Path)
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	r.svc.ports.mu.Lock()
	for k, p := range m.Ports {
		if r.svc.ports.taken[p] {
			t.Errorf("%s: port %d of %s is still reserved after the deploy", step, p, k)
		}
	}
	r.svc.ports.mu.Unlock()
	if _, err := os.Stat(m.Code); err != nil {
		t.Fatalf("%s: code of the live release: %v", step, err)
	}
	r.compose.mu.Lock()
	up := r.compose.last["ingrest-app-shop"]
	r.compose.mu.Unlock()
	if !bytes.Equal(up, file) {
		t.Fatalf("%s: the running project is not the live release #%d", step, c.Seq)
	}
	if strings.Contains(string(file), "privileged") {
		t.Fatalf("%s: the rendered file took a change made inside the release folder", step)
	}
	var f fakeComposeFile
	if err := yaml.Unmarshal(file, &f); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Services["dev"]; ok {
		t.Fatalf("%s: a service outside the profiles was rendered", step)
	}
	web, api := f.Services["web"], f.Services["api"]
	if web.Image != m.Images["web"] || api.Image != m.Images["api"] || !strings.Contains(api.Image, "@sha256:") {
		t.Fatalf("%s: images %s %s", step, web.Image, api.Image)
	}
	if api.Environment["MODE"] != "prod" || api.Environment["PRICE"] != "$$5" {
		t.Fatalf("%s: environment %v", step, api.Environment)
	}
	mounts := map[string]string{}
	for _, v := range web.Volumes {
		mounts[v.Target] = v.Source
	}
	for _, v := range api.Volumes {
		mounts["api:"+v.Target] = v.Source
	}
	if mounts["/app"] != m.Code || mounts["/conf"] != filepath.Join(m.Code, "conf") || mounts["/app/data"] != r.shared("data") || mounts["api:/data"] != r.shared("data") {
		t.Fatalf("%s: mounts %v", step, mounts)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.site != c.Address || len(r.routes) != 1 || r.routes[0].Path != "/api/" || r.routes[0].Address == c.Address || r.routes[0].Address == "" {
		t.Fatalf("%s: site %s routes %v, live %s", step, r.site, r.routes, c.Address)
	}
}

func cur(t *testing.T, r *composeRig, a db.App) db.AppRelease {
	t.Helper()
	c, err := r.svc.deps.Store.Q.GetAppRelease(t.Context(), a.CurrentRelease)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestComposeStateSequence(t *testing.T) {
	t.Parallel()
	r := newComposeRig(t)
	a := r.seedCompose(t, "1-aaaaaaa", map[string]string{"compose.yml": composeYAML, "conf/app.conf": "a", "data/seed": "one"})
	b := r.seedCompose(t, "2-bbbbbbb", map[string]string{"compose.yml": composeYAML, "conf/app.conf": "b", "data/seed": "two", "data/new": "x"})

	relA, j := r.deployFrom(t, a.ID)
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("deploy a: %s %s", j.Status, r.logs(t, j.ID))
	}
	r.check(t, "deploy a")
	if got, _ := os.ReadFile(r.shared("data/seed")); string(got) != "one" {
		t.Fatalf("seed %q", got)
	}
	if err := os.WriteFile(r.shared("data/upload"), []byte("kept"), 0o644); err != nil {
		t.Fatal(err)
	}
	apiBefore := r.docker.get("ingrest-app-shop-api-1").ID

	relB, j := r.deployFrom(t, b.ID)
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("deploy b: %s %s", j.Status, r.logs(t, j.ID))
	}
	r.check(t, "deploy b")
	if got, _ := os.ReadFile(r.shared("data/upload")); string(got) != "kept" {
		t.Fatal("shared data lost on deploy")
	}
	if got, _ := os.ReadFile(r.shared("data/seed")); string(got) != "one" {
		t.Fatal("a release overwrote shared data")
	}
	if r.docker.get("ingrest-app-shop-api-1").ID != apiBefore {
		t.Fatal("an unchanged service was recreated")
	}

	evil := strings.Replace(composeYAML, "  api:\n", "  api:\n    privileged: true\n", 1)
	if err := os.WriteFile(filepath.Join(r.svc.deps.AppsRoot, "shop", "releases", "1-aaaaaaa", "compose.yml"), []byte(evil), 0o644); err != nil {
		t.Fatal(err)
	}
	_, j = r.deployFrom(t, relA.ID)
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("rollback: %s %s", j.Status, r.logs(t, j.ID))
	}
	r.check(t, "rollback to a")
	m, _, _ := readComposeMeta(cur(t, r, r.row(t)).Path)
	if !strings.HasSuffix(m.Code, "1-aaaaaaa") {
		t.Fatalf("rollback runs %s", m.Code)
	}

	r.docker.stopAll()
	release, ok := r.svc.runner.TryHold("app:" + r.row(t).ID)
	if !ok {
		t.Fatal("the app is still held after its deploy")
	}
	before := r.compose.count("up")
	if held, err := r.svc.restoreHeld(t.Context(), cur(t, r, r.row(t))); held || err != nil || r.compose.count("up") != before {
		t.Fatalf("a restore ran beside a job of the app: %v %v", held, err)
	}
	release()
	if held, err := r.svc.restoreHeld(t.Context(), cur(t, r, r.row(t))); !held || err != nil {
		t.Fatalf("restore after the job: %v %v", held, err)
	}
	r.check(t, "restore after the job")
	if release, ok = r.svc.runner.TryHold("app:" + r.row(t).ID); !ok {
		t.Fatal("the restore kept the app held")
	}
	release()

	r.docker.stopAll()
	if err := r.svc.restoreLive(t.Context(), cur(t, r, r.row(t))); err != nil {
		t.Fatal(err)
	}
	r.check(t, "restart")

	live := r.row(t).CurrentRelease
	r.docker.mu.Lock()
	r.docker.deaf = true
	r.docker.mu.Unlock()
	ups := r.compose.count("up")
	r.seed = relB.ID
	_, j = r.deploy(t)
	r.docker.mu.Lock()
	r.docker.deaf = false
	r.docker.mu.Unlock()
	if j.Status != jobs.StatusFailed || r.row(t).CurrentRelease != live {
		t.Fatalf("failing b: %s, live %s", j.Status, r.row(t).CurrentRelease)
	}
	if r.compose.count("up") != ups+2 || r.compose.count("logs") == 0 || !strings.Contains(r.logs(t, j.ID), "boom") {
		t.Fatalf("auto rollback: %v", r.compose.calls)
	}
	r.docker.stopAll()
	if err := r.svc.restoreLive(t.Context(), cur(t, r, r.row(t))); err != nil {
		t.Fatal(err)
	}
	r.check(t, "after auto rollback")

	for _, step := range []struct {
		name string
		fail func() func()
	}{
		{"edge refuses the site", func() func() {
			r.siteErr = errors.New("edge refused")
			return func() { r.siteErr = nil }
		}},
		{"commit fails", func() func() {
			if _, err := r.svc.deps.Store.DB.ExecContext(t.Context(), `CREATE TRIGGER no_commit BEFORE UPDATE OF current_release ON apps BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
				t.Fatal(err)
			}
			return func() { _, _ = r.svc.deps.Store.DB.ExecContext(t.Context(), `DROP TRIGGER no_commit`) }
		}},
	} {
		live := r.row(t).CurrentRelease
		target := relB.ID
		if live == relB.ID {
			target = relA.ID
		}
		undo := step.fail()
		_, j = r.deployFrom(t, target)
		undo()
		if j.Status != jobs.StatusFailed || r.row(t).CurrentRelease != live {
			t.Fatalf("%s: %s, live %s", step.name, j.Status, r.row(t).CurrentRelease)
		}
		r.check(t, step.name)
	}

	other := relB.ID
	for i := range 3 {
		was := r.row(t).CurrentRelease
		_, j = r.deployFrom(t, other)
		other = was
		if j.Status != jobs.StatusSucceeded {
			t.Fatalf("redeploy %d: %s", i, r.logs(t, j.ID))
		}
		r.check(t, fmt.Sprintf("redeploy %d", i))
	}
	dirs, _ := filepath.Glob(filepath.Join(r.svc.deps.Data, "apps", r.app.ID, "compose", "*"))
	if len(dirs) > 4 {
		t.Fatalf("rendered dirs pile up: %v", dirs)
	}

	dj, err := r.svc.submitDelete(t.Context(), DeleteParams{AppID: r.app.ID, Site: true}, "t")
	job := dj.ID
	if err != nil {
		t.Fatal(err)
	}
	if j := r.wait(t, job); j.Status != jobs.StatusSucceeded {
		t.Fatalf("delete: %s %s", j.Status, r.logs(t, job))
	}
	if left := r.docker.running(r.app.ID); len(left) != 0 {
		t.Fatalf("containers left: %v", left)
	}
	if _, err := os.Stat(filepath.Join(r.svc.deps.AppsRoot, "shop", "releases")); err == nil {
		t.Fatal("release files left")
	}
	if got, _ := os.ReadFile(r.shared("data/upload")); string(got) != "kept" {
		t.Fatal("delete without volumes removed the app data")
	}
}

func TestComposeDeployAfterInterruptedRecreate(t *testing.T) {
	t.Parallel()
	r := newComposeRig(t)
	a := r.seedCompose(t, "1-aaaaaaa", map[string]string{"compose.yml": composeYAML, "conf/app.conf": "a"})
	b := r.seedCompose(t, "2-bbbbbbb", map[string]string{"compose.yml": composeYAML, "conf/app.conf": "b"})
	project := ComposeProject("shop")
	clean := func(step string) {
		t.Helper()
		if name := r.docker.leftover(project); name != "" {
			t.Fatalf("%s: %s is still there", step, name)
		}
		r.check(t, step)
	}
	relA, j := r.deployFrom(t, a.ID)
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("deploy a: %s %s", j.Status, r.logs(t, j.ID))
	}
	clean("deploy a")

	copyName := r.docker.interruptRecreate(t, project, "web", true)
	_, j = r.deployFrom(t, b.ID)
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("deploy b over a copy next to the old container: %s %s", j.Status, r.logs(t, j.ID))
	}
	if !strings.Contains(r.logs(t, j.ID), "Removing "+copyName) {
		t.Fatalf("deploy b: the job log does not say what was removed:\n%s", r.logs(t, j.ID))
	}
	clean("deploy b")

	copyName = r.docker.interruptRecreate(t, project, "web", false)
	_, j = r.deployFrom(t, relA.ID)
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("rollback over a copy with the old container gone: %s %s", j.Status, r.logs(t, j.ID))
	}
	if !strings.Contains(r.logs(t, j.ID), "Renaming "+copyName+" back to "+project+"-web-1") {
		t.Fatalf("rollback: the copy was not put back:\n%s", r.logs(t, j.ID))
	}
	clean("rollback to a")

	r.docker.interruptRecreate(t, project, "api", false)
	r.docker.stopAll()
	if err := r.svc.restoreLive(t.Context(), cur(t, r, r.row(t))); err != nil {
		t.Fatal(err)
	}
	clean("restart after a killed recreate")
}

func TestComposeDeleteWithVolumes(t *testing.T) {
	t.Parallel()
	r := newComposeRig(t)
	a := r.seedCompose(t, "1-aaaaaaa", map[string]string{"compose.yml": composeYAML, "data/seed": "one"})
	if _, j := r.deployFrom(t, a.ID); j.Status != jobs.StatusSucceeded {
		t.Fatalf("deploy: %s", r.logs(t, j.ID))
	}
	dj, err := r.svc.submitDelete(t.Context(), DeleteParams{AppID: r.app.ID, Site: true, Volumes: true}, "t")
	job := dj.ID
	if err != nil {
		t.Fatal(err)
	}
	if j := r.wait(t, job); j.Status != jobs.StatusSucceeded {
		t.Fatalf("delete: %s", r.logs(t, job))
	}
	if _, err := os.Stat(filepath.Join(r.svc.deps.AppsRoot, "shop")); err == nil {
		t.Fatal("app files left")
	}
	if !slices.Contains(r.compose.calls, "down --remove-orphans --volumes") {
		t.Fatalf("calls %v", r.compose.calls)
	}
	r.docker.mu.Lock()
	defer r.docker.mu.Unlock()
	if !slices.Contains(r.docker.untagged, "ingrest-app/shop-web:1-aaaaaaa") {
		t.Fatalf("built image kept: %v", r.docker.untagged)
	}
}

func TestRenderCompose(t *testing.T) {
	t.Parallel()
	code := t.TempDir()
	shared := filepath.Join(t.TempDir(), "shared")
	write := func(name, body string) {
		p := filepath.Join(code, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("compose.yml", `services:
  web:
    build:
      context: .
    user: "1000:1000"
    env_file: [web.env]
    volumes:
      - .:/app
      - ./data:/ro:ro
      - /var/log:/host-log:ro
      - cache:/cache
  worker:
    image: busybox:1.37.0
    profiles: [jobs]
    user: "2000"
    volumes:
      - ./data:/data
      - ./uploads:/uploads
  cron:
    image: busybox:1.37.0
    user: "3000:3000"
    volumes:
      - ./uploads:/uploads
volumes:
  cache: {}
`)
	write("web.env", "TOKEN=a$$b\n")
	p, err := loadComposeAt(t.Context(), "shop", code, code, "compose.yml", nil, []string{"jobs"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := renderCompose(p, renderInput{
		appID: "app1", appName: "shop", code: code, shared: shared, composeFile: filepath.Join(code, "compose.yml"),
		images: map[string]string{"web": "ingrest-app/shop-web:1-a", "worker": "busybox@sha256:" + strings.Repeat("c", 64), "cron": "busybox@sha256:" + strings.Repeat("c", 64)},
		ports:  map[string]int{"web:3000": 41000}, network: "ingrest-pg",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(out.seeds, []string{"data", "uploads"}) {
		t.Fatalf("seeds %v", out.seeds)
	}
	if out.web["web:3000"] != "127.0.0.1:41000" {
		t.Fatalf("web %v", out.web)
	}
	owners := map[string]composeOwner{}
	for _, o := range out.owners {
		owners[o.path] = o
	}
	if o := owners[code]; o.uid != 1000 || o.gid != 1000 {
		t.Fatalf("code owner %v", owners)
	}
	if o := owners[filepath.Join(shared, "data")]; o.uid != 2000 {
		t.Fatalf("data owner %v", owners)
	}
	if _, ok := owners[filepath.Join(shared, "uploads")]; ok {
		t.Fatalf("mixed users got an owner: %v", owners)
	}
	if strings.Contains(string(out.yaml), "profiles") {
		t.Fatal("the rendered file keeps profiles; compose would skip those services")
	}
	joined := strings.Join(out.warnings, "\n")
	if !strings.Contains(joined, "/var/log") || !strings.Contains(joined, "uploads: services run as different users") {
		t.Fatalf("warnings %v", out.warnings)
	}
	var f struct {
		Services map[string]struct {
			Image       string            `yaml:"image"`
			Build       any               `yaml:"build"`
			PullPolicy  string            `yaml:"pull_policy"`
			Labels      map[string]string `yaml:"labels"`
			Environment map[string]string `yaml:"environment"`
			Networks    map[string]any    `yaml:"networks"`
			Ports       []map[string]any  `yaml:"ports"`
			Volumes     []struct {
				Type, Source, Target string
				ReadOnly             bool `yaml:"read_only"`
			} `yaml:"volumes"`
		} `yaml:"services"`
		Networks map[string]struct {
			Name     string `yaml:"name"`
			External bool   `yaml:"external"`
		} `yaml:"networks"`
	}
	if err := yaml.Unmarshal(out.yaml, &f); err != nil {
		t.Fatal(err)
	}
	web := f.Services["web"]
	if web.Build != nil || web.Image != "ingrest-app/shop-web:1-a" || web.PullPolicy != "never" || web.Labels[LabelApp] != "app1" || web.Labels[LabelAppName] != "shop" {
		t.Fatalf("web %+v", web)
	}
	if web.Environment["TOKEN"] != "a$$b" {
		t.Fatalf("env_file not inlined and escaped: %v", web.Environment)
	}
	if len(web.Ports) != 1 || web.Ports[0]["host_ip"] != "127.0.0.1" || web.Ports[0]["published"] != "41000" {
		t.Fatalf("ports %v", web.Ports)
	}
	if _, ok := web.Networks["ingrest-network"]; !ok || !f.Networks["ingrest-network"].External || f.Networks["ingrest-network"].Name != "ingrest-pg" {
		t.Fatalf("networks %v %v", web.Networks, f.Networks)
	}
	mounts := map[string]string{}
	for _, v := range web.Volumes {
		mounts[v.Target] = v.Source
		if v.Target == "/ro" && !v.ReadOnly {
			t.Fatal("read-only bind became writable")
		}
	}
	want := map[string]string{"/app": code, "/app/data": filepath.Join(shared, "data"), "/app/uploads": filepath.Join(shared, "uploads"), "/ro": filepath.Join(shared, "data"), "/host-log": "/var/log", "/cache": "cache"}
	for k, v := range want {
		if mounts[k] != v {
			t.Fatalf("mount %s = %q, want %q (%v)", k, mounts[k], v, mounts)
		}
	}
}

func TestLoadComposeStaysInRepo(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	code := filepath.Join(root, "code")
	if err := os.MkdirAll(code, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "base.yml"), []byte("services:\n  base:\n    image: busybox\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(code, "compose.yml"), []byte("services:\n  web:\n    extends:\n      file: ../base.yml\n      service: base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadComposeAt(t.Context(), "shop", code, code, "compose.yml", nil, nil, nil); err == nil {
		t.Fatal("extends outside the repository was loaded")
	}
}

func TestComposeBuildArgs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "docker"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "docker", "web.Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v := "1"
	svc := &composeService{
		name: "web", build: &types.BuildConfig{Context: dir, Dockerfile: "docker/web.Dockerfile", Target: "prod", Args: types.MappingWithEquals{"V": &v, "UNSET": nil}, AdditionalContexts: types.Mapping{"shared": filepath.Join(dir, "docker")}, Secrets: []types.ServiceSecretConfig{{Source: "npm", Target: "npmrc"}}},
		secrets: types.Secrets{"npm": {Environment: "NPM_TOKEN"}}, env: types.Mapping{"NPM_TOKEN": "s3cret"},
	}
	args, env, paths, err := composeBuildArgs(t.TempDir(), svc)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(paths, []string{filepath.Join(dir, "docker"), filepath.Join(dir, "docker")}) {
		t.Fatalf("paths %v", paths)
	}
	got := strings.Join(args, " ")
	for _, want := range []string{"--local dockerfile=" + filepath.Join(dir, "docker"), "--opt filename=web.Dockerfile", "--opt target=prod", "--opt build-arg:V=1", "--local shared=" + filepath.Join(dir, "docker"), "--opt context:shared=local:shared", "--secret id=npmrc,env=INGREST_COMPOSE_SECRET_0"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %s", want, got)
		}
	}
	if strings.Contains(got, "UNSET") || strings.Contains(got, "s3cret") {
		t.Fatalf("args %s", got)
	}
	if !slices.Equal(env, []string{"INGREST_COMPOSE_SECRET_0=s3cret"}) {
		t.Fatalf("env %v", env)
	}
	svc.build = &types.BuildConfig{Context: dir, DockerfileInline: "FROM busybox\n"}
	work := t.TempDir()
	if args, _, _, err = composeBuildArgs(work, svc); err != nil || !strings.Contains(strings.Join(args, " "), "dockerfile="+filepath.Join(work, "compose", "web")) {
		t.Fatalf("inline: %v %v", args, err)
	}
	svc.build = &types.BuildConfig{Context: dir, Dockerfile: "missing"}
	if _, _, _, err := composeBuildArgs(work, svc); err == nil {
		t.Fatal("a missing Dockerfile passed")
	}
}

func TestComposeBuildSecretNames(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, name := range []string{"Dockerfile", "token", "to,ken", `to"ken`} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("FROM scratch\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		id, file string
		ok       bool
	}{
		{"npmrc", "token", true},
		{"my npm/rc=1", "token", true},
		{"", "token", true},
		{"a,b", "token", false},
		{`a"b`, "token", false},
		{"a\nb", "token", false},
		{"npmrc", "to,ken", false},
		{"npmrc", `to"ken`, false},
		{"npmrc", "missing", false},
		{"npmrc", ".", false},
	} {
		svc := &composeService{
			name: "web", build: &types.BuildConfig{Context: dir, Secrets: []types.ServiceSecretConfig{{Source: "npm", Target: c.id}}},
			secrets: types.Secrets{"npm": {File: filepath.Join(dir, c.file)}},
		}
		args, _, paths, err := composeBuildArgs(t.TempDir(), svc)
		if (err == nil) != c.ok {
			t.Fatalf("%q %q: %v", c.id, c.file, err)
		}
		if c.ok && (args[len(args)-1] != "id="+cmp.Or(c.id, "npm")+",src="+filepath.Join(dir, c.file) || !slices.Contains(paths, filepath.Join(dir, c.file))) {
			t.Fatalf("%q: %v %v", c.id, args, paths)
		}
	}
	svc := &composeService{name: "web", build: &types.BuildConfig{Context: dir, AdditionalContexts: types.Mapping{"a=b": dir}}}
	if _, _, _, err := composeBuildArgs(t.TempDir(), svc); err == nil {
		t.Fatal("a context name with = passed")
	}
}

func TestComposeSpecEdits(t *testing.T) {
	t.Parallel()
	sp := validSpec()
	sp.Run.Volumes = []AppVolume{{Name: "data", Path: "/data"}}
	sp.Run.Start = "node server.js"
	sp.Preview = &AppPreview{Enabled: true}
	steps := []struct {
		name string
		edit func(*AppSpec)
		err  string
		ok   func(AppSpec) bool
	}{
		{"pick compose without a service", func(s *AppSpec) { s.Build.Builder = BuilderCompose }, "spec.run.service", nil},
		{"set the web service", func(s *AppSpec) { s.Run.Service = "web"; s.Run.Port = 8080 }, "", func(s AppSpec) bool {
			return s.Compose() && s.Build.Compose == "compose.yaml" && s.Run.Start == "" && s.Run.Volumes == nil && s.Preview == nil && s.Run.Strategy == "recreate"
		}},
		{"route to the api", func(s *AppSpec) { s.Run.Routes = []AppRoute{{Path: "/api/", Service: "api", Port: 9000}} }, "", func(s AppSpec) bool { return len(s.Run.Routes) == 1 }},
		{"route the root", func(s *AppSpec) { s.Run.Routes = append(s.Run.Routes, AppRoute{Path: "/", Service: "api", Port: 9000}) }, "spec.run.routes[1].path", nil},
		{"drop the bad route", func(s *AppSpec) { s.Run.Routes = s.Run.Routes[:1] }, "", nil},
		{"route without a port", func(s *AppSpec) { s.Run.Routes = append(s.Run.Routes, AppRoute{Path: "/_/", Service: "api"}) }, "spec.run.routes[1].port", nil},
		{"drop it", func(s *AppSpec) { s.Run.Routes = s.Run.Routes[:1] }, "", nil},
		{"profiles", func(s *AppSpec) { s.Build.Profiles = []string{" static", "static", "ssr"} }, "", func(s AppSpec) bool { return slices.Equal(s.Build.Profiles, []string{"static", "ssr"}) }},
		{"bad file", func(s *AppSpec) { s.Build.Compose = "compose.json" }, "spec.build.compose", nil},
		{"good file", func(s *AppSpec) { s.Build.Compose = "deploy/compose.yml" }, "", func(s AppSpec) bool { return s.Build.Compose == "deploy/compose.yml" }},
		{"join a database network", func(s *AppSpec) { s.Run.Network = " ingrest-pg-main " }, "", func(s AppSpec) bool { return s.Run.Network == "ingrest-pg-main" }},
		{"host network", func(s *AppSpec) { s.Run.Network = "host" }, "spec.run.network", nil},
		{"leave the network", func(s *AppSpec) { s.Run.Network = "" }, "", func(s AppSpec) bool { return s.Run.Network == "" }},
		{"join it again", func(s *AppSpec) { s.Run.Network = "ingrest-pg-main" }, "", func(s AppSpec) bool { return s.Compose() && s.Run.Network == "ingrest-pg-main" }},
		{"back to a container", func(s *AppSpec) { s.Build.Builder = "railpack" }, "", func(s AppSpec) bool {
			return !s.Compose() && s.Run.Service == "" && s.Run.Routes == nil && s.Build.Compose == "" && s.Build.Profiles == nil
		}},
	}
	for _, st := range steps {
		next := sp
		next.Run.Routes = slices.Clone(sp.Run.Routes)
		next.Build.Profiles = slices.Clone(sp.Build.Profiles)
		st.edit(&next)
		err := next.normalize()
		if st.err != "" {
			if err == nil || !strings.Contains(err.Error(), st.err) {
				t.Fatalf("%s: err %v, want %s", st.name, err, st.err)
			}
			sp.Build, sp.Run = next.Build, next.Run
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		if st.ok != nil && !st.ok(next) {
			t.Fatalf("%s: %+v", st.name, next)
		}
		sp = next
	}
}

func TestRenderComposeRefusesTheAppNetworkKey(t *testing.T) {
	t.Parallel()
	code := t.TempDir()
	file := []byte("services:\n  web:\n    image: busybox:1.37.0\n    networks: [ingrest-network]\nnetworks:\n  ingrest-network: {}\n")
	if err := os.WriteFile(filepath.Join(code, "compose.yml"), file, 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := loadComposeAt(t.Context(), "shop", code, code, "compose.yml", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	in := renderInput{appID: "app1", appName: "shop", code: code, shared: filepath.Join(t.TempDir(), "shared"), composeFile: filepath.Join(code, "compose.yml")}
	if _, err := renderCompose(p, in); err != nil {
		t.Fatalf("without an app network: %v", err)
	}
	in.network = "ingrest-pg-main"
	if _, err := renderCompose(p, in); err == nil || !strings.Contains(err.Error(), "ingrest-network") {
		t.Fatalf("the user's network was replaced: %v", err)
	}
}

func TestComposeKindIsFixed(t *testing.T) {
	t.Parallel()
	svc := newTestService(t)
	svc.deps.AppsRoot = filepath.Join(t.TempDir(), "apps")
	ctx := t.Context()
	key, _, err := svc.CreateKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sp := validSpec()
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: sp, KeyID: key})
	if err != nil {
		t.Fatal(err)
	}
	to := a.Spec
	to.Build = AppBuild{Builder: BuilderCompose}
	to.Run.Service = "web"
	if _, err := svc.Update(ctx, a.ID, AppInput{Name: "shop", Spec: to}); err == nil || !strings.Contains(err.Error(), "compose") {
		t.Fatalf("container to compose: %v", err)
	}
	key2, _, err := svc.CreateKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, err := svc.Create(ctx, AppInput{Name: "blog", Spec: to, KeyID: key2})
	if err != nil {
		t.Fatal(err)
	}
	if b.Kind != "compose" || b.Dir != filepath.Join(svc.deps.AppsRoot, "blog") {
		t.Fatalf("kind %s dir %q", b.Kind, b.Dir)
	}
	if a, _ = svc.Get(ctx, a.ID); a.Dir != "" {
		t.Fatalf("container app dir %q", a.Dir)
	}
	back := b.Spec
	back.Build = AppBuild{Builder: "railpack"}
	if _, err := svc.Update(ctx, b.ID, AppInput{Name: "blog", Spec: back}); err == nil || !strings.Contains(err.Error(), "compose") {
		t.Fatalf("compose to container: %v", err)
	}
}

func TestSeedSharedUnderPanelUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	code, shared := t.TempDir(), filepath.Join(t.TempDir(), "shared")
	if err := os.MkdirAll(filepath.Join(code, "pb", "public", "img"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(code, "pb", "public", "img", "a.png"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := mkdirReadable(filepath.Dir(shared), shared); err != nil {
		t.Fatal(err)
	}
	s := &Service{}
	if err := s.seedShared(code, shared, []string{"pb/data", "pb/public"}); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"pb", "pb/data", "pb/public", "pb/public/img"} {
		fi, err := os.Stat(filepath.Join(shared, rel))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o755 {
			t.Fatalf("%s is %v: a rootless daemon cannot reach the mounts", rel, fi.Mode().Perm())
		}
	}
	if fi, err := os.Stat(filepath.Join(shared, "pb/public/img/a.png")); err != nil || fi.Mode().Perm()&0o044 == 0 {
		t.Fatalf("seeded file %v %v", fi, err)
	}
	if err := os.WriteFile(filepath.Join(shared, "pb/data/db"), []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.seedShared(code, shared, []string{"pb/data", "pb/public"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(shared, "pb/data/db")); string(got) != "live" {
		t.Fatal("a second seed touched existing data")
	}
}

func TestSeedSharedRefusesContainerSymlinks(t *testing.T) {
	code, shared, outside := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(code, "data", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(code, "data", "sub", "evil"), []byte("* * * * * root id\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(code, "data", "tree", "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(shared, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(shared, "data", "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(shared, "data", "tree")); err != nil {
		t.Fatal(err)
	}
	s := &Service{}
	for _, seed := range []string{"data/sub/evil", "data/sub/new/dir", "data/tree", "../escape"} {
		if err := s.seedShared(code, shared, []string{seed}); err == nil {
			t.Errorf("seed %s through a container symlink passed", seed)
		}
		entries, _ := os.ReadDir(outside)
		if len(entries) != 0 {
			t.Fatalf("seed %s wrote outside shared: %v", seed, entries)
		}
		if fi, err := os.Stat(outside); err != nil || fi.Mode().Perm() != 0o700 {
			t.Fatalf("seed %s changed a directory outside shared: %v %v", seed, fi.Mode(), err)
		}
	}
}

func TestComposeRollbackKeepsConfigFiles(t *testing.T) {
	t.Parallel()
	r := newComposeRig(t)
	yml := strings.Replace(composeYAML, "  web:\n", "  web:\n    configs: [app]\n    secrets: [token]\n", 1) + "configs:\n  app:\n    file: ./conf/app.conf\nsecrets:\n  token:\n    file: ./conf/token\n"
	a := r.seedCompose(t, "1-aaaaaaa", map[string]string{"compose.yml": yml, "conf/app.conf": "a", "conf/token": "t", "data/seed": "one"})
	for i := range 2 {
		if _, j := r.deployFrom(t, a.ID); j.Status != jobs.StatusSucceeded {
			t.Fatalf("deploy %d: %s", i, r.logs(t, j.ID))
		}
		r.check(t, fmt.Sprintf("deploy %d", i))
		m, file, err := readComposeMeta(cur(t, r, r.row(t)).Path)
		if err != nil {
			t.Fatal(err)
		}
		var f struct {
			Configs map[string]struct{ File string } `yaml:"configs"`
			Secrets map[string]struct{ File string } `yaml:"secrets"`
		}
		if err := yaml.Unmarshal(file, &f); err != nil {
			t.Fatal(err)
		}
		if f.Configs["app"].File != filepath.Join(m.Code, "conf", "app.conf") || f.Secrets["token"].File != filepath.Join(m.Code, "conf", "token") {
			t.Fatalf("deploy %d: configs %v secrets %v, code %s", i, f.Configs, f.Secrets, m.Code)
		}
	}
}

func TestComposeBuildsStayInRepo(t *testing.T) {
	t.Parallel()
	code := filepath.Join(t.TempDir(), "code")
	run := AppRun{Service: "web", Port: 80}
	project := func(b *types.BuildConfig, secrets types.Secrets) *types.Project {
		return &types.Project{Services: types.Services{"web": {Name: "web", Build: b}}, Secrets: secrets}
	}
	ok := []*types.Project{
		project(&types.BuildConfig{Context: code}, nil),
		project(&types.BuildConfig{Context: filepath.Join(code, "web"), Dockerfile: "../Dockerfile", AdditionalContexts: types.Mapping{"lib": filepath.Join(code, "lib")}, Secrets: []types.ServiceSecretConfig{{Source: "npm"}}}, types.Secrets{"npm": {File: filepath.Join(code, ".npmrc")}}),
		project(&types.BuildConfig{Context: code, Secrets: []types.ServiceSecretConfig{{Source: "env"}}}, types.Secrets{"env": {Environment: "TOKEN"}}),
	}
	for i, p := range ok {
		if err := checkComposeServices(p, run, code); err != nil {
			t.Fatalf("ok %d: %v", i, err)
		}
	}
	bad := []*types.Project{
		project(&types.BuildConfig{Context: "/"}, nil),
		project(&types.BuildConfig{Context: filepath.Dir(code)}, nil),
		project(&types.BuildConfig{Context: code, Dockerfile: "/etc/shadow"}, nil),
		project(&types.BuildConfig{Context: code, Dockerfile: "../../etc/shadow"}, nil),
		project(&types.BuildConfig{Context: code, AdditionalContexts: types.Mapping{"root": "/root"}}, nil),
		project(&types.BuildConfig{Context: code, AdditionalContexts: types.Mapping{"img": "docker-image://alpine"}}, nil),
		project(&types.BuildConfig{Context: code, Secrets: []types.ServiceSecretConfig{{Source: "key"}}}, types.Secrets{"key": {File: "/root/.ssh/id_ed25519"}}),
		project(&types.BuildConfig{Context: "https://github.com/a/b.git"}, nil),
	}
	for i, p := range bad {
		if err := checkComposeServices(p, run, code); err == nil {
			t.Fatalf("bad %d passed", i)
		}
	}
}

func TestServiceTagIsAValidReference(t *testing.T) {
	t.Parallel()
	for _, svc := range []string{"web", "Web_API", "web-", "a..b", "db.primary", "x__y_"} {
		tag := serviceTag("shop", svc, 3, "abcdef0123")
		if _, err := reference.ParseNormalizedNamed(tag); err != nil {
			t.Fatalf("%s: %s: %v", svc, tag, err)
		}
	}
}

func TestRenderComposeRestartPolicy(t *testing.T) {
	t.Parallel()
	code := t.TempDir()
	if err := os.WriteFile(filepath.Join(code, "compose.yml"), []byte(`services:
  web:
    image: busybox:1.37.0
    depends_on:
      migrate:
        condition: service_completed_successfully
      db:
        condition: service_healthy
  db:
    image: busybox:1.37.0
  migrate:
    image: busybox:1.37.0
  pinned:
    image: busybox:1.37.0
    restart: always
  off:
    image: busybox:1.37.0
    restart: "no"
  swarm:
    image: busybox:1.37.0
    deploy:
      restart_policy:
        condition: on-failure
`), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := loadComposeAt(t.Context(), "shop", code, code, "compose.yml", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := renderCompose(p, renderInput{appID: "app1", appName: "shop", code: code, shared: filepath.Join(t.TempDir(), "shared"), composeFile: filepath.Join(code, "compose.yml")})
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Services map[string]struct {
			Restart string `yaml:"restart"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(out.yaml, &f); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"web": "unless-stopped", "db": "unless-stopped", "migrate": "no", "pinned": "always", "off": "no", "swarm": "on-failure"}
	for name, policy := range want {
		if got := f.Services[name].Restart; got != policy {
			t.Errorf("%s: restart %q, want %q", name, got, policy)
		}
	}
}

func TestRollbackRenderMovesLabelFiles(t *testing.T) {
	t.Parallel()
	source, code := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "compose.yml"), []byte("services:\n  web:\n    image: busybox:1.37.0\n    label_file: conf/labels\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := loadComposeAt(t.Context(), "shop", source, source, "compose.yml", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := renderCompose(p, renderInput{appID: "app1", appName: "shop", code: code, loaded: source, shared: filepath.Join(t.TempDir(), "shared"), composeFile: filepath.Join(source, "compose.yml")})
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Services map[string]struct {
			LabelFile []string `yaml:"label_file"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(out.yaml, &f); err != nil {
		t.Fatal(err)
	}
	if got, want := f.Services["web"].LabelFile, []string{filepath.Join(code, "conf/labels")}; !slices.Equal(got, want) {
		t.Fatalf("label_file %v, want %v", got, want)
	}
}

func TestRollbackRenderMovesVolumeDevice(t *testing.T) {
	t.Parallel()
	source, code := t.TempDir(), t.TempDir()
	compose := "services:\n  web:\n    image: busybox:1.37.0\n    volumes: [\"d:/d\"]\nvolumes:\n  d:\n    driver: local\n    driver_opts: {type: none, o: bind, device: ./data}\n"
	if err := os.WriteFile(filepath.Join(source, "compose.yml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := loadComposeAt(t.Context(), "shop", source, source, "compose.yml", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := renderCompose(p, renderInput{appID: "app1", appName: "shop", code: code, loaded: source, shared: filepath.Join(t.TempDir(), "shared"), composeFile: filepath.Join(source, "compose.yml")})
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Volumes map[string]struct {
			DriverOpts map[string]string `yaml:"driver_opts"`
		} `yaml:"volumes"`
	}
	if err := yaml.Unmarshal(out.yaml, &f); err != nil {
		t.Fatal(err)
	}
	if got, want := f.Volumes["d"].DriverOpts["device"], filepath.Join(code, "data"); got != want {
		t.Fatalf("device %s, want %s", got, want)
	}
	if got := p.Volumes["d"].DriverOpts["device"]; got != filepath.Join(source, "data") {
		t.Fatalf("the loaded project changed: %s", got)
	}
}

func TestSeedSharedRefusesSymlinkFromAnEarlierRelease(t *testing.T) {
	code, shared, outside := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(shared, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(shared, "data", "sub")); err != nil {
		t.Fatal(err)
	}
	s := &Service{}
	if err := s.seedShared(code, shared, []string{"data/sub"}); err == nil {
		t.Fatal("a shared dir planted as a symlink by an earlier release passed")
	}
	if err := s.seedShared(code, shared, []string{"data/other"}); err != nil {
		t.Fatalf("a real shared dir: %v", err)
	}
}

func TestSnapshotKeepsLexicalPaths(t *testing.T) {
	t.Parallel()
	code := filepath.Join(t.TempDir(), "code")
	if err := os.MkdirAll(filepath.Join(code, "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(code, "config", "prod.env"), []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("config", filepath.Join(code, "envs")); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "source")
	if err := snapshotSource(code, source, []string{filepath.Join(code, "envs", "prod.env")}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(source, "envs", "prod.env")); err != nil || string(b) != "A=1\n" {
		t.Fatalf("snapshot at the compose path: %q %v", b, err)
	}
}

func TestComposePruneRemovesOnlyAppDirs(t *testing.T) {
	data, apps := t.TempDir(), t.TempDir()
	victim := t.TempDir()
	s := &Service{deps: Deps{Data: data, AppsRoot: apps}}
	release := func(code, source string) string {
		dir := filepath.Join(data, "apps", "a1", "compose", filepath.Base(code))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(composeMeta{Code: code, Source: source})
		for name, body := range map[string][]byte{composeMetaFile: raw, composeRendered: []byte("services: {}\n")} {
			if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	for _, c := range []struct{ code, source string }{
		{apps + "/../" + filepath.Base(victim), data + "/apps/../../" + filepath.Base(victim)},
		{apps, filepath.Join(data, "apps")},
	} {
		dir := release(c.code, c.source)
		s.pruneCompose(t.Context(), nil, db.AppRelease{Path: dir}, map[string]bool{}, t.Logf)
		for _, p := range []string{victim, apps, filepath.Join(data, "apps")} {
			if _, err := os.Stat(p); err != nil {
				t.Fatalf("prune of %s removed %s: %v", c.code, p, err)
			}
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("release dir %s kept: %v", dir, err)
		}
	}
	if err := os.MkdirAll(filepath.Join(victim, "7"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(apps, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(data, "apps", "linked")); err != nil {
		t.Fatal(err)
	}
	s.pruneCompose(t.Context(), nil, db.AppRelease{Path: release(filepath.Join(apps, "linked", "7"), filepath.Join(data, "apps", "linked", "7"))}, map[string]bool{}, t.Logf)
	if _, err := os.Stat(filepath.Join(victim, "7")); err != nil {
		t.Fatalf("prune followed a symlink out of the app dirs: %v", err)
	}
	code := filepath.Join(apps, "shop", "releases", "7")
	source := filepath.Join(data, "apps", "a1", "source", "7")
	for _, d := range []string{code, source} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	s.pruneCompose(t.Context(), nil, db.AppRelease{Path: release(code, source)}, map[string]bool{}, t.Logf)
	for _, d := range []string{code, source} {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Errorf("%s kept: %v", d, err)
		}
	}
}

func TestStopGracesFromRenderedFile(t *testing.T) {
	grace := types.Duration(90 * time.Second)
	p := &types.Project{Name: "x", Services: types.Services{
		"web": {Name: "web", Image: "nginx", StopGracePeriod: &grace},
		"api": {Name: "api", Image: "api"},
	}}
	raw, err := p.MarshalYAML()
	if err != nil {
		t.Fatal(err)
	}
	if got := stopGraces(raw); len(got) != 1 || got["web"] != 90*time.Second {
		t.Fatalf("stop graces %v from:\n%s", got, raw)
	}
	if got := stopGraces([]byte("services: [")); len(got) != 0 {
		t.Fatalf("broken file gave %v", got)
	}
}
