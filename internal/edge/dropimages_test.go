package edge

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/moby/moby/client"
)

type fakeImage struct {
	id   string
	refs []string
}

type imageAPI struct {
	mu       sync.Mutex
	images   []*fakeImage
	cli      *client.Client
	security []string
	infoFail bool
}

func newImageAPI(t *testing.T, images ...*fakeImage) *imageAPI {
	t.Helper()
	a := &imageAPI{images: images}
	srv := httptest.NewServer(http.HandlerFunc(a.serve))
	t.Cleanup(srv.Close)
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.52"))
	if err != nil {
		t.Fatal(err)
	}
	a.cli = cli
	return a
}

func (a *imageAPI) serve(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	path := r.URL.Path
	if i := strings.Index(path, "/images/"); i >= 0 {
		path = path[i:]
	}
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/info") && a.infoFail:
		http.Error(w, "busy", http.StatusInternalServerError)
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/info"):
		_ = json.NewEncoder(w).Encode(map[string]any{"SecurityOptions": a.security})
	case r.Method == http.MethodGet && path == "/images/json":
		out := []map[string]any{}
		for _, im := range a.images {
			tags, digests := []string{}, []string{}
			for _, ref := range im.refs {
				if strings.Contains(ref, "@") {
					digests = append(digests, ref)
				} else {
					tags = append(tags, ref)
				}
			}
			out = append(out, map[string]any{"Id": im.id, "RepoTags": tags, "RepoDigests": digests})
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/images/"):
		a.remove(w, strings.TrimPrefix(path, "/images/"), r.URL.Query().Get("force") == "1")
	default:
		http.NotFound(w, r)
	}
}

func repoOf(ref string) string {
	if repo, _, ok := strings.Cut(ref, "@"); ok {
		return repo
	}
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[:i]
	}
	return ref
}

func (a *imageAPI) remove(w http.ResponseWriter, name string, force bool) {
	for i, im := range a.images {
		if im.id == name {
			repos := map[string]bool{}
			for _, ref := range im.refs {
				repos[repoOf(ref)] = true
			}
			if len(repos) > 1 && !force {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "conflict: unable to delete " + name + " (must be forced) - image is referenced in multiple repositories"})
				return
			}
			a.images = slices.Delete(a.images, i, i+1)
			_ = json.NewEncoder(w).Encode([]map[string]string{{"Deleted": name}})
			return
		}
		if j := slices.Index(im.refs, name); j >= 0 {
			im.refs = slices.Delete(im.refs, j, j+1)
			out := []map[string]string{{"Untagged": name}}
			if len(im.refs) == 0 {
				a.images = slices.Delete(a.images, i, i+1)
				out = append(out, map[string]string{"Deleted": im.id})
			}
			_ = json.NewEncoder(w).Encode(out)
			return
		}
	}
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": "No such image: " + name})
}

func (a *imageAPI) refs() map[string][]string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[string][]string{}
	for _, im := range a.images {
		out[im.id] = slices.Clone(im.refs)
	}
	return out
}

type apiRuntime struct {
	*fakeRuntime
	cli *client.Client
}

func (r apiRuntime) API() *client.Client { return r.cli }

func TestDropOldImagesKeepsForeignTags(t *testing.T) {
	const (
		local    = "sha256:aaaa"
		built    = "sha256:bbbb"
		twoTags  = "sha256:cccc"
		current  = "sha256:dddd"
		next     = "sha256:eeee"
		other    = "sha256:ffff"
		curRef   = ImageRepo + "@sha256:1111"
		nextRef  = ImageRepo + "@sha256:2222"
		foreign  = "edge-local:ms3017"
		otherRef = "nginx:1.29"
	)
	api := newImageAPI(t,
		&fakeImage{id: local, refs: []string{ImageRepo + ":local-ms3017", foreign}},
		&fakeImage{id: built, refs: []string{builtRepo + ":old1"}},
		&fakeImage{id: twoTags, refs: []string{builtRepo + ":x", ImageRepo + ":y"}},
		&fakeImage{id: current, refs: []string{curRef}},
		&fakeImage{id: other, refs: []string{otherRef}},
	)
	rt := apiRuntime{fakeRuntime: newFakeRuntime("docker"), cli: api.cli}
	m := &Manager{}

	check := func(step string, out string, want map[string][]string) {
		t.Helper()
		if strings.Contains(out, "warning") {
			t.Fatalf("%s: warning in output:\n%s", step, out)
		}
		got := api.refs()
		for id, refs := range want {
			if !slices.Equal(got[id], refs) {
				t.Fatalf("%s: image %s refs %v, want %v (all %v)", step, id, got[id], refs, got)
			}
		}
		for id := range got {
			if _, ok := want[id]; !ok {
				t.Fatalf("%s: image %s should be gone (all %v)", step, id, got)
			}
		}
		if !slices.Equal(got[other], []string{otherRef}) {
			t.Fatalf("%s: foreign image touched: %v", step, got[other])
		}
	}

	var out bytes.Buffer
	m.dropOldImages(t.Context(), rt, &out, curRef)
	check("first deploy", out.String(), map[string][]string{local: {foreign}, current: {curRef}, other: {otherRef}})
	if !strings.Contains(out.String(), "untagging old web server image "+ImageRepo+":local-ms3017") {
		t.Fatalf("first deploy output:\n%s", out.String())
	}

	out.Reset()
	m.dropOldImages(t.Context(), rt, &out, curRef)
	if out.Len() != 0 {
		t.Fatalf("repeat deploy did something:\n%s", out.String())
	}
	check("repeat deploy", "", map[string][]string{local: {foreign}, current: {curRef}, other: {otherRef}})

	api.mu.Lock()
	api.images = append(api.images, &fakeImage{id: next, refs: []string{nextRef}})
	api.mu.Unlock()
	out.Reset()
	m.dropOldImages(t.Context(), rt, &out, nextRef, curRef)
	check("upgrade keeps previous", out.String(), map[string][]string{local: {foreign}, current: {curRef}, next: {nextRef}, other: {otherRef}})

	out.Reset()
	m.dropOldImages(t.Context(), rt, &out, nextRef)
	check("previous dropped", out.String(), map[string][]string{local: {foreign}, next: {nextRef}, other: {otherRef}})
	if !strings.Contains(out.String(), "removing old web server image "+curRef) {
		t.Fatalf("previous dropped output:\n%s", out.String())
	}
}

func TestDeployKeepsThePinnedImage(t *testing.T) {
	r := newImageRig(t)
	ctx := t.Context()
	pinned, stale := ImageRepo+":local-1", ImageRepo+":local-0"
	api := newImageAPI(t, &fakeImage{id: "sha256:aaaa", refs: []string{pinned}}, &fakeImage{id: "sha256:bbbb", refs: []string{stale}})
	if _, err := r.m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.SetImagePin(ctx, pinned); err != nil {
		t.Fatal(err)
	}
	r.rt.mu.Lock()
	r.rt.api = api.cli
	r.rt.mu.Unlock()
	if _, err := r.m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	r.expect("redeploy with a pin", Floor.Ref, "", nil, true)
	got := api.refs()
	if !slices.Equal(got["sha256:aaaa"], []string{pinned}) {
		t.Fatalf("the pinned image was dropped: %v", got)
	}
	if _, ok := got["sha256:bbbb"]; ok {
		t.Fatalf("an unpinned old image stayed: %v", got)
	}
}
