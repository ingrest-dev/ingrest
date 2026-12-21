package containers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

var versionPrefix = regexp.MustCompile(`^/v[0-9.]+`)

type fakeImage struct {
	id      string
	tags    []string
	digests []string
	cmd     []string
	env     []string
	volumes map[string]struct{}
	labels  map[string]string
	created int64
	tagged  time.Time
}

type fakeCall struct {
	op, id string
	query  string
}

type fakeDocker struct {
	t       *testing.T
	mu      sync.Mutex
	seq     int
	ctrs    map[string]*container.InspectResponse
	images  map[string]*fakeImage
	nets    []map[string]any
	vols    []map[string]any
	calls   []fakeCall
	before  func(op string, ins *container.InspectResponse) int
	logs    func(w http.ResponseWriter)
	pulled  *fakeImage
	cache   []map[string]any
	hang    chan struct{}
	failAll bool
	badImg  string
	badVol  string
	badDF   bool
	slowMv  bool
	cli     *client.Client
}

func hexID(seed string) string {
	h := sha256.Sum256([]byte(seed))
	return hex.EncodeToString(h[:])
}

func newFakeDocker(t *testing.T) *fakeDocker {
	t.Helper()
	f := &fakeDocker{t: t, ctrs: map[string]*container.InspectResponse{}, images: map[string]*fakeImage{}, hang: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(func() {
		close(f.hang)
		srv.CloseClientConnections()
		srv.Close()
	})
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.52"))
	if err != nil {
		t.Fatal(err)
	}
	f.cli = cli
	return f
}

func (f *fakeDocker) image(ref string, im fakeImage) *fakeImage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addImage(ref, im)
}

func (f *fakeDocker) addImage(ref string, im fakeImage) *fakeImage {
	if im.id == "" {
		f.seq++
		im.id = "sha256:" + hexID(fmt.Sprintf("image-%d", f.seq))
	}
	if ref != "" {
		norm, err := NormalizeImage(ref)
		if err != nil {
			f.t.Fatal(err)
		}
		f.untag(norm)
		im.tags = append(im.tags, norm)
	}
	if im.digests == nil {
		im.digests = []string{"docker.io/library/x@sha256:" + hexID(im.id)}
	}
	if cur, ok := f.images[im.id]; ok {
		cur.tags = append(cur.tags, im.tags...)
		return cur
	}
	f.images[im.id] = &im
	return &im
}

func (f *fakeDocker) untag(ref string) {
	for _, im := range f.images {
		im.tags = slices.DeleteFunc(im.tags, func(t string) bool { return t == ref })
	}
}

func (f *fakeDocker) findImage(ref string) *fakeImage {
	if im, ok := f.images[ref]; ok {
		return im
	}
	norm, err := NormalizeImage(ref)
	if err != nil {
		return nil
	}
	for _, im := range f.images {
		if slices.Contains(im.tags, norm) {
			return im
		}
	}
	return nil
}

func (f *fakeDocker) find(ref string) *container.InspectResponse {
	for _, c := range f.ctrs {
		if c.ID == ref || trimName(c.Name) == ref || (len(ref) >= 6 && strings.HasPrefix(c.ID, ref)) {
			return c
		}
	}
	return nil
}

func (f *fakeDocker) add(ins container.InspectResponse) *container.InspectResponse {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	if ins.ID == "" {
		ins.ID = hexID(fmt.Sprintf("ctr-%d", f.seq))
	}
	if ins.Config == nil {
		ins.Config = &container.Config{}
	}
	if ins.HostConfig == nil {
		ins.HostConfig = &container.HostConfig{}
	}
	if ins.State == nil {
		ins.State = &container.State{Status: container.StateRunning, Running: true}
	}
	ins.Name = "/" + trimName(ins.Name)
	f.ctrs[ins.ID] = &ins
	return &ins
}

func (f *fakeDocker) get(ref string) *container.InspectResponse {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.find(ref)
	if c == nil {
		return nil
	}
	out := *c
	return &out
}

func (f *fakeDocker) names() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for _, c := range f.ctrs {
		out = append(out, trimName(c.Name))
	}
	slices.Sort(out)
	return out
}

func (f *fakeDocker) called(op string) []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeCall
	for _, c := range f.calls {
		if c.op == op {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeDocker) stop(c *container.InspectResponse) {
	c.State.Running = false
	c.State.Status = container.StateExited
	if c.HostConfig.AutoRemove {
		delete(f.ctrs, c.ID)
	}
}

func decodeBody(r *http.Request, v any) { _ = json.NewDecoder(r.Body).Decode(v) }

func (f *fakeDocker) create(w http.ResponseWriter, r *http.Request) {
	var in struct {
		container.Config
		HostConfig       container.HostConfig
		NetworkingConfig network.NetworkingConfig
	}
	decodeBody(r, &in)
	name := r.URL.Query().Get("name")
	reply := jsonReply(w)
	if f.find(name) != nil {
		reply(http.StatusConflict, map[string]string{"message": "name in use"})
		return
	}
	im := f.findImage(in.Image)
	if im == nil {
		reply(http.StatusNotFound, map[string]string{"message": "no such image"})
		return
	}
	hc := in.HostConfig
	if hc.Memory > 0 && hc.MemorySwap == 0 {
		hc.MemorySwap = 2 * hc.Memory
	}
	if hc.MemorySwap > 0 && hc.MemorySwap < hc.Memory {
		reply(http.StatusBadRequest, map[string]string{"message": "memory swap below memory"})
		return
	}
	if len(in.Cmd) == 0 {
		in.Cmd = im.cmd
	}
	in.Env = append(slices.Clone(im.env), in.Env...)
	f.seq++
	ins := &container.InspectResponse{
		ID: hexID(fmt.Sprintf("ctr-%d", f.seq)), Name: "/" + name, Image: im.id, Config: &in.Config, HostConfig: &hc,
		State: &container.State{Status: container.StateCreated},
	}
	if ins.Config.Hostname == "" {
		ins.Config.Hostname = ins.ID[:12]
	}
	seen := map[string]bool{}
	addMount := func(m container.MountPoint) {
		if !seen[m.Destination] {
			seen[m.Destination] = true
			ins.Mounts = append(ins.Mounts, m)
		}
	}
	anon := func(target string) {
		f.seq++
		addMount(container.MountPoint{Type: mount.TypeVolume, Name: hexID(fmt.Sprintf("vol-%d", f.seq)), Destination: target, RW: true})
	}
	for _, b := range hc.Binds {
		p := strings.Split(b, ":")
		m := container.MountPoint{Type: mount.TypeVolume, Name: p[0], Destination: p[1], RW: !strings.HasSuffix(b, ":ro")}
		if strings.HasPrefix(p[0], "/") {
			m.Type, m.Name, m.Source = mount.TypeBind, "", p[0]
		}
		addMount(m)
	}
	for _, m := range hc.Mounts {
		switch {
		case m.Type == mount.TypeTmpfs:
			addMount(container.MountPoint{Type: mount.TypeTmpfs, Destination: m.Target, RW: true})
		case m.Source == "":
			anon(m.Target)
		default:
			addMount(container.MountPoint{Type: m.Type, Name: m.Source, Destination: m.Target, RW: !m.ReadOnly})
		}
	}
	for t := range in.Volumes {
		if !seen[t] {
			anon(t)
		}
	}
	for t := range im.volumes {
		if !seen[t] {
			anon(t)
		}
	}
	if nc := in.NetworkingConfig.EndpointsConfig; len(nc) > 0 {
		ins.NetworkSettings = &container.NetworkSettings{Networks: nc}
	}
	f.ctrs[ins.ID] = ins
	reply(http.StatusCreated, map[string]any{"Id": ins.ID})
}

func jsonReply(w http.ResponseWriter) func(int, any) {
	return func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
}

func (f *fakeDocker) list(w http.ResponseWriter, r *http.Request) {
	var in map[string]map[string]bool
	_ = json.Unmarshal([]byte(r.URL.Query().Get("filters")), &in)
	all := r.URL.Query().Get("all") == "1"
	out := []map[string]any{}
	for _, c := range f.ctrs {
		match := all || c.State.Running
		for l := range in["label"] {
			k, v, hasValue := strings.Cut(l, "=")
			got, ok := c.Config.Labels[k]
			match = match && ok && (!hasValue || got == v)
		}
		for n := range in["name"] {
			match = match && strings.Contains(c.Name, n)
		}
		if match {
			mounts := []map[string]any{}
			for _, m := range c.Mounts {
				mounts = append(mounts, map[string]any{"Type": m.Type, "Name": m.Name, "Destination": m.Destination})
			}
			created := time.Now().Add(-time.Hour)
			if t, err := time.Parse(time.RFC3339Nano, c.Created); err == nil {
				created = t
			}
			out = append(out, map[string]any{
				"Id": c.ID, "Names": []string{c.Name}, "Labels": c.Config.Labels, "State": c.State.Status, "ImageID": c.Image, "Mounts": mounts,
				"Created": created.Unix(), "HostConfig": map[string]any{"NetworkMode": string(c.HostConfig.NetworkMode)},
			})
		}
	}
	jsonReply(w)(http.StatusOK, out)
}

func (f *fakeDocker) inspectBody(c *container.InspectResponse) []byte {
	b, err := json.Marshal(c)
	if err != nil {
		f.t.Error(err)
	}
	return b
}

func (f *fakeDocker) serveImage(w http.ResponseWriter, r *http.Request, p string) {
	reply := jsonReply(w)
	ref := strings.TrimPrefix(p, "/images/")
	switch {
	case p == "/images/json":
		out := []map[string]any{}
		for _, im := range f.images {
			out = append(out, map[string]any{"Id": im.id, "RepoTags": im.tags, "RepoDigests": im.digests, "Created": im.created, "Size": 10})
		}
		reply(http.StatusOK, out)
	case p == "/images/create":
		img := r.URL.Query().Get("fromImage") + ":" + r.URL.Query().Get("tag")
		if next := f.pulled; next != nil {
			f.untag(img)
			next.tags = append(next.tags, img)
			f.images[next.id] = next
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"status":"pulled"}`+"\n")
	case r.Method == http.MethodDelete:
		im := f.findImage(ref)
		if im == nil {
			notFound(w)
			return
		}
		if strings.HasPrefix(ref, "sha256:") {
			if len(im.tags) > 1 && r.URL.Query().Get("force") != "1" {
				reply(http.StatusConflict, map[string]string{"message": "unable to delete " + ref + " (must be forced) - image is referenced in multiple repositories"})
				return
			}
			delete(f.images, im.id)
		} else {
			norm, _ := NormalizeImage(ref)
			f.untag(norm)
			if len(im.tags) == 0 {
				delete(f.images, im.id)
			}
		}
		reply(http.StatusOK, []any{})
	case strings.HasSuffix(ref, "/tag"):
		im := f.findImage(strings.TrimSuffix(ref, "/tag"))
		if im == nil {
			notFound(w)
			return
		}
		target := r.URL.Query().Get("repo") + ":" + r.URL.Query().Get("tag")
		f.untag(target)
		im.tags = append(im.tags, target)
		w.WriteHeader(http.StatusCreated)
	default:
		im := f.findImage(strings.TrimSuffix(ref, "/json"))
		if im != nil && im.id == f.badImg {
			reply(http.StatusInternalServerError, map[string]string{"message": "injected inspect failure"})
			return
		}
		if im == nil {
			notFound(w)
			return
		}
		reply(http.StatusOK, map[string]any{
			"Id": im.id, "RepoTags": im.tags, "RepoDigests": im.digests, "Metadata": map[string]any{"LastTagTime": im.tagged},
			"Config": map[string]any{"Cmd": im.cmd, "Env": im.env, "Volumes": im.volumes, "Labels": im.labels},
		})
	}
}

func notFound(w http.ResponseWriter) {
	jsonReply(w)(http.StatusNotFound, map[string]string{"message": "not found"})
}

func (f *fakeDocker) serve(w http.ResponseWriter, r *http.Request) {
	p := versionPrefix.ReplaceAllString(r.URL.Path, "")
	w.Header().Set("Api-Version", "1.52")
	f.mu.Lock()
	failAll := f.failAll
	f.mu.Unlock()
	if failAll {
		jsonReply(w)(http.StatusInternalServerError, map[string]string{"message": "daemon broken"})
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := jsonReply(w)
	switch {
	case p == "/_ping":
		w.WriteHeader(http.StatusOK)
	case strings.HasPrefix(p, "/images/"):
		f.calls = append(f.calls, fakeCall{"image" + r.Method, p, r.URL.RawQuery})
		f.serveImage(w, r, p)
	case p == "/networks":
		reply(http.StatusOK, f.nets)
	case p == "/networks/create":
		var in struct{ Name string }
		decodeBody(r, &in)
		f.nets = append(f.nets, map[string]any{"Id": hexID(in.Name), "Name": in.Name, "Driver": "bridge", "Created": time.Now()})
		reply(http.StatusCreated, map[string]any{"Id": hexID(in.Name)})
	case strings.HasPrefix(p, "/networks/"):
		reply(http.StatusOK, map[string]any{"Name": strings.TrimPrefix(p, "/networks/")})
	case p == "/volumes":
		reply(http.StatusOK, map[string]any{"Volumes": f.vols})
	case p == "/volumes/create" && r.Method == http.MethodPost:
		var in struct{ Name string }
		decodeBody(r, &in)
		v := map[string]any{"Name": in.Name, "Driver": "local", "Mountpoint": "/var/lib/docker/volumes/" + in.Name + "/_data"}
		f.vols = append(f.vols, v)
		reply(http.StatusCreated, v)
	case strings.HasPrefix(p, "/volumes/") && r.Method == http.MethodGet:
		name := strings.TrimPrefix(p, "/volumes/")
		if name == f.badVol {
			reply(http.StatusInternalServerError, map[string]string{"message": "injected inspect failure"})
			return
		}
		if i := slices.IndexFunc(f.vols, func(v map[string]any) bool { return v["Name"] == name }); i >= 0 {
			reply(http.StatusOK, f.vols[i])
			return
		}
		notFound(w)
	case strings.HasPrefix(p, "/volumes/"):
		f.calls = append(f.calls, fakeCall{"volumeRemove", strings.TrimPrefix(p, "/volumes/"), ""})
		w.WriteHeader(http.StatusNoContent)
	case p == "/system/df" && f.badDF:
		reply(http.StatusInternalServerError, map[string]string{"message": "injected disk usage failure"})
	case p == "/system/df":
		reply(http.StatusOK, map[string]any{"BuildCacheUsage": map[string]any{"Items": f.cache}, "VolumeUsage": map[string]any{"Items": []any{}}})
	case p == "/build/prune":
		f.calls = append(f.calls, fakeCall{"buildPrune", "", r.URL.RawQuery})
		reply(http.StatusOK, map[string]any{"SpaceReclaimed": 1})
	case p == "/containers/create":
		if code := f.intercept("create", nil); code != 0 {
			reply(code, map[string]string{"message": "injected create failure"})
			return
		}
		f.create(w, r)
	case p == "/containers/json":
		if code := f.intercept("list", nil); code != 0 {
			reply(code, map[string]string{"message": "injected list failure"})
			return
		}
		f.list(w, r)
	case strings.HasPrefix(p, "/containers/"):
		f.serveContainer(w, r, p)
	default:
		notFound(w)
	}
}

func (f *fakeDocker) intercept(op string, c *container.InspectResponse) int {
	id := ""
	if c != nil {
		id = c.ID
	}
	f.calls = append(f.calls, fakeCall{op: op, id: id})
	if f.before == nil {
		return 0
	}
	return f.before(op, c)
}

func (f *fakeDocker) serveContainer(w http.ResponseWriter, r *http.Request, p string) {
	reply := jsonReply(w)
	parts := strings.Split(strings.TrimPrefix(p, "/containers/"), "/")
	c := f.find(parts[0])
	if c == nil {
		notFound(w)
		return
	}
	action := "delete"
	if len(parts) > 1 {
		action = parts[1]
	}
	if action == "json" && r.Method == http.MethodGet {
		action = "inspect"
	}
	if code := f.intercept(action, c); code != 0 {
		reply(code, map[string]string{"message": "injected " + action + " failure"})
		return
	}
	f.calls[len(f.calls)-1].query = r.URL.RawQuery
	switch action {
	case "delete":
		delete(f.ctrs, c.ID)
		w.WriteHeader(http.StatusNoContent)
	case "start":
		c.State.Running, c.State.Status = true, container.StateRunning
		w.WriteHeader(http.StatusNoContent)
	case "stop":
		f.stop(c)
		w.WriteHeader(http.StatusNoContent)
	case "rename":
		c.Name = "/" + r.URL.Query().Get("name")
		if f.slowMv {
			f.slowMv = false
			reply(http.StatusInternalServerError, map[string]string{"message": "context deadline exceeded"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case "logs":
		f.mu.Unlock()
		defer f.mu.Lock()
		w.WriteHeader(http.StatusOK)
		if f.logs != nil {
			f.logs(w)
		}
	case "inspect":
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(f.inspectBody(c))
	default:
		notFound(w)
	}
}

type fakeRuntime struct {
	engine.Runtime
	name string
	cli  *client.Client
}

func (r fakeRuntime) Name() string        { return r.name }
func (r fakeRuntime) User() string        { return engine.UserOf(r.name) }
func (r fakeRuntime) Socket() string      { return "/run/" + r.name }
func (r fakeRuntime) API() *client.Client { return r.cli }

type fakeEngines struct {
	mu   sync.Mutex
	list []engine.Runtime
}

func (e *fakeEngines) All(context.Context) ([]engine.Runtime, []engine.Probe) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.list), nil
}

func (e *fakeEngines) set(list ...engine.Runtime) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.list = list
}

type rig struct {
	t      *testing.T
	s      *Service
	docker *fakeDocker
	st     *store.Store
	runner *jobs.Runner
	eng    *fakeEngines
}

func newRig(t *testing.T, tune ...func(*Deps)) *rig {
	t.Helper()
	ctx := t.Context()
	st := storetest.Open(t)
	box, err := secrets.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	docker := newFakeDocker(t)
	eng := &fakeEngines{list: []engine.Runtime{fakeRuntime{name: "docker", cli: docker.cli}}}
	deps := Deps{Store: st, Box: box}
	for _, fn := range tune {
		fn(&deps)
	}
	s := NewService(eng, events.NewBroker(), deps)
	s.stableWait = time.Millisecond
	s.settleWait = time.Millisecond
	s.healthPoll = time.Millisecond
	s.timeout = 2 * time.Second
	runner := jobs.NewRunner(st, events.NewBroker(), 2)
	runner.Register(jobs.Kind{Name: JobCreate, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p CreateParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return s.RunCreate(ctx, run, p)
	}})
	runner.Register(jobs.Kind{Name: JobUpdate, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p UpdateParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return nil, s.RunUpdate(ctx, run, p)
	}})
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return &rig{t: t, s: s, docker: docker, st: st, runner: runner, eng: eng}
}

func (r *rig) wait(j *jobs.Job) *jobs.Job {
	r.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !j.Done() {
		if time.Now().After(deadline) {
			r.t.Fatalf("job %s still %s", j.Kind, j.Status)
		}
		time.Sleep(5 * time.Millisecond)
		var err error
		if j, err = r.runner.Get(r.t.Context(), j.ID); err != nil {
			r.t.Fatal(err)
		}
	}
	var key string
	if err := r.st.DB.QueryRowContext(r.t.Context(), "SELECT lock_key FROM jobs WHERE id = ?", j.ID).Scan(&key); err != nil {
		r.t.Fatal(err)
	}
	for key != "" {
		if release, ok := r.runner.TryHold(key); ok {
			release()
			break
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("job %s still holds %s", j.Kind, key)
		}
		time.Sleep(time.Millisecond)
	}
	return j
}

func (r *rig) recreate(f ContainerForm, id string) *jobs.Job {
	r.t.Helper()
	_, j, err := r.s.submitCreate(r.t.Context(), r.runner, f, id)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.wait(j)
}

func (r *rig) mustRecreate(f ContainerForm, id string) {
	r.t.Helper()
	if j := r.recreate(f, id); j.Status != jobs.StatusSucceeded {
		r.t.Fatalf("recreate: %s %s", j.Status, j.Error)
	}
}

func (r *rig) update(id string) *jobs.Job {
	r.t.Helper()
	return r.updateTo(id, "")
}

func (r *rig) updateTo(id, tag string) *jobs.Job {
	r.t.Helper()
	_, j, err := r.s.submitUpdate(r.t.Context(), r.runner, id, tag, false, false)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.wait(j)
}

func (r *rig) form(id string) ContainerForm {
	r.t.Helper()
	out, err := r.s.Form(r.t.Context(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return out.Form
}
