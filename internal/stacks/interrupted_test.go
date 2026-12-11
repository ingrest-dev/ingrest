package stacks

import (
	"bytes"
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDropInterruptedApply(t *testing.T) {
	svc, row := newTestService(t)
	list := []fakeContainer{
		{project: "demo", service: "a", dir: row.Dir},
		{project: "demo", service: "a", dir: row.Dir, name: "aaaaaaaaaaaa_demo-a-1", state: "created", replace: "a-1"},
		{project: "demo", service: "web", dir: row.Dir, name: "shop_web"},
		{project: "demo", service: "web", dir: row.Dir, name: "cccccccccccc_shop_web", state: "created", replace: "shop_web"},
		{project: "demo", service: "a", dir: "/srv/stacks/other", name: "aaaaaaaaaaaa_demo-a-1", state: "created", replace: "a-1"},
		{project: "demo", service: "db", dir: row.Dir, name: "demo-db-1", aliases: []string{"/web/db"}},
		{project: "demo", service: "db", dir: row.Dir, name: "ffffffffffff_demo-db-1", state: "created"},
		{project: "demo", service: "d", dir: row.Dir, name: "0123456789ab_demo-d-1", state: "created", replace: "d-1", created: 200},
		{project: "demo", service: "web2", dir: row.Dir, name: "0123456789ab_shop_web2", state: "created", replace: "shop_web2"},
		{project: "demo", service: "e", dir: row.Dir, name: "demo-e-1"},
		{project: "demo", service: "e", dir: row.Dir, name: "0123456789ab_demo-e-1", state: "created", replace: "e-1"},
		{project: "other", service: "x", dir: row.Dir, name: "demo-x-1"},
		{project: "demo", service: "x", dir: row.Dir, name: "0123456789ab_demo-x-1", state: "created", replace: "x-1"},
		{project: "demo", service: "c", dir: row.Dir, name: "demo-c-1", state: "created"},
		{project: "demo", service: "b", dir: row.Dir, name: "0123456789ab_demo-b-1", replace: "b-1"},
		{project: "demo", service: "worker", dir: row.Dir, name: "0123456789ab_worker", state: "created"},
		{project: "demo", service: "e", dir: row.Dir, name: "0123456789ab_demo-e-1", state: "created", number: "2", replace: "e-2"},
		{project: "demo", service: "d", dir: row.Dir, name: "abcdefabcdef_demo-d-1", state: "created", replace: "d-1", created: 100},
		{project: "demo", service: "y", dir: row.Dir, name: "0123456789ab_demo-y-1", state: "created"},
	}
	svc.deps.Engines = fakeDocker(t, &list)
	svc.deps.Tool = fakeCompose(t)
	rt, err := svc.runtime(t.Context(), row.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	removedIDs()
	var out bytes.Buffer
	dropInterrupted(t.Context(), &out, rt, row, nil)
	want := []string{"bbbbbbbbbbbb", "dddddddddddd", "gggggggggggg", "kkkkkkkkkkkk", "rename:hhhhhhhhhhhh=demo-d-1", "rename:iiiiiiiiiiii=shop_web2", "rrrrrrrrrrrr"}
	if got := slices.Sorted(slices.Values(removedIDs())); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v:\n%s", got, want, out.String())
	}
	for _, line := range []string{
		"Removing aaaaaaaaaaaa_demo-a-1", "Removing cccccccccccc_shop_web", "Removing ffffffffffff_demo-db-1",
		"Renaming 0123456789ab_demo-d-1 back to demo-d-1", "Renaming 0123456789ab_shop_web2 back to shop_web2",
		"Removing abcdefabcdef_demo-d-1", "Could not rename 0123456789ab_demo-x-1",
	} {
		if !strings.Contains(out.String(), line) {
			t.Fatalf("log lacks %q:\n%s", line, out.String())
		}
	}
	if strings.Contains(out.String(), "Waiting") {
		t.Fatalf("old leftovers need no wait:\n%s", out.String())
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

func TestDropInterruptedWaitsForYoungCopy(t *testing.T) {
	svc, row := newTestService(t)
	grace := leftoverGrace
	leftoverGrace = -defaultStop + time.Second
	t.Cleanup(func() { leftoverGrace = grace })
	list := []fakeContainer{
		{project: "demo", service: "a", dir: row.Dir},
		{project: "demo", service: "a", dir: row.Dir, name: "aaaaaaaaaaaa_demo-a-1", state: "created", replace: "a-1", created: time.Now().Unix()},
	}
	svc.deps.Engines = fakeDocker(t, &list)
	rt, err := svc.runtime(t.Context(), row.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	removedIDs()
	var out bytes.Buffer
	dropInterrupted(t.Context(), &out, rt, row, nil)
	if !strings.Contains(out.String(), "Waiting") || !slices.Equal(removedIDs(), []string{"bbbbbbbbbbbb"}) {
		t.Fatalf("a young copy is removed only after the wait:\n%s", out.String())
	}

	list[1].created = time.Now().Unix()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	out.Reset()
	dropInterrupted(ctx, &out, rt, row, nil)
	if got := removedIDs(); len(got) != 0 {
		t.Fatalf("a cancelled wait touched %v", got)
	}
}
