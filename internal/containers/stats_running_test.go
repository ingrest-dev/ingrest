package containers

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
)

func (f *fakeDocker) listCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c.op == "list" {
			n++
		}
	}
	return n
}

func TestStatsReuseRunningSet(t *testing.T) {
	r := newRig(t)
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	h := newStatsHub(r.s)
	h.now = func() time.Time { return now }
	a := r.docker.add(container.InspectResponse{Name: "a"})
	rh := r.s.runtimes(t.Context())[0]
	fail := false
	r.docker.before = func(op string, _ *container.InspectResponse) int {
		if op == "list" && fail {
			return http.StatusInternalServerError
		}
		return 0
	}
	step := func(name string, wantLists int, want ...string) {
		t.Helper()
		ids, err := h.runningIDs(t.Context(), rh)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		slices.Sort(ids)
		slices.Sort(want)
		if !slices.Equal(ids, want) {
			t.Fatalf("%s: running %v, want %v", name, ids, want)
		}
		if got := r.docker.listCalls(); got != wantLists {
			t.Fatalf("%s: %d list calls, want %d", name, got, wantLists)
		}
	}
	step("first tick lists", 1, a.ID)
	now = now.Add(statsInterval)
	step("next tick reuses", 1, a.ID)
	b := r.docker.add(container.InspectResponse{Name: "b"})
	now = now.Add(statsInterval)
	step("no event yet", 1, a.ID)
	r.s.containerEvent("health_status", a.ID)
	r.s.containerEvent("update", a.ID)
	r.s.containerEvent("oom", a.ID)
	step("health and update events reuse", 1, a.ID)
	r.s.containerEvent("start", b.ID)
	step("start event lists again", 2, a.ID, b.ID)
	now = now.Add(runningMaxAge - time.Second)
	step("inside max age", 2, a.ID, b.ID)
	r.docker.mu.Lock()
	delete(r.docker.ctrs, a.ID)
	r.docker.mu.Unlock()
	now = now.Add(time.Second)
	step("max age lists again", 3, b.ID)
	now = now.Add(-time.Hour)
	step("clock moved back", 4, b.ID)
	fail = true
	r.s.containerEvent("die", b.ID)
	if _, err := h.runningIDs(t.Context(), rh); err == nil {
		t.Fatal("list failure hidden")
	}
	fail = false
	step("retry after a failure", 6, b.ID)
}
