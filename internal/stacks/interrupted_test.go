package stacks

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestDropInterruptedApply(t *testing.T) {
	svc, row := newTestService(t)
	list := []fakeContainer{
		{project: "demo", service: "a", dir: row.Dir},
		{project: "demo", service: "a", dir: row.Dir, name: "aaaaaaaaaaaa_demo-a-1", state: "created"},
		{project: "demo", service: "web", dir: row.Dir, name: "shop_web"},
		{project: "demo", service: "web", dir: row.Dir, name: "cccccccccccc_shop_web", state: "created"},
		{project: "demo", service: "a", dir: "/srv/stacks/other", name: "aaaaaaaaaaaa_demo-a-1", state: "created"},
		{project: "demo", service: "db", dir: row.Dir, name: "demo-db-1", aliases: []string{"/web/db"}},
		{project: "demo", service: "db", dir: row.Dir, name: "ffffffffffff_demo-db-1", state: "created"},
		{project: "demo", service: "d", dir: row.Dir, name: "0123456789ab_demo-d-1", state: "created"},
		{project: "demo", service: "web2", dir: row.Dir, name: "0123456789ab_shop_web2", state: "created"},
		{project: "demo", service: "e", dir: row.Dir, name: "demo-e-1"},
		{project: "demo", service: "e", dir: row.Dir, name: "0123456789ab_demo-e-1", state: "created"},
		{project: "other", service: "x", dir: row.Dir, name: "demo-x-1"},
		{project: "demo", service: "x", dir: row.Dir, name: "0123456789ab_demo-x-1", state: "created"},
		{project: "demo", service: "c", dir: row.Dir, name: "demo-c-1", state: "created"},
		{project: "demo", service: "b", dir: row.Dir, name: "0123456789ab_demo-b-1"},
		{project: "demo", service: "worker", dir: row.Dir, name: "0123456789ab_worker", state: "created"},
		{project: "demo", service: "e", dir: row.Dir, name: "0123456789ab_demo-e-1", state: "created", number: "2"},
		{project: "demo", service: "d", dir: row.Dir, name: "abcdefabcdef_demo-d-1", state: "created"},
	}
	svc.deps.Engines = fakeDocker(t, &list)
	svc.deps.Tool = fakeCompose(t)
	rt, err := svc.runtime(t.Context(), row.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	removedIDs()
	var out bytes.Buffer
	dropInterrupted(t.Context(), &out, rt, row, map[string]string{"web": "shop_web", "web2": "shop_web2"})
	want := []string{"bbbbbbbbbbbb", "dddddddddddd", "gggggggggggg", "rename:hhhhhhhhhhhh=demo-d-1", "rename:iiiiiiiiiiii=shop_web2", "kkkkkkkkkkkk", "rrrrrrrrrrrr"}
	if got := removedIDs(); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v:\n%s", got, want, out.String())
	}
	for _, line := range []string{
		"Removing aaaaaaaaaaaa_demo-a-1", "Removing cccccccccccc_shop_web", "Removing ffffffffffff_demo-db-1",
		"Renaming 0123456789ab_demo-d-1 back to demo-d-1", "Renaming 0123456789ab_shop_web2 back to shop_web2",
		"Removing 0123456789ab_demo-e-1", "Removing abcdefabcdef_demo-d-1", "Could not rename 0123456789ab_demo-x-1",
	} {
		if !strings.Contains(out.String(), line) {
			t.Fatalf("log lacks %q:\n%s", line, out.String())
		}
	}

	if err := os.MkdirAll(row.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	list = list[:2]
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
		t.Fatalf("compose up dropped %v", got)
	}

	list = list[:1]
	out.Reset()
	dropInterrupted(t.Context(), &out, rt, row, nil)
	if got := removedIDs(); len(got) != 0 || out.Len() != 0 {
		t.Fatalf("a clean project: %v, log %q", got, out.String())
	}
}
