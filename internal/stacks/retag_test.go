package stacks

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestSetServiceImage(t *testing.T) {
	const base = `# app stack
services:
  web:
    image: nginx:1.25.3 # pinned by hand
    ports: ["8080:80"]
  worker:
    image: nginx:1.25.3
  quoted:
    image: "ghcr.io/org/app:v2.1.0"
  single:
    image: 'redis:7.2.4-alpine'
`
	for _, tc := range []struct {
		name, src, svc, from, old, next, want, err string
	}{
		{
			name: "plain keeps comments and the other service", src: base, svc: "web", from: "nginx:1.25.3", old: "1.25.3", next: "1.25.4",
			want: strings.Replace(base, "image: nginx:1.25.3 # pinned", "image: nginx:1.25.4 # pinned", 1),
		},
		{
			name: "second service with the same image", src: base, svc: "worker", from: "docker.io/library/nginx:1.25.3", old: "1.25.3", next: "1.26.0",
			want: strings.Replace(base, "  worker:\n    image: nginx:1.25.3", "  worker:\n    image: nginx:1.26.0", 1),
		},
		{
			name: "double quoted", src: base, svc: "quoted", from: "ghcr.io/org/app:v2.1.0", old: "v2.1.0", next: "v2.2.0",
			want: strings.Replace(base, `"ghcr.io/org/app:v2.1.0"`, `"ghcr.io/org/app:v2.2.0"`, 1),
		},
		{
			name: "single quoted", src: base, svc: "single", from: "redis:7.2.4-alpine", old: "7.2.4-alpine", next: "7.2.5-alpine",
			want: strings.Replace(base, `'redis:7.2.4-alpine'`, `'redis:7.2.5-alpine'`, 1),
		},
		{
			name: "unicode before the value", src: "services:\n  web: {image: nginx:1.25.3, labels: {a: \"é\"}}\n  x:\n    labels: {é: é}\n    image: nginx:1.25.3\n", svc: "x", from: "nginx:1.25.3", old: "1.25.3", next: "1.25.4",
			want: "services:\n  web: {image: nginx:1.25.3, labels: {a: \"é\"}}\n  x:\n    labels: {é: é}\n    image: nginx:1.25.4\n",
		},
		{name: "variable", src: "services:\n  web:\n    image: nginx:${TAG}\n", svc: "web", from: "nginx:1.25.3", old: "1.25.3", next: "1.25.4", err: "variable"},
		{name: "anchor", src: "x-base: &b\n  image: nginx:1.25.3\nservices:\n  web:\n    <<: *b\n", svc: "web", from: "nginx:1.25.3", old: "1.25.3", next: "1.25.4", err: "merge key"},
		{name: "anchored image", src: "services:\n  web:\n    image: &img nginx:1.25.3\n  b:\n    image: *img\n", svc: "web", from: "nginx:1.25.3", old: "1.25.3", next: "1.25.4", err: "anchor"},
		{name: "other image in the file", src: base, svc: "web", from: "nginx:1.25.2", old: "1.25.2", next: "1.25.4", err: "not nginx:1.25.2"},
		{name: "digest pinned", src: "services:\n  web:\n    image: nginx:1.25.3@sha256:" + strings.Repeat("a", 64) + "\n", svc: "web", from: "nginx:1.25.3", old: "1.25.3", next: "1.25.4", err: "not nginx"},
		{name: "missing service", src: base, svc: "db", from: "nginx:1.25.3", old: "1.25.3", next: "1.25.4", err: "not in the compose file"},
		{name: "build only", src: "services:\n  web:\n    build: .\n", svc: "web", from: "web:1.0.0", old: "1.0.0", next: "1.0.1", err: "sets no image"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := setServiceImage(tc.src, tc.svc, tc.from, tc.old, tc.next)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("got\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

func TestRetagFilesAndRestore(t *testing.T) {
	svc, row := newTestService(t)
	ctx := t.Context()
	compose := "services:\n  web:\n    image: nginx:1.25.3 # keep\n"
	_, vid, err := svc.Save(ctx, row.ID, StackApply{StackBundle: Simple(Files{Compose: compose, Env: "TOKEN=one"})}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, _, err := svc.retagFiles(ctx, ProjectRef{Runtime: "docker", Project: "demo"}, "web", "nginx:1.25.3", "1.25.3", "1.25.4", "system"); !errors.Is(err, ErrUnapplied) {
		t.Fatalf("retag over an unapplied edit: %v", err)
	}
	if err := svc.CheckRetag(ctx, ProjectRef{Runtime: "docker", Project: "demo"}, "web", "nginx:1.25.3", "1.25.3"); !errors.Is(err, ErrUnapplied) {
		t.Fatalf("tag offer over an unapplied edit: %v", err)
	}
	if err := svc.UpdateService(ctx, io.Discard, ProjectRef{Runtime: "docker", Project: "demo"}, "web"); !errors.Is(err, ErrUnapplied) {
		t.Fatalf("digest update over an unapplied edit: %v", err)
	}
	if err := svc.setStatus(vid, "applied"); err != nil {
		t.Fatal(err)
	}
	if err := svc.CheckRetag(ctx, ProjectRef{Runtime: "docker", Project: "demo"}, "web", "nginx:1.25.3", "1.25.3"); err != nil {
		t.Fatalf("tag offer once applied: %v", err)
	}
	versions := func() int {
		list, err := svc.Versions(ctx, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	read := func() Files {
		f, err := svc.readBundle(row)
		if err != nil {
			t.Fatal(err)
		}
		return f.Simple()
	}
	_, cur, next, _, rid, err := svc.retagFiles(ctx, ProjectRef{Runtime: "docker", Project: "demo"}, "web", "nginx:1.25.3", "1.25.3", "1.25.4", "system")
	if err != nil {
		t.Fatal(err)
	}
	if got := read(); got.Compose != "services:\n  web:\n    image: nginx:1.25.4 # keep\n" || got.Env != "TOKEN=one\n" || versions() != 2 {
		t.Fatalf("after retag %+v, %d versions", got, versions())
	}
	status := func() string {
		list, err := svc.Versions(ctx, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		return list[0].Status
	}
	if status() != "pending" {
		t.Fatalf("retag recorded as %s before compose up", status())
	}
	if err := svc.setStatus(rid, "failed"); err != nil {
		t.Fatal(err)
	}
	back, err := svc.restoreFiles(ctx, row, next, cur, "system", "restore")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.setStatus(back, "applied"); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != cur.Simple() || versions() != 3 {
		t.Fatalf("after restore %+v, %d versions", got, versions())
	}

	_, cur, next, _, _, err = svc.retagFiles(ctx, ProjectRef{Runtime: "docker", Project: "demo"}, "web", "nginx:1.25.3", "1.25.3", "1.26.0", "system")
	if err != nil {
		t.Fatal(err)
	}
	edited := Files{Compose: next.Simple().Compose + "  db:\n    image: postgres:17\n", Env: next.Simple().Env}
	if _, _, err := svc.Save(ctx, row.ID, StackApply{StackBundle: Simple(edited)}, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.restoreFiles(ctx, row, next, cur, "system", "restore"); !errors.Is(err, ErrChanged) {
		t.Fatalf("restore over an edit: %v", err)
	}
	if got := read(); got.Compose != edited.Compose {
		t.Fatalf("an edit made during the update was overwritten: %q", got.Compose)
	}
	if _, _, _, _, _, err := svc.retagFiles(ctx, ProjectRef{Runtime: "docker", Project: "other"}, "web", "nginx:1.25.3", "1.25.3", "1.25.4", "system"); err == nil {
		t.Fatal("unknown project accepted")
	}
}

func TestApplyOfUnchangedFilesSettlesTheNewestVersion(t *testing.T) {
	svc, row := newTestService(t)
	ctx := t.Context()
	newest := func() string {
		list, err := svc.Versions(ctx, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		return list[0].Status
	}
	f := Files{Compose: "services:\n  web:\n    image: nginx:1.25.3\n", Env: "A=1"}
	if _, vid, err := svc.Save(ctx, row.ID, StackApply{StackBundle: Simple(f)}, "admin"); err != nil || vid == "" {
		t.Fatalf("save: %q %v", vid, err)
	}
	if _, vid, err := svc.Save(ctx, row.ID, StackApply{StackBundle: Simple(f)}, "admin"); err != nil || vid != "" {
		t.Fatalf("unchanged save: %q %v", vid, err)
	}
	if got := svc.unappliedOnDisk(ctx, row); got == "" {
		t.Fatal("a pending version whose files are on disk is not found")
	}
	if err := svc.RunApply(ctx, io.Discard, JobParams{StackID: row.ID}); err == nil || newest() != "failed" {
		t.Fatalf("apply of unchanged files: %v, newest %s", err, newest())
	}
	if err := os.WriteFile(filepath.Join(row.Dir, setupOf(row).main()), []byte(f.Compose+"  db:\n    image: postgres:17\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := svc.unappliedOnDisk(ctx, row); got != "" {
		t.Fatal("a hand edit is taken for the saved version")
	}
	list, _ := svc.Versions(ctx, row.ID)
	if err := svc.setStatus(list[0].ID, "applied"); err != nil {
		t.Fatal(err)
	}
	if got := svc.unappliedOnDisk(ctx, row); got != "" {
		t.Fatal("an applied version is settled again")
	}
}

func TestApplySettlesOnlyTheVersionItStarted(t *testing.T) {
	svc, row := newTestService(t)
	ctx := t.Context()
	f := Files{Compose: "services:\n  web:\n    image: nginx:1.25.3\n"}
	if _, _, err := svc.Save(ctx, row.ID, StackApply{StackBundle: Simple(f)}, "admin"); err != nil {
		t.Fatal(err)
	}
	svc.deps.Snapshot = func(ctx context.Context, _ io.Writer, _, _ string, _ []string) error {
		_, _, err := svc.Save(ctx, row.ID, StackApply{StackBundle: Simple(Files{Compose: f.Compose + "  db:\n    image: postgres:17\n"})}, "admin")
		return err
	}
	_ = svc.RunApply(ctx, io.Discard, JobParams{StackID: row.ID, Snapshot: true})
	list, err := svc.Versions(ctx, row.ID)
	if err != nil || len(list) != 2 {
		t.Fatalf("versions %v %v", list, err)
	}
	if list[0].Status != "pending" || list[1].Status != "failed" {
		t.Fatalf("a version saved during the apply was settled: newest %s, started %s", list[0].Status, list[1].Status)
	}
}

func TestRetagUpSettlesOnlyTheNewestVersion(t *testing.T) {
	svc, row := newTestService(t)
	ctx := t.Context()
	var list []fakeContainer
	svc.deps.Engines = fakeDocker(t, &list)
	svc.deps.Tool = fakeCompose(t)
	compose := "services:\n  web:\n    image: nginx:1.25.3\n"
	_, vid, err := svc.Save(ctx, row.ID, StackApply{StackBundle: Simple(Files{Compose: compose})}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.setStatus(vid, "applied"); err != nil {
		t.Fatal(err)
	}
	_, _, next, _, rid, err := svc.retagFiles(ctx, ProjectRef{Runtime: "docker", Project: "demo"}, "web", "nginx:1.25.3", "1.25.3", "1.25.4", "system")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Save(ctx, row.ID, StackApply{StackBundle: Simple(Files{Compose: next.Simple().Compose + "# later\n"})}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := svc.upRetagged(ctx, row, io.Discard, rid, "web"); err != nil {
		t.Fatal(err)
	}
	v, err := svc.Version(ctx, row.ID, rid)
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != "saved" {
		t.Fatalf("an overtaken retag settled as %s", v.Status)
	}
}

func TestJointStackTagWorkIsRefusedBeforeAnyWrite(t *testing.T) {
	svc, row := newTestService(t)
	ctx := t.Context()
	compose := "services:\n  web:\n    image: nginx:1.25.3\n"
	_, vid, err := svc.Save(ctx, row.ID, StackApply{StackBundle: Simple(Files{Compose: compose})}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.setStatus(vid, "applied"); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "demo")
	list := []fakeContainer{
		{project: "demo", service: "web", dir: row.Dir, files: row.Dir + "/compose.yml", created: 100},
		{project: "demo", service: "api", dir: other, files: other + "/compose.yml", created: 200},
	}
	svc.deps.Engines = fakeDocker(t, &list)
	ref := ProjectRef{Runtime: "docker", Project: "demo", Dir: row.Dir}
	versions := func() int {
		vs, err := svc.deps.Store.Q.ListStackVersions(ctx, db.ListStackVersionsParams{StackID: row.ID, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		return len(vs)
	}
	before := versions()
	refused := func(step string) {
		t.Helper()
		if err := svc.CheckRetag(ctx, ref, "web", "nginx:1.25.3", "1.25.3"); !errors.Is(err, ErrJoint) {
			t.Fatalf("%s: tag offer: %v", step, err)
		}
		if _, _, _, _, _, err := svc.retagFiles(ctx, ref, "web", "nginx:1.25.3", "1.25.3", "1.25.4", "system"); !errors.Is(err, ErrJoint) {
			t.Fatalf("%s: retag: %v", step, err)
		}
		if f, _ := svc.readBundle(row); versions() != before || f.Simple().Compose != compose {
			t.Fatalf("%s: a refused retag wrote files or a version", step)
		}
	}
	refused("another dir runs the project")

	list = list[:1]
	if err := svc.CheckRetag(ctx, ref, "web", "nginx:1.25.3", "1.25.3"); err != nil {
		t.Fatalf("own project: %v", err)
	}
	if err := svc.deps.Store.Q.SetStackProject(ctx, db.SetStackProjectParams{Project: "shared", UpdatedAt: store.Now(), ID: row.ID}); err != nil {
		t.Fatal(err)
	}
	row.Project = "shared"
	ref.Project = "shared"
	cli, err := client.New(client.WithHost("tcp://127.0.0.1:1"), client.WithAPIVersion("1.52"))
	if err != nil {
		t.Fatal(err)
	}
	svc.deps.Engines = apiRuntimes{rt: apiRuntime{name: "docker", cli: cli}}
	refused("imported from a shared project, container list failed")
}

func TestManagedKeepsNoFailedContainerList(t *testing.T) {
	svc, demo := newTestService(t)
	ctx := t.Context()
	cli, err := client.New(client.WithHost("tcp://127.0.0.1:1"), client.WithAPIVersion("1.52"))
	if err != nil {
		t.Fatal(err)
	}
	svc.deps.Engines = apiRuntimes{rt: apiRuntime{name: "docker", cli: cli}}
	ref := ProjectRef{Runtime: "docker", Project: "demo", Dir: demo.Dir}
	if err := svc.Managed(ctx, ref); err != nil {
		t.Fatalf("plain stack while the container list fails: %v", err)
	}
	other := t.TempDir()
	list := []fakeContainer{{project: "demo", service: "web", dir: other, files: other + "/compose.yml", created: 1}}
	svc.deps.Engines = fakeDocker(t, &list)
	if err := svc.Managed(ctx, ref); !errors.Is(err, ErrJoint) {
		t.Fatalf("the failed list was kept: %v", err)
	}
}
