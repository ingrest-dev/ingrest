package stacks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/compose"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func diskHasher(calls *int) Hasher {
	return func(_ context.Context, inv compose.Invocation) (map[string]string, error) {
		*calls++
		h := sha256.New()
		for _, f := range append(append([]string{inv.File}, inv.More...), inv.EnvFiles...) {
			b, err := os.ReadFile(filepath.Join(inv.Dir, f))
			if err != nil {
				return nil, err
			}
			h.Write([]byte(f + "\x00"))
			h.Write(b)
		}
		sum := hex.EncodeToString(h.Sum(nil))[:12]
		out := map[string]string{}
		raw, _ := os.ReadFile(filepath.Join(inv.Dir, inv.File))
		for _, svc := range []string{"web", "worker", "tools"} {
			if strings.Contains(string(raw), "  "+svc+":") {
				out[svc] = svc + "-" + sum
			}
		}
		return out, nil
	}
}

func TestSyncFollowsTheDisk(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "shop")
	compose1 := "services:\n  web:\n    image: nginx:1.29\n  worker:\n    image: busybox\n"
	writeTree(t, dir, map[string]string{"docker-compose.yml": compose1, ".env": "A=1\n"}, 0o644)
	calls := 0
	hasher := diskHasher(&calls)
	svc.deps.Hasher = hasher
	file := dir + "/docker-compose.yml"
	var list []fakeContainer
	up := func(env string, at int64) {
		t.Helper()
		var envFiles []string
		for f := range strings.SplitSeq(env, ",") {
			if f != "" {
				envFiles = append(envFiles, strings.TrimPrefix(f, dir+"/"))
			}
		}
		want, err := hasher(ctx, compose.Invocation{Dir: dir, File: "docker-compose.yml", EnvFiles: envFiles})
		if err != nil {
			t.Fatal(err)
		}
		calls--
		list = list[:0]
		for _, name := range slices.Sorted(func(yield func(string) bool) {
			for k := range want {
				if !yield(k) {
					return
				}
			}
		}) {
			list = append(list, fakeContainer{project: "shop", service: name, dir: dir, files: file, env: env, hash: want[name], created: at})
		}
	}
	up("", 100)
	svc.deps.Engines = fakeDocker(t, &list)
	d, err := svc.Import(ctx, StackImport{Name: "shop", Runtime: "docker"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	id := d.ID

	type state struct {
		versions  int
		status    string
		actor     string
		unapplied bool
		files     []string
	}
	check := func(step string, want state) {
		t.Helper()
		if err := svc.Sync(ctx, false); err != nil {
			t.Fatalf("%s: sync %v", step, err)
		}
		vs, err := svc.Versions(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		det, err := svc.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		f, err := svc.Files(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var paths []string
		for _, x := range f.Files {
			paths = append(paths, x.Path)
		}
		got := state{versions: len(vs), status: vs[0].Status, actor: vs[0].Actor, unapplied: det.Unapplied, files: paths}
		if got.versions != want.versions || got.status != want.status || got.actor != want.actor || got.unapplied != want.unapplied || !slices.Equal(got.files, want.files) {
			t.Fatalf("%s: got %+v, want %+v", step, got, want)
		}
		row, err := svc.row(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		_, invalid := loadBundle(ctx, row.Name, row.Dir, setupOf(row), f.StackBundle)
		last, err := svc.lastVersion(ctx, id)
		if err != nil || (invalid == nil) != (last.hash() == f.hash()) {
			t.Fatalf("%s: the newest version must be the disk exactly when the files are valid (invalid: %v)", step, invalid)
		}
	}
	base := []string{"docker-compose.yml", ".env"}

	check("imported", state{1, "applied", "admin", false, base})
	before := calls
	check("nothing changed", state{1, "applied", "admin", false, base})
	if calls != before {
		t.Fatalf("an unchanged stack ran compose config %d times", calls-before)
	}

	compose2 := strings.Replace(compose1, "1.29", "1.30", 1)
	writeTree(t, dir, map[string]string{"docker-compose.yml": compose2}, 0o644)
	check("edited on disk", state{2, "saved", diskActor, true, base})
	before = calls
	check("edited, synced again", state{2, "saved", diskActor, true, base})
	if calls != before {
		t.Fatal("the hash check is not cached")
	}

	writeTree(t, dir, map[string]string{"docker-compose.yml": compose2 + "  # second edit\n"}, 0o644)
	check("second edit before an apply", state{2, "saved", diskActor, true, base})

	up("", 200)
	check("just up", state{2, "applied", diskActor, false, base})

	writeTree(t, dir, map[string]string{"docker-compose.yml": compose2 + "  # note\n"}, 0o644)
	up("", 300)
	check("edited and up before a sync", state{3, "applied", diskActor, false, base})

	writeTree(t, dir, map[string]string{"docker-compose.yml": "services:\n  web:\n    image: [\n"}, 0o644)
	check("half-written file", state{3, "applied", diskActor, false, base})
	writeTree(t, dir, map[string]string{"docker-compose.yml": compose2 + "  # note\n"}, 0o644)
	check("file restored", state{3, "applied", diskActor, false, base})

	writeTree(t, dir, map[string]string{"apps/api/.env": "B=2\n"}, 0o600)
	up(dir+"/apps/api/.env,"+dir+"/.env", 400)
	check("run with env files", state{4, "applied", diskActor, false, []string{"docker-compose.yml", "apps/api/.env", ".env"}})
	row, _ := svc.row(ctx, id)
	if st := setupOf(row); !slices.Equal(st.EnvFiles, []string{"apps/api/.env", ".env"}) {
		t.Fatalf("setup %+v", st)
	}

	writeTree(t, dir, map[string]string{"apps/api/.env": "B=3\n"}, 0o600)
	up(dir+"/apps/api/.env,"+dir+"/.env", 450)
	list = append(list, fakeContainer{project: "shop", service: "web", dir: dir, files: file, env: list[0].env, hash: "other", created: 50, oneoff: true})
	check("one-off container", state{5, "applied", diskActor, false, []string{"docker-compose.yml", "apps/api/.env", ".env"}})

	writeTree(t, dir, map[string]string{".env": "A=2\n"}, 0o644)
	up(dir+"/apps/api/.env,"+dir+"/.env", 500)
	list = append(list, fakeContainer{project: "shop", service: "old", dir: dir, files: file, env: list[0].env, hash: "x", created: 60})
	check("orphan container", state{6, "saved", diskActor, true, []string{"docker-compose.yml", "apps/api/.env", ".env"}})

	if _, _, err := svc.Save(ctx, id, StackApply{StackBundle: mustFiles(t, svc, id), Note: "same"}, "admin"); err != nil {
		t.Fatal(err)
	}
	check("panel save of the disk files", state{6, "saved", diskActor, true, []string{"docker-compose.yml", "apps/api/.env", ".env"}})

	withTools := strings.Replace(compose2, "services:\n", "services:\n  tools:\n    image: busybox\n", 1)
	writeTree(t, dir, map[string]string{"docker-compose.yml": withTools}, 0o644)
	up(dir+"/apps/api/.env,"+dir+"/.env", 600)
	list = slices.DeleteFunc(list, func(c fakeContainer) bool { return c.service == "tools" })
	check("new service without containers", state{6, "saved", diskActor, true, []string{"docker-compose.yml", "apps/api/.env", ".env"}})
	writeTree(t, dir, map[string]string{"docker-compose.yml": strings.Replace(withTools, "image: busybox\n", "image: busybox\n    scale: 0\n", 1)}, 0o644)
	up(dir+"/apps/api/.env,"+dir+"/.env", 700)
	list = slices.DeleteFunc(list, func(c fakeContainer) bool { return c.service == "tools" })
	check("service scaled to zero", state{6, "applied", diskActor, false, []string{"docker-compose.yml", "apps/api/.env", ".env"}})
}

func mustFiles(t *testing.T, svc *Service, id string) StackBundle {
	t.Helper()
	f, err := svc.Files(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return f.StackBundle
}

func TestActiveProfilesPicksOneOfSeveral(t *testing.T) {
	dir := t.TempDir()
	row := db.Stack{Name: "p", Dir: dir}
	st := StackSetup{Files: []string{defaultFile}, EnvFiles: []string{}, Profiles: []string{}}
	b := StackBundle{Files: []StackFile{{Path: defaultFile, Kind: KindCompose, Content: "services:\n  web:\n    image: nginx\n  dbg:\n    image: busybox\n    profiles: [debug, all]\n  ops:\n    image: busybox\n    profiles: [ops, all]\n  extra:\n    image: busybox\n    profiles: [debug]\n"}, {Path: defaultEnv, Kind: KindEnv}}}
	pr := &project{services: map[string][]StackContainer{"web": {{}}, "dbg": {{}}, "extra": {{}}}}
	got, err := activeProfiles(t.Context(), row, st, b, pr)
	if err != nil || !slices.Equal(got, []string{"debug"}) {
		t.Fatalf("%v %v", got, err)
	}
	pr.services["ops"] = []StackContainer{{oneoff: true}}
	if got, _ = activeProfiles(t.Context(), row, st, b, pr); !slices.Equal(got, []string{"debug"}) {
		t.Fatalf("a one-off run turned a profile on: %v", got)
	}
	pr.services["ops"] = []StackContainer{{oneoff: true}, {}}
	if got, _ = activeProfiles(t.Context(), row, st, b, pr); !slices.Equal(got, []string{"debug", "ops"}) {
		t.Fatalf("%v", got)
	}
}

func TestSetupTreatsDefaultEnvAsImplicit(t *testing.T) {
	dir := "/srv/stacks/p"
	for _, tc := range []struct {
		env  []string
		want []string
	}{
		{[]string{dir + "/.env"}, []string{}},
		{[]string{dir + "/apps/api/.env", dir + "/.env"}, []string{"apps/api/.env", ".env"}},
		{nil, []string{}},
	} {
		pr := &project{name: "p", dir: dir, files: []string{dir + "/compose.yml"}, envFiles: tc.env}
		st, err := pr.setup()
		if err != nil || !slices.Equal(st.EnvFiles, tc.want) {
			t.Fatalf("%v: %+v %v", tc.env, st, err)
		}
	}
}

func TestAdoptSetupSkipsMissingFiles(t *testing.T) {
	svc, row := newTestService(t)
	dir := row.Dir
	writeTree(t, dir, map[string]string{defaultFile: "services:\n  web:\n    image: nginx\n"}, 0o644)
	pr := &project{runtime: row.Runtime, name: row.Name, dir: dir, files: []string{dir + "/" + defaultFile, dir + "/gone.yml"}, services: map[string][]StackContainer{}}
	got, err := svc.adoptSetup(t.Context(), row, pr)
	if err != nil || got.Files != row.Files {
		t.Fatalf("adopted a setup with a missing file: %s %v", got.Files, err)
	}
	if fresh, _ := svc.row(t.Context(), row.ID); fresh.Files != row.Files {
		t.Fatalf("stored %s", fresh.Files)
	}
}

func TestWriteInRootOwnsNewDirs(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := writeInRoot(root, "apps/api/.env", []byte("A=1\n"), 0o600, false); err != nil {
		t.Fatal(err)
	}
	if fi, err := root.Stat("apps/api"); err != nil || !fi.IsDir() {
		t.Fatalf("%v %v", fi, err)
	}
	if err := writeInRoot(root, "apps/api/.env", []byte("A=2\n"), 0o600, false); err != nil {
		t.Fatal(err)
	}
}

func TestSyncCachesAFailedHashCheck(t *testing.T) {
	svc, row := newTestService(t)
	ctx := t.Context()
	writeTree(t, row.Dir, map[string]string{"compose.yml": composeA}, 0o644)
	list := []fakeContainer{{project: row.Name, service: "web", dir: row.Dir, files: row.Dir + "/compose.yml", hash: "h", created: 1}}
	svc.deps.Engines = fakeDocker(t, &list)
	calls := 0
	svc.deps.Hasher = func(context.Context, compose.Invocation) (map[string]string, error) {
		calls++
		return nil, os.ErrPermission
	}
	for range 3 {
		if _, err := svc.Get(ctx, row.ID); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("compose config ran %d times for unchanged files", calls)
	}
	writeTree(t, row.Dir, map[string]string{"compose.yml": composeA + "# edit\n"}, 0o644)
	if _, err := svc.Get(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("a change must check again: %d", calls)
	}
}

func fakeCompose(t *testing.T) *compose.Tool {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "docker-compose")
	script := "#!/bin/sh\nif [ \"$1\" = version ]; then echo 5.8.0; exit 0; fi\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return &compose.Tool{Paths: []string{bin}}
}

func TestSupersededVersionsAreNotApplied(t *testing.T) {
	svc, row := newTestService(t)
	ctx := t.Context()
	var list []fakeContainer
	svc.deps.Engines = fakeDocker(t, &list)
	svc.deps.Tool = fakeCompose(t)
	svc.deps.Hasher = func(context.Context, compose.Invocation) (map[string]string, error) { return map[string]string{}, nil }
	statuses := func() []string {
		t.Helper()
		vs, err := svc.Versions(ctx, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, v := range vs {
			out = append(out, v.Actor+":"+v.Status)
		}
		return out
	}
	save := func(c string) string {
		t.Helper()
		_, vid, err := svc.Save(ctx, row.ID, StackApply{StackBundle: Simple(Files{Compose: c})}, "admin")
		if err != nil || vid == "" {
			t.Fatalf("save %q %v", vid, err)
		}
		return vid
	}
	v1 := save(composeA)
	svc.deps.Snapshot = func(context.Context, io.Writer, string, string, []string) error {
		save(composeA + "# during the apply\n")
		return nil
	}
	if err := svc.RunApply(ctx, io.Discard, JobParams{StackID: row.ID, VersionID: v1, Snapshot: true}); err != nil {
		t.Fatal(err)
	}
	if got := statuses(); !slices.Equal(got, []string{"admin:pending", "admin:saved"}) {
		t.Fatalf("after an apply overtaken by a save: %v", got)
	}
	svc.deps.Snapshot = nil
	if err := svc.RunApply(ctx, io.Discard, JobParams{StackID: row.ID}); err != nil {
		t.Fatal(err)
	}
	if got := statuses(); !slices.Equal(got, []string{"admin:applied", "admin:saved"}) {
		t.Fatalf("after applying the newest: %v", got)
	}

	v3 := save(composeA + "# third\n")
	writeTree(t, row.Dir, map[string]string{"compose.yml": composeA + "# by hand\n"}, 0o640)
	if err := svc.Sync(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got := statuses(); !slices.Equal(got, []string{"disk:saved", "admin:saved", "admin:applied", "admin:saved"}) {
		t.Fatalf("a hand edit over a pending version: %v", got)
	}
	if err := svc.RunApply(ctx, io.Discard, JobParams{StackID: row.ID, VersionID: v3}); err != nil {
		t.Fatal(err)
	}
	if got := statuses(); got[1] != "admin:saved" {
		t.Fatalf("a queued apply of an overtaken version settled it: %v", got)
	}
}

func TestHandEditsKeepTheirOwnVersions(t *testing.T) {
	svc, row := newTestService(t)
	ctx := t.Context()
	var list []fakeContainer
	svc.deps.Engines = fakeDocker(t, &list)
	svc.deps.Hasher = func(context.Context, compose.Invocation) (map[string]string, error) { return map[string]string{}, nil }
	actors := func(step string, want ...string) []db.StackVersion {
		t.Helper()
		vs, err := svc.deps.Store.Q.ListStackVersions(ctx, db.ListStackVersionsParams{StackID: row.ID, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, v := range vs {
			got = append(got, v.Actor+":"+v.Status)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s: versions %v, want %v", step, got, want)
		}
		return vs
	}
	write := func(c string) { t.Helper(); writeTree(t, row.Dir, map[string]string{"compose.yml": c}, 0o644) }

	write(composeA)
	if err := svc.Sync(ctx, false); err != nil {
		t.Fatal(err)
	}
	actors("first sync", "disk:saved")

	write(composeA + "# hand\n")
	if _, _, err := svc.Save(ctx, row.ID, StackApply{StackBundle: Simple(Files{Compose: composeA + "# hand\n# panel\n"})}, "admin"); err != nil {
		t.Fatal(err)
	}
	vs := actors("panel save over a hand edit", "admin:pending", "disk:saved")
	if v, err := svc.Version(ctx, row.ID, vs[1].ID); err != nil || v.Simple().Compose != composeA+"# hand\n" {
		t.Fatalf("the hand edit must be its own version: %v", err)
	}

	write(composeA + "# hand 2\n")
	if err := svc.Sync(ctx, false); err != nil {
		t.Fatal(err)
	}
	actors("hand edit after a panel save", "disk:saved", "admin:saved", "disk:saved")

	last, err := svc.lastVersion(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.setStatus(last.ID, "failed"); err != nil {
		t.Fatal(err)
	}
	write(composeA + "# hand 3\n")
	if err := svc.Sync(ctx, false); err != nil {
		t.Fatal(err)
	}
	actors("a failed disk version stays", "disk:saved", "disk:failed", "admin:saved", "disk:saved")

	write(composeA + "# hand 4\n")
	if err := svc.Sync(ctx, false); err != nil {
		t.Fatal(err)
	}
	actors("a saved disk version collapses", "disk:saved", "disk:failed", "admin:saved", "disk:saved")
}

func TestFailedHashCheckIsRetried(t *testing.T) {
	svc, row := newTestService(t)
	ctx := t.Context()
	writeTree(t, row.Dir, map[string]string{"compose.yml": composeA}, 0o644)
	list := []fakeContainer{{project: row.Name, service: "app", dir: row.Dir, files: row.Dir + "/compose.yml", hash: "h", created: 1}}
	svc.deps.Engines = fakeDocker(t, &list)
	fail := true
	svc.deps.Hasher = func(context.Context, compose.Invocation) (map[string]string, error) {
		if fail {
			return nil, os.ErrPermission
		}
		return map[string]string{"app": "h"}, nil
	}
	get := func() bool {
		t.Helper()
		d, err := svc.Get(ctx, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		return d.Unapplied
	}
	if !get() {
		t.Fatal("a failed check must leave the stack unapplied")
	}
	fail = false
	if !get() {
		t.Fatal("a failed check is cached within the retry time")
	}
	c := svc.checks[row.ID]
	c.failed = c.failed.Add(-SyncEvery)
	svc.checks[row.ID] = c
	if get() {
		t.Fatal("a failed check must run again after the retry time")
	}
}

func TestSaveOverANewFileSetIsAConflict(t *testing.T) {
	svc, row := newTestService(t)
	ctx := t.Context()
	writeTree(t, row.Dir, map[string]string{"compose.yml": composeA}, 0o644)
	f, err := svc.Files(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	old, err := f.WithSimple(Files{Compose: composeA + "# panel\n"})
	if err != nil {
		t.Fatal(err)
	}
	writeTree(t, row.Dir, map[string]string{"override.yml": "services: {}\n"}, 0o644)
	withSetup(t, svc, row, StackSetup{Files: []string{"compose.yml", "override.yml"}})
	if _, _, err := svc.Save(ctx, row.ID, StackApply{StackBundle: old, Base: f.Hash}, "admin"); !errors.Is(err, ErrConflict) {
		t.Fatalf("a stale save over a new file set: %v", err)
	}
	if _, _, err := svc.Save(ctx, row.ID, StackApply{StackBundle: old}, "admin"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a save without base keeps the shape check: %v", err)
	}
}

func recordingCompose(t *testing.T) (*compose.Tool, func() []string) {
	return failingCompose(t, "never-matches")
}

func failingCompose(t *testing.T, fail string) (*compose.Tool, func() []string) {
	t.Helper()
	dir := t.TempDir()
	bin, log := filepath.Join(dir, "docker-compose"), filepath.Join(dir, "args")
	script := "#!/bin/sh\nif [ \"$1\" = version ]; then echo 5.8.0; exit 0; fi\necho \"$*\" >> " + log + "\ncase \"$*\" in *'" + fail + "'*) exit 1;; esac\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return &compose.Tool{Paths: []string{bin}}, func() []string {
		raw, _ := os.ReadFile(log)
		_ = os.Remove(log)
		var out []string
		for l := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
			if l != "" {
				out = append(out, l[strings.Index(l, "--project-name"):])
			}
		}
		return out
	}
}

func TestJointStackJobsLeaveContainersAlone(t *testing.T) {
	svc, demo := newTestService(t)
	ctx := t.Context()
	tool, calls := recordingCompose(t)
	svc.deps.Tool = tool
	svc.deps.Hasher = func(context.Context, compose.Invocation) (map[string]string, error) { return map[string]string{}, nil }
	base := t.TempDir()
	river, id := filepath.Join(base, "river", "index"), filepath.Join(base, "id", "index")
	riverCompose := "services:\n  web:\n    image: nginx:1.29\n  worker:\n    image: busybox\n"
	writeTree(t, river, map[string]string{"docker-compose.yml": riverCompose}, 0o644)
	writeTree(t, id, map[string]string{"docker-compose.yml": "services:\n  id:\n    image: busybox\n"}, 0o644)
	writeTree(t, demo.Dir, map[string]string{defaultFile: "services:\n  web:\n    image: nginx\n"}, 0o644)
	list := []fakeContainer{
		{project: "index", service: "web", dir: river, files: river + "/docker-compose.yml", created: 100},
		{project: "index", service: "worker", dir: river, files: river + "/docker-compose.yml", created: 100},
		{project: "index", service: "id", dir: id, files: id + "/docker-compose.yml", created: 300},
	}
	svc.deps.Engines = fakeDocker(t, &list)
	d, err := svc.Import(ctx, StackImport{Name: "index", Runtime: "docker", Dir: river, StackName: "river"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	has := func(got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("compose calls %q, want %q", got, want)
		}
		for i := range want {
			if !strings.HasSuffix(got[i], want[i]) {
				t.Fatalf("compose calls %q, want %q", got, want)
			}
		}
	}
	joint := func(step string, err error) {
		t.Helper()
		if !errors.Is(err, ErrJoint) || !strings.Contains(err.Error(), "river") || !strings.Contains(err.Error(), "separate") {
			t.Fatalf("%s: %v", step, err)
		}
	}
	removedIDs()
	for range 2 {
		snapshots := 0
		svc.deps.Snapshot = func(context.Context, io.Writer, string, string, []string) error { snapshots++; return nil }
		joint("apply", svc.RunApply(ctx, &out, JobParams{StackID: d.ID, Snapshot: true}))
		if snapshots != 0 {
			t.Fatal("a refused apply took a snapshot")
		}
		_, _, err := svc.Save(ctx, d.ID, StackApply{StackBundle: Simple(Files{Compose: riverCompose + "  extra:\n    image: busybox\n"})}, "admin")
		joint("save", err)
		joint("down", svc.RunDown(ctx, &out, JobParams{StackID: d.ID}))
		joint("exec", svc.Exec(ctx, &out, d.ID, "web", "true"))
		joint("update", svc.UpdateService(ctx, &out, ProjectRef{Runtime: "docker", Project: "index", Dir: river}, "web"))
		svc.live.at = time.Time{}
		joint("managed", svc.Managed(ctx, ProjectRef{Runtime: "docker", Project: "index", Dir: river}))
		has(calls())
		if b, err := svc.readBundle(mustRow(t, svc, d.ID)); err != nil || b.Files[0].Content != riverCompose {
			t.Fatalf("files after refused jobs %+v %v", b, err)
		}
		list = list[:2]
	}
	lists := fakeLists.Load()
	for range 20 {
		joint("managed", svc.Managed(ctx, ProjectRef{Runtime: "docker", Project: "index", Dir: river}))
	}
	if n := fakeLists.Load() - lists; n > 1 {
		t.Fatalf("an updates overview lists the containers %d times", n)
	}
	if err := svc.RunPull(ctx, &out, JobParams{StackID: d.ID}); err != nil {
		t.Fatal(err)
	}
	has(calls(), "--project-name index --project-directory "+river+" --file "+river+"/docker-compose.yml pull --ignore-buildable")

	list = append(list, fakeContainer{project: "index", service: "id", dir: id, files: id + "/docker-compose.yml", created: 300})
	out.Reset()
	if err := svc.RunDelete(ctx, &out, JobParams{StackID: d.ID, Volumes: true}); !errors.Is(err, ErrJoint) {
		t.Fatalf("delete with volumes: %v", err)
	}
	if err := svc.RunDelete(ctx, &out, JobParams{StackID: d.ID, Purge: true}); !errors.Is(err, ErrJoint) {
		t.Fatalf("delete with purge: %v", err)
	}
	if err := svc.RunDelete(ctx, &out, JobParams{StackID: d.ID}); err != nil {
		t.Fatal(err)
	}
	has(calls())
	if got := removedIDs(); len(got) != 0 || !strings.Contains(out.String(), "keep running") {
		t.Fatalf("delete of a joint stack removed %q: %s", got, out.String())
	}
	if _, err := svc.row(ctx, d.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("row after delete: %v", err)
	}

	if err := svc.RunApply(ctx, &out, JobParams{StackID: demo.ID}); err != nil {
		t.Fatal(err)
	}
	if err := svc.RunDown(ctx, &out, JobParams{StackID: demo.ID, Volumes: true}); err != nil {
		t.Fatal(err)
	}
	has(calls(), "compose.yml up --detach --remove-orphans --pull missing", "compose.yml down --remove-orphans --volumes")
}

func mustRow(t *testing.T, svc *Service, id string) db.Stack {
	t.Helper()
	row, err := svc.row(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return row
}
