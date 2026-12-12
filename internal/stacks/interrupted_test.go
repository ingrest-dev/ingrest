package stacks

import (
	"bytes"
	"os"
	"slices"
	"testing"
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
