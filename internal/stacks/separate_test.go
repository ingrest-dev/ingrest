package stacks

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/compose"
)

func TestSetProjectName(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"first key", "services:\n  web:\n    image: nginx\n", "name: river\nservices:\n  web:\n    image: nginx\n"},
		{"after comments", "# app\n\n# more\nservices: {}\n", "# app\n\n# more\nname: river\nservices: {}\n"},
		{"replaces", "name: index # old\nservices: {}\n", "name: river # old\nservices: {}\n"},
		{"replaces quoted", "services: {}\nname: \"index\"\n", "services: {}\nname: river\n"},
	}
	for _, c := range cases {
		if got, err := setProjectName(c.src, "river"); err != nil || got != c.want {
			t.Errorf("%s: %q %v", c.name, got, err)
		}
	}
	if got, err := setProjectName("services: {}\n", "123"); err != nil || got != "name: \"123\"\nservices: {}\n" {
		t.Errorf("numeric name: %q %v", got, err)
	}
	for _, bad := range []string{"{services: {}}\n", "  services: {}\n", "- a\n", "name: &n index\nservices: {}\n"} {
		if got, err := setProjectName(bad, "river"); err == nil {
			t.Errorf("%q: %q", bad, got)
		}
	}
}

func TestPinVolume(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"empty", "volumes:\n  data:\n", "volumes:\n  data:\n    name: index_data\n"},
		{"no newline", "volumes:\n  data:", "volumes:\n  data:\n    name: index_data"},
		{"braces", "volumes:\n  data: {}\nservices: {}\n", "volumes:\n  data:\n    name: index_data\nservices: {}\n"},
		{"tilde", "volumes:\n  data: ~\n", "volumes:\n  data:\n    name: index_data\n"},
		{"comment", "volumes:\n  data: # keep\n  logs:\n", "volumes:\n  data: # keep\n    name: index_data\n  logs:\n"},
		{"mapping", "volumes:\n    data:\n        driver: local\n", "volumes:\n    data:\n        name: index_data\n        driver: local\n"},
		{"named", "volumes:\n  data:\n    name: other\n", "volumes:\n  data:\n    name: other\n"},
	}
	for _, c := range cases {
		if got, err := pinVolume(c.src, "data", "index_data"); err != nil || got != c.want {
			t.Errorf("%s: %q %v", c.name, got, err)
		}
	}
	for _, bad := range []string{"volumes: {data: {}}\n", "volumes:\n  data: {driver: local}\n", "volumes:\n  logs:\n", "x: &v {}\nvolumes:\n  data: *v\n", "volumes:\r  data:\r", "volumes:\u2028  data:\u2028"} {
		if got, err := pinVolume(bad, "data", "index_data"); err == nil {
			t.Errorf("%q: %q", bad, got)
		}
	}
}

func TestSeparateGivesTheStackItsOwnProject(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := t.Context()
	tool, calls := recordingCompose(t)
	svc.deps.Tool = tool
	svc.deps.Hasher = func(context.Context, compose.Invocation) (map[string]string, error) { return map[string]string{}, nil }
	base := t.TempDir()
	river, id := filepath.Join(base, "river", "index"), filepath.Join(base, "id", "index")
	riverCompose := "# river\nservices:\n  web:\n    image: nginx:1.29\n    volumes: [data:/data, cache:/cache]\n  worker:\n    image: busybox\nvolumes:\n  data:\n  cache: {}\n"
	writeTree(t, river, map[string]string{"docker-compose.yml": riverCompose}, 0o644)
	writeTree(t, id, map[string]string{"docker-compose.yml": "services:\n  id:\n    image: busybox\n"}, 0o644)
	list := []fakeContainer{
		{project: "index", service: "web", dir: river, files: river + "/docker-compose.yml", created: 100, nets: []string{"index_default", "index_back"}},
		{project: "index", service: "worker", dir: river, files: river + "/docker-compose.yml", created: 100, nets: []string{"index_back"}},
		{project: "index", service: "id", dir: id, files: id + "/docker-compose.yml", created: 300, nets: []string{"index_default"}},
	}
	svc.deps.Engines = fakeDocker(t, &list)
	d, err := svc.Import(ctx, StackImport{Name: "index", Runtime: "docker", Dir: river, StackName: "river"}, "admin")
	if err != nil {
		t.Fatal(err)
	}

	sp, err := svc.Separation(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if sp.Project != "index" || sp.Name != "river" || !slices.Equal(sp.Volumes, []string{"index_data"}) {
		t.Fatalf("separation %+v", sp)
	}
	if !strings.Contains(sp.Diff, "+name: river") || !strings.Contains(sp.Diff, "+    name: index_data") || strings.Contains(sp.Diff, "index_cache") {
		t.Fatalf("diff %s", sp.Diff)
	}
	notes := strings.Join(sp.Notes, "\n")
	if !strings.Contains(notes, "Network index_default is shared") || strings.Contains(notes, "Network index_back") || !strings.Contains(notes, "index-web-1, index-worker-1") {
		t.Fatalf("notes %s", notes)
	}
	if b, _ := svc.readBundle(mustRow(t, svc, d.ID)); b.Files[0].Content != riverCompose {
		t.Fatal("the preview wrote the compose file")
	}
	calls()

	removedIDs()
	var out strings.Builder
	if err := svc.RunSeparate(ctx, &out, JobParams{StackID: d.ID}, "admin"); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if got := removedIDs(); !slices.Equal(got, []string{"aaaaaaaaaaaa", "bbbbbbbbbbbb", "network:index_back"}) {
		t.Fatalf("removed %q: the containers and networks of the dir and none of the other", got)
	}
	got := calls()
	if len(got) != 1 || !strings.HasPrefix(got[0], "--project-name river --project-directory "+river) || !strings.HasSuffix(got[0], "up --detach --remove-orphans --pull missing") {
		t.Fatalf("compose calls %q", got)
	}
	row := mustRow(t, svc, d.ID)
	b, _ := svc.readBundle(row)
	want := "# river\nname: river\nservices:\n  web:\n    image: nginx:1.29\n    volumes: [data:/data, cache:/cache]\n  worker:\n    image: busybox\nvolumes:\n  data:\n    name: index_data\n  cache: {}\n"
	if row.Project != "" || b.Files[0].Content != want {
		t.Fatalf("after the separation project %q\n%s", row.Project, b.Files[0].Content)
	}
	v, err := svc.lastVersion(ctx, d.ID)
	if err != nil || v.Status != "applied" || v.Actor != "admin" || !strings.Contains(v.Note, "separate") {
		t.Fatalf("version %+v %v", v, err)
	}

	list = append(list[2:], fakeContainer{project: "river", service: "web", dir: river, files: river + "/docker-compose.yml", created: 400})
	if dd, err := svc.Get(ctx, d.ID); err != nil || dd.Shared || dd.Project != "river" {
		t.Fatalf("separated stack %+v %v", dd, err)
	}
	if _, err := svc.Separation(ctx, d.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("second separation: %v", err)
	}
	var snapshot []string
	svc.deps.Snapshot = func(_ context.Context, _ io.Writer, _, project string, volumes []string) error {
		snapshot = append([]string{project}, volumes...)
		return nil
	}
	if err := svc.RunApply(ctx, &out, JobParams{StackID: d.ID, Snapshot: true}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(snapshot, []string{"river", "index_data", "river_cache"}) {
		t.Fatalf("snapshot after the separation %q: the pinned volume keeps the old project label", snapshot)
	}
	if got := calls(); len(got) != 1 || !strings.HasPrefix(got[0], "--project-name river ") {
		t.Fatalf("apply after the separation %q", got)
	}

	pocket, err := svc.Import(ctx, StackImport{Name: "index", Runtime: "docker", Dir: id, StackName: "river"}, "admin")
	if !errors.Is(err, ErrExists) {
		t.Fatalf("stack name of a separated stack: %v %+v", err, pocket)
	}
	pocket, err = svc.Import(ctx, StackImport{Name: "index", Runtime: "docker", Dir: id, StackName: "solo"}, "admin")
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("only dir left: %v %+v", err, pocket)
	}
}

func TestSeparationRefusalsAndRollback(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := t.Context()
	tool, calls := failingCompose(t, "--project-name river --project-directory")
	svc.deps.Tool = tool
	svc.deps.Hasher = func(context.Context, compose.Invocation) (map[string]string, error) { return map[string]string{}, nil }
	base := t.TempDir()
	river, id := filepath.Join(base, "river", "index"), filepath.Join(base, "id", "index")
	riverCompose := "services:\n  web:\n    image: nginx:1.29\n  worker:\n    image: busybox\n"
	writeTree(t, river, map[string]string{"docker-compose.yml": riverCompose, ".env": "A=1\n"}, 0o644)
	writeTree(t, id, map[string]string{"docker-compose.yml": "services:\n  id:\n    image: busybox\n"}, 0o644)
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
	refused := func(step, text string) {
		t.Helper()
		if _, err := svc.Separation(ctx, d.ID); err == nil || !strings.Contains(err.Error(), text) {
			t.Fatalf("%s: %v", step, err)
		}
		if err := svc.RunSeparate(ctx, &strings.Builder{}, JobParams{StackID: d.ID}, "admin"); err == nil {
			t.Fatalf("%s: the job ran", step)
		}
		if got := calls(); len(got) != 0 {
			t.Fatalf("%s: compose calls %q", step, got)
		}
		if b, _ := svc.readBundle(mustRow(t, svc, d.ID)); b.Files[0].Content != riverCompose {
			t.Fatalf("%s: files changed", step)
		}
	}
	writeTree(t, river, map[string]string{".env": "export COMPOSE_PROJECT_NAME=index\n"}, 0o644)
	refused("env sets the project", "COMPOSE_PROJECT_NAME")
	writeTree(t, river, map[string]string{".env": "A=1\n"}, 0o644)
	list = append(list, fakeContainer{project: "river", service: "x", dir: base, files: base + "/compose.yml", created: 400})
	refused("stack name runs as a project", "already runs")
	list = list[:3]

	removedIDs()
	var out strings.Builder
	if err := svc.RunSeparate(ctx, &out, JobParams{StackID: d.ID}, "admin"); err == nil {
		t.Fatal("a failed start reported success")
	}
	got := calls()
	if len(got) != 3 || !strings.HasSuffix(got[0], "up --detach --remove-orphans --pull missing") || !strings.HasSuffix(got[1], "down --remove-orphans") ||
		!strings.HasPrefix(got[2], "--project-name index ") || !strings.HasSuffix(got[2], "up --detach --pull missing web worker") {
		t.Fatalf("compose calls %q", got)
	}
	row := mustRow(t, svc, d.ID)
	if b, _ := svc.readBundle(row); row.Project != "index" || b.Files[0].Content != riverCompose {
		t.Fatalf("rollback left project %q and\n%s", row.Project, b.Files[0].Content)
	}
	vs, err := svc.Versions(ctx, d.ID)
	if err != nil || len(vs) < 3 || vs[0].Status != "applied" || !strings.Contains(vs[0].Note, "restore") || vs[1].Status != "failed" {
		t.Fatalf("versions %+v %v", vs, err)
	}

	writeTree(t, id, map[string]string{"docker-compose.yml": "services:\n  web:\n    image: busybox\n"}, 0o644)
	list[2].service = "web"
	removedIDs()
	out.Reset()
	if err := svc.RunSeparate(ctx, &out, JobParams{StackID: d.ID}, "admin"); err == nil || !strings.Contains(err.Error(), "start the stack by hand") {
		t.Fatalf("rollback with a service of another dir: %v", err)
	}
	if got := calls(); len(got) != 2 {
		t.Fatalf("compose calls with a clash %q", got)
	}
}
