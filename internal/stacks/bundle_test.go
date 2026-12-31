package stacks

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/compose"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func withSetup(t *testing.T, svc *Service, row db.Stack, st StackSetup) db.Stack {
	t.Helper()
	files, envs, profiles := encodeSetup(st)
	if err := svc.deps.Store.Q.SetStackSetup(t.Context(), db.SetStackSetupParams{Files: files, EnvFiles: envs, Profiles: profiles, UpdatedAt: store.Now(), ID: row.ID}); err != nil {
		t.Fatal(err)
	}
	got, err := svc.row(t.Context(), row.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func writeTree(t *testing.T, dir string, files map[string]string, mode os.FileMode) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
}

func modeOf(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func fieldOf(err error) string {
	if fe, ok := errors.AsType[*fielderr.Error](err); ok {
		return fe.Field
	}
	return ""
}

func TestBundleEditSequence(t *testing.T) {
	svc, row := newTestService(t)
	ctx := t.Context()
	row.Source = "import"
	row = withSetup(t, svc, row, StackSetup{Files: []string{"docker-compose.yml", "override.yml"}, EnvFiles: []string{"apps/api/.env", ".env"}})
	main := "services:\n  web:\n    image: nginx:${TAG}\n"
	writeTree(t, row.Dir, map[string]string{"docker-compose.yml": main, "override.yml": "services:\n  web:\n    environment: {A: \"1\"}\n"}, 0o644)
	writeTree(t, row.Dir, map[string]string{"apps/api/.env": "TAG=1.28\n", ".env": "TAG=1.29\n"}, 0o640)

	files, err := svc.Files(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range files.Files {
		paths = append(paths, f.Kind+":"+f.Path)
	}
	if !slices.Equal(paths, []string{"compose:docker-compose.yml", "compose:override.yml", "env:apps/api/.env", "env:.env"}) {
		t.Fatalf("paths %v", paths)
	}
	d, err := svc.Get(ctx, row.ID)
	if err != nil || d.Error != "" || d.Items[0].Image != "nginx:1.29" || d.File != "docker-compose.yml" {
		t.Fatalf("later env file must win: %+v %v", d, err)
	}

	if _, _, err := svc.Save(ctx, row.ID, StackApply{StackBundle: Simple(Files{Compose: main})}, "admin"); !errors.Is(err, ErrInvalid) || fieldOf(err) != "files" {
		t.Fatalf("a bundle of other files must be refused: %v", err)
	}

	next := files.clone()
	next.Files[1].Content = "services:\n  web:\n    environment: {A: \"2\"}\n"
	next.Files[3].Content = "TAG=1.30"
	_, vid, err := svc.Save(ctx, row.ID, StackApply{StackBundle: next, Base: files.Hash}, "admin")
	if err != nil || vid == "" {
		t.Fatalf("save %q %v", vid, err)
	}
	if got, _ := os.ReadFile(filepath.Join(row.Dir, ".env")); string(got) != "TAG=1.30\n" {
		t.Fatalf(".env %q", got)
	}
	if m := modeOf(t, filepath.Join(row.Dir, "docker-compose.yml")); m != 0o644 {
		t.Fatalf("compose mode changed to %o", m)
	}
	if m := modeOf(t, filepath.Join(row.Dir, "apps/api/.env")); m != 0o640 {
		t.Fatalf("env mode changed to %o", m)
	}
	if left, _ := filepath.Glob(filepath.Join(row.Dir, ".*.*")); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
	v, err := svc.Version(ctx, row.ID, vid)
	if err != nil || len(v.Files) != 4 || v.Files[3].Content != "TAG=1.30\n" || v.Files[2].Content != "TAG=1.28\n" || v.hash() != next.normalized().hash() {
		t.Fatalf("version %+v %v", v, err)
	}
	if _, _, err := svc.Save(ctx, row.ID, StackApply{StackBundle: next, Base: files.Hash}, "admin"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale base: %v", err)
	}

	bad := next.clone()
	bad.Files[2].Content = "TAG='x\n"
	if plan, err := svc.Plan(ctx, row.ID, bad); err != nil || plan.Valid || plan.Field != "apps/api/.env" {
		t.Fatalf("env error field: %+v %v", plan, err)
	}
	bad = next.clone()
	bad.Files[1].Content = "services:\n  web:\n    image: [\n"
	if plan, err := svc.Plan(ctx, row.ID, bad); err != nil || plan.Valid || plan.Field != "override.yml" {
		t.Fatalf("override error field: %+v %v", plan, err)
	}
	plan, err := svc.Plan(ctx, row.ID, next)
	if err != nil || !plan.Valid || plan.Changes != 0 {
		t.Fatalf("unchanged plan %+v %v", plan, err)
	}

	real := filepath.Join(t.TempDir(), "real.env")
	if err := os.WriteFile(real, []byte("TAG=9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(row.Dir, ".env")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(row.Dir, ".env")); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Files(ctx, row.ID); err == nil {
		t.Fatal("a symlink out of the stack directory must not be read")
	}
	edited := next.clone()
	edited.Files[3].Content = "TAG=2\n"
	if _, _, err := svc.Save(ctx, row.ID, StackApply{StackBundle: edited}, "admin"); err == nil {
		t.Fatal("a symlinked env file must not be written")
	}
	if got, _ := os.ReadFile(real); string(got) != "TAG=9\n" {
		t.Fatalf("symlink target written: %q", got)
	}
}

func TestDefaultEnvIsOptional(t *testing.T) {
	svc, row := newTestService(t)
	ctx := t.Context()
	steps := []Files{
		{Compose: composeA, Env: "TOKEN=one"},
		{Compose: composeA},
		{Compose: composeA, Env: "TOKEN=two"},
	}
	for i, f := range steps {
		if _, _, err := svc.Save(ctx, row.ID, StackApply{StackBundle: Simple(f)}, "admin"); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		_, err := os.Stat(filepath.Join(row.Dir, ".env"))
		if exists := err == nil; exists != (f.Env != "") {
			t.Fatalf("step %d: .env exists %v", i, exists)
		}
		got, err := svc.Files(ctx, row.ID)
		if err != nil || got.Simple() != (Files{Compose: normalizeText(f.Compose), Env: normalizeText(f.Env)}) {
			t.Fatalf("step %d: files %+v %v", i, got, err)
		}
	}
}

func TestRetagEditsTheFileThatSetsTheImage(t *testing.T) {
	b := StackBundle{Files: []StackFile{
		{Path: "compose.yml", Kind: KindCompose, Content: "services:\n  web:\n    image: nginx:1.25.3\n  db:\n    image: postgres:17\n"},
		{Path: "override.yml", Kind: KindCompose, Content: "services:\n  web:\n    image: nginx:1.25.3\n  db:\n    environment: {A: \"1\"}\n"},
		{Path: ".env", Kind: KindEnv},
	}}
	next, file, err := retagBundle(b, "web", "nginx:1.25.3", "1.25.3", "1.25.4")
	if err != nil || file != "override.yml" || next.Files[0].Content != b.Files[0].Content || !strings.Contains(next.Files[1].Content, "nginx:1.25.4") {
		t.Fatalf("web: %s %+v %v", file, next, err)
	}
	next, file, err = retagBundle(b, "db", "postgres:17", "17", "18")
	if err != nil || file != "compose.yml" || !strings.Contains(next.Files[0].Content, "postgres:18") || next.Files[1].Content != b.Files[1].Content {
		t.Fatalf("db: %s %+v %v", file, next, err)
	}
	if b.Files[1].Content != "services:\n  web:\n    image: nginx:1.25.3\n  db:\n    environment: {A: \"1\"}\n" {
		t.Fatal("retag changed its input")
	}
}

type fakeContainer struct {
	project, service, dir, files, env, hash string
	name, state, number, replace            string
	aliases                                 []string
	created                                 int64
	oneoff                                  bool
	nets, writes                            []string
}

type apiRuntime struct {
	engine.Runtime
	name string
	cli  *client.Client
}

func (r apiRuntime) Name() string        { return r.name }
func (r apiRuntime) Socket() string      { return "/run/fake.sock" }
func (r apiRuntime) API() *client.Client { return r.cli }

type apiRuntimes struct{ rt apiRuntime }

func (a apiRuntimes) All(context.Context) ([]engine.Runtime, []engine.Probe) {
	return []engine.Runtime{a.rt}, nil
}

var fakeLists atomic.Int64

var fakeRemoved struct {
	sync.Mutex
	ids []string
}

func removedIDs() []string {
	fakeRemoved.Lock()
	defer fakeRemoved.Unlock()
	out := fakeRemoved.ids
	fakeRemoved.ids = nil
	return out
}

func fakeDocker(t *testing.T, list *[]fakeContainer) apiRuntimes {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/networks/") {
			fakeRemoved.Lock()
			fakeRemoved.ids = append(fakeRemoved.ids, "network:"+r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
			fakeRemoved.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/rename") {
			id := strings.TrimSuffix(r.URL.Path, "/rename")
			for _, c := range *list {
				if c.name == r.URL.Query().Get("name") {
					http.Error(w, `{"message":"name in use"}`, http.StatusConflict)
					return
				}
			}
			fakeRemoved.Lock()
			fakeRemoved.ids = append(fakeRemoved.ids, "rename:"+id[strings.LastIndex(id, "/")+1:]+"="+r.URL.Query().Get("name"))
			fakeRemoved.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if action := path.Base(r.URL.Path); r.Method == http.MethodPost && (action == "start" || action == "stop") {
			if action == "stop" && !slices.ContainsFunc(*list, func(c fakeContainer) bool { return len(c.writes) > 0 }) {
				http.NotFound(w, r)
				return
			}
			fakeRemoved.Lock()
			fakeRemoved.ids = append(fakeRemoved.ids, action+":"+path.Base(path.Dir(r.URL.Path)))
			fakeRemoved.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/containers/") {
			fakeRemoved.Lock()
			fakeRemoved.ids = append(fakeRemoved.ids, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
			fakeRemoved.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if i := strings.Index(r.URL.Path, "/volumes/"); i >= 0 && r.Method == http.MethodGet {
			name := r.URL.Path[i+len("/volumes/"):]
			if !strings.HasSuffix(name, "_data") {
				http.Error(w, `{"message":"no such volume"}`, http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Name": name, "Driver": "local"})
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/containers/json") {
			http.NotFound(w, r)
			return
		}
		fakeLists.Add(1)
		var want string
		if f := r.URL.Query().Get("filters"); f != "" {
			var fs map[string]map[string]bool
			_ = json.Unmarshal([]byte(f), &fs)
			for l := range fs["label"] {
				if v, ok := strings.CutPrefix(l, LabelProject+"="); ok {
					want = v
				}
			}
		}
		out := []map[string]any{}
		for i, c := range *list {
			if want != "" && c.project != want {
				continue
			}
			nets := map[string]any{}
			for _, n := range c.nets {
				nets[n] = map[string]any{}
			}
			mounts := []map[string]any{}
			for _, src := range c.writes {
				mounts = append(mounts, map[string]any{"Type": "bind", "Source": src, "RW": true})
			}
			out = append(out, map[string]any{
				"Mounts": mounts, "NetworkSettings": map[string]any{"Networks": nets},
				"Id": strings.Repeat(string(rune('a'+i)), 12), "Names": append(slices.Clone(c.aliases), "/"+cmp.Or(c.name, c.project+"-"+c.service+"-1")),
				"State": cmp.Or(c.state, "running"), "Status": "Up", "Image": "img", "Created": c.created,
				"Labels": map[string]string{LabelProject: c.project, LabelService: c.service, LabelWorkdir: c.dir, LabelConfigFiles: c.files, LabelEnvFiles: c.env, LabelConfigHash: c.hash, LabelOneoff: map[bool]string{true: "True", false: "False"}[c.oneoff], compose.LabelNumber: cmp.Or(c.number, "1"), compose.LabelReplace: c.replace},
			})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.52"))
	if err != nil {
		t.Fatal(err)
	}
	return apiRuntimes{rt: apiRuntime{name: "docker", cli: cli}}
}

func TestImportReadsComposeLabels(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := t.Context()
	base := t.TempDir()
	shop := filepath.Join(base, "shop")
	writeTree(t, shop, map[string]string{
		"docker-compose.yml": "services:\n  api:\n    image: php:${PHP}\n  web:\n    image: nginx:1.29\n  tools:\n    image: busybox\n    profiles: [debug]\n  docs:\n    image: busybox\n    profiles: [docs]\n",
		"apps/api/.env":      "PHP=8.3\n",
		".env":               "PHP=8.4\n",
	}, 0o644)
	other := filepath.Join(base, "other")
	writeTree(t, other, map[string]string{"compose.yml": "services:\n  id:\n    image: busybox\n"}, 0o644)
	list := []fakeContainer{
		{project: "shop", service: "api", dir: shop, files: shop + "/docker-compose.yml", env: shop + "/apps/api/.env", created: 100},
		{project: "shop", service: "web", dir: shop, files: shop + "/docker-compose.yml", env: shop + "/apps/api/.env," + shop + "/.env", created: 200},
		{project: "shop", service: "tools", dir: shop, files: shop + "/docker-compose.yml", env: shop + "/apps/api/.env", created: 150},
		{project: "index", service: "api", dir: shop, files: shop + "/docker-compose.yml", created: 100},
		{project: "index", service: "id", dir: other, files: other + "/compose.yml", created: 300},
		{project: "far", service: "x", dir: other, files: base + "/shared.yml", created: 100},
	}
	svc.deps.Engines = fakeDocker(t, &list)

	d, err := svc.Import(ctx, StackImport{Name: "shop", Runtime: "docker"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	want := StackSetup{Files: []string{"docker-compose.yml"}, EnvFiles: []string{"apps/api/.env", ".env"}, Profiles: []string{"debug"}}
	if d.Setup == nil || !d.Setup.equal(want) {
		t.Fatalf("setup %+v", d.Setup)
	}
	row, err := svc.row(ctx, d.ID)
	if err != nil || !setupOf(row).equal(want) {
		t.Fatalf("stored setup %+v %v", setupOf(row), err)
	}
	inv := svc.invocation(row, "/s", nil, nil, []string{"up"}, nil)
	if inv.File != "docker-compose.yml" || len(inv.More) != 0 || !slices.Equal(inv.EnvFiles, want.EnvFiles) || !slices.Equal(inv.Profiles, []string{"debug"}) {
		t.Fatalf("invocation %+v", inv)
	}
	for _, it := range d.Items {
		if it.Name == "api" && it.Image != "php:8.4" {
			t.Fatalf("api image %s", it.Image)
		}
	}
	v, err := svc.lastVersion(ctx, d.ID)
	if err != nil || len(v.Files) != 3 || v.Status != "applied" {
		t.Fatalf("imported version %+v %v", v, err)
	}

	if _, err := svc.Import(ctx, StackImport{Name: "index", Runtime: "docker"}, "admin"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "several directories") {
		t.Fatalf("shared project name: %v", err)
	}
	if _, err := svc.Import(ctx, StackImport{Name: "far", Runtime: "docker"}, "admin"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "outside the project directory") {
		t.Fatalf("file outside the dir: %v", err)
	}
	if _, err := svc.Import(ctx, StackImport{Name: "shop", Runtime: "docker"}, "admin"); !errors.Is(err, ErrExists) {
		t.Fatalf("second import: %v", err)
	}
}

func TestSimpleChangeKeepsTheStackFiles(t *testing.T) {
	svc, row := newTestService(t)
	ctx := t.Context()
	row = withSetup(t, svc, row, StackSetup{Files: []string{"compose.yml", "override.yml"}, EnvFiles: []string{"apps/api/.env", ".env"}})
	writeTree(t, row.Dir, map[string]string{"compose.yml": composeA, "override.yml": "services: {}\n", "apps/api/.env": "X=1\n", ".env": "TOKEN=old\n"}, 0o644)
	cur, err := svc.Files(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := cur.Simple(); got.Compose != composeA || got.Env != "TOKEN=old\n" {
		t.Fatalf("simple view %+v", got)
	}
	next, err := cur.WithSimple(Files{Compose: composeA, Env: "TOKEN=new\n"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Save(ctx, row.ID, StackApply{StackBundle: next}, "admin"); err != nil {
		t.Fatalf("a library change to a stack with more files: %v", err)
	}
	after, err := svc.Files(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Files[1].Content != "services: {}\n" || after.Files[2].Content != "X=1\n" || after.Files[3].Content != "TOKEN=new\n" {
		t.Fatalf("files after %+v", after.Files)
	}
	if got, err := (StackBundle{}).WithSimple(Files{Compose: "a"}); err != nil || len(got.Files) != 2 || got.Files[0].Path != defaultFile {
		t.Fatalf("empty bundle %+v %v", got, err)
	}
	moved := StackBundle{Files: []StackFile{{Path: "override.yml", Kind: KindCompose}, {Path: "docker-compose.yml", Kind: KindCompose}, {Path: "x.env", Kind: KindEnv}}}
	if got := moved.Simple(); got != (Files{}) {
		t.Fatalf("simple view without the library files %+v", got)
	}
	if _, err := moved.WithSimple(Files{Compose: "a"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a library change to a stack without compose.yml and .env: %v", err)
	}
}

func TestImportOneDirectoryOfASharedProject(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := t.Context()
	calls := 0
	svc.deps.Hasher = diskHasher(&calls)
	base := t.TempDir()
	river, id, junk := filepath.Join(base, "river", "index"), filepath.Join(base, "id", "index"), filepath.Join(base, "junk", "index")
	writeTree(t, river, map[string]string{"docker-compose.yml": "services:\n  web:\n    image: nginx:1.29\n  worker:\n    image: busybox\n"}, 0o644)
	writeTree(t, id, map[string]string{"docker-compose.yml": "services:\n  id:\n    image: busybox\n"}, 0o644)
	writeTree(t, junk, map[string]string{"compose.yml": "services:\n  web:\n    image: busybox\n"}, 0o644)
	list := []fakeContainer{
		{project: "index", service: "web", dir: river, files: river + "/docker-compose.yml", hash: "old", created: 100},
		{project: "index", service: "worker", dir: river, files: river + "/docker-compose.yml", hash: "old", created: 100},
		{project: "index", service: "id", dir: id, files: id + "/docker-compose.yml", hash: "id-hash", created: 300},
	}
	svc.deps.Engines = fakeDocker(t, &list)

	if _, err := svc.Import(ctx, StackImport{Name: "index", Runtime: "docker"}, "admin"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "several directories") {
		t.Fatalf("import without a dir: %v", err)
	}
	d, err := svc.Import(ctx, StackImport{Name: "index", Runtime: "docker", Dir: river, StackName: "river"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != "river" || d.Project != "index" || !slices.Equal(d.SharedWith, []string{id}) {
		t.Fatalf("imported %+v", d.StackSummary)
	}
	row, err := svc.row(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if inv := svc.invocation(row, "/s", nil, nil, nil, nil); inv.Project != "index" || inv.Dir != river {
		t.Fatalf("invocation %+v", inv)
	}
	if _, err := svc.Import(ctx, StackImport{Name: "index", Runtime: "docker", Dir: river, StackName: "again"}, "admin"); !errors.Is(err, ErrExists) {
		t.Fatalf("second import of the dir: %v", err)
	}
	if _, err := svc.Import(ctx, StackImport{Name: "index", Runtime: "docker", Dir: id, StackName: "river"}, "admin"); !errors.Is(err, ErrExists) {
		t.Fatalf("taken stack name: %v", err)
	}

	sums, err := svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(sums) != 3 {
		t.Fatalf("list %+v", sums)
	}
	for _, sum := range sums {
		switch {
		case sum.Name == "river":
			if !sum.Managed || sum.Services != 2 || sum.Running != 2 {
				t.Fatalf("river %+v", sum)
			}
		case sum.Name == "index" && sum.Dir == id:
			if sum.Managed || sum.Services != 1 || !slices.Equal(sum.SharedWith, []string{river}) {
				t.Fatalf("external id dir %+v", sum)
			}
		}
	}

	writeTree(t, river, map[string]string{"docker-compose.yml": "services:\n  web:\n    image: nginx:1.30\n  worker:\n    image: busybox\n"}, 0o644)
	if err := svc.Sync(ctx, false); err != nil {
		t.Fatal(err)
	}
	v, err := svc.lastVersion(ctx, d.ID)
	if err != nil || v.Actor != diskActor || v.Status != "saved" {
		t.Fatalf("hand edit %+v %v", v, err)
	}
	want, err := svc.deps.Hasher(ctx, svc.invocation(row, "/s", nil, nil, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	list[0].hash, list[1].hash = want["web"], want["worker"]
	if err := svc.Sync(ctx, false); err != nil {
		t.Fatal(err)
	}
	if v, err := svc.lastVersion(ctx, d.ID); err != nil || v.Status != "applied" {
		t.Fatalf("after up %+v %v", v, err)
	}

	saved := list
	list = nil
	if _, _, err := svc.Create(ctx, StackCreate{Name: "index", Compose: "services:\n  x:\n    image: busybox\n"}, "admin"); !errors.Is(err, ErrExists) {
		t.Fatalf("create over a stopped shared project: %v", err)
	}
	list = saved
	if _, err := svc.Import(ctx, StackImport{Name: "index", Runtime: "docker", Dir: id}, "admin"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "a name of its own") {
		t.Fatalf("shared dir under the project name: %v", err)
	}
	idStack, err := svc.Import(ctx, StackImport{Name: "index", Runtime: "docker", Dir: id, StackName: "pocket"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if idStack.Name != "pocket" || idStack.Project != "index" || !idStack.Shared || !slices.Equal(idStack.SharedWith, []string{river}) {
		t.Fatalf("second dir of a shared project %+v", idStack.StackSummary)
	}
	if _, _, err := svc.Create(ctx, StackCreate{Name: "river", Compose: "services:\n  x:\n    image: busybox\n"}, "admin"); !errors.Is(err, ErrExists) {
		t.Fatalf("create over a stack name: %v", err)
	}
	list = nil
	if err := svc.CheckStop(ctx, idStack.ID, false, false, false); !errors.Is(err, ErrJoint) {
		t.Fatalf("down of a joint stack whose other dirs are gone: %v", err)
	}
	if err := svc.CheckStop(ctx, idStack.ID, true, true, false); !errors.Is(err, ErrJoint) {
		t.Fatalf("delete with volumes of a joint stack: %v", err)
	}
	if err := svc.CheckStop(ctx, idStack.ID, true, false, true); !errors.Is(err, ErrJoint) {
		t.Fatalf("delete with purge of a joint stack: %v", err)
	}
	if err := svc.CheckStop(ctx, idStack.ID, true, false, false); err != nil {
		t.Fatalf("forgetting a joint stack: %v", err)
	}
	if d, err := svc.Get(ctx, idStack.ID); err != nil || !d.Shared || len(d.SharedWith) != 1 {
		t.Fatalf("joint stack without live containers %+v %v", d, err)
	}

	solo := filepath.Join(base, "solo")
	writeTree(t, solo, map[string]string{"compose.yml": "services:\n  app:\n    image: busybox\n"}, 0o644)
	list = append(saved, fakeContainer{project: "index", service: "web", dir: junk, files: junk + "/compose.yml", created: 400}, fakeContainer{project: "solo", service: "app", dir: solo, files: solo + "/compose.yml", created: 400})
	if _, err := svc.Import(ctx, StackImport{Name: "index", Runtime: "docker", Dir: junk, StackName: "solo"}, "admin"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "already runs") {
		t.Fatalf("stack name of a running project: %v", err)
	}
	if _, err := svc.Import(ctx, StackImport{Name: "solo", Runtime: "docker", StackName: "other"}, "admin"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "only a directory of a shared") {
		t.Fatalf("own name for a project of one dir: %v", err)
	}
	list = list[len(saved):]
	sums, err = svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(sums, func(s StackSummary) bool { return s.Dir == junk }); i < 0 || !slices.Equal(sums[i].SharedWith, []string{id, river}) {
		t.Fatalf("external dir whose project is also a stopped stack %+v", sums)
	}
	if j, err := svc.Import(ctx, StackImport{Name: "index", Runtime: "docker", Dir: junk, StackName: "junk"}, "admin"); err != nil || !j.Shared {
		t.Fatalf("dir with a service name of another dir %+v %v", j, err)
	}
}
