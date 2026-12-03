package stacks

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

const composeA = `services:
  app:
    image: nginx:1.29
    ports:
      - "127.0.0.1:8080:80"
    environment:
      TOKEN: ${TOKEN}
  db:
    image: valkey/valkey:8.0-alpine
`

func TestLoadProject(t *testing.T) {
	dir := t.TempDir()
	p, err := loadProject(t.Context(), "demo", dir, Files{Compose: composeA, Env: "TOKEN=x\n"})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Services) != 2 || p.Services["app"].Environment["TOKEN"] == nil || *p.Services["app"].Environment["TOKEN"] != "x" {
		t.Fatalf("project %+v", p.Services)
	}
	for _, c := range []struct {
		f     Files
		field string
	}{
		{Files{Compose: ""}, "compose"},
		{Files{Compose: "services:\n  app:\n    image: [\n"}, "compose"},
		{Files{Compose: "services:\n  app:\n    image: nginx\n    unknown_key: 1\n"}, "compose"},
		{Files{Compose: "volumes: {}\n"}, "compose"},
		{Files{Compose: composeA, Env: "TOKEN='x\n"}, "env"},
	} {
		_, err := loadProject(t.Context(), "demo", dir, c.f)
		var fe *fielderr.Error
		if !errors.As(err, &fe) || fe.Field != c.field {
			t.Fatalf("%q: %v", c.f.Compose, err)
		}
	}
}

func TestDiffServices(t *testing.T) {
	dir := t.TempDir()
	a, err := loadProject(t.Context(), "demo", dir, Files{Compose: composeA})
	if err != nil {
		t.Fatal(err)
	}
	next := strings.Replace(composeA, "nginx:1.29", "nginx:1.30", 1)
	next = strings.Replace(next, "  db:\n    image: valkey/valkey:8.0-alpine\n", "  worker:\n    image: busybox:1.37.0\n", 1)
	b, err := loadProject(t.Context(), "demo", dir, Files{Compose: next})
	if err != nil {
		t.Fatal(err)
	}
	got := diffServices(a, b)
	want := map[string]string{"app": "update", "worker": "create", "db": "remove"}
	if len(got) != 3 {
		t.Fatalf("changes %+v", got)
	}
	for _, c := range got {
		if want[c.Name] != c.Action {
			t.Fatalf("%s: %s", c.Name, c.Action)
		}
		if c.Name == "app" && !slices.Equal(c.Fields, []string{"image"}) {
			t.Fatalf("fields %v", c.Fields)
		}
	}
	if all := diffServices(nil, a); all[0].Action != "create" || all[1].Action != "create" {
		t.Fatalf("from nil %+v", all)
	}
}

func TestMaskEnvAndDiff(t *testing.T) {
	a := maskEnv("# c\nA=secret\nB=\nC=secret\n")
	if strings.Contains(a, "secret") || !strings.Contains(a, "# c") || !strings.Contains(a, "B=\n") {
		t.Fatalf("masked %q", a)
	}
	lines := strings.Split(a, "\n")
	if strings.TrimPrefix(lines[1], "A") != strings.TrimPrefix(lines[3], "C") {
		t.Fatalf("same values mask differently: %q", a)
	}
	if maskEnv("A=1\n") == maskEnv("A=2\n") {
		t.Fatal("changed value must change the mask")
	}
	d, n := diffText("compose.yml", "a\nb\n", "a\nc\nd\n")
	if n != 3 || !strings.Contains(d, "+++ b/compose.yml") {
		t.Fatalf("diff %d %q", n, d)
	}
	if d, n := diffText("x", "a\n", "a\n"); d != "" || n != 0 {
		t.Fatal("equal files must not diff")
	}
	if normalizeText("a\r\nb") != "a\nb\n" || normalizeText("") != "" {
		t.Fatal("normalize")
	}
}

type noRuntimes struct{}

func (noRuntimes) All(context.Context) ([]engine.Runtime, []engine.Probe) { return nil, nil }

func newTestService(t *testing.T) (*Service, db.Stack) {
	t.Helper()
	st := storetest.Open(t)
	box, err := secrets.New(make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	svc := NewService(Deps{Engines: noRuntimes{}, Store: st, Box: box, Root: root})
	now := store.Now()
	row := db.Stack{ID: "0190a000-0000-7000-8000-000000000001", NodeID: store.LocalNode, Name: "demo", Runtime: "docker", Dir: filepath.Join(root, "demo"), Files: `["compose.yml"]`, EnvFiles: "[]", Profiles: "[]", Source: "manual", CreatedAt: now, UpdatedAt: now}
	if err := insertStack(t.Context(), st.Q, row); err != nil {
		t.Fatal(err)
	}
	return svc, row
}

func TestSaveAndVersions(t *testing.T) {
	svc, row := newTestService(t)
	ctx := t.Context()

	plan, err := svc.Plan(ctx, row.ID, Simple(Files{Compose: composeA, Env: "TOKEN=one"}))
	if err != nil || !plan.Valid || plan.Base != Simple(Files{}).hash() || len(plan.Services) != 2 || plan.Services[0].Action != "create" {
		t.Fatalf("plan %+v %v", plan, err)
	}
	if strings.Contains(plan.Diff, "one") {
		t.Fatal("env value leaked into diff")
	}
	if len(plan.Warnings) != 0 || !slices.Equal(plan.Images, []string{"nginx:1.29", "valkey/valkey:8.0-alpine"}) {
		t.Fatalf("plan extras %+v", plan)
	}

	_, v1, err := svc.Save(ctx, row.ID, StackApply{StackBundle: Simple(Files{Compose: composeA, Env: "TOKEN=one"}), Base: plan.Base}, "admin")
	if err != nil || v1 == "" {
		t.Fatalf("save: %q %v", v1, err)
	}
	if fi, err := os.Stat(filepath.Join(row.Dir, ".env")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("env file %v %v", fi, err)
	}
	if _, _, err := svc.Save(ctx, row.ID, StackApply{StackBundle: Simple(Files{Compose: composeA}), Base: plan.Base}, "admin"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale base: %v", err)
	}
	if _, v, err := svc.Save(ctx, row.ID, StackApply{StackBundle: Simple(Files{Compose: composeA, Env: "TOKEN=one\n"})}, "admin"); err != nil || v != "" {
		t.Fatalf("unchanged save: %q %v", v, err)
	}
	if _, _, err := svc.Save(ctx, row.ID, StackApply{StackBundle: Simple(Files{Compose: "services: {}\n"})}, "admin"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid save: %v", err)
	}

	files, err := svc.Files(ctx, row.ID)
	if err != nil || files.Simple().Env != "TOKEN=one\n" {
		t.Fatalf("files %+v %v", files, err)
	}

	_, v2, err := svc.Save(ctx, row.ID, StackApply{StackBundle: Simple(Files{Compose: strings.Replace(composeA, "1.29", "1.30", 1)}), Note: "bump"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(row.Dir, ".env")); !os.IsNotExist(err) {
		t.Fatalf("empty env must remove the file: %v", err)
	}
	list, err := svc.Versions(ctx, row.ID)
	if err != nil || len(list) != 2 || list[0].ID != v2 || list[0].Note != "bump" || list[0].Status != "pending" {
		t.Fatalf("versions %+v %v", list, err)
	}
	v, err := svc.Version(ctx, row.ID, v1)
	if err != nil || v.Simple().Env != "TOKEN=one\n" || v.Simple().Compose != composeA {
		t.Fatalf("version %+v %v", v, err)
	}
	if _, err := svc.Version(ctx, "0190a000-0000-7000-8000-000000000002", v1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign version: %v", err)
	}
	if err := svc.setStatus(v2, "applied"); err != nil {
		t.Fatal(err)
	}

	d, err := svc.Get(ctx, row.ID)
	if err != nil || d.Services != 2 || d.State != "down" || d.Items[0].State != "missing" || d.Items[0].Image != "nginx:1.30" {
		t.Fatalf("detail %+v %v", d, err)
	}
	if _, err := svc.Get(ctx, "0190a000-0000-7000-8000-000000000009"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

func TestSummarize(t *testing.T) {
	pr := &project{services: map[string][]StackContainer{
		"app":   {{Name: "a1", State: "running"}, {Name: "a2", State: "exited"}},
		"db":    {{Name: "d1", State: "running"}},
		"stale": {{Name: "s1", State: "exited"}},
	}}
	var sum StackSummary
	items := summarize(&sum, []string{"app", "db", "web"}, pr)
	states := map[string]string{}
	for _, it := range items {
		states[it.Name] = it.State
	}
	if states["app"] != "partial" || states["db"] != "running" || states["web"] != "missing" || states["stale"] != "orphan" {
		t.Fatalf("states %v", states)
	}
	if sum.Services != 3 || sum.Running != 1 || sum.State != "partial" {
		t.Fatalf("summary %+v", sum)
	}
	sum = StackSummary{}
	summarize(&sum, []string{"x"}, nil)
	if sum.State != "down" {
		t.Fatalf("down %+v", sum)
	}
}

func TestExtendsConfined(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "base.yaml")
	if err := os.WriteFile(outside, []byte("services:\n  b:\n    image: alpine:3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base.yaml"), []byte("services:\n  b:\n    image: alpine:3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link.yaml")); err != nil {
		t.Fatal(err)
	}
	for file, ok := range map[string]bool{"base.yaml": true, outside: false, "link.yaml": false, "../x.yaml": false} {
		f := Files{Compose: "services:\n  a:\n    extends: {file: " + file + ", service: b}\n"}
		_, err := loadProject(t.Context(), "x", dir, f)
		if (err == nil) != ok {
			t.Errorf("%s: %v", file, err)
		}
	}
}

func TestCreateFromGitIsRefused(t *testing.T) {
	svc, _ := newTestService(t)
	_, _, err := svc.Create(t.Context(), StackCreate{Name: "pocket", Git: map[string]any{"url": "https://github.com/a/b.git"}}, "t")
	var fe *fielderr.Error
	if !errors.As(err, &fe) || fe.Field != "git" || !strings.Contains(fe.Msg, "Deploy") {
		t.Fatalf("err %v", err)
	}
	if rows, _ := svc.deps.Store.Q.ListStacks(t.Context(), store.LocalNode); len(rows) != 1 {
		t.Fatalf("stacks %d", len(rows))
	}
}

func TestCreateRefusesAppProjectNames(t *testing.T) {
	svc, _ := newTestService(t)
	_, _, err := svc.Create(t.Context(), StackCreate{Name: "ingrest-app-shop", Compose: "services:\n  web:\n    image: busybox\n"}, "t")
	var fe *fielderr.Error
	if !errors.As(err, &fe) || fe.Field != "name" {
		t.Fatalf("err %v", err)
	}
}

func TestPlanWarnsAboutHostReach(t *testing.T) {
	cases := map[string]string{
		"pid host":        "pid: host",
		"cap_add":         "cap_add: [SYS_ADMIN]",
		"devices":         "devices: [\"/dev/sda:/dev/sda\"]",
		"api socket":      "use_api_socket: true",
		"pre_start":       "pre_start:\n      - command: [\"true\"]",
		"privileged hook": "post_start:\n      - command: [\"true\"]\n        privileged: true",
	}
	for name, field := range cases {
		t.Run(name, func(t *testing.T) {
			compose := "services:\n  web:\n    image: nginx:1.29\n    " + field + "\n"
			p, err := LoadProject(t.Context(), "demo", t.TempDir(), Files{Compose: compose})
			if err != nil {
				t.Fatal(err)
			}
			if len(projectWarnings(p)) == 0 {
				t.Fatalf("no warning for %s", name)
			}
		})
	}
	p, err := LoadProject(t.Context(), "demo", t.TempDir(), Files{Compose: "services:\n  web:\n    image: nginx:1.29\n    post_start:\n      - command: [\"true\"]\n"})
	if err != nil || len(projectWarnings(p)) != 0 {
		t.Fatalf("plain hook warned: %v %v", projectWarnings(p), err)
	}
}

func TestPurgeKeepsTheStackUntilItsDirectoryIsGone(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes read-only directories")
	}
	svc, row := newTestService(t)
	ctx := t.Context()
	locked := filepath.Join(row.Dir, "data", "locked")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	if err := svc.RunDelete(ctx, io.Discard, JobParams{StackID: row.ID, Purge: true}); err == nil {
		t.Fatal("a directory that cannot be removed reported success")
	}
	if _, err := svc.Stack(ctx, row.ID); err != nil {
		t.Fatalf("the stack must stay for a retry: %v", err)
	}
	if err := os.Chmod(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := svc.RunDelete(ctx, io.Discard, JobParams{StackID: row.ID, Purge: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(row.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory kept: %v", err)
	}
	if _, err := svc.Stack(ctx, row.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stack row kept: %v", err)
	}
}
