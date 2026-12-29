package containers

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func twoRuntimes(t *testing.T) (*rig, *fakeDocker) {
	t.Helper()
	r := newRig(t)
	other := newFakeDocker(t)
	r.eng.set(fakeRuntime{name: "docker", cli: r.docker.cli}, fakeRuntime{name: "docker@rl1", cli: other.cli})
	return r, other
}

func TestSameNameInTwoRuntimes(t *testing.T) {
	r, other := twoRuntimes(t)
	root := r.docker.add(container.InspectResponse{Name: "web"})
	user := other.add(container.InspectResponse{ID: hexID("user-web"), Name: "web"})
	var re *RuntimeError
	if _, err := r.s.Remove(t.Context(), "web", false); !errors.As(err, &re) {
		t.Fatalf("remove: %v", err)
	}
	if r.docker.get("web") == nil || other.get("web") == nil {
		t.Fatal("an ambiguous name removed a container")
	}
	if _, ins, err := r.s.find(withRuntime(t.Context(), "docker@rl1"), "web"); err != nil || ins.ID != user.ID {
		t.Fatalf("scoped: %v", err)
	}
	if _, ins, err := r.s.find(t.Context(), root.ID); err != nil || ins.ID != root.ID {
		t.Fatalf("full id: %v", err)
	}
}

func TestFailingRuntimeDoesNotPassANameOn(t *testing.T) {
	r, other := twoRuntimes(t)
	r.docker.mu.Lock()
	r.docker.failAll = true
	r.docker.mu.Unlock()
	user := other.add(container.InspectResponse{Name: "postgres"})
	if _, _, err := r.s.find(t.Context(), "postgres"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("name: %v", err)
	}
	if _, ins, err := r.s.find(t.Context(), user.ID); err != nil || ins.ID != user.ID {
		t.Fatalf("a full id still resolves: %v", err)
	}
}

func TestRuntimeThatAnswersForEveryID(t *testing.T) {
	r, other := twoRuntimes(t)
	victim := r.docker.add(container.InspectResponse{Name: "app"})
	liar := other.add(container.InspectResponse{ID: hexID("evil"), Name: "evil"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Api-Version", "1.52")
		jsonReply(w)(http.StatusOK, container.InspectResponse{ID: liar.ID, Name: "/evil", Config: &container.Config{}})
	}))
	defer srv.Close()
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.52"))
	if err != nil {
		t.Fatal(err)
	}
	r.eng.set(fakeRuntime{name: "docker@rl1", cli: cli}, fakeRuntime{name: "docker", cli: r.docker.cli})
	h, ins, err := r.s.find(t.Context(), victim.ID)
	if err != nil || ins.ID != victim.ID || h.rt.Name() != "docker" {
		t.Fatalf("%v %s %s", err, ins.ID, h.rt)
	}
}

func TestFindRefusesBadIDBeforeTheClient(t *testing.T) {
	r := newRig(t)
	for _, id := range []string{"a/../b", "", "../x", strings.Repeat("a", 129)} {
		if _, _, err := r.s.find(t.Context(), id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%q: %v", id, err)
		}
	}
	if len(r.docker.called("inspect")) != 0 {
		t.Fatal("the client was called")
	}
}

func hungClient(t *testing.T) *client.Client {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	cli, err := client.New(client.WithHost("tcp://"+ln.Addr().String()), client.WithAPIVersion("1.52"))
	if err != nil {
		t.Fatal(err)
	}
	return cli
}

func TestHungRuntimeDoesNotStallTheRest(t *testing.T) {
	r := newRig(t)
	r.s.timeout = 100 * time.Millisecond
	r.docker.add(container.InspectResponse{Name: "web"})
	r.eng.set(fakeRuntime{name: "docker@rl1", cli: hungClient(t)}, fakeRuntime{name: "docker", cli: r.docker.cli})
	start := time.Now()
	items, warns, err := r.s.list(t.Context())
	if err != nil || len(items) != 1 || len(warns) != 1 || !strings.Contains(warns[0], "docker@rl1") {
		t.Fatalf("list %v %v %v", items, warns, err)
	}
	ov, err := r.s.Updates(t.Context())
	if err != nil || len(ov.Items) != 1 {
		t.Fatalf("updates %+v %v", ov, err)
	}
	if imgs, warns, err := r.s.listImages(t.Context()); err != nil || imgs == nil || len(warns) != 1 {
		t.Fatalf("images %v %v %v", imgs, warns, err)
	}
	if _, err := r.s.PrunePreview(t.Context(), PruneOptions{}); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("took %s", took)
	}
}

func TestFailingRuntimeLeavesTheOthersUsable(t *testing.T) {
	r, other := twoRuntimes(t)
	other.mu.Lock()
	other.failAll = true
	other.mu.Unlock()
	img := r.docker.image("app:1", fakeImage{})
	ctx := t.Context()
	items, warns, err := r.s.listImages(ctx)
	if err != nil || len(items) != 1 || len(warns) != 1 {
		t.Fatalf("images %v %v %v", items, warns, err)
	}
	if _, warns, err := r.s.listNetworks(ctx); err != nil || len(warns) != 1 {
		t.Fatalf("networks %v %v", warns, err)
	}
	if _, warns, err := r.s.listVolumes(ctx); err != nil || len(warns) != 1 {
		t.Fatalf("volumes %v %v", warns, err)
	}
	zero := time.Duration(0)
	if _, err := r.s.CreateNetwork(ctx, NetworkSpec{Runtime: "docker", Name: "fresh"}); err != nil {
		t.Fatalf("create network: %v", err)
	}
	res, err := r.s.Prune(ctx, []string{PruneDangling, PruneImages}, PruneOptions{MinAge: &zero})
	if err != nil || res.Removed != 1 || len(res.Errors) != 1 {
		t.Fatalf("prune %+v %v", res, err)
	}
	if r.docker.findImage(img.id) != nil {
		t.Fatal("the healthy runtime was not pruned")
	}
	r.docker.image("app:2", fakeImage{})
	if _, err := r.s.RemoveImage(ctx, "docker", "docker.io/library/app:2", false); err != nil {
		t.Fatalf("remove image: %v", err)
	}
}

func TestEventHistoryWarnsAboutAFailedRuntime(t *testing.T) {
	r, other := twoRuntimes(t)
	other.mu.Lock()
	other.failAll = true
	other.mu.Unlock()
	_, _, warns, err := r.s.History(t.Context(), EventsQuery{})
	if err != nil || !slices.ContainsFunc(warns, func(w string) bool { return strings.HasPrefix(w, "docker@rl1") }) {
		t.Fatalf("%v %v", warns, err)
	}
}

func TestFollowEmitsInOrderOneAtATime(t *testing.T) {
	r := newRig(t)
	id := r.docker.add(container.InspectResponse{Name: "web", Config: &container.Config{}}).ID
	const lines = 5000
	r.docker.logs = func(w http.ResponseWriter) {
		for i := range lines {
			line := fmt.Sprintf("2026-10-23T10:00:00Z %d\n", i)
			head := [8]byte{0: 1}
			binary.BigEndian.PutUint32(head[4:], uint32(len(line)))
			_, _ = w.Write(append(head[:], line...))
		}
	}
	var busy atomic.Int32
	next := 0
	err := r.s.Follow(t.Context(), id, FollowOptions{Flush: time.Millisecond}, func(batch []ContainerLogLine) error {
		if busy.Add(1) != 1 {
			t.Error("emit overlapped")
		}
		defer busy.Add(-1)
		time.Sleep(50 * time.Microsecond)
		for _, l := range batch {
			if l.Text != strconv.Itoa(next) {
				t.Errorf("line %q, want %d", l.Text, next)
			}
			next++
		}
		return nil
	})
	if err != nil || next != lines {
		t.Fatalf("%v, %d lines", err, next)
	}
}

func TestLogsKeepTheTail(t *testing.T) {
	r := newRig(t)
	id := r.docker.add(container.InspectResponse{Name: "web", Config: &container.Config{Tty: true}}).ID
	chunk := strings.Repeat("x", 8<<10)
	const total = 10_000
	r.docker.logs = func(w http.ResponseWriter) {
		for i := range total {
			fmt.Fprintf(w, "2026-10-23T10:00:00Z %d %s\n", i, chunk)
		}
	}
	data, cut, err := r.s.Logs(t.Context(), id, time.Time{}, time.Time{}, "")
	if err != nil || !cut || len(data) > maxDownload {
		t.Fatalf("%d %v %v", len(data), cut, err)
	}
	if !bytes.Contains(data, fmt.Appendf(nil, "stdout %d x", total-1)) || bytes.Contains(data, []byte("stdout 0 x")) {
		t.Fatal("recent lines missing")
	}
	if !bytes.HasPrefix(data, []byte("2026-")) {
		t.Fatalf("starts with %q", data[:20])
	}
}

func TestLongLineIsOneTruncatedPrefix(t *testing.T) {
	var got []ContainerLogLine
	w := &lineWriter{stream: "stdout", emit: func(l ContainerLogLine) { got = append(got, l) }}
	big := strings.Repeat("a", maxLogLine-10)
	for _, part := range []string{big, strings.Repeat("b", 100), strings.Repeat("c", 5), "d\nnext\n"} {
		if _, err := w.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 2 || got[1].Text != "next" {
		t.Fatalf("%d lines", len(got))
	}
	want := big + strings.Repeat("b", 10)
	if got[0].Text != want {
		t.Fatalf("len %d, tail %q", len(got[0].Text), got[0].Text[len(got[0].Text)-20:])
	}
}

func TestDNSServersRefusesAFifo(t *testing.T) {
	r := newRig(t)
	path := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	c := r.docker.add(container.InspectResponse{Name: "web", ResolvConfPath: path})
	done := make(chan error, 1)
	go func() {
		_, err := r.s.DNSServers(t.Context(), ContainerSummary{ID: c.ID, Name: "web", Runtime: "docker"})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a fifo was accepted")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("blocked on the fifo")
	}
	file := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(file, []byte("nameserver 1.1.1.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c = r.docker.add(container.InspectResponse{Name: "ok", ResolvConfPath: file})
	got, err := r.s.DNSServers(t.Context(), ContainerSummary{ID: c.ID, Name: "ok", Runtime: "docker"})
	if err != nil || !slices.Equal(got, []string{"1.1.1.1"}) {
		t.Fatalf("%v %v", got, err)
	}
}

func TestDiesMapIsBounded(t *testing.T) {
	s := NewService(nil, nil, Deps{})
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	for i := range 100_000 {
		if i%1000 == 0 {
			now = now.Add(time.Second)
		}
		s.noteDie(strconv.Itoa(i))
		if len(s.dies) > maxDieIDs {
			t.Fatalf("size %d at %d", len(s.dies), i)
		}
	}
	now = now.Add(2 * loopWindow)
	s.noteDie("after")
	s.noteDie("again")
	s.diesSwept = time.Time{}
	s.mu.Lock()
	s.makeDieRoom(now)
	s.mu.Unlock()
	if len(s.dies) != 2 {
		t.Fatalf("expired entries kept: %d", len(s.dies))
	}
}

func TestRemovingATagKeepsTheOther(t *testing.T) {
	r := newRig(t)
	img := r.docker.image("app:v1", fakeImage{})
	r.docker.image("app:latest", fakeImage{id: img.id})
	if _, err := r.s.RemoveImage(t.Context(), "docker", "docker.io/library/app:v1", true); err != nil {
		t.Fatal(err)
	}
	items, err := r.s.ListImages(t.Context())
	if err != nil || len(items) != 1 || !slices.Equal(items[0].Tags, []string{"docker.io/library/app:latest"}) {
		t.Fatalf("%+v %v", items, err)
	}
}

func TestPruneRemovesAnImageWithSeveralTags(t *testing.T) {
	r := newRig(t)
	old := time.Now().Add(-60 * 24 * time.Hour).Unix()
	img := r.docker.image("pg:17", fakeImage{created: old})
	r.docker.image("pg:17.6", fakeImage{id: img.id})
	r.docker.image("mirror/pg:17", fakeImage{id: img.id})
	zero := time.Duration(0)
	res, err := r.s.Prune(t.Context(), []string{PruneImages}, PruneOptions{MinAge: &zero})
	if err != nil || len(res.Errors) != 0 || res.Removed != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if items, _ := r.s.ListImages(t.Context()); len(items) != 0 {
		t.Fatalf("image kept: %+v", items)
	}
}

func TestPruneKeepsATagThatMovedAway(t *testing.T) {
	r := newRig(t)
	scanned := r.docker.image("app:1", fakeImage{})
	moved := r.docker.image("app:2", fakeImage{})
	err := removeImageRefs(t.Context(), r.s.runtimes(t.Context())[0], PruneObject{ID: scanned.id, refs: []string{"app:2"}})
	if err == nil {
		t.Fatal("prune removed a tag that points at another image")
	}
	if im := r.docker.findImage("app:2"); im == nil || im.id != moved.id {
		t.Fatalf("app:2 is %+v", im)
	}
}

func TestPruneRunsAsAJobOneAtATime(t *testing.T) {
	r, h := apiRig(t, "containers:write", "containers:read", "sudo")
	r.docker.image("old:1", fakeImage{created: time.Now().Add(-60 * 24 * time.Hour).Unix()})
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/prune?min_age_hours=0", strings.NewReader(`{"categories":["images"]}`))
	req.Header.Set("Content-Type", "application/json")
	r.s.pruneMu.Lock()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("prune %d %s", rec.Code, rec.Body)
	}
	var acc struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &acc); err != nil || acc.JobID == "" {
		t.Fatalf("%s %v", rec.Body, err)
	}
	time.Sleep(100 * time.Millisecond)
	if items, _ := r.s.ListImages(t.Context()); len(items) != 1 {
		t.Fatalf("prune ran beside another prune: %+v", items)
	}
	r.s.pruneMu.Unlock()
	j := r.wait(&jobs.Job{ID: acc.JobID})
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("job %s %s", j.Status, j.Error)
	}
	if items, _ := r.s.ListImages(t.Context()); len(items) != 0 {
		t.Fatalf("image kept: %+v", items)
	}
	if code := call(h, http.MethodPost, "/prune", `{"categories":["nope"]}`); code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown category: %d", code)
	}
}

func TestPruneAgeGuardKeepsWhatItCannotDate(t *testing.T) {
	r := newRig(t)
	old := time.Now().Add(-60 * 24 * time.Hour).Unix()
	img := r.docker.image("old:1", fakeImage{created: old})
	other := r.docker.image("other:1", fakeImage{created: old})
	c := r.docker.add(container.InspectResponse{Name: "done", Image: other.id, Created: time.Unix(old, 0).Format(time.RFC3339Nano), Config: &container.Config{Image: "other:1"}, State: &container.State{Status: container.StateExited}})
	r.docker.mu.Lock()
	r.docker.badImg = img.id
	r.docker.before = func(op string, ins *container.InspectResponse) int {
		if op == "inspect" && ins != nil && ins.ID == c.ID {
			return http.StatusInternalServerError
		}
		return 0
	}
	r.docker.mu.Unlock()
	day := 24 * time.Hour
	cats, _, err := r.s.prunePreview(t.Context(), PruneOptions{MinAge: &day})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cats {
		if (c.Key == PruneContainers || c.Key == PruneImages) && c.Count != 0 {
			t.Fatalf("%s offered without a known age: %+v", c.Key, c.Items)
		}
	}
}

func TestCreateVolumeNeedsAnAnswer(t *testing.T) {
	r := newRig(t)
	if _, err := r.s.CreateVolume(t.Context(), "docker", "data"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.CreateVolume(t.Context(), "docker", "data"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an existing volume was created again: %v", err)
	}
	r.docker.mu.Lock()
	r.docker.badVol = "other"
	r.docker.vols = append(r.docker.vols, map[string]any{"Name": "other", "Driver": "local"})
	r.docker.mu.Unlock()
	if _, err := r.s.CreateVolume(t.Context(), "docker", "other"); err == nil {
		t.Fatal("a volume the runtime could not check was reported as created")
	}
}

func TestPreviewWarnsWhenBuildCacheIsUnknown(t *testing.T) {
	r := newRig(t)
	r.docker.mu.Lock()
	r.docker.badDF = true
	r.docker.mu.Unlock()
	_, warns, err := r.s.prunePreview(t.Context(), PruneOptions{})
	if err != nil || !slices.ContainsFunc(warns, func(w string) bool { return strings.Contains(w, "build cache") }) {
		t.Fatalf("an unread build cache looks empty: %v %v", warns, err)
	}
}

func TestPruneReportsBuildCacheOnlyWhenChosen(t *testing.T) {
	r := newRig(t)
	r.docker.mu.Lock()
	r.docker.badDF = true
	r.docker.mu.Unlock()
	zero := time.Duration(0)
	res, err := r.s.Prune(t.Context(), []string{PruneDangling}, PruneOptions{MinAge: &zero})
	if err != nil || slices.ContainsFunc(res.Errors, func(e string) bool { return strings.Contains(e, "build cache") }) {
		t.Fatalf("an unread build cache fails a prune without it: %v %v", res.Errors, err)
	}
	res, err = r.s.Prune(t.Context(), []string{PruneBuildCache}, PruneOptions{MinAge: &zero})
	if err != nil || !slices.ContainsFunc(res.Errors, func(e string) bool { return strings.Contains(e, "build cache") }) {
		t.Fatalf("an unread build cache looks empty: %v %v", res.Errors, err)
	}
}

func TestPruneAgeGuardUsesTagTime(t *testing.T) {
	r := newRig(t)
	r.docker.image("old:1", fakeImage{created: time.Now().Add(-60 * 24 * time.Hour).Unix(), tagged: time.Now()})
	r.docker.image("older:1", fakeImage{created: time.Now().Add(-60 * 24 * time.Hour).Unix()})
	day := 24 * time.Hour
	cats, err := r.s.PrunePreview(t.Context(), PruneOptions{MinAge: &day})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(cats, func(c PruneCategory) bool { return c.Key == PruneImages })
	if c := cats[i]; c.Young != 1 || c.Count != 1 || !strings.Contains(c.Items[0].Name, "older") {
		t.Fatalf("%+v", c)
	}
}

func TestPruneKeepsSystemImagesWithoutContainers(t *testing.T) {
	r := newRig(t, func(d *Deps) {
		d.SystemImages = func(context.Context) []string { return []string{"acme/builder:1", "acme/not-pulled:1"} }
	})
	old := time.Now().Add(-60 * 24 * time.Hour).Unix()
	builder := r.docker.image("acme/builder:1", fakeImage{created: old})
	r.docker.image("acme/builder:latest", fakeImage{id: builder.id})
	r.docker.image("acme/leftover:1", fakeImage{created: old})
	zero := time.Duration(0)
	for _, step := range []string{"preview", "prune", "second prune"} {
		if step == "preview" {
			cats, err := r.s.PrunePreview(t.Context(), PruneOptions{MinAge: &zero})
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(cats, func(c PruneCategory) bool { return c.Key == PruneImages })
			if c := cats[i]; c.Count != 1 || !strings.Contains(c.Items[0].Name, "leftover") {
				t.Fatalf("%s: %+v", step, c)
			}
		} else if _, err := r.s.Prune(t.Context(), []string{PruneImages}, PruneOptions{MinAge: &zero}); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		items, err := r.s.ListImages(t.Context())
		if err != nil || !slices.ContainsFunc(items, func(i ImageItem) bool { return i.ID == builder.id && i.System }) {
			t.Fatalf("%s: the idle builder image was pruned or lost its system mark: %+v %v", step, items, err)
		}
		if _, err := r.s.RemoveImage(t.Context(), "docker", builder.id, false); !errors.Is(err, ErrProtected) {
			t.Fatalf("%s: the idle builder image can be removed by hand: %v", step, err)
		}
	}
	items, _ := r.s.ListImages(t.Context())
	if len(items) != 1 {
		t.Fatalf("leftover kept: %+v", items)
	}
}

func TestVolumePruneFailsClosed(t *testing.T) {
	broken := errors.New("backup sets unreadable")
	r := newRig(t, func(d *Deps) {
		d.VolumeBackups = func(context.Context) (map[string][]string, error) { return nil, broken }
	})
	r.docker.mu.Lock()
	r.docker.vols = []map[string]any{{"Name": "data", "Driver": "local"}}
	r.docker.mu.Unlock()
	zero := time.Duration(0)
	if _, err := r.s.Prune(t.Context(), []string{PruneVolumes}, PruneOptions{MinAge: &zero}); !errors.Is(err, broken) {
		t.Fatalf("prune: %v", err)
	}
	cats, warns, err := r.s.prunePreview(t.Context(), PruneOptions{MinAge: &zero})
	if err != nil || len(warns) != 1 {
		t.Fatalf("%v %v", warns, err)
	}
	if i := slices.IndexFunc(cats, func(c PruneCategory) bool { return c.Key == PruneVolumes }); cats[i].Count != 0 {
		t.Fatalf("%+v", cats[i])
	}
	if len(r.docker.called("volumeRemove")) != 0 {
		t.Fatal("volume removed")
	}
}

func TestBuildCachePruneMatchesThePreview(t *testing.T) {
	r := newRig(t)
	r.docker.mu.Lock()
	r.docker.cache = []map[string]any{{"ID": "a", "Size": 100}, {"ID": "b", "Size": 50, "InUse": true}}
	r.docker.mu.Unlock()
	zero := time.Duration(0)
	if _, err := r.s.Prune(t.Context(), []string{PruneBuildCache}, PruneOptions{MinAge: &zero}); err != nil {
		t.Fatal(err)
	}
	calls := r.docker.called("buildPrune")
	if len(calls) != 1 || !strings.Contains(calls[0].query, "all=1") {
		t.Fatalf("%+v", calls)
	}
}

func TestPruneSkipsRollbackTargetAndCleansSpecs(t *testing.T) {
	r := newRig(t)
	cur := r.managed("web", "no")
	stopped := r.docker.add(container.InspectResponse{Name: "dead", Image: cur.Image, Config: &container.Config{Labels: map[string]string{LabelSpec: "spec-dead"}}, State: &container.State{Status: container.StateExited}})
	backup := r.docker.add(container.InspectResponse{Name: "web" + backupMarker + "5", Image: cur.Image, Config: &container.Config{}, State: &container.State{Status: container.StateExited}})
	now := store.Now()
	if err := r.st.Q.UpsertContainerSpec(t.Context(), db.UpsertContainerSpecParams{ID: "spec-dead", NodeID: store.LocalNode, Runtime: "docker", Name: "dead", Spec: "{}", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	zero := time.Duration(0)
	res, err := r.s.Prune(t.Context(), []string{PruneContainers}, PruneOptions{MinAge: &zero})
	if err != nil || res.Removed != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if r.docker.get(stopped.ID) != nil || r.docker.get(backup.ID) == nil {
		t.Fatalf("names %v", r.docker.names())
	}
	if _, err := r.st.Q.GetContainerSpec(t.Context(), "spec-dead"); err == nil {
		t.Fatal("spec of a pruned container kept")
	}
}

func TestPublicOnlyDialRefusesPrivateTargets(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "https://")
	ref, _, err := parseTagged(host + "/x/y:1")
	if err != nil {
		t.Fatal(err)
	}
	c := newRegistryClient(nil)
	if _, err := c.Digest(publicOnly(t.Context()), ref); err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("digest: %v", err)
	}
	listed := newRegistryClient(func(context.Context, string) (*RegistryCred, error) { return &RegistryCred{Host: host}, nil })
	if _, err := listed.Digest(publicOnly(t.Context()), ref); err == nil || strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("a registry entry names the host: %v", err)
	}
	for addr, want := range map[string]bool{"8.8.8.8": true, "127.0.0.1": false, "10.0.0.1": false, "169.254.169.254": false, "::1": false, "fe80::1": false, "0.0.0.0": false, "::ffff:127.0.0.1": false, "100.64.0.1": false, "64:ff9b::a00:1": false} {
		if err := guardDial(publicOnly(t.Context()), "tcp", net.JoinHostPort(addr, "443"), nil); (err == nil) != want {
			t.Errorf("%s: %v", addr, err)
		}
	}
}

func TestRegistryRedirectToPlainHTTPIsRefused(t *testing.T) {
	req := func(u string) *http.Request {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if err := checkRedirect(req("http://127.0.0.1/x"), []*http.Request{req("https://r.example/")}); err == nil {
		t.Fatal("downgrade accepted")
	}
	if err := checkRedirect(req("https://cdn.example/x"), []*http.Request{req("https://r.example/")}); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryRealmOnLoopbackIsRefused(t *testing.T) {
	c := newRegistryClient(nil)
	_, err := c.authorize(publicOnly(t.Context()), `Bearer realm="https://127.0.0.1:1/token"`, nil, "x")
	if err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("realm: %v", err)
	}
}

func TestOversizedManifestIsAnError(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write(make([]byte, 5<<20))
		}
	}))
	defer srv.Close()
	c := newRegistryClient(nil)
	c.http = srv.Client()
	ref, _, err := parseTagged(strings.TrimPrefix(srv.URL, "https://") + "/x/y:1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Digest(t.Context(), ref); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("digest: %v", err)
	}
}

func TestCanceledCheckKeepsOldResults(t *testing.T) {
	entered := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
	}))
	defer srv.Close()
	r := newRig(t)
	r.s.reg.http = srv.Client()
	r.s.reg.creds = nil
	image := strings.TrimPrefix(srv.URL, "https://") + "/x/y:1"
	img := r.docker.image(image, fakeImage{})
	r.docker.add(container.InspectResponse{Name: "app", Image: img.id, Config: &container.Config{Image: image}})
	ref, _ := NormalizeImage(image)
	prior := db.UpsertImageCheckParams{NodeID: store.LocalNode, Runtime: "docker", Image: ref, RemoteDigest: "sha256:good", CheckedAt: store.Now()}
	if err := r.st.Q.UpsertImageCheck(t.Context(), prior); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	r.runner.Register(jobs.Kind{Name: "test.check", Handler: func(_ context.Context, run *jobs.Run) (any, error) {
		return r.s.RunCheckUpdates(ctx, run)
	}})
	j, err := r.runner.Submit(t.Context(), jobs.Spec{Kind: "test.check", Target: "x"})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	cancel()
	r.wait(j)
	rows, err := r.st.Q.ListImageChecks(t.Context(), store.LocalNode)
	if err != nil || len(rows) != 1 || rows[0].RemoteDigest != "sha256:good" || rows[0].Error != "" {
		t.Fatalf("%+v %v", rows, err)
	}
}

func TestMaskedCommandForReadOnlyPrincipal(t *testing.T) {
	labels := map[string]string{"com.docker.compose.project": "shop", "traefik.http.middlewares.auth.basicauth.users": "admin:abc"}
	d := &ContainerDetail{Entrypoint: []string{"/app", "--password=hunter2"}, Command: []string{"--token", "abc"}, Labels: labels}
	maskDetail(d)
	if slices.Contains(d.Entrypoint, "--password=hunter2") || slices.Contains(d.Command, "abc") || d.Entrypoint[0] != "/app" || d.Command[0] != masked {
		t.Fatalf("%+v", d)
	}
	if d.Labels["com.docker.compose.project"] != "shop" || d.Labels["traefik.http.middlewares.auth.basicauth.users"] != masked || labels["traefik.http.middlewares.auth.basicauth.users"] != "admin:abc" {
		t.Fatalf("labels %v, source %v", d.Labels, labels)
	}
	bare := &ContainerDetail{Command: []string{"app", "--token=abc"}}
	maskDetail(bare)
	if !slices.Equal(bare.Command, []string{"app", masked}) {
		t.Fatalf("%+v", bare)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(`{"Path":"app","Args":["--token=abc"],"Config":{"Cmd":["app","--token=abc"],
		"Healthcheck":{"Test":["CMD-SHELL","redis-cli -a abc ping"]},
		"Labels":{"com.docker.compose.project":"shop","traefik.http.middlewares.auth.basicauth.users":"admin:abc"}}}`), &m); err != nil {
		t.Fatal(err)
	}
	maskInspect(m)
	raw, _ := json.Marshal(m)
	if bytes.Contains(raw, []byte("abc")) || !bytes.Contains(raw, []byte(`"CMD-SHELL"`)) || !bytes.Contains(raw, []byte(`"shop"`)) {
		t.Fatalf("%s", raw)
	}
	reader := &auth.Principal{Source: auth.SourceToken, Scopes: []string{"containers:read"}}
	writer := &auth.Principal{Source: auth.SourceToken, Scopes: []string{"containers:write"}}
	if canReadCommand(auth.WithPrincipal(t.Context(), reader)) || !canReadCommand(auth.WithPrincipal(t.Context(), writer)) {
		t.Fatal("scope check")
	}
}

func apiRig(t *testing.T, scopes ...string) (*rig, http.Handler) {
	t.Helper()
	r := newRig(t)
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			p := &auth.Principal{Source: auth.SourceToken, Actor: "tok", Scopes: scopes}
			next.ServeHTTP(w, req.WithContext(auth.WithPrincipal(req.Context(), p)))
		})
	})
	reg := api.NewRegistry(humachi.New(mux, huma.DefaultConfig("t", "1")), audit.NewRecorder(r.st))
	registerUpdates(reg, r.s, r.runner)
	registerSettings(reg, r.s)
	registerObjects(reg, r.s, r.runner)
	return r, mux
}

func TestPruneOverTheAPIKeepsTheAgeGuard(t *testing.T) {
	r, h := apiRig(t, "containers:write", "sudo")
	body := `{"categories":["images"]}`
	for query, want := range map[string]int{"": -1, "?min_age_hours=0": 0, "?min_age_hours=48": 48, "?min_age_hours=-1": -1} {
		if code := call(h, http.MethodPost, "/prune"+query, body); code != http.StatusAccepted {
			t.Fatalf("prune%s: %d", query, code)
		}
		var raw string
		if err := r.st.DB.QueryRowContext(t.Context(), "SELECT params FROM jobs WHERE kind = ? ORDER BY rowid DESC LIMIT 1", JobPrune).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var p PruneParams
		if err := json.Unmarshal([]byte(raw), &p); err != nil || p.MinAgeHours != want {
			t.Fatalf("prune%s runs with %q, want min_age_hours %d: %v", query, raw, want, err)
		}
	}
}

func TestRuntimeParameterPicksTheContainer(t *testing.T) {
	r, h := apiRig(t, "*")
	other := newFakeDocker(t)
	r.eng.set(fakeRuntime{name: "docker", cli: r.docker.cli}, fakeRuntime{name: "docker@rl1", cli: other.cli})
	r.docker.add(container.InspectResponse{Name: "web", Config: &container.Config{}})
	other.add(container.InspectResponse{ID: hexID("user-web"), Name: "web", Config: &container.Config{}})
	path, body := "/containers/web/update-policy", `{"when":"notify","follow":"minor"}`
	if code := call(h, http.MethodPut, path, body); code == http.StatusOK {
		t.Fatal("an ambiguous name got a policy")
	}
	if code := call(h, http.MethodPut, path+"?runtime=docker@rl1", body); code != http.StatusOK {
		t.Fatalf("scoped: %d", code)
	}
	rows, err := r.st.Q.ListUpdatePolicies(t.Context(), store.LocalNode)
	if err != nil || len(rows) != 1 || rows[0].Runtime != "docker@rl1" {
		t.Fatalf("policies: %+v %v", rows, err)
	}
}

func call(h http.Handler, method, path, body string) int {
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestScheduledDestructiveChangesNeedSudo(t *testing.T) {
	r, h := apiRig(t, "containers:write", "containers:read")
	r.docker.add(container.InspectResponse{Name: "web", Config: &container.Config{}})
	path := "/containers/web/update-policy"
	if code := call(h, http.MethodPut, path, `{"when":"window","follow":"digest"}`); code != http.StatusForbidden {
		t.Fatalf("window: %d", code)
	}
	if code := call(h, http.MethodPut, path, `{"when":"notify","follow":"minor"}`); code != http.StatusOK {
		t.Fatalf("notify: %d", code)
	}
	if err := r.st.Q.UpsertUpdatePolicy(t.Context(), db.UpsertUpdatePolicyParams{NodeID: store.LocalNode, Runtime: "docker", Name: "web", Policy: "window", Follow: "minor", UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"when":"notify","follow":"digest"}`, `{"when":"notify","follow":"minor"}`} {
		if code := call(h, http.MethodPut, path, body); code != http.StatusForbidden {
			t.Fatalf("turning off automatic updates without sudo (%s): %d", body, code)
		}
	}
	settings := "/containers/settings"
	if code := call(h, http.MethodPut, settings, `{"defaults":{},"prune":{"auto":true,"min_age_hours":0,"categories":["containers","images"]}}`); code != http.StatusForbidden {
		t.Fatalf("auto: %d", code)
	}
	if code := call(h, http.MethodPut, settings, `{"defaults":{"restart":"always"},"prune":{"auto":false,"min_age_hours":24,"categories":[]}}`); code != http.StatusOK {
		t.Fatalf("defaults: %d", code)
	}
	r2, h2 := apiRig(t, "containers:write", "sudo")
	r2.docker.add(container.InspectResponse{Name: "web", Config: &container.Config{}})
	if code := call(h2, http.MethodPut, path, `{"when":"window","follow":"digest"}`); code != http.StatusOK {
		t.Fatalf("sudo window: %d", code)
	}
}

func TestWidensPrune(t *testing.T) {
	cur := PrunePolicy{Auto: true, MinAgeHours: 24, Categories: []string{PruneDangling}}
	for _, tc := range []struct {
		next PrunePolicy
		want bool
	}{
		{cur, false},
		{PrunePolicy{Auto: false, MinAgeHours: 0, Categories: []string{PruneImages}}, false},
		{PrunePolicy{Auto: true, MinAgeHours: 48, Categories: []string{}}, false},
		{PrunePolicy{Auto: true, MinAgeHours: 1, Categories: []string{PruneDangling}}, true},
		{PrunePolicy{Auto: true, MinAgeHours: 24, Categories: []string{PruneImages}}, true},
	} {
		if got := widensPrune(cur, tc.next); got != tc.want {
			t.Errorf("%+v: %v", tc.next, got)
		}
	}
	if !widensPrune(PrunePolicy{}, cur) {
		t.Error("turning it on widens it")
	}
}

func TestListWithSlowAndFailingRuntimes(t *testing.T) {
	r := newRig(t)
	r.s.timeout = 50 * time.Millisecond
	failing := newFakeDocker(t)
	failing.mu.Lock()
	failing.failAll = true
	failing.mu.Unlock()
	r.docker.add(container.InspectResponse{Name: "web"})
	r.eng.set(fakeRuntime{name: "docker", cli: r.docker.cli}, fakeRuntime{name: "docker@a", cli: failing.cli}, fakeRuntime{name: "docker@b", cli: hungClient(t)})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			items, warns, err := r.s.list(t.Context())
			if err != nil || len(items) != 1 || len(warns) != 2 {
				t.Errorf("%v %v %v", items, warns, err)
			}
		})
	}
	wg.Wait()
}

func TestBridgesComeFromTheRootDocker(t *testing.T) {
	r, other := twoRuntimes(t)
	r.docker.mu.Lock()
	r.docker.nets = []map[string]any{
		{"Id": hexID("app"), "Name": "app", "Driver": "bridge", "Options": map[string]string{bridgeNameOption: "ig-app"}},
		{"Id": hexID("plain"), "Name": "plain", "Driver": "bridge"},
		{"Id": hexID("host"), "Name": "host", "Driver": "host"},
		{"Id": hexID("dup"), "Name": "dup", "Driver": "bridge", "Options": map[string]string{bridgeNameOption: "ig-app"}},
	}
	r.docker.mu.Unlock()
	other.mu.Lock()
	other.nets = []map[string]any{{"Id": hexID("rl"), "Name": "rl", "Driver": "bridge", "Options": map[string]string{bridgeNameOption: "ig-rl"}}}
	other.mu.Unlock()
	got, err := r.s.NetworkBridges(t.Context())
	want := map[string]string{"app": "ig-app", "plain": "br-" + hexID("plain")[:12], "dup": "ig-app"}
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("bridges %v %v, want %v", got, err, want)
	}
	names, err := r.s.BridgeNames(t.Context())
	if err != nil || !slices.Equal(names, []string{"ig-app"}) {
		t.Fatalf("names %v %v", names, err)
	}
}

func TestInspectHidesLogDriverOptions(t *testing.T) {
	var m map[string]any
	if err := json.Unmarshal([]byte(`{"HostConfig":{"LogConfig":{"Type":"splunk","Config":{"splunk-token":"abc","splunk-url":"https://x"}}}}`), &m); err != nil {
		t.Fatal(err)
	}
	maskLogConfig(m)
	raw, _ := json.Marshal(m)
	if bytes.Contains(raw, []byte("abc")) || !bytes.Contains(raw, []byte(`"splunk-token"`)) || !bytes.Contains(raw, []byte(`"splunk"`)) {
		t.Fatalf("%s", raw)
	}
	for _, in := range []string{`{}`, `{"HostConfig":null}`, `{"HostConfig":{"LogConfig":{"Type":"json-file"}}}`} {
		var m map[string]any
		_ = json.Unmarshal([]byte(in), &m)
		maskLogConfig(m)
	}
}

func TestCommandFindsItsRuntime(t *testing.T) {
	r, other := twoRuntimes(t)
	running := func() *container.State { return &container.State{Running: true} }
	user := other.add(container.InspectResponse{ID: hexID("user-app"), Name: "app", State: running()})
	_, _ = r.s.Command(t.Context(), "app", "", []string{"id"}, time.Second)
	if calls := other.called("exec"); len(calls) != 1 || calls[0].id != user.ID {
		t.Fatalf("rootless only: %+v", calls)
	}
	if n := len(other.called("inspect")); n != 1 {
		t.Fatalf("command inspected the container %d times", n)
	}
	root := r.docker.add(container.InspectResponse{ID: hexID("root-app"), Name: "app", State: running()})
	var re *RuntimeError
	if _, err := r.s.Command(t.Context(), "app", "", []string{"id"}, time.Second); !errors.As(err, &re) {
		t.Fatalf("same name: %v", err)
	}
	if len(r.docker.called("exec")) != 0 || len(other.called("exec")) != 1 {
		t.Fatal("an ambiguous name ran a command")
	}
	_, _ = r.s.Command(withRuntime(t.Context(), "docker"), "app", "", []string{"id"}, time.Second)
	if calls := r.docker.called("exec"); len(calls) != 1 || calls[0].id != root.ID {
		t.Fatalf("scoped root: %+v", calls)
	}
	_, _ = r.s.Command(withRuntime(t.Context(), "docker@rl1"), user.ID, "", []string{"id"}, time.Second)
	if len(other.called("exec")) != 2 || len(r.docker.called("exec")) != 1 {
		t.Fatal("scoped rootless reached the wrong runtime")
	}
}

func TestRemovedCleanupHasADeadline(t *testing.T) {
	r := newRig(t)
	r.s.timeout = 100 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan struct{})
	start := time.Now()
	go func() {
		r.s.removed(ctx, handle{rt: fakeRuntime{name: "docker@rl1"}, cli: hungClient(t)}, "web", "spec-1")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup waits for a hung runtime")
	}
	if time.Since(start) < 50*time.Millisecond {
		t.Fatal("cleanup skipped the spec check on a canceled request")
	}
}

func TestPruneSkipsAnOpenUpdate(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	zero := time.Duration(0)
	old := r.docker.add(container.InspectResponse{Name: "web", Image: "sha256:old", Config: &container.Config{Image: "app:1"}, State: &container.State{Status: container.StateExited}})
	swap, err := r.s.beginSwap(ctx, "docker", *old, "web", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	created := r.docker.add(container.InspectResponse{Name: "web-next", Config: &container.Config{Image: "app:2", Labels: map[string]string{labelSwap: swap.ID}}, State: &container.State{Status: container.StateCreated}})
	other := r.docker.add(container.InspectResponse{Name: "dead", Config: &container.Config{}, State: &container.State{Status: container.StateExited}})
	r.docker.image("app:2", fakeImage{})
	r.docker.image("junk:1", fakeImage{})
	release := r.s.hold("docker", "docker.io/library/app:2")
	images := func() []string {
		cats, err := r.s.PrunePreview(ctx, PruneOptions{MinAge: &zero})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range cats {
			if c.Key == PruneImages {
				for _, it := range c.Items {
					out = append(out, it.Name)
				}
			}
		}
		return out
	}
	if got := images(); slices.ContainsFunc(got, func(n string) bool { return strings.Contains(n, "app:2") }) {
		t.Fatalf("held image listed: %v", got)
	}
	res, err := r.s.Prune(ctx, []string{PruneContainers, PruneImages}, PruneOptions{MinAge: &zero})
	if err != nil {
		t.Fatal(err)
	}
	if r.docker.get(created.ID) == nil || r.docker.get(old.ID) == nil {
		t.Fatalf("prune removed a container of an open update: %+v %v", res, r.docker.names())
	}
	if r.docker.get(other.ID) != nil || r.docker.findImage("app:2") == nil || r.docker.findImage("junk:1") != nil {
		t.Fatalf("prune: %+v %v", res, r.docker.names())
	}
	release()
	if err := r.s.endSwap(ctx, swap.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Prune(ctx, []string{PruneContainers}, PruneOptions{MinAge: &zero}); err != nil {
		t.Fatal(err)
	}
	if r.docker.get(created.ID) != nil || r.docker.get(old.ID) != nil {
		t.Fatalf("closed update still protected: %v", r.docker.names())
	}
	if got := images(); !slices.ContainsFunc(got, func(n string) bool { return strings.Contains(n, "app:2") }) {
		t.Fatalf("released image not listed: %v", got)
	}
}

func TestHeldRefsCoverDigestPulls(t *testing.T) {
	const d = "sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for in, want := range map[string][]string{
		"docker.io/library/app:2":      {"docker.io/library/app:2"},
		"docker.io/library/app@" + d:   {"docker.io/library/app@" + d},
		"docker.io/library/app:2@" + d: {"docker.io/library/app:2@" + d, "docker.io/library/app@" + d, "docker.io/library/app:2"},
		"":                             {""},
	} {
		if got := heldRefs(in); !slices.Equal(got, want) {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

func TestPruneRechecksUpdatesBeforeRemoving(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	zero := time.Duration(0)
	exited := func() *container.State { return &container.State{Status: container.StateExited} }
	first := r.docker.add(container.InspectResponse{ID: hexID("a-first"), Name: "a-first", Config: &container.Config{}, State: exited()})
	later := r.docker.add(container.InspectResponse{ID: hexID("b-later"), Name: "b-later", Config: &container.Config{Image: "app:1"}, State: exited()})
	r.docker.image("app:2", fakeImage{})
	r.docker.image("junk:1", fakeImage{})
	var release func()
	r.docker.before = func(op string, c *container.InspectResponse) int {
		if op != "delete" || c == nil || c.ID != first.ID || release != nil {
			return 0
		}
		release = r.s.hold("docker", "docker.io/library/app:2")
		if _, err := r.s.beginSwap(ctx, "docker", *later, "b-later", false, nil); err != nil {
			t.Error(err)
		}
		return 0
	}
	res, err := r.s.Prune(ctx, []string{PruneContainers, PruneImages}, PruneOptions{MinAge: &zero})
	if err != nil {
		t.Fatal(err)
	}
	if release == nil {
		t.Fatal("hook did not run")
	}
	release()
	if r.docker.get(first.ID) != nil || r.docker.findImage("junk:1") != nil {
		t.Fatalf("free objects kept: %+v %v", res, r.docker.names())
	}
	if r.docker.get(later.ID) == nil {
		t.Fatal("container of an update begun after the preview was removed")
	}
	if r.docker.findImage("app:2") == nil {
		t.Fatal("image held after the preview was removed")
	}
}

func TestEnsureImageHoldsUntilReleased(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	h := r.s.runtimes(ctx)[0]
	r.docker.image("app:2", fakeImage{})
	empty := func() bool {
		r.s.heldMu.Lock()
		defer r.s.heldMu.Unlock()
		return len(r.s.held) == 0
	}
	image, release, err := r.s.ensureImage(ctx, nil, h, "docker", "app:2")
	if err != nil || image != "app:2" || !r.s.isHeld("docker", "docker.io/library/app:2") {
		t.Fatalf("present image: %q %v", image, err)
	}
	release()
	if !empty() {
		t.Fatal("hold kept after release")
	}
	if _, release, err := r.s.ensureImage(ctx, nil, h, "docker", "UPPER:case"); err == nil {
		t.Fatal("invalid image accepted")
	} else {
		release()
	}
	if !empty() {
		t.Fatal("hold kept after a refused image")
	}
}

func TestRuntimeWorkerPanicIsAnError(t *testing.T) {
	r := newRig(t)
	errs := r.s.eachHandle(t.Context(), func(context.Context, int, handle) error { panic("boom") })
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "internal error") {
		t.Fatalf("a panic in a runtime worker is not reported: %v", errs)
	}
}
