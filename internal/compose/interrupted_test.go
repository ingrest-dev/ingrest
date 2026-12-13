package compose

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

type leftoverBox struct {
	project, service, dir, name, state, number, replace string
	aliases                                             []string
	created                                             int64
}

type apiRuntime struct {
	engine.Runtime
	cli *client.Client
}

func (r apiRuntime) Name() string        { return "docker" }
func (r apiRuntime) API() *client.Client { return r.cli }

type touched struct {
	sync.Mutex
	ids []string
}

func (t *touched) add(id string) {
	t.Lock()
	t.ids = append(t.ids, id)
	t.Unlock()
}

func (t *touched) take() []string {
	t.Lock()
	defer t.Unlock()
	out := slices.Sorted(slices.Values(t.ids))
	t.ids = nil
	return out
}

func leftoverDocker(t *testing.T, list *[]leftoverBox) (engine.Runtime, *touched) {
	t.Helper()
	var mu sync.Mutex
	seen := &touched{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		id := func() string {
			p := strings.TrimSuffix(r.URL.Path, "/rename")
			return p[strings.LastIndex(p, "/")+1:]
		}
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/rename"):
			for _, c := range *list {
				if c.name == r.URL.Query().Get("name") {
					http.Error(w, `{"message":"name in use"}`, http.StatusConflict)
					return
				}
			}
			seen.add("rename:" + id() + "=" + r.URL.Query().Get("name"))
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
			p := strings.TrimSuffix(r.URL.Path, "/start")
			seen.add("start:" + p[strings.LastIndex(p, "/")+1:])
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/containers/"):
			seen.add(id())
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			var want string
			var fs map[string]map[string]bool
			_ = json.Unmarshal([]byte(r.URL.Query().Get("filters")), &fs)
			for l := range fs["label"] {
				if v, ok := strings.CutPrefix(l, labelProject+"="); ok {
					want = v
				}
			}
			out := []map[string]any{}
			for i, c := range *list {
				if c.project != want {
					continue
				}
				out = append(out, map[string]any{
					"Id": strings.Repeat(string(rune('a'+i)), 12), "Names": append(slices.Clone(c.aliases), "/"+cmp.Or(c.name, c.project+"-"+c.service+"-1")),
					"State": cmp.Or(c.state, "running"), "Created": c.created,
					"Labels": map[string]string{labelProject: c.project, labelService: c.service, labelWorkdir: c.dir, LabelNumber: cmp.Or(c.number, "1"), LabelReplace: c.replace},
				})
			}
			_ = json.NewEncoder(w).Encode(out)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.52"))
	if err != nil {
		t.Fatal(err)
	}
	return apiRuntime{cli: cli}, seen
}

func TestDropInterruptedApply(t *testing.T) {
	const dir = "/srv/stacks/demo"
	list := []leftoverBox{
		{project: "demo", service: "a", dir: dir},
		{project: "demo", service: "a", dir: dir, name: "aaaaaaaaaaaa_demo-a-1", state: "created", replace: "a-1"},
		{project: "demo", service: "web", dir: dir, name: "shop_web"},
		{project: "demo", service: "web", dir: dir, name: "cccccccccccc_shop_web", state: "created", replace: "shop_web"},
		{project: "demo", service: "a", dir: "/srv/stacks/other", name: "aaaaaaaaaaaa_demo-a-1", state: "created", replace: "a-1"},
		{project: "demo", service: "db", dir: dir, name: "demo-db-1", aliases: []string{"/web/db"}},
		{project: "demo", service: "db", dir: dir, name: "ffffffffffff_demo-db-1", state: "created"},
		{project: "demo", service: "d", dir: dir, name: "0123456789ab_demo-d-1", state: "created", replace: "d-1", created: 200},
		{project: "demo", service: "web2", dir: dir, name: "0123456789ab_shop_web2", state: "created", replace: "shop_web2"},
		{project: "demo", service: "e", dir: dir, name: "demo-e-1"},
		{project: "demo", service: "e", dir: dir, name: "0123456789ab_demo-e-1", state: "created", replace: "e-1"},
		{project: "other", service: "x", dir: dir, name: "demo-x-1"},
		{project: "demo", service: "x", dir: dir, name: "0123456789ab_demo-x-1", state: "created", replace: "x-1"},
		{project: "demo", service: "c", dir: dir, name: "demo-c-1", state: "created"},
		{project: "demo", service: "b", dir: dir, name: "0123456789ab_demo-b-1", replace: "b-1"},
		{project: "demo", service: "worker", dir: dir, name: "0123456789ab_worker", state: "created"},
		{project: "demo", service: "e", dir: dir, name: "0123456789ab_demo-e-1", state: "created", number: "2", replace: "e-2"},
		{project: "demo", service: "d", dir: dir, name: "abcdefabcdef_demo-d-1", state: "created", replace: "d-1", created: 100},
		{project: "demo", service: "y", dir: dir, name: "0123456789ab_demo-y-1", state: "created"},
	}
	rt, seen := leftoverDocker(t, &list)
	var out bytes.Buffer
	DropInterrupted(t.Context(), &out, rt, "demo", dir, nil)
	want := []string{"bbbbbbbbbbbb", "dddddddddddd", "gggggggggggg", "kkkkkkkkkkkk", "rename:hhhhhhhhhhhh=demo-d-1", "rename:iiiiiiiiiiii=shop_web2", "rrrrrrrrrrrr"}
	if got := seen.take(); !slices.Equal(got, want) {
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

	list = []leftoverBox{
		{project: "app", service: "web", dir: "/srv/apps/shop/releases/2"},
		{project: "app", service: "web", dir: "/srv/apps/shop/releases/3", name: "aaaaaaaaaaaa_app-web-1", state: "created", replace: "app-web-1"},
		{project: "app", service: "api", dir: "/srv/apps/shop/releases/3", name: "0123456789ab_app-api-1", state: "created", replace: "app-api-1"},
	}
	out.Reset()
	DropInterrupted(t.Context(), &out, rt, "app", "", nil)
	if got := seen.take(); !slices.Equal(got, []string{"bbbbbbbbbbbb", "rename:cccccccccccc=app-api-1"}) {
		t.Fatalf("a project without a fixed folder: %v\n%s", got, out.String())
	}

	list = list[:1]
	out.Reset()
	DropInterrupted(t.Context(), &out, rt, "app", "", nil)
	if got := seen.take(); len(got) != 0 || out.Len() != 0 {
		t.Fatalf("a clean project: %v, log %q", got, out.String())
	}
}

func TestCleanInterruptedStartsNothingAndNeverWaits(t *testing.T) {
	list := []leftoverBox{
		{project: "demo", service: "a", state: "exited"},
		{project: "demo", service: "a", name: "aaaaaaaaaaaa_demo-a-1", state: "created", replace: "a-1"},
		{project: "demo", service: "c", name: "0123456789ab_demo-c-1", state: "created", replace: "c-1"},
		{project: "demo", service: "d", state: "exited"},
		{project: "demo", service: "d", name: "dddddddddddd_demo-d-1", state: "created", replace: "d-1", created: time.Now().Unix()},
	}
	rt, seen := leftoverDocker(t, &list)
	var out bytes.Buffer
	done := make(chan struct{})
	go func() {
		CleanInterrupted(t.Context(), &out, rt, "demo", "", nil)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the cleanup waited for a young copy: it holds the stack lock meanwhile")
	}
	if got := seen.take(); !slices.Equal(got, []string{"bbbbbbbbbbbb", "rename:cccccccccccc=demo-c-1"}) {
		t.Fatalf("cleanup removes old copies, renames back, starts nothing and leaves a young copy: %v\n%s", got, out.String())
	}
}

func TestDropInterruptedWaitsForYoungCopy(t *testing.T) {
	grace := leftoverGrace
	leftoverGrace = -defaultStop + time.Second
	t.Cleanup(func() { leftoverGrace = grace })
	list := []leftoverBox{
		{project: "demo", service: "a"},
		{project: "demo", service: "a", name: "aaaaaaaaaaaa_demo-a-1", state: "created", replace: "a-1", created: time.Now().Unix()},
	}
	rt, seen := leftoverDocker(t, &list)
	var out bytes.Buffer
	DropInterrupted(t.Context(), &out, rt, "demo", "", nil)
	if !strings.Contains(out.String(), "Waiting") || !slices.Equal(seen.take(), []string{"bbbbbbbbbbbb"}) {
		t.Fatalf("a young copy is removed only after the wait:\n%s", out.String())
	}

	list[1].created = time.Now().Unix()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	out.Reset()
	DropInterrupted(ctx, &out, rt, "demo", "", nil)
	if got := seen.take(); len(got) != 0 {
		t.Fatalf("a cancelled wait touched %v", got)
	}
}
