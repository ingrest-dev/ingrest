package stacks

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

func TestComposeUpDropsInterruptedApply(t *testing.T) {
	svc, row := newTestService(t)
	list := []fakeContainer{
		{project: "demo", service: "a", dir: row.Dir},
		{project: "demo", service: "a", dir: row.Dir, name: "aaaaaaaaaaaa_demo-a-1", state: "created", replace: "a-1"},
		{project: "demo", service: "b", dir: "/srv/stacks/other"},
		{project: "demo", service: "b", dir: "/srv/stacks/other", name: "aaaaaaaaaaaa_demo-b-1", state: "created", replace: "b-1"},
	}
	svc.deps.Engines = fakeDocker(t, &list)
	svc.deps.Tool = fakeCompose(t)
	if err := os.MkdirAll(row.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	removedIDs()
	var out bytes.Buffer
	for _, args := range [][]string{{"pull"}, {"down"}, {"config"}} {
		if err := svc.compose(t.Context(), row, &out, args...); err != nil {
			t.Fatal(err)
		}
		if got := removedIDs(); len(got) != 0 {
			t.Fatalf("compose %v touched %v", args, got)
		}
	}
	if err := svc.compose(t.Context(), row, &out, "up", "-d"); err != nil {
		t.Fatal(err)
	}
	if got := removedIDs(); !slices.Equal(got, []string{"bbbbbbbbbbbb"}) {
		t.Fatalf("compose up dropped %v, want only the copy in this stack's folder:\n%s", got, out.String())
	}
}

func TestSyncRecoversInterruptedApply(t *testing.T) {
	svc, row := newTestService(t)
	ctx := t.Context()
	list := []fakeContainer{
		{project: "demo", service: "a", dir: row.Dir, state: "exited"},
		{project: "demo", service: "a", dir: row.Dir, name: "aaaaaaaaaaaa_demo-a-1", state: "created", replace: "a-1"},
		{project: "demo", service: "b", dir: row.Dir},
		{project: "demo", service: "c", dir: row.Dir, state: "exited"},
	}
	svc.deps.Engines = fakeDocker(t, &list)
	svc.deps.Tool = fakeCompose(t)
	svc.runner = jobs.NewRunner(svc.deps.Store, events.NewBroker(), 1)
	if err := os.MkdirAll(row.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	removedIDs()
	release, ok := svc.runner.TryHold("stack:" + row.ID)
	if !ok {
		t.Fatal("stack lock taken")
	}
	_ = svc.Sync(ctx, false)
	if got := removedIDs(); len(got) != 0 {
		t.Fatalf("sync touched a stack with a running job: %v", got)
	}
	release()
	_ = svc.Sync(ctx, false)
	if got := removedIDs(); !slices.Equal(got, []string{"bbbbbbbbbbbb"}) {
		t.Fatalf("sync after an interrupted apply drops the copy and starts nothing: %v", got)
	}
	if _, ok := svc.runner.TryHold("stack:" + row.ID); !ok {
		t.Fatal("sync kept the stack lock")
	}
}

func TestRecoverSkipsAStackGoneMeanwhile(t *testing.T) {
	svc, row := newTestService(t)
	list := []fakeContainer{
		{project: "demo", service: "a", dir: row.Dir, state: "exited"},
		{project: "demo", service: "a", dir: row.Dir, name: "aaaaaaaaaaaa_demo-a-1", state: "created", replace: "a-1"},
	}
	svc.deps.Engines = fakeDocker(t, &list)
	prs, err := svc.projects(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.deps.Store.DB.ExecContext(t.Context(), "DELETE FROM stacks WHERE id = ?", row.ID); err != nil {
		t.Fatal(err)
	}
	removedIDs()
	svc.recoverInterrupted(t.Context(), row.ID, prs)
	if got := removedIDs(); len(got) != 0 {
		t.Fatalf("recovery touched containers of a stack the panel no longer manages: %v", got)
	}
}

func TestApplyChecksNamedMounts(t *testing.T) {
	svc, row := newTestService(t)
	var list []fakeContainer
	svc.deps.Engines = fakeDocker(t, &list)
	tool, calls := recordingCompose(t)
	svc.deps.Tool = tool
	writeTree(t, row.Dir, map[string]string{"compose.yml": composeA, "data/sub/file": "x"}, 0o640)
	params := JobParams{StackID: row.ID, Mounts: []string{filepath.Join(row.Dir, "data", "sub"), filepath.Join(row.Dir, "later")}}
	up := func(l string) bool { return strings.Contains(l, " up ") }
	if err := svc.RunApply(t.Context(), io.Discard, params); err != nil || !slices.ContainsFunc(calls(), up) {
		t.Fatalf("apply with plain folders: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(row.Dir, "data", "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(row.Dir, "data", "sub")); err != nil {
		t.Fatal(err)
	}
	if err := svc.RunApply(t.Context(), io.Discard, params); err == nil || !strings.Contains(err.Error(), "is a symlink") || slices.ContainsFunc(calls(), up) {
		t.Fatalf("apply over a replaced folder: %v", err)
	}
	if err := svc.RunApply(t.Context(), io.Discard, JobParams{StackID: row.ID}); err != nil {
		t.Fatalf("apply of an own stack: %v", err)
	}
}

func TestFailedApplyStartsStoppedWriters(t *testing.T) {
	svc, row := newTestService(t)
	sub := filepath.Join(row.Dir, "data", "sub")
	list := []fakeContainer{{project: "demo", service: "a", dir: row.Dir, writes: []string{filepath.Join(row.Dir, "data")}}}
	svc.deps.Engines = fakeDocker(t, &list)
	writeTree(t, row.Dir, map[string]string{"compose.yml": composeA, "data/sub/file": "x"}, 0o640)
	params := JobParams{StackID: row.ID, Mounts: []string{sub}}
	for fail, want := range map[string][]string{"never-matches": {"stop:aaaaaaaaaaaa"}, " up ": {"stop:aaaaaaaaaaaa", "start:aaaaaaaaaaaa"}} {
		svc.deps.Tool, _ = failingCompose(t, fail)
		removedIDs()
		err := svc.RunApply(t.Context(), io.Discard, params)
		if got := removedIDs(); (err != nil) != (len(want) > 1) || !slices.Equal(got, want) {
			t.Fatalf("%q: %v, want %v: %v", fail, got, want, err)
		}
	}
}
