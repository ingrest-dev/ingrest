package apps

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type fakeContainer struct {
	ID, Name string
	Labels   map[string]string
	Running  bool
	Port     int
	Restarts int
	Env      []string
	Image    string
	Mounts   []fakeMount
	Config   string
	Restart  string
	Created  bool
	Born     int64
	ln       net.Listener
}

func (c *fakeContainer) state() string {
	switch {
	case c.Running:
		return "running"
	case c.Created:
		return "created"
	}
	return "exited"
}

type fakeMount struct {
	Type, Source, Target string
	ReadOnly             bool
}

type fakeConfig struct {
	Entrypoint, Cmd []string
}

type fakeDocker struct {
	mu        sync.Mutex
	seq       int
	byID      map[string]*fakeContainer
	deaf      bool
	refuse    bool
	restarts  int
	removed   []string
	volumes   map[string]struct{}
	configs   map[string]fakeConfig
	nanoCPUs  int64
	cacheSize int64
	vols      map[string]map[string]string
	remote    string
	pulled    string
	pulls     []string
	tags      []string
	pullErr   string
	refs      map[string]bool
	untagged  []string
	onStop    func(name string)
	cli       *client.Client
}

var versionPrefix = regexp.MustCompile(`^/v[0-9.]+`)

func newFakeDocker(t *testing.T) *fakeDocker {
	t.Helper()
	f := &fakeDocker{byID: map[string]*fakeContainer{}, configs: map[string]fakeConfig{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(func() {
		srv.Close()
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, c := range f.byID {
			if c.ln != nil {
				_ = c.ln.Close()
			}
		}
	})
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.52"))
	if err != nil {
		t.Fatal(err)
	}
	f.cli = cli
	return f
}

func (f *fakeDocker) find(ref string) *fakeContainer {
	if c, ok := f.byID[ref]; ok {
		return c
	}
	for _, c := range f.byID {
		if c.Name == ref {
			return c
		}
	}
	return nil
}

func (f *fakeDocker) listen(c *fakeContainer) error {
	if f.deaf {
		return nil
	}
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(c.Port)))
	if err != nil {
		return err
	}
	c.ln = ln
	refuse := f.refuse
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			if refuse {
				_ = conn.Close()
				continue
			}
			go func() {
				buf := make([]byte, 1)
				_, _ = conn.Read(buf)
				_ = conn.Close()
			}()
		}
	}()
	return nil
}

func (f *fakeDocker) refLists() (tags, digests []string) {
	for ref := range f.refs {
		if strings.Contains(ref, "@") {
			digests = append(digests, ref)
		} else {
			tags = append(tags, ref)
		}
	}
	slices.Sort(tags)
	slices.Sort(digests)
	return tags, digests
}

func notFound(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"message":"not found"}`))
}

func (f *fakeDocker) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := versionPrefix.ReplaceAllString(r.URL.Path, "")
	w.Header().Set("Api-Version", "1.52")
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	switch {
	case p == "/_ping":
		w.WriteHeader(http.StatusOK)
	case p == "/images/create":
		from, tag := r.URL.Query().Get("fromImage"), r.URL.Query().Get("tag")
		w.Header().Set("Content-Type", "application/json")
		if f.pullErr != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"error": f.pullErr, "errorDetail": map[string]any{"message": f.pullErr}})
			return
		}
		ref := from + ":" + tag
		digest := "sha256:" + f.remote
		if strings.HasPrefix(tag, "sha256:") {
			ref, digest = from+"@"+tag, tag
		}
		f.pulls = append(f.pulls, ref)
		f.pulled = strings.TrimPrefix(digest, "sha256:")
		if f.refs == nil {
			f.refs = map[string]bool{}
		}
		f.refs[ref], f.refs[from+"@"+digest] = true, true
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "Digest: " + digest})
	case strings.HasPrefix(p, "/images/") && strings.HasSuffix(p, "/tag") && r.Method == http.MethodPost:
		f.tags = append(f.tags, r.URL.Query().Get("repo")+":"+r.URL.Query().Get("tag"))
		w.WriteHeader(http.StatusCreated)
	case strings.HasPrefix(p, "/distribution/"):
		reply(http.StatusOK, map[string]any{"Descriptor": map[string]any{"mediaType": "application/vnd.oci.image.index.v1+json", "digest": "sha256:" + f.remote, "size": 1}, "Platforms": []any{}})
	case p == "/images/json":
		tags, digests := f.refLists()
		reply(http.StatusOK, []map[string]any{{"Id": "sha256:aa", "RepoTags": tags, "RepoDigests": digests}})
	case strings.HasPrefix(p, "/images/") && r.Method == http.MethodGet:
		tags, digests := f.refLists()
		reply(http.StatusOK, map[string]any{"Id": "sha256:aa", "Config": map[string]any{"Volumes": f.volumes}, "RepoTags": tags, "RepoDigests": digests})
	case strings.HasPrefix(p, "/images/") && r.Method == http.MethodDelete:
		ref := strings.TrimPrefix(p, "/images/")
		if f.refs[ref] {
			delete(f.refs, ref)
			f.untagged = append(f.untagged, ref)
		}
		reply(http.StatusOK, []any{})
	case p == "/system/df":
		reply(http.StatusOK, map[string]any{"VolumeUsage": map[string]any{"Items": []map[string]any{{"Name": buildkitVolume, "UsageData": map[string]any{"Size": f.cacheSize, "RefCount": 0}}}}})
	case p == "/volumes/create":
		var in struct {
			Name   string
			Labels map[string]string
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if f.vols == nil {
			f.vols = map[string]map[string]string{}
		}
		if _, ok := f.vols[in.Name]; !ok {
			f.vols[in.Name] = in.Labels
		}
		reply(http.StatusCreated, map[string]any{"Name": in.Name, "Labels": f.vols[in.Name]})
	case p == "/volumes":
		var in map[string]map[string]bool
		_ = json.Unmarshal([]byte(r.URL.Query().Get("filters")), &in)
		out := []map[string]any{}
		for name, labels := range f.vols {
			match := true
			for l := range in["label"] {
				k, v, _ := strings.Cut(l, "=")
				match = match && labels[k] == v
			}
			if match {
				out = append(out, map[string]any{"Name": name, "Labels": labels})
			}
		}
		reply(http.StatusOK, map[string]any{"Volumes": out})
	case strings.HasPrefix(p, "/volumes/"):
		name := strings.TrimPrefix(p, "/volumes/")
		labels, ok := f.vols[name]
		switch {
		case !ok:
			notFound(w)
		case r.Method == http.MethodDelete:
			delete(f.vols, name)
			w.WriteHeader(http.StatusNoContent)
		default:
			reply(http.StatusOK, map[string]any{"Name": name, "Labels": labels})
		}
	case strings.HasPrefix(p, "/networks/"):
		reply(http.StatusOK, map[string]any{"Name": "n"})
	case p == "/containers/create":
		var in struct {
			Labels     map[string]string
			Entrypoint []string
			Cmd        []string
			Env        []string
			Image      string
			HostConfig struct {
				PortBindings  map[string][]struct{ HostPort string }
				Mounts        []fakeMount
				RestartPolicy struct{ Name string }
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		name := r.URL.Query().Get("name")
		if f.find(name) != nil {
			reply(http.StatusConflict, map[string]string{"message": "name in use"})
			return
		}
		f.seq++
		c := &fakeContainer{ID: fmt.Sprintf("c%04d", f.seq), Name: name, Labels: in.Labels, Env: in.Env, Image: in.Image, Mounts: in.HostConfig.Mounts, Restart: in.HostConfig.RestartPolicy.Name}
		for _, b := range in.HostConfig.PortBindings {
			if len(b) > 0 {
				c.Port, _ = strconv.Atoi(b[0].HostPort)
			}
		}
		f.byID[c.ID] = c
		f.configs[name] = fakeConfig{in.Entrypoint, in.Cmd}
		reply(http.StatusCreated, map[string]any{"Id": c.ID})
	case p == "/containers/json":
		var in map[string]map[string]bool
		_ = json.Unmarshal([]byte(r.URL.Query().Get("filters")), &in)
		out := []map[string]any{}
		for _, c := range f.byID {
			match := true
			for l := range in["label"] {
				k, v, _ := strings.Cut(l, "=")
				match = match && c.Labels[k] == v
			}
			if match {
				mounts := []map[string]any{}
				for _, m := range c.Mounts {
					mounts = append(mounts, map[string]any{"Type": m.Type, "Source": m.Source, "Destination": m.Target, "RW": !m.ReadOnly})
				}
				out = append(out, map[string]any{"Id": c.ID, "Names": []string{"/" + c.Name}, "Labels": c.Labels, "State": c.state(), "Created": c.Born, "Mounts": mounts})
			}
		}
		reply(http.StatusOK, out)
	case strings.HasPrefix(p, "/containers/"):
		parts := strings.Split(strings.TrimPrefix(p, "/containers/"), "/")
		c := f.find(parts[0])
		if c == nil {
			notFound(w)
			return
		}
		action := ""
		if len(parts) > 1 {
			action = parts[1]
		}
		switch {
		case r.Method == http.MethodDelete && c.Running && r.URL.Query().Get("force") != "1":
			reply(http.StatusConflict, map[string]string{"message": "cannot remove a running container"})
		case r.Method == http.MethodDelete:
			if c.ln != nil {
				_ = c.ln.Close()
			}
			f.removed = append(f.removed, c.Name)
			delete(f.byID, c.ID)
			w.WriteHeader(http.StatusNoContent)
		case action == "rename":
			name := r.URL.Query().Get("name")
			if f.find(name) != nil {
				reply(http.StatusConflict, map[string]string{"message": "name in use"})
				return
			}
			c.Name = name
			w.WriteHeader(http.StatusNoContent)
		case action == "start":
			if err := f.listen(c); err != nil {
				reply(http.StatusInternalServerError, map[string]string{"message": err.Error()})
				return
			}
			c.Running = true
			c.Restarts = f.restarts
			w.WriteHeader(http.StatusNoContent)
		case action == "stop":
			if f.onStop != nil {
				f.onStop(c.Name)
			}
			c.Running = false
			if c.ln != nil {
				_ = c.ln.Close()
				c.ln = nil
			}
			w.WriteHeader(http.StatusNoContent)
		case action == "update":
			var in struct {
				NanoCpus      int64
				RestartPolicy *struct{ Name string }
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in.RestartPolicy != nil && in.RestartPolicy.Name != "" {
				c.Restart = in.RestartPolicy.Name
			} else {
				f.nanoCPUs = in.NanoCpus
			}
			reply(http.StatusOK, map[string]any{})
		case action == "wait":
			reply(http.StatusOK, map[string]any{"StatusCode": 0})
		case action == "logs":
			w.WriteHeader(http.StatusOK)
		case action == "json":
			reply(http.StatusOK, map[string]any{
				"Id": c.ID, "Name": "/" + c.Name, "RestartCount": c.Restarts,
				"State":      map[string]any{"Running": c.Running, "Status": "running"},
				"HostConfig": map[string]any{"RestartPolicy": map[string]any{"Name": c.Restart}},
				"Config":     map[string]any{"Labels": c.Labels},
			})
		default:
			notFound(w)
		}
	default:
		notFound(w)
	}
}

func (f *fakeDocker) add(t *testing.T, name string, labels map[string]string, running bool) *fakeContainer {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	c := &fakeContainer{ID: fmt.Sprintf("c%04d", f.seq), Name: name, Labels: labels, Running: running}
	f.byID[c.ID] = c
	return c
}

func (f *fakeDocker) running(labelValue string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.byID {
		if c.Labels[LabelApp] == labelValue && c.Running {
			out = append(out, c.Name)
		}
	}
	return out
}

func (f *fakeDocker) get(name string) *fakeContainer {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.find(name)
}

type apiRuntime struct {
	fakeRuntime
	cli  *client.Client
	user string
}

func (r apiRuntime) API() *client.Client { return r.cli }
func (r apiRuntime) Name() string        { return engine.RuntimeName(engine.Docker, r.user) }
func (r apiRuntime) User() string        { return r.user }
func (r apiRuntime) Socket() string      { return "/run/fake.sock" }

type apiEngines struct {
	cli      *client.Client
	rootless map[string]*client.Client
}

func (e apiEngines) Runtimes(context.Context) ([]engine.Runtime, []engine.Probe) {
	return []engine.Runtime{apiRuntime{cli: e.cli}}, nil
}

func (e apiEngines) All(ctx context.Context) ([]engine.Runtime, []engine.Probe) {
	out, _ := e.Runtimes(ctx)
	for _, user := range slices.Sorted(maps.Keys(e.rootless)) {
		out = append(out, apiRuntime{cli: e.rootless[user], user: user})
	}
	return out, nil
}

type deployRig struct {
	svc       *Service
	docker    *fakeDocker
	runner    *jobs.Runner
	app       App
	seed      string
	mu        sync.Mutex
	site      string
	static    string
	siteErr   error
	sitePanic bool
}

func newDeployRig(t *testing.T, tune func(*AppSpec)) *deployRig {
	t.Helper()
	svc := newTestService(t)
	ctx := t.Context()
	r := &deployRig{svc: svc, docker: newFakeDocker(t)}
	svc.healthPause = 20 * time.Millisecond
	svc.deps.Engines = apiEngines{cli: r.docker.cli}
	svc.deps.EnsureSite = func(_ context.Context, id string, ref SiteRef) (string, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.sitePanic {
			panic("site boom")
		}
		if r.siteErr != nil {
			return "", r.siteErr
		}
		r.site, r.static = ref.Address, ref.Static
		return "site-1", nil
	}
	sp := validSpec()
	sp.Run.Drain = 1
	if tune != nil {
		tune(&sp)
	}
	key, _, err := svc.CreateKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: sp, KeyID: key})
	if err != nil {
		t.Fatal(err)
	}
	r.app = *a
	r.runner = jobs.NewRunner(svc.deps.Store, events.NewBroker(), 2)
	r.runner.Register(jobs.Kind{Name: JobDeploy, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p DeployParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return nil, svc.RunDeploy(ctx, run, p)
	}, Canceled: svc.deployCanceled})
	r.runner.Register(jobs.Kind{Name: JobDelete, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p DeleteParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return nil, svc.RunDelete(ctx, run, p)
	}})
	svc.runner = r.runner
	if err := r.runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	r.seed = r.seedRelease(t, "ingrest-app/shop:seed", "").ID
	return r
}

func (r *deployRig) seedRelease(t *testing.T, image, path string) db.AppRelease {
	t.Helper()
	ctx := t.Context()
	rel, err := r.svc.NewRelease(ctx, r.app.ID, ReleaseRequest{Trigger: "manual", Actor: "t", Commit: "aaaa"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.deps.Store.Q.SetAppReleaseArtifact(ctx, db.SetAppReleaseArtifactParams{Image: image, Path: path, ID: rel.ID}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.deps.Store.Q.FinishAppRelease(ctx, db.FinishAppReleaseParams{Status: "succeeded", FinishedAt: nullTime(store.Now()), ID: rel.ID}); err != nil {
		t.Fatal(err)
	}
	return rel
}

func (r *deployRig) start(t *testing.T) (db.AppRelease, string) {
	t.Helper()
	rel, err := r.svc.NewRelease(t.Context(), r.app.ID, ReleaseRequest{Trigger: "manual", Actor: "t", From: r.seed})
	if err != nil {
		t.Fatal(err)
	}
	job, err := r.svc.submitDeploy(t.Context(), r.app.ID, rel.ID, "t")
	if err != nil {
		t.Fatal(err)
	}
	return rel, job
}

func (r *deployRig) wait(t *testing.T, job string) *jobs.Job {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		j, err := r.runner.Get(t.Context(), job)
		if err != nil {
			t.Fatal(err)
		}
		if j.Done() {
			return j
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("job did not finish")
	return nil
}

func (r *deployRig) deploy(t *testing.T) (db.AppRelease, *jobs.Job) {
	t.Helper()
	rel, job := r.start(t)
	return rel, r.wait(t, job)
}

func (r *deployRig) until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func (r *deployRig) status(t *testing.T, id string) string {
	t.Helper()
	rel, err := r.svc.deps.Store.Q.GetAppRelease(context.WithoutCancel(t.Context()), id)
	if err != nil {
		t.Fatal(err)
	}
	return rel.Status
}

func (r *deployRig) row(t *testing.T) db.App {
	t.Helper()
	a, err := r.svc.row(t.Context(), r.app.ID)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (r *deployRig) invariants(t *testing.T, step string) {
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
	}
	running := r.docker.running(a.ID)
	if a.CurrentRelease == "" {
		if len(running) != 0 {
			t.Fatalf("%s: containers run with no live release: %v", step, running)
		}
		return
	}
	cur, err := r.svc.deps.Store.Q.GetAppRelease(ctx, a.CurrentRelease)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != "succeeded" {
		t.Fatalf("%s: live release #%d is %s", step, cur.Seq, cur.Status)
	}
	if len(running) != 1 || running[0] != cur.Container {
		t.Fatalf("%s: live is %s, running %v", step, cur.Container, running)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.site != cur.Address {
		t.Fatalf("%s: site points at %s, live release at %s", step, r.site, cur.Address)
	}
}

func (r *deployRig) crash(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	rows, err := r.svc.deps.Store.Q.FailStaleAppReleases(ctx, nullTime(store.Now()))
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range rows {
		if err := r.svc.keepLive(ctx, rel); err != nil {
			t.Fatal(err)
		}
		if err := r.svc.restoreLive(ctx, rel); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDeploySequenceCancelAndRetry(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, nil)
	first, j := r.deploy(t)
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("first deploy: %s %s", j.Status, j.Error)
	}
	r.invariants(t, "first deploy")

	_, j = r.deploy(t)
	if j.Status != jobs.StatusSucceeded || r.status(t, first.ID) != "succeeded" {
		t.Fatalf("second deploy: %s %s", j.Status, j.Error)
	}
	r.invariants(t, "second deploy")

	r.docker.deaf = true
	rel, job := r.start(t)
	r.until(t, "the new container", func() bool { return len(r.docker.running(r.app.ID)) == 2 })
	if err := r.runner.Cancel(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if got := r.wait(t, job); got.Status != jobs.StatusCanceled {
		t.Fatalf("cancel during health wait: %s %s", got.Status, got.Error)
	}
	if st := r.status(t, rel.ID); st != "canceled" {
		t.Fatalf("release %s", st)
	}
	r.invariants(t, "cancel during the health check")

	r.docker.deaf = false
	if _, j = r.deploy(t); j.Status != jobs.StatusSucceeded {
		t.Fatalf("retry: %s %s", j.Status, j.Error)
	}
	r.invariants(t, "retry after cancel")
}

func TestCancelDuringDrainKeepsNewRelease(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, func(sp *AppSpec) { sp.Run.Drain = 60 })
	first, job := r.start(t)
	r.wait(t, job)
	r.invariants(t, "first deploy")
	first, _ = r.svc.deps.Store.Q.GetAppRelease(t.Context(), first.ID)

	rel, job := r.start(t)
	r.until(t, "the switch", func() bool { return r.row(t).CurrentRelease == rel.ID })
	if len(r.docker.running(r.app.ID)) != 2 {
		t.Fatal("the old container should still drain")
	}
	if err := r.runner.Cancel(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	got := r.wait(t, job)
	if got.Status != jobs.StatusSucceeded {
		t.Fatalf("job %s %s", got.Status, got.Error)
	}
	if st := r.status(t, rel.ID); st != "succeeded" {
		t.Fatalf("release %s", st)
	}
	r.invariants(t, "cancel during drain")
	if r.docker.get(first.Container) != nil {
		t.Fatal("drained container left behind")
	}
}

func TestCancelFromQueueSettlesRelease(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, func(sp *AppSpec) { sp.Run.Drain = 2 })
	_, running := r.start(t)
	queued, job := r.start(t)
	if err := r.runner.Cancel(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if st := r.status(t, queued.ID); st != "canceled" {
		t.Fatalf("queued release %s", st)
	}
	if j := r.wait(t, running); j.Status != jobs.StatusSucceeded {
		t.Fatalf("running job %s %s", j.Status, j.Error)
	}
	r.invariants(t, "cancel from the queue")
	if _, j := r.deploy(t); j.Status != jobs.StatusSucceeded {
		t.Fatalf("next deploy %s %s", j.Status, j.Error)
	}
	r.invariants(t, "deploy after a canceled queue entry")
}

func TestFailedSiteKeepsLiveRelease(t *testing.T) {
	for _, strategy := range []string{"zero", "recreate"} {
		t.Run(strategy, func(t *testing.T) {
			t.Parallel()
			r := newDeployRig(t, func(sp *AppSpec) { sp.Run.Strategy = strategy; sp.Run.AutoRollback = true })
			r.deploy(t)
			r.invariants(t, "first deploy")
			r.siteErr = errors.New("edge refused")
			rel, j := r.deploy(t)
			if j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "edge refused") {
				t.Fatalf("job %s %s", j.Status, j.Error)
			}
			if st := r.status(t, rel.ID); st != "failed" {
				t.Fatalf("release %s", st)
			}
			r.invariants(t, "failed site update")
			r.siteErr = nil
			if _, j = r.deploy(t); j.Status != jobs.StatusSucceeded {
				t.Fatalf("retry %s %s", j.Status, j.Error)
			}
			r.invariants(t, "retry after a failed site update")
		})
	}
}

func TestFailedCommitKeepsLiveRelease(t *testing.T) {
	for _, strategy := range []string{"zero", "recreate"} {
		t.Run(strategy, func(t *testing.T) {
			t.Parallel()
			r := newDeployRig(t, func(sp *AppSpec) { sp.Run.Strategy = strategy; sp.Run.AutoRollback = true })
			r.deploy(t)
			r.invariants(t, "first deploy")
			ctx := t.Context()
			if _, err := r.svc.deps.Store.DB.ExecContext(ctx, `CREATE TRIGGER no_commit BEFORE UPDATE OF current_release ON apps BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
				t.Fatal(err)
			}
			rel, j := r.deploy(t)
			if j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "disk full") {
				t.Fatalf("job %s %s", j.Status, j.Error)
			}
			if st := r.status(t, rel.ID); st != "failed" {
				t.Fatalf("release %s", st)
			}
			r.invariants(t, "failed commit")
			if _, err := r.svc.deps.Store.DB.ExecContext(ctx, `DROP TRIGGER no_commit`); err != nil {
				t.Fatal(err)
			}
			if _, j = r.deploy(t); j.Status != jobs.StatusSucceeded {
				t.Fatalf("retry %s %s", j.Status, j.Error)
			}
			r.invariants(t, "retry after a failed commit")
		})
	}
}

func TestForeignContainerNameSurvives(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, nil)
	r.deploy(t)
	next := r.row(t)
	cur, _ := r.svc.deps.Store.Q.GetAppRelease(t.Context(), next.CurrentRelease)
	name := fmt.Sprintf("shop-%d", cur.Seq+1)
	r.docker.add(t, name, map[string]string{"owner": "someone"}, true)
	_, j := r.deploy(t)
	if j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "does not belong") {
		t.Fatalf("job %s %s", j.Status, j.Error)
	}
	if r.docker.get(name) == nil {
		t.Fatal("foreign container removed")
	}
	if _, j = r.deploy(t); j.Status != jobs.StatusSucceeded {
		t.Fatalf("retry %s %s", j.Status, j.Error)
	}
	r.invariants(t, "retry after a name clash")
	if r.docker.get(name) == nil {
		t.Fatal("foreign container removed on retry")
	}
}

func TestPanicFinishesRelease(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, nil)
	r.sitePanic = true
	rel, j := r.deploy(t)
	if j.Status != jobs.StatusFailed {
		t.Fatalf("job %s", j.Status)
	}
	if st := r.status(t, rel.ID); st != "failed" {
		t.Fatalf("release %s", st)
	}
	r.sitePanic = false
	if _, j = r.deploy(t); j.Status != jobs.StatusSucceeded {
		t.Fatalf("retry %s %s", j.Status, j.Error)
	}
	r.invariants(t, "deploy after a panic")
}

func (r *deployRig) interrupted(t *testing.T, seq int64) (db.AppRelease, *fakeContainer) {
	t.Helper()
	ctx := t.Context()
	rel, err := r.svc.NewRelease(ctx, r.app.ID, ReleaseRequest{Trigger: "manual", Actor: "t", From: r.seed})
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("shop-%d", rel.Seq)
	c := r.docker.add(t, name, map[string]string{LabelApp: r.app.ID, LabelRelease: rel.ID}, true)
	addr := "127.0.0.1:" + strconv.FormatInt(29000+seq, 10)
	if err := r.svc.deps.Store.Q.SetAppReleaseArtifact(ctx, db.SetAppReleaseArtifactParams{Image: rel.Image, Container: name, Address: addr, ID: rel.ID}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.deps.Store.Q.SetAppReleaseStatus(ctx, db.SetAppReleaseStatusParams{Status: "deploying", ID: rel.ID}); err != nil {
		t.Fatal(err)
	}
	rel, _ = r.svc.deps.Store.Q.GetAppRelease(ctx, rel.ID)
	return rel, c
}

func TestCrashInTheSwitchWindow(t *testing.T) {
	cases := []struct {
		name   string
		commit bool
		stop   bool
	}{
		{"site moved, commit lost", false, false},
		{"commit done, old container left", true, false},
		{"old container stopped by recreate", false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newDeployRig(t, nil)
			r.deploy(t)
			r.invariants(t, "first deploy")
			prev, _ := r.svc.deps.Store.Q.GetAppRelease(t.Context(), r.row(t).CurrentRelease)
			rel, _ := r.interrupted(t, 1)
			r.mu.Lock()
			r.site = rel.Address
			r.mu.Unlock()
			if c.commit {
				if err := r.svc.deps.Store.Q.SetAppCurrentRelease(t.Context(), db.SetAppCurrentReleaseParams{CurrentRelease: rel.ID, ID: r.app.ID}); err != nil {
					t.Fatal(err)
				}
			}
			if c.stop {
				r.docker.mu.Lock()
				old := r.docker.find(prev.Container)
				old.Running = false
				_ = old.ln.Close()
				old.ln = nil
				r.docker.mu.Unlock()
			}
			r.crash(t)
			r.invariants(t, "after restart")
			want := "failed"
			if c.commit {
				want = "succeeded"
			}
			if st := r.status(t, rel.ID); st != want {
				t.Fatalf("interrupted release %s, want %s", st, want)
			}
			if _, j := r.deploy(t); j.Status != jobs.StatusSucceeded {
				t.Fatalf("next deploy %s %s", j.Status, j.Error)
			}
			r.invariants(t, "deploy after restart")
		})
	}
}

func TestCrashOnFirstDeployKeepsHealthyContainer(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, nil)
	rel, _ := r.interrupted(t, 2)
	r.mu.Lock()
	r.site = rel.Address
	r.mu.Unlock()
	r.crash(t)
	r.invariants(t, "after restart")
	if a := r.row(t); a.CurrentRelease != rel.ID {
		t.Fatalf("current %q", a.CurrentRelease)
	}
}

func TestCrashSparesNewerQueuedDeploy(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, nil)
	if _, j := r.deploy(t); j.Status != jobs.StatusSucceeded {
		t.Fatalf("first deploy %s %s", j.Status, j.Error)
	}
	rel, _ := r.interrupted(t, 3)
	newer, c := r.interrupted(t, 4)
	if err := r.svc.deps.Store.Q.FinishAppRelease(t.Context(), db.FinishAppReleaseParams{Status: "failed", FinishedAt: nullTime(store.Now()), ID: rel.ID}); err != nil {
		t.Fatal(err)
	}
	cur := r.row(t)
	live, _ := r.svc.deps.Store.Q.GetAppRelease(t.Context(), cur.CurrentRelease)
	r.mu.Lock()
	r.site = rel.Address
	r.mu.Unlock()
	rel, _ = r.svc.deps.Store.Q.GetAppRelease(t.Context(), rel.ID)
	if err := r.svc.restoreLive(t.Context(), rel); err != nil {
		t.Fatal(err)
	}
	if r.docker.get(rel.Container) != nil {
		t.Fatal("interrupted container left")
	}
	if r.docker.get(c.Name) == nil || r.docker.get(live.Container) == nil {
		t.Fatalf("newer %s or live %s removed", newer.Container, live.Container)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.site != live.Address {
		t.Fatalf("site %s, live %s", r.site, live.Address)
	}
}

func TestStaticStateSequence(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, func(sp *AppSpec) {
		sp.Build = AppBuild{Builder: "static", Command: "true", Output: "."}
		sp.Run.Port = 0
	})
	dir := filepath.Join(r.svc.deps.SitesRoot, "shop")
	mk := func(name string) db.AppRelease {
		p := filepath.Join(dir, "releases", name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return r.seedRelease(t, "", p)
	}
	current := func() string {
		got, _ := os.Readlink(filepath.Join(dir, "current"))
		return got
	}
	r.seed = mk("one").ID
	r.deploy(t)
	if current() != "releases/one" {
		t.Fatalf("current %q", current())
	}
	live := r.row(t).CurrentRelease

	r.seed = mk("two").ID
	r.siteErr = errors.New("edge refused")
	_, j := r.deploy(t)
	if j.Status != jobs.StatusFailed || current() != "releases/one" || r.row(t).CurrentRelease != live {
		t.Fatalf("failed site: %s, current %q", j.Status, current())
	}
	r.siteErr = nil
	livePath := func(step string) {
		t.Helper()
		got, err := r.svc.deps.Store.Q.GetAppRelease(t.Context(), r.row(t).CurrentRelease)
		if err != nil {
			t.Fatal(err)
		}
		if rel, err := filepath.Rel(dir, got.Path); got.Path == "" || err != nil || rel != current() {
			t.Fatalf("%s: live release #%d records %q, current %q", step, got.Seq, got.Path, current())
		}
	}
	one := live
	if _, j = r.deploy(t); j.Status != jobs.StatusSucceeded || current() != "releases/two" {
		t.Fatalf("deploy two: %s, current %q", j.Status, current())
	}
	livePath("deploy two")
	if _, err := r.svc.deps.Store.DB.ExecContext(t.Context(), `CREATE TRIGGER no_artifact BEFORE UPDATE OF path ON app_releases WHEN NEW.source_release != '' BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	r.seed = one
	_, j = r.deploy(t)
	if _, err := r.svc.deps.Store.DB.ExecContext(t.Context(), `DROP TRIGGER no_artifact`); err != nil {
		t.Fatal(err)
	}
	if j.Status != jobs.StatusFailed || current() != "releases/two" {
		t.Fatalf("rollback that cannot record its folder: %s, current %q", j.Status, current())
	}
	livePath("rollback that cannot record its folder")
	if _, j = r.deploy(t); j.Status != jobs.StatusSucceeded || current() != "releases/one" {
		t.Fatalf("rollback: %s, current %q", j.Status, current())
	}
	livePath("rollback")

	if err := swapLink(filepath.Join(dir, "current"), "releases/two"); err != nil {
		t.Fatal(err)
	}
	rel, err := r.svc.NewRelease(t.Context(), r.app.ID, ReleaseRequest{Trigger: "manual", Actor: "t", From: r.seed})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.deps.Store.Q.SetAppReleaseStatus(t.Context(), db.SetAppReleaseStatusParams{Status: "deploying", ID: rel.ID}); err != nil {
		t.Fatal(err)
	}
	r.crash(t)
	if current() != "releases/one" || r.status(t, rel.ID) != "failed" {
		t.Fatalf("after restart: current %q, release %s", current(), r.status(t, rel.ID))
	}
}

func TestFailedDeploysDoNotPileUp(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, func(sp *AppSpec) { sp.Run.Keep = 2; sp.Run.HealthTimeout = 1 })
	r.deploy(t)
	live := r.row(t).CurrentRelease
	r.docker.deaf = true
	var failed []db.AppRelease
	for range 4 {
		rel := r.seedRelease(t, "ingrest-app/shop:bad", "")
		if err := r.svc.deps.Store.Q.FinishAppRelease(t.Context(), db.FinishAppReleaseParams{Status: "failed", FinishedAt: nullTime(store.Now()), ID: rel.ID}); err != nil {
			t.Fatal(err)
		}
		failed = append(failed, rel)
		if _, j := r.deploy(t); j.Status != jobs.StatusFailed {
			t.Fatalf("job %s", j.Status)
		}
	}
	for _, rel := range failed {
		got, _ := r.svc.deps.Store.Q.GetAppRelease(t.Context(), rel.ID)
		if got.Pruned == 0 {
			t.Fatalf("failed release #%d kept its artifact", got.Seq)
		}
	}
	got, _ := r.svc.deps.Store.Q.GetAppRelease(t.Context(), live)
	if got.Pruned != 0 {
		t.Fatal("live release pruned")
	}
}

func TestSweepInterruptedWork(t *testing.T) {
	r := newDeployRig(t, nil)
	builds := filepath.Join(r.svc.deps.Data, "apps", r.app.ID, "builds", "x")
	tmp := filepath.Join(r.svc.deps.SitesRoot, "shop", "releases", ".tmp-3")
	keep := filepath.Join(r.svc.deps.SitesRoot, "shop", "releases", "3")
	detect := filepath.Join(r.svc.deps.Data, "detect-1")
	stage := filepath.Join(r.svc.deps.Data, ".detect-1.clone-2", ".git")
	r.svc.deps.AppsRoot = filepath.Join(t.TempDir(), "apps")
	composeTmp := filepath.Join(r.svc.deps.AppsRoot, "shop", "releases", ".4-aaaaaaa")
	composeKeep := filepath.Join(r.svc.deps.AppsRoot, "shop", "releases", "3-bbbbbbb")
	shared := filepath.Join(r.svc.deps.AppsRoot, "shop", "shared", ".env")
	for _, p := range []string{builds, tmp, keep, detect, stage, composeTmp, composeKeep, shared} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.svc.sweepWork(t.Context())
	for _, p := range []string{builds, tmp, detect, filepath.Dir(stage), composeTmp} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s left", p)
		}
	}
	for _, p := range []string{keep, composeKeep, shared} {
		if _, err := os.Stat(p); err != nil {
			t.Fatal(err)
		}
	}
}

func (r *deployRig) logs(t *testing.T, job string) string {
	t.Helper()
	lines, err := r.runner.Logs(t.Context(), job, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.Line + "\n")
	}
	return b.String()
}

func TestHealthCheckRejectsDeadApps(t *testing.T) {
	cases := []struct {
		name  string
		tune  func(*fakeDocker)
		error string
	}{
		{"proxy accepts and drops", func(f *fakeDocker) { f.refuse = true }, "did not pass"},
		{"crash loop", func(f *fakeDocker) { f.restarts = 1 }, "keeps restarting"},
		{"nothing listens", func(f *fakeDocker) { f.deaf = true }, "did not pass"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newDeployRig(t, func(sp *AppSpec) { sp.Run.HealthTimeout = 1 })
			r.deploy(t)
			r.invariants(t, "first deploy")
			c.tune(r.docker)
			rel, j := r.deploy(t)
			if j.Status != jobs.StatusFailed || !strings.Contains(j.Error, c.error) {
				t.Fatalf("job %s %s", j.Status, j.Error)
			}
			if st := r.status(t, rel.ID); st != "failed" {
				t.Fatalf("release %s", st)
			}
			r.invariants(t, "failed health check")
		})
	}
}

func TestProbeTCP(t *testing.T) {
	serve := func(t *testing.T, h func(net.Conn)) string {
		t.Helper()
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go h(c)
			}
		}()
		return ln.Addr().String()
	}
	silent := serve(t, func(c net.Conn) { time.Sleep(time.Second); _ = c.Close() })
	banner := serve(t, func(c net.Conn) { _, _ = c.Write([]byte("220 ready\n")); _ = c.Close() })
	closed := serve(t, func(c net.Conn) { _ = c.Close() })
	if err := probeTCP(t.Context(), silent); err != nil {
		t.Fatalf("a server waiting for the client: %v", err)
	}
	if err := probeTCP(t.Context(), banner); err != nil {
		t.Fatalf("a server speaking first: %v", err)
	}
	if err := probeTCP(t.Context(), closed); err == nil {
		t.Fatal("a closed connection passed")
	}
}

func TestVolumeWarning(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, nil)
	r.docker.volumes = map[string]struct{}{"/data": {}, "/cache": {}}
	_, job := r.start(t)
	r.wait(t, job)
	if got := r.logs(t, job); !strings.Contains(got, "/cache, /data") {
		t.Fatalf("no warning in %q", got)
	}
}

func TestCommandsBypassImageEntrypoint(t *testing.T) {
	sp := validSpec()
	sp.Build = AppBuild{Builder: "dockerfile"}
	sp.Run.Start = "bin/server"
	d := &deployRun{spec: sp, app: db.App{ID: "a", Name: "a"}, rel: db.AppRelease{ID: "r", Image: "i"}}
	opts, err := d.containerOptions("a-1", 21000)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(opts.Config.Entrypoint, " "); got != "/bin/sh -c" {
		t.Fatalf("entrypoint %q", got)
	}
	if len(opts.Config.Cmd) != 1 || opts.Config.Cmd[0] != "bin/server" {
		t.Fatalf("cmd %q", opts.Config.Cmd)
	}
}

func TestHealthSpecLimits(t *testing.T) {
	sp := validSpec()
	if err := sp.normalize(); err != nil || sp.Run.HealthTimeout != defaultHealthTimeout {
		t.Fatalf("%v %d", err, sp.Run.HealthTimeout)
	}
	for _, p := range []string{"/%zz", "health", "/a b"} {
		sp := validSpec()
		sp.Run.Health = p
		if err := sp.normalize(); err == nil {
			t.Fatalf("%q accepted", p)
		}
	}
	for _, p := range []string{"/", "/health?full=1", "/up%20now"} {
		sp := validSpec()
		sp.Run.Health = p
		if err := sp.normalize(); err != nil {
			t.Fatalf("%q: %v", p, err)
		}
	}
}

func TestBuildSlotParksAndCancels(t *testing.T) {
	t.Parallel()
	svc := newTestService(t)
	st := svc.deps.Store
	runner := jobs.NewRunner(st, events.NewBroker(), 1)
	got := make(chan error, 4)
	runner.Register(jobs.Kind{Name: "slot", Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		d := &deployRun{s: svc, run: run, log: run}
		err := d.waitBuildSlot(ctx)
		got <- err
		return nil, err
	}})
	runner.Register(jobs.Kind{Name: "quick", Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
	if err := runner.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	done := func(id string) *jobs.Job {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if j, err := runner.Get(t.Context(), id); err == nil && j.Done() {
				return j
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("job did not finish")
		return nil
	}
	svc.buildSem <- struct{}{}
	canceled, err := runner.Submit(t.Context(), jobs.Spec{Kind: "slot"})
	if err != nil {
		t.Fatal(err)
	}
	waiting, err := runner.Submit(t.Context(), jobs.Spec{Kind: "slot"})
	if err != nil {
		t.Fatal(err)
	}
	quick, err := runner.Submit(t.Context(), jobs.Spec{Kind: "quick"})
	if err != nil {
		t.Fatal(err)
	}
	if j := done(quick.ID); j.Status != jobs.StatusSucceeded {
		t.Fatalf("quick job behind parked deploys: %s", j.Status)
	}
	if err := runner.Cancel(t.Context(), canceled.ID); err != nil {
		t.Fatal(err)
	}
	if j := done(canceled.ID); j.Status != jobs.StatusCanceled {
		t.Fatalf("canceled while parked: %s", j.Status)
	}
	if err := <-got; !errors.Is(err, context.Canceled) {
		t.Fatalf("parked cancel: %v", err)
	}
	<-svc.buildSem
	if j := done(waiting.ID); j.Status != jobs.StatusSucceeded {
		t.Fatalf("waiting job: %s", j.Status)
	}
	if err := <-got; err != nil {
		t.Fatal(err)
	}
	if len(svc.buildSem) != 1 {
		t.Fatal("the slot should be held by the job that got it")
	}
}

func TestTimedOutNames(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	limited, stop := context.WithTimeout(parent, time.Nanosecond)
	defer stop()
	<-limited.Done()
	base := errors.New("killed")
	if err := timedOut(limited, parent, "the build", time.Minute, base); err == nil || !strings.Contains(err.Error(), "the build did not finish within 1m0s") {
		t.Fatalf("timeout: %v", err)
	}
	if err := timedOut(limited, parent, "the build", time.Minute, nil); err != nil {
		t.Fatalf("success after the deadline: %v", err)
	}
	cancel()
	if err := timedOut(limited, parent, "the build", time.Minute, base); !errors.Is(err, base) {
		t.Fatalf("a canceled parent is not a timeout: %v", err)
	}
}

func TestFreePortReservesUntilReleased(t *testing.T) {
	r := newDeployRig(t, nil)
	r.svc.ports = newPortBook()
	var mu sync.Mutex
	seen := map[int]bool{}
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			p, err := r.svc.freePort(context.Background())
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if seen[p] {
				t.Errorf("port %d handed out twice", p)
			}
			seen[p] = true
		})
	}
	wg.Wait()
	for p := range seen {
		r.svc.releasePort(p)
	}
	if len(r.svc.ports.taken) != 0 {
		t.Fatalf("reservations left: %v", r.svc.ports.taken)
	}
	for p := portMin; p <= portMax; p++ {
		r.svc.ports.taken[p] = true
	}
	if _, err := r.svc.freePort(t.Context()); err == nil {
		t.Fatal("no free port should be an error")
	}
	delete(r.svc.ports.taken, portMax)
	if p, err := r.svc.freePort(t.Context()); err != nil || p != portMax {
		t.Fatalf("the last free port: %d %v", p, err)
	}
}

func TestFreePortSkipsLiveReleaseOutsideTheWindow(t *testing.T) {
	r := newDeployRig(t, nil)
	r.svc.ports = newPortBook()
	ctx := t.Context()
	live, _ := r.interrupted(t, 5)
	if err := r.svc.deps.Store.Q.SetAppCurrentRelease(ctx, db.SetAppCurrentReleaseParams{CurrentRelease: live.ID, ID: r.app.ID}); err != nil {
		t.Fatal(err)
	}
	for range 55 {
		r.seedRelease(t, "ingrest-app/shop:x", "")
	}
	_, ps, _ := net.SplitHostPort(live.Address)
	port, _ := strconv.Atoi(ps)
	for p := portMin; p <= portMax; p++ {
		if p != port && p != portMax {
			r.svc.ports.taken[p] = true
		}
	}
	got, err := r.svc.freePort(ctx)
	if err != nil || got != portMax {
		t.Fatalf("got %d %v, live port is %d", got, err, port)
	}
}

func TestBuilderLimitClearsCPU(t *testing.T) {
	r := newDeployRig(t, nil)
	r.docker.add(t, buildkitName, nil, true)
	b := &builder{cli: r.docker.cli}
	if err := b.limit(t.Context(), 1, 0); err != nil {
		t.Fatal(err)
	}
	if r.docker.nanoCPUs != 1e9 {
		t.Fatalf("one cpu: %d", r.docker.nanoCPUs)
	}
	if err := b.limit(t.Context(), 0, 0); err != nil {
		t.Fatal(err)
	}
	if want := int64(runtime.NumCPU()) * 1e9; r.docker.nanoCPUs != want {
		t.Fatalf("no limit: %d, want %d", r.docker.nanoCPUs, want)
	}
}

func TestStoppedBuilderReportsVolumeSize(t *testing.T) {
	r := newDeployRig(t, nil)
	if u, err := r.svc.BuildCacheUsage(t.Context()); err != nil || u.Present || u.Size != 0 {
		t.Fatalf("no builder: %+v %v", u, err)
	}
	r.docker.cacheSize = 4096
	r.docker.add(t, buildkitName, nil, false)
	u, err := r.svc.BuildCacheUsage(t.Context())
	if err != nil || !u.Present || u.Size != 4096 || u.Reclaimable != 4096 {
		t.Fatalf("stopped builder: %+v %v", u, err)
	}
}

func TestSecretsHashIsSalted(t *testing.T) {
	env := []EnvVar{{Key: "A", Value: "weak"}}
	one, two := []byte("one"), []byte("two")
	if secretsHash(one, env) == secretsHash(two, env) {
		t.Fatal("the salt changes nothing")
	}
	first, second := secretsHash(one, env), secretsHash(one, env)
	if first != second {
		t.Fatal("the hash must be stable for the build cache")
	}
}

func TestDeleteNeedsRuntimeUnlessForced(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, nil)
	r.deploy(t)
	board := drift.New()
	r.svc.deps.Drift = board
	board.Set(drift.Item{Key: "app." + r.app.ID, Code: "app_missing"})
	board.Set(drift.Item{Key: "app_poll." + r.app.ID, Code: "app_poll"})
	r.svc.live.set(r.app.ID, stateGone)
	engines := r.svc.deps.Engines
	r.svc.deps.Engines = oneRuntime{}

	j, err := r.svc.submitDelete(t.Context(), DeleteParams{AppID: r.app.ID}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.wait(t, j.ID); got.Status != jobs.StatusFailed || !strings.Contains(got.Error, "not available") {
		t.Fatalf("delete without a runtime: %s %s", got.Status, got.Error)
	}
	r.row(t)

	j, err = r.svc.submitDelete(t.Context(), DeleteParams{AppID: r.app.ID, Force: true}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.wait(t, j.ID); got.Status != jobs.StatusSucceeded {
		t.Fatalf("forced delete: %s %s", got.Status, got.Error)
	}
	if !strings.Contains(r.logs(t, j.ID), "stay on the server") {
		t.Fatal("the forced delete must say what stays")
	}
	if _, err := r.svc.row(t.Context(), r.app.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("row left: %v", err)
	}
	if len(board.List()) != 0 {
		t.Fatalf("drift left: %v", board.List())
	}
	if r.svc.live.get(r.app.ID) != "" {
		t.Fatal("live state left")
	}
	r.svc.deps.Engines = engines
}

func TestDeleteRemovesContainersWithRuntime(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, nil)
	r.deploy(t)
	j, err := r.svc.submitDelete(t.Context(), DeleteParams{AppID: r.app.ID}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.wait(t, j.ID); got.Status != jobs.StatusSucceeded {
		t.Fatalf("delete: %s %s", got.Status, got.Error)
	}
	if got := r.docker.running(r.app.ID); len(got) != 0 {
		t.Fatalf("containers left: %v", got)
	}
}

func TestStopDeploysWaitsForTheJob(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, func(sp *AppSpec) { sp.Run.Drain = 60 })
	_, job := r.start(t)
	r.wait(t, job)
	rel, job := r.start(t)
	r.until(t, "the switch", func() bool { return r.row(t).CurrentRelease == rel.ID })
	if err := r.svc.stopDeploys(t.Context(), r.app.ID); err != nil {
		t.Fatal(err)
	}
	j, err := r.runner.Get(t.Context(), job)
	if err != nil || !j.Done() {
		t.Fatalf("job not done: %+v %v", j, err)
	}
	r.invariants(t, "stopped by a parent delete")
}

func TestSiteFollowsAppAfterDomainRemoved(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, nil)
	r.deploy(t)
	r.invariants(t, "with a domain")
	sp := r.app.Spec
	sp.Run.Domain = ""
	if _, err := r.svc.Update(t.Context(), r.app.ID, AppInput{Name: "shop", Spec: sp}); err != nil {
		t.Fatal(err)
	}
	if _, j := r.deploy(t); j.Status != jobs.StatusSucceeded {
		t.Fatalf("deploy %s %s", j.Status, j.Error)
	}
	r.invariants(t, "the domain was removed")
}

func TestReapplySitesAfterConfigRollback(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, nil)
	r.deploy(t)
	r.mu.Lock()
	r.site = "127.0.0.1:1"
	r.mu.Unlock()
	if err := r.svc.ReapplySites(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.invariants(t, "after a config rollback")
}

func TestCheckSiteFailsBeforeAnyWork(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, nil)
	r.svc.deps.CheckSite = func(context.Context, SiteRef) error { return errors.New("a site named shop already exists") }
	_, j := r.deploy(t)
	if j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "already exists") {
		t.Fatalf("job %s %s", j.Status, j.Error)
	}
	if got := r.docker.running(r.app.ID); len(got) != 0 {
		t.Fatalf("containers started: %v", got)
	}
}

func TestPreviewEnvDropsOnlyDatabaseVariables(t *testing.T) {
	env := func() []EnvVar {
		return []EnvVar{
			{Key: "API", Value: "a"},
			{Key: "DATABASE_URL", Value: "postgres://prod"},
			{Key: "STRIPE", Value: "s", Secret: true, Preview: new(true)},
			{Key: "DATABASE_DIRECT_URL", Value: "postgres://prod-direct"},
			{Key: "PGPASSWORD", Value: "pw"},
			{Key: "DB_HOST", Value: "ingrest-pg-main"},
			{Key: "DB_PASSWORD_FILE", Value: "/run/secrets/db"},
			{Key: "PGSERVICEFILE", Value: "/etc/pg"},
			{Key: "DATABASE_PASSWORD", Value: "pw"},
			{Key: "MY_DB_HOST", Value: "kept"},
			{Key: "POSTGRES_URL", Value: "postgres://prod"},
			{Key: "MYSQL_PASSWORD", Value: "pw"},
			{Key: "MONGODB_URI", Value: "mongodb://prod"},
			{Key: "PGUSER", Value: "app"},
			{Key: "PGSSLROOTCERT", Value: "/ca"},
			{Key: "PUID", Value: "1000"},
			{Key: "PGID", Value: "1000"},
			{Key: "PG_PASSWORD", Value: "pw"},
			{Key: "PGP_KEY", Value: "k"},
			{Key: "PGRST_DB_URI", Value: "postgres://prod"},
		}
	}
	var logged []string
	logf := func(f string, _ ...any) { logged = append(logged, f) }
	got := previewEnv(env(), &AppPreview{}, logf)
	keys := func(env []EnvVar) []string {
		out := []string{}
		for _, e := range env {
			out = append(out, e.Key)
		}
		return out
	}
	kept := []string{"API", "STRIPE", "MY_DB_HOST", "PUID", "PGID", "PGP_KEY"}
	if !slices.Equal(keys(got), kept) || len(logged) != 14 {
		t.Fatalf("off: %v %v", keys(got), logged)
	}
	if got := previewEnv(env(), &AppPreview{Database: true}, logf); len(got) != 20 {
		t.Fatalf("on: %+v", got)
	}
	if got := previewEnv(env(), nil, logf); !slices.Equal(keys(got), kept) {
		t.Fatalf("no preview settings: %+v", got)
	}
}

func TestMaskSecretForms(t *testing.T) {
	pem := "-----BEGIN KEY-----\nabcdefgh1234\nzzzzyyyy5678\n-----END KEY-----\n"
	mask := maskSecrets([]string{"p@ss/w0rd", pem, "abc"})
	for _, in := range []string{
		"p@ss/w0rd",
		"postgres://u:p%40ss%2Fw0rd@db/x",
		"postgres://u:" + url.PathEscape("p@ss/w0rd") + "@db/x",
		"token " + base64.StdEncoding.EncodeToString([]byte("p@ss/w0rd")),
		"line abcdefgh1234 end",
		"line zzzzyyyy5678",
	} {
		got := string(mask([]byte(in)))
		for _, leak := range []string{"p@ss", "p%40ss", "abcdefgh", "zzzzyyyy", "cEBzcy93MHJk"} {
			if strings.Contains(got, leak) {
				t.Fatalf("%q masked to %q", in, got)
			}
		}
	}
	if got := string(mask([]byte("abc"))); got != "abc" {
		t.Fatalf("a 3-byte secret stays visible, it would blank most of the log: %q", got)
	}
}

func TestIdleBuilderLeavesNoStoppedContainer(t *testing.T) {
	r := newDeployRig(t, nil)
	now := time.Now()
	r.svc.now = func() time.Time { return now }
	for _, step := range []struct {
		name    string
		running bool
	}{{"running after a reboot", true}, {"stopped by an older panel", false}} {
		c := r.docker.add(t, buildkitName, nil, step.running)
		c.Restart = "unless-stopped"
		if err := r.svc.stopIdleBuilder(t.Context()); err != nil {
			t.Fatal(err)
		}
		if r.docker.get(buildkitName) != nil {
			t.Fatalf("%s: an idle builder stays as an exited container, shown as failed", step.name)
		}
		if err := r.svc.stopIdleBuilder(t.Context()); err != nil {
			t.Fatalf("%s: second pass: %v", step.name, err)
		}
	}
}

func TestBuilderIdleStopSequence(t *testing.T) {
	r := newDeployRig(t, nil)
	now := time.Now()
	r.svc.now = func() time.Time { return now }
	r.docker.cacheSize = 4096
	tick := func(step string, want bool) {
		t.Helper()
		if err := r.svc.stopIdleBuilder(t.Context()); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		c := r.docker.get(buildkitName)
		switch {
		case want && (c == nil || !c.Running):
			t.Fatalf("%s: the builder is gone or stopped while in use", step)
		case !want && c != nil:
			t.Fatalf("%s: the idle builder was left as a container (running %v)", step, c.Running)
		}
		if !r.svc.BuilderPresent(t.Context()) {
			t.Fatalf("%s: a set-up builder counts as not in use, updates skip its check", step)
		}
		if !want {
			u, err := r.svc.BuildCacheUsage(t.Context())
			if err != nil || !u.Present || !u.Stopped || u.Size != 4096 {
				t.Fatalf("%s: usage %+v %v", step, u, err)
			}
		}
		if _, ok := r.docker.vols[buildkitVolume]; !ok {
			t.Fatalf("%s: the cache volume was removed", step)
		}
	}
	use := func() {
		r.svc.buildSem <- struct{}{}
		if r.docker.get(buildkitName) == nil {
			r.docker.add(t, buildkitName, nil, true)
			r.docker.vols = map[string]map[string]string{buildkitVolume: {labelSystem: "true"}}
		}
		r.svc.releaseBuilder()
	}
	if err := r.svc.stopIdleBuilder(t.Context()); err != nil {
		t.Fatalf("no builder: %v", err)
	}
	if u, err := r.svc.BuildCacheUsage(t.Context()); err != nil || u.Present || r.svc.BuilderPresent(t.Context()) {
		t.Fatalf("nothing set up: %+v %v", u, err)
	}
	if n, err := r.svc.PruneBuildCache(t.Context(), 0); err != nil || n != 0 || r.docker.get(buildkitName) != nil {
		t.Fatalf("cleanup without a builder creates one: %d %v", n, err)
	}

	use()
	tick("just used", true)
	now = now.Add(builderIdle - time.Second)
	tick("still within the idle time", true)
	now = now.Add(2 * time.Second)

	r.svc.buildSem <- struct{}{}
	tick("build running", true)
	<-r.svc.buildSem
	tick("idle", false)
	tick("idle again", false)

	if err := func() error {
		r.svc.buildSem <- struct{}{}
		defer func() { <-r.svc.buildSem }()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()
		_, err := r.svc.PruneBuildCache(ctx, 0)
		return err
	}(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cleanup must wait for a running build: %v", err)
	}

	use()
	tick("used again", true)
	now = now.Add(builderIdle + time.Second)
	tick("idle after the second use", false)
	if err := r.svc.RefreshBuilder(t.Context(), func(string, ...any) {}); err != nil || r.docker.get(buildkitName) != nil {
		t.Fatalf("an upgrade of the idle builder starts it: %v", err)
	}
}

func TestUnreadableLiveReleaseFailsTheDeploy(t *testing.T) {
	for _, strategy := range []string{"zero", "recreate"} {
		t.Run(strategy, func(t *testing.T) {
			t.Parallel()
			r := newDeployRig(t, func(sp *AppSpec) { sp.Run.Strategy = strategy })
			r.deploy(t)
			r.invariants(t, "first deploy")
			ctx := t.Context()
			live := r.row(t).CurrentRelease
			var created string
			if err := r.svc.deps.Store.DB.QueryRowContext(ctx, `SELECT created_at FROM app_releases WHERE id = ?`, live).Scan(&created); err != nil {
				t.Fatal(err)
			}
			if _, err := r.svc.deps.Store.DB.ExecContext(ctx, `UPDATE app_releases SET created_at = 'garbled' WHERE id = ?`, live); err != nil {
				t.Fatal(err)
			}
			if _, err := r.svc.deps.Store.Q.GetAppRelease(ctx, live); err == nil {
				t.Fatal("the garbled release still reads")
			}
			rel, j := r.deploy(t)
			if j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "current release") {
				t.Fatalf("job %s %s", j.Status, j.Error)
			}
			if _, err := r.svc.deps.Store.DB.ExecContext(ctx, `UPDATE app_releases SET created_at = ? WHERE id = ?`, created, live); err != nil {
				t.Fatal(err)
			}
			if st := r.status(t, rel.ID); st != "failed" {
				t.Fatalf("release %s", st)
			}
			if got := r.row(t).CurrentRelease; got != live {
				t.Fatalf("live release moved to %s", got)
			}
			r.invariants(t, "unreadable live release")
			if _, j = r.deploy(t); j.Status != jobs.StatusSucceeded {
				t.Fatalf("retry %s %s", j.Status, j.Error)
			}
			r.invariants(t, "retry with a readable live release")
		})
	}
}

func TestStopDeploysFailsWhenTheJobIsUnreadable(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, func(sp *AppSpec) { sp.Run.Drain = 60 })
	_, job := r.start(t)
	r.wait(t, job)
	rel, _ := r.start(t)
	r.until(t, "the switch", func() bool { return r.row(t).CurrentRelease == rel.ID })
	ctx := t.Context()
	if _, err := r.svc.deps.Store.DB.ExecContext(ctx, "ALTER TABLE jobs RENAME TO jobs_gone"); err != nil {
		t.Fatal(err)
	}
	err := r.svc.stopDeploys(ctx, r.app.ID)
	if _, rerr := r.svc.deps.Store.DB.ExecContext(ctx, "ALTER TABLE jobs_gone RENAME TO jobs"); rerr != nil {
		t.Fatal(rerr)
	}
	if err == nil {
		t.Fatal("stop reported done without reading the job")
	}
}
