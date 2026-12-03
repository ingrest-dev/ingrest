package edge

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/minisign"
	"github.com/ingrest-dev/ingrest/internal/nginxconf"
	"github.com/ingrest-dev/ingrest/internal/updpolicy"
	"github.com/ingrest-dev/ingrest/internal/version"
)

var embeddedTable, _ = json.Marshal(nginxconf.Default())

func TestFloorTable(t *testing.T) {
	if got := nginxconf.Default().Source; got != Floor.Directives {
		t.Fatalf("directives.json comes from %s, the floor image has %s: run make edge-floor", got, Floor.Directives)
	}
}

func ref(c byte) string { return ImageRepo + "@sha256:" + strings.Repeat(string(c), 64) }

func TestPickImage(t *testing.T) {
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	entries := []ImageEntry{
		{Version: "99.0.0.1", Image: ref('a'), MinPanel: "1.0.0", PublishedAt: at},
		{Version: "99.0.0.1", Image: ref('b'), MinPanel: "1.0.0", PublishedAt: at.Add(time.Hour)},
		{Version: "99.1.0.1", Image: ref('c'), MinPanel: "2.0.0", PublishedAt: at},
		{Version: "99.9.0.1", Image: "docker.io/evil/edge@sha256:" + strings.Repeat("d", 64), PublishedAt: at},
		{Version: "1.0.0.1", Image: ref('e'), PublishedAt: at},
	}
	cases := []struct {
		name  string
		bad   []string
		panel string
		want  string
	}{
		{"newest compatible, rebuild wins", nil, "1.5.0", ref('b')},
		{"min_panel equal", nil, "2.0.0", ref('c')},
		{"min_panel above the panel", nil, "1.9.9", ref('b')},
		{"dev build takes the newest", nil, "dev", ref('c')},
		{"prerelease of min_panel", nil, "2.0.0-dev.267.g9c6f4815", ref('c')},
		{"prerelease below min_panel", nil, "1.9.9-dev.3.gabc", ref('b')},
		{"prerelease below every min_panel", nil, "0.9.0-beta.1", Floor.Ref},
		{"bad digest skipped", []string{ref('b')}, "1.5.0", ref('a')},
		{"all bad falls back to the floor", []string{ref('a'), ref('b')}, "1.5.0", Floor.Ref},
		{"panel below every min_panel", nil, "0.9.0", Floor.Ref},
	}
	for _, c := range cases {
		if got := pickImage(entries, c.bad, c.panel).Image; got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
	if got := pickImage([]ImageEntry{{Version: "1.0.0.1", Image: ref('e')}}, nil, "1.0.0").Image; got != Floor.Ref {
		t.Errorf("an image older than the floor was picked: %s", got)
	}
}

func TestStateKinds(t *testing.T) {
	cases := []struct {
		image string
		built bool
	}{
		{ref('a'), false},
		{ImageRepo + ":test-1.31.9.1-abc", false},
		{builtRepo + ":1.31.8.1-0123456789ab", true},
	}
	for _, c := range cases {
		st := State{Image: c.image}
		if st.Built() != c.built {
			t.Errorf("%s: built %v", c.image, st.Built())
		}
	}
}

type channel struct {
	mu      sync.Mutex
	sec     *minisign.SecretKey
	images  []ImageEntry
	at      time.Time
	srv     *httptest.Server
	entered chan struct{}
	gate    chan struct{}
}

func newChannel(t *testing.T) (*channel, string) {
	pub, sec, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	c := &channel{sec: sec}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		body, _ := json.Marshal(imageManifest{Channel: imageChannel, PublishedAt: c.at, Images: c.images})
		var gate, entered chan struct{}
		if r.URL.Path == "/stable.json.minisig" {
			gate, entered = c.gate, c.entered
			c.gate, c.entered = nil, nil
		}
		c.mu.Unlock()
		if gate != nil {
			entered <- struct{}{}
			<-gate
		}
		switch r.URL.Path {
		case "/stable.json":
			_, _ = w.Write(body)
		case "/stable.json.minisig":
			_, _ = w.Write([]byte(c.sec.Sign(body, "file:stable.json")))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(c.srv.Close)
	return c, pub.String()
}

func (c *channel) publish(e ImageEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.images = append([]ImageEntry{e}, c.images...)
}

type imageRig struct {
	t  *testing.T
	m  *Manager
	rt *fakeRuntime
	ch *channel
}

func newImageRig(t *testing.T) *imageRig {
	rt := newFakeRuntime(engine.Docker)
	m, _ := newTestManager(t, rt)
	fa := serveFakeEdge(t, m.paths.APISocket)
	rt.onStart = func(engine.ContainerSpec) {
		fa.loaded.Store(m.CurrentVersion())
		fa.healthy.Store(true)
	}
	rt.onSignal = func() { fa.loaded.Store(m.CurrentVersion()) }
	ch, pub := newChannel(t)
	m.SetImageChannel(ImageChannel{URL: ch.srv.URL, PublicKey: pub})
	t.Cleanup(func() { nginxconf.Use(nil) })
	return &imageRig{t: t, m: m, rt: rt, ch: ch}
}

func (r *imageRig) expect(step, image, prev string, bad []string, available bool) {
	r.t.Helper()
	ctx := r.t.Context()
	st, err := r.m.State(ctx)
	if err != nil || st == nil {
		r.t.Fatalf("%s: state %v %v", step, st, err)
	}
	if st.Image != image || st.PrevImage != prev {
		r.t.Fatalf("%s: image %s prev %s, want %s prev %s", step, st.Image, st.PrevImage, image, prev)
	}
	c, _ := r.rt.Container(ctx, ContainerName)
	if c == nil || !c.Running || c.Image != image {
		r.t.Fatalf("%s: container %+v", step, c)
	}
	if prevC, _ := r.rt.Container(ctx, prevName); prevC != nil {
		r.t.Fatalf("%s: %s left behind", step, prevName)
	}
	is, err := r.m.ImageStatus(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	if !slices.Equal(is.Bad, bad) || is.Available != available || is.Current != image {
		r.t.Fatalf("%s: status %+v", step, is)
	}
}

func TestImageUpdateSequence(t *testing.T) {
	old := version.Version
	version.Version = "1.0.0"
	t.Cleanup(func() { version.Version = old })
	r := newImageRig(t)
	ctx := t.Context()
	m, rt := r.m, r.rt

	if _, err := m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	r.expect("first deploy takes the floor", Floor.Ref, "", nil, false)
	if !slices.Equal(rt.pulled, []string{Floor.Ref}) {
		t.Fatalf("pulled %v", rt.pulled)
	}

	rt.tables = map[string]string{ref('a'): strings.Replace(string(embeddedTable), `"directives":{`, `"directives":{"edge_only_in_a":[{"ctx":["http"],"flag":true}],`, 1)}
	if issues := CheckConfig("edge_only_in_a on;", nginxconf.CtxHTTP); len(issues) == 0 {
		t.Fatal("the floor table knows a directive of image a")
	}
	r.ch.publish(ImageEntry{Version: "99.0.0.1", Image: ref('a'), MinPanel: "1.0.0", PublishedAt: time.Now()})
	r.ch.publish(ImageEntry{Version: "99.9.0.1", Image: ref('z'), MinPanel: "9.0.0", PublishedAt: time.Now()})
	if _, err := m.CheckImage(ctx); err != nil {
		t.Fatal(err)
	}
	r.expect("manifest checked", Floor.Ref, "", nil, true)
	if _, err := m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	r.expect("a plain redeploy keeps the image", Floor.Ref, "", nil, true)

	if _, err := m.UpdateImage(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	r.expect("updated to a", ref('a'), Floor.Ref, nil, false)
	if issues := CheckConfig("edge_only_in_a on;", nginxconf.CtxHTTP); len(issues) != 0 {
		t.Fatalf("the table of image a is not in use: %v", issues)
	}

	rt.failImages = map[string]bool{ref('b'): true}
	r.ch.publish(ImageEntry{Version: "99.0.1.1", Image: ref('b'), MinPanel: "0.1.0", PublishedAt: time.Now()})
	if _, err := m.CheckImage(ctx); err != nil {
		t.Fatal(err)
	}
	r.expect("b announced", ref('a'), Floor.Ref, nil, true)
	var te *TestError
	if _, err := m.UpdateImage(ctx, io.Discard, "test"); !errors.As(err, &te) {
		t.Fatalf("update to a broken image: %v", err)
	}
	r.expect("b failed and is skipped", ref('a'), Floor.Ref, []string{ref('b')}, false)

	if _, err := m.RollbackImage(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	r.expect("rolled back to the floor", Floor.Ref, "", []string{ref('b'), ref('a')}, false)
	if issues := CheckConfig("edge_only_in_a on;", nginxconf.CtxHTTP); len(issues) == 0 {
		t.Fatal("the table of image a stayed after the rollback")
	}
	if _, err := m.RollbackImage(ctx, io.Discard, "test"); !errors.Is(err, ErrNoPrevious) {
		t.Fatalf("second rollback: %v", err)
	}

	pin := ImageRepo + ":test-1.32.0.1-abc1234"
	if _, err := m.SetImagePin(ctx, "docker.io/evil/edge:1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("foreign pin: %v", err)
	}
	if _, err := m.SetImagePin(ctx, pin); err != nil {
		t.Fatal(err)
	}
	r.expect("pinned", Floor.Ref, "", []string{ref('b'), ref('a')}, true)
	if _, err := m.UpdateImage(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	st, _ := m.State(ctx)
	if !strings.HasPrefix(st.Image, ImageRepo+"@sha256:") || st.Image == Floor.Ref || st.PrevImage != Floor.Ref {
		t.Fatalf("pinned state %+v", st)
	}
	pinned := st.Image
	is, _ := m.ImageStatus(ctx)
	if !is.Available {
		t.Fatal("a tag pin should keep pointing at the tag")
	}
	if _, err := m.SetImagePin(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.UpdateImage(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	r.expect("unpinned back to the target", Floor.Ref, pinned, []string{ref('b'), ref('a')}, false)

	r.ch.publish(ImageEntry{Version: "99.0.2.1", Image: ref('c'), MinPanel: "1.0.0", PublishedAt: time.Now()})
	if _, err := m.CheckImage(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := m.UpdateImage(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	r.expect("a newer image after failures", ref('c'), Floor.Ref, []string{ref('b'), ref('a')}, false)
}

func TestBuiltImageMovesToTarget(t *testing.T) {
	r := newImageRig(t)
	ctx := t.Context()
	if _, err := r.m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	built := builtRepo + ":1.31.8.1-0123456789ab"
	if err := r.m.save(ctx, stateKey, &State{Runtime: engine.Docker, Image: built, DeployedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if !r.m.Outdated(ctx) {
		t.Fatal("a locally built image is not outdated")
	}
	if ov, err := r.m.Overview(ctx); err != nil || !ov.UpdateAvailable || ov.ImageUpdate {
		t.Fatalf("overview %+v %v", ov, err)
	}
	if _, err := r.m.Deploy(ctx, io.Discard, "system"); err != nil {
		t.Fatal(err)
	}
	r.expect("built image replaced", Floor.Ref, "", nil, false)
	if r.m.Outdated(ctx) {
		t.Fatal("still outdated after the move")
	}
}

func TestImageChannelErrors(t *testing.T) {
	r := newImageRig(t)
	ctx := t.Context()
	other, _ := newChannel(t)
	r.ch.publish(ImageEntry{Version: "99.0.0.1", Image: ref('a'), PublishedAt: time.Now()})
	r.m.SetImageChannel(ImageChannel{URL: other.srv.URL, PublicKey: r.m.channel.PublicKey})
	other.publish(ImageEntry{Version: "99.0.0.1", Image: ref('a'), PublishedAt: time.Now()})
	is, err := r.m.CheckImage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if is.Error == "" || len(is.Images) != 0 || is.Target != Floor.Ref {
		t.Fatalf("a manifest signed by another key was used: %+v", is)
	}
	r.m.SetImageChannel(ImageChannel{URL: r.ch.srv.URL, PublicKey: r.m.channel.PublicKey})
	if is, err = r.m.CheckImage(ctx); err != nil || is.Error != "" || is.Target != ref('a') {
		t.Fatalf("good manifest: %+v %v", is, err)
	}
	r.m.SetImageChannel(ImageChannel{URL: other.srv.URL, PublicKey: r.m.channel.PublicKey})
	if is, err = r.m.CheckImage(ctx); err != nil || is.Error == "" || is.Target != ref('a') {
		t.Fatalf("a failed check must keep the last good list: %+v %v", is, err)
	}
	r.m.SetImageChannel(ImageChannel{})
	if _, err := r.m.CheckImage(ctx); err == nil {
		t.Fatal("check without a key")
	}
}

func TestImageStateWritesKeepEachOther(t *testing.T) {
	r := newImageRig(t)
	ctx := t.Context()
	m := r.m
	r.ch.publish(ImageEntry{Version: "99.0.0.1", Image: ref('a'), PublishedAt: time.Now()})
	entered, gate := make(chan struct{}), make(chan struct{})
	r.ch.mu.Lock()
	r.ch.entered, r.ch.gate = entered, gate
	r.ch.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		_, err := m.CheckImage(ctx)
		done <- err
	}()
	<-entered
	pin := ImageRepo + ":test-1.32.0.1-abc1234"
	if _, err := m.SetImagePin(ctx, pin); err != nil {
		t.Fatal(err)
	}
	if err := m.markBad(ctx, ref('b')); err != nil {
		t.Fatal(err)
	}
	close(gate)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s, err := m.imageState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.Pin != pin || !slices.Equal(s.Bad, []string{ref('b')}) || len(s.Images) != 1 || s.CheckedAt == nil {
		t.Fatalf("a write during the check was lost: %+v", s)
	}

	var wg sync.WaitGroup
	marked := []string{}
	for i := range 8 {
		bad := ref(byte('c' + i))
		marked = append(marked, bad)
		wg.Go(func() {
			if err := m.markBad(ctx, bad); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			if _, err := m.CheckImage(ctx); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			if _, err := m.SetImagePin(ctx, pin); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		s, err := m.imageState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range marked {
			if !slices.Contains(s.Bad, b) {
				t.Fatalf("step %d: %s lost from bad %v", i, b, s.Bad)
			}
		}
		if s.Pin != pin || len(s.Images) != 1 || len(s.Bad) > maxBadDigests {
			t.Fatalf("step %d: state %+v", i, s)
		}
	}
}

func TestRollbackOfPinnedImage(t *testing.T) {
	r := newImageRig(t)
	ctx := t.Context()
	m := r.m
	if _, err := m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	r.ch.publish(ImageEntry{Version: "99.0.0.1", Image: ref('a'), PublishedAt: time.Now()})
	if _, err := m.CheckImage(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetImagePin(ctx, ref('a')); err != nil {
		t.Fatal(err)
	}
	r.expect("pinned", Floor.Ref, "", nil, true)
	if _, err := m.UpdateImage(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	r.expect("on the pin", ref('a'), Floor.Ref, nil, false)
	if _, err := m.RollbackImage(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	r.expect("rolled back", Floor.Ref, "", []string{ref('a')}, false)
	s, err := m.imageState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.Pin != "" || len(s.Images) != 1 {
		t.Fatalf("rollback kept the pin or lost the manifest: %+v", s)
	}
}

func TestImageCheckKeepsTheNewerManifest(t *testing.T) {
	r := newImageRig(t)
	ctx := t.Context()
	r.ch.publish(ImageEntry{Version: "99.0.0.1", Image: ref('a'), PublishedAt: time.Now()})
	entered, gate := make(chan struct{}), make(chan struct{})
	r.ch.mu.Lock()
	r.ch.entered, r.ch.gate = entered, gate
	r.ch.mu.Unlock()
	slow := make(chan error, 1)
	go func() {
		_, err := r.m.CheckImage(ctx)
		slow <- err
	}()
	<-entered
	r.ch.publish(ImageEntry{Version: "99.0.1.1", Image: ref('b'), PublishedAt: time.Now()})
	fast := make(chan error, 1)
	go func() {
		_, err := r.m.CheckImage(ctx)
		fast <- err
	}()
	time.Sleep(200 * time.Millisecond)
	close(gate)
	for _, ch := range []chan error{slow, fast} {
		if err := <-ch; err != nil {
			t.Fatal(err)
		}
	}
	s, err := r.m.imageState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Images) != 2 || !slices.ContainsFunc(s.Images, func(e ImageEntry) bool { return e.Image == ref('b') }) {
		t.Fatalf("an older manifest overwrote the newer one: %+v", s.Images)
	}
}

func TestReplayedImageManifestIsRefused(t *testing.T) {
	r := newImageRig(t)
	ctx := t.Context()
	if _, err := r.m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	oldA := ImageEntry{Version: "99.0.0.1", Image: ref('a'), PublishedAt: now.Add(-48 * time.Hour), Security: true}
	r.ch.publish(oldA)
	r.ch.publish(ImageEntry{Version: "99.0.1.1", Image: ref('b'), PublishedAt: now})
	if _, err := r.m.CheckImage(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.UpdateImage(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	r.expect("updated to b", ref('b'), Floor.Ref, nil, false)

	r.ch.mu.Lock()
	r.ch.images = []ImageEntry{oldA}
	r.ch.mu.Unlock()
	is, err := r.m.CheckImage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(is.Error, "older than the accepted") || is.Target != ref('b') || is.Available {
		t.Fatalf("replayed manifest: %+v", is)
	}
	if r.m.RaiseToFloor(ctx, nil) {
		t.Fatal("a replayed manifest raised the image to the floor")
	}
	for _, what := range []string{"all", "minor", "patch", "security"} {
		if image, err := r.m.ImageInstallable(ctx, updpolicy.KindPolicy{What: what, When: updpolicy.WhenNow}); err != nil || image != "" {
			t.Fatalf("%s policy takes a replayed manifest: %v %v", what, image, err)
		}
	}

	r.ch.mu.Lock()
	r.ch.images = []ImageEntry{{Version: "99.0.2.1", Image: ref('c'), PublishedAt: now.Add(time.Minute)}, oldA}
	r.ch.mu.Unlock()
	if is, err = r.m.CheckImage(ctx); err != nil || is.Error != "" || is.Target != ref('c') {
		t.Fatalf("newer manifest after a refused one: %+v %v", is, err)
	}
}

func TestWithdrawnImageLeavesTheChannel(t *testing.T) {
	r := newImageRig(t)
	ctx := t.Context()
	if _, err := r.m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	a := ImageEntry{Version: "99.0.0.1", Image: ref('a'), PublishedAt: now.Add(-time.Hour)}
	b := ImageEntry{Version: "99.0.1.1", Image: ref('b'), PublishedAt: now}
	r.ch.mu.Lock()
	r.ch.images, r.ch.at = []ImageEntry{b, a}, now
	r.ch.mu.Unlock()
	if is, err := r.m.CheckImage(ctx); err != nil || is.Target != ref('b') {
		t.Fatalf("check: %+v %v", is, err)
	}
	r.ch.mu.Lock()
	r.ch.images, r.ch.at = []ImageEntry{a}, now.Add(time.Minute)
	r.ch.mu.Unlock()
	if is, err := r.m.CheckImage(ctx); err != nil || is.Error != "" || is.Target != ref('a') {
		t.Fatalf("a newer manifest without the withdrawn entry: %+v %v", is, err)
	}
	r.ch.mu.Lock()
	r.ch.images, r.ch.at = []ImageEntry{b, a}, now
	r.ch.mu.Unlock()
	is, err := r.m.CheckImage(ctx)
	if err != nil || is.Error == "" || is.Target != ref('a') {
		t.Fatalf("the manifest that still listed the withdrawn image came back: %+v %v", is, err)
	}
	if image, err := r.m.ImageInstallable(ctx, updpolicy.KindPolicy{What: "all", When: updpolicy.WhenNow}); err != nil || image != "" {
		t.Fatalf("installable after a refused check: %v %v", image, err)
	}
}

func TestRunningImageOffTheListStays(t *testing.T) {
	old := version.Version
	version.Version = "1.0.0"
	t.Cleanup(func() { version.Version = old })
	r := newImageRig(t)
	ctx := t.Context()
	if _, err := r.m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	running := ImageEntry{Version: "99.0.0.1", Image: ref('a'), PublishedAt: now}
	r.ch.mu.Lock()
	r.ch.images, r.ch.at = []ImageEntry{running}, now
	r.ch.mu.Unlock()
	if _, err := r.m.CheckImage(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.UpdateImage(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		r.ch.mu.Lock()
		r.ch.images, r.ch.at = []ImageEntry{{Version: "99.1.0.1", Image: ref('b'), MinPanel: "9.0.0", PublishedAt: now.Add(time.Hour)}}, now.Add(time.Duration(i+1)*time.Hour)
		r.ch.mu.Unlock()
		is, err := r.m.CheckImage(ctx)
		if err != nil || is.Error != "" || is.CurrentVersion != "99.0.0.1" {
			t.Fatalf("check %d: %+v %v", i, is, err)
		}
		if r.m.RaiseToFloor(ctx, nil) {
			t.Fatalf("check %d: an image that left the list was taken for one below the floor", i)
		}
		for _, what := range []string{"all", "minor", "patch", "security"} {
			if image, err := r.m.ImageInstallable(ctx, updpolicy.KindPolicy{What: what, When: updpolicy.WhenNow}); err != nil || image != "" {
				t.Fatalf("check %d: %s policy moves back to the floor: %v %v", i, what, image, err)
			}
		}
	}
}

func TestPinOfALocalOnlyImage(t *testing.T) {
	r := newImageRig(t)
	ctx := t.Context()
	m := r.m
	if _, err := m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	local1, local2 := ImageRepo+":local-1", ImageRepo+":local-2"
	withDirective := func(name string) string {
		return strings.Replace(string(embeddedTable), `"directives":{`, `"directives":{"`+name+`":[{"ctx":["http"],"flag":true}],`, 1)
	}
	r.rt.mu.Lock()
	r.rt.images[local1], r.rt.images[local2] = true, true
	r.rt.tables = map[string]string{local1: withDirective("edge_local_one"), local2: withDirective("edge_local_two")}
	r.rt.pullErr = errors.New("denied: requested access to the resource is denied")
	r.rt.mu.Unlock()
	known := func(step, directive string, want bool) {
		t.Helper()
		if got := len(CheckConfig(directive+" on;", nginxconf.CtxHTTP)) == 0; got != want {
			t.Fatalf("%s: %s known %v, want %v", step, directive, got, want)
		}
	}

	if _, err := m.SetImagePin(ctx, ImageRepo+":missing"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.UpdateImage(ctx, io.Discard, "test"); err == nil {
		t.Fatal("a pin that is neither pullable nor local must fail")
	}
	r.expect("unpullable pin", Floor.Ref, "", nil, true)

	for i, step := range []struct{ pin, image, prev, directive string }{
		{local1, local1, Floor.Ref, "edge_local_one"},
		{local2, local2, local1, "edge_local_two"},
		{local1, local1, local2, "edge_local_one"},
	} {
		if _, err := m.SetImagePin(ctx, step.pin); err != nil {
			t.Fatal(err)
		}
		if _, err := m.UpdateImage(ctx, io.Discard, "test"); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		r.expect(step.pin, step.image, step.prev, nil, false)
		known(step.pin, step.directive, true)
		nginxconf.Use(nil)
		m.UseTable(ctx)
		known(step.pin+" after restart", step.directive, true)
		s, err := m.imageState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(s.Bad) != 0 {
			t.Fatalf("step %d: a local pin went to bad: %v", i, s.Bad)
		}
	}

	r.rt.mu.Lock()
	r.rt.pullErr = nil
	r.rt.mu.Unlock()
	if _, err := m.SetImagePin(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.UpdateImage(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	r.expect("unpinned", Floor.Ref, local1, nil, false)
	known("unpinned", "edge_local_one", false)
}
