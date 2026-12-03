package stacks

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/compose"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func owners(t *testing.T, dir, compose string) ([]StackVolumeOwner, []string) {
	t.Helper()
	p, err := loadProject(t.Context(), "demo", dir, Files{Compose: compose})
	if err != nil {
		t.Fatal(err)
	}
	return volumeOwners(p, dir, []string{"compose.yml", ".env"})
}

func TestVolumeOwners(t *testing.T) {
	dir := t.TempDir()
	base := `services:
  app:
    image: a:1
    user: "1000"
    volumes:
      - ./data:/data
      - ./ro:/ro:ro
      - /srv/outside:/outside
      - named:/named
      - ./.env:/app/.env
      - ../other:/other
  root:
    image: b:1
    volumes:
      - ./data:/data2
volumes:
  named: {}
`
	got, warnings := owners(t, dir, base)
	want := []StackVolumeOwner{{Path: "data", UID: 1000, GID: 1000}}
	if !slices.Equal(got, want) || len(warnings) != 0 {
		t.Fatalf("%+v %v", got, warnings)
	}

	seq := []struct {
		name, from, to string
		want           []StackVolumeOwner
		warnings       int
	}{
		{"user changed", `user: "1000"`, `user: "33:44"`, []StackVolumeOwner{{Path: "data", UID: 33, GID: 44}}, 0},
		{"user removed", `    user: "1000"\n`, "", []StackVolumeOwner{}, 0},
		{"named user", `user: "1000"`, "user: node", []StackVolumeOwner{}, 0},
		{"volume removed", "      - ./data:/data\n", "", []StackVolumeOwner{}, 0},
		{"profile keeps the volume", "    image: a:1\n", "    image: a:1\n    profiles: [extra]\n", want, 0},
	}
	for _, tc := range seq {
		compose := strings.Replace(base, strings.ReplaceAll(tc.from, `\n`, "\n"), tc.to, 1)
		got, warnings := owners(t, dir, compose)
		if !slices.Equal(got, tc.want) || len(warnings) != tc.warnings {
			t.Fatalf("%s: %+v %v", tc.name, got, warnings)
		}
	}
}

func TestVolumeOwnersMixedUsers(t *testing.T) {
	got, warnings := owners(t, t.TempDir(), `services:
  a:
    image: a:1
    user: "1000"
    volumes: [./shared:/s, ./one:/o]
  b:
    image: b:1
    user: "2000"
    volumes: [./shared:/s]
`)
	if !slices.Equal(got, []StackVolumeOwner{{Path: "one", UID: 1000, GID: 1000}}) || len(warnings) != 1 || !strings.Contains(warnings[0], "shared") {
		t.Fatalf("%+v %v", got, warnings)
	}
}

func TestStackDirectoryIsNeverGiven(t *testing.T) {
	got, warnings := owners(t, t.TempDir(), `services:
  app:
    image: a:1
    user: "1000"
    volumes: [.:/app]
  root:
    image: b:1
    volumes: [.:/app]
`)
	if len(got) != 0 || len(warnings) != 1 || !strings.Contains(warnings[0], "app: mounts the stack directory") {
		t.Fatalf("%+v %v", got, warnings)
	}
}

type chownCall struct {
	path     string
	uid, gid int
}

func recording(calls *[]chownCall) compose.ChownFunc {
	return func(_ *os.Root, p string, uid, gid int) error {
		*calls = append(*calls, chownCall{p, uid, gid})
		return nil
	}
}

const ownedCompose = `services:
  app:
    image: a:1
    user: "54321"
    volumes: [./data:/data]
`

func saveCompose(t *testing.T, row db.Stack, compose string) {
	t.Helper()
	if err := os.MkdirAll(row.Dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(row.Dir, setupOf(row).main()), []byte(compose), 0o640); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareVolumes(t *testing.T) {
	svc, row := newTestService(t)
	var calls []chownCall
	svc.chown = recording(&calls)
	saveCompose(t, row, ownedCompose)
	var out bytes.Buffer
	svc.prepareVolumes(t.Context(), &out, row)
	if fi, err := os.Stat(filepath.Join(row.Dir, "data")); err != nil || !fi.IsDir() {
		t.Fatal(err)
	}
	if !slices.Equal(calls, []chownCall{{"data", 54321, 54321}}) || !strings.Contains(out.String(), "volume data") {
		t.Fatalf("%+v %s", calls, out.String())
	}
	if err := os.MkdirAll(filepath.Join(row.Dir, "data", "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	calls = nil
	svc.prepareVolumes(t.Context(), &out, row)
	if !slices.Equal(calls, []chownCall{{"data", 54321, 54321}, {"data/sub", 54321, 54321}}) {
		t.Fatalf("recursive: %+v", calls)
	}
}

func TestPrepareVolumesLeavesCorrectOwnerAlone(t *testing.T) {
	svc, row := newTestService(t)
	var calls []chownCall
	svc.chown = recording(&calls)
	me := os.Getuid()
	saveCompose(t, row, strings.Replace(ownedCompose, "54321", fmt.Sprintf("%d:%d", me, os.Getgid()), 1))
	var out bytes.Buffer
	svc.prepareVolumes(t.Context(), &out, row)
	svc.prepareVolumes(t.Context(), &out, row)
	if len(calls) != 0 || out.Len() != 0 {
		t.Fatalf("%+v %s", calls, out.String())
	}
}

func TestPrepareVolumesStaysInsideTheStack(t *testing.T) {
	svc, row := newTestService(t)
	var calls []chownCall
	svc.chown = recording(&calls)
	saveCompose(t, row, ownedCompose)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(row.Dir, "data")); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	svc.prepareVolumes(t.Context(), &out, row)
	if len(calls) != 0 || !strings.Contains(out.String(), "owner not set") {
		t.Fatalf("%+v %s", calls, out.String())
	}
}

func TestImportedStackKeepsOwners(t *testing.T) {
	svc, row := newTestService(t)
	var calls []chownCall
	svc.chown = recording(&calls)
	saveCompose(t, row, ownedCompose)
	imported := row
	imported.Source = "import"
	outside := row
	outside.Dir = filepath.Join(svc.Root(), "deep", "demo")
	saveCompose(t, outside, ownedCompose)
	for _, r := range []db.Stack{imported, outside} {
		var out bytes.Buffer
		svc.prepareVolumes(context.Background(), &out, r)
		if plan := svc.plan(t.Context(), r, Simple(Files{}), Simple(Files{Compose: ownedCompose})); len(plan.Owners) != 0 {
			t.Fatalf("%+v", plan.Owners)
		}
	}
	if len(calls) != 0 {
		t.Fatalf("%+v", calls)
	}
}

func TestPlanListsOwners(t *testing.T) {
	svc, row := newTestService(t)
	plan, err := svc.Plan(t.Context(), row.ID, Simple(Files{Compose: ownedCompose}))
	if err != nil || !slices.Equal(plan.Owners, []StackVolumeOwner{{Path: "data", UID: 54321, GID: 54321}}) {
		t.Fatalf("%+v %v", plan, err)
	}
}
