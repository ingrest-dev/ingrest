package containers

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type tagRegistry struct {
	srv    *httptest.Server
	mu     sync.Mutex
	tags   []string
	arch   map[string]string
	remote map[string]string
	gets   int
	down   bool
}

func newTagRegistry(t *testing.T, tags ...string) *tagRegistry {
	reg := &tagRegistry{tags: tags, arch: map[string]string{}, remote: map[string]string{}}
	reg.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reg.mu.Lock()
		defer reg.mu.Unlock()
		switch {
		case r.URL.Path == "/v2/org/app/tags/list" && reg.down:
			http.Error(w, "busy", http.StatusTooManyRequests)
		case r.URL.Path == "/v2/org/app/tags/list":
			_, _ = fmt.Fprintf(w, `{"tags":["%s"]}`, strings.Join(reg.tags, `","`))
		case strings.HasPrefix(r.URL.Path, "/v2/org/app/manifests/"):
			tag := strings.TrimPrefix(r.URL.Path, "/v2/org/app/manifests/")
			if r.Method == http.MethodHead {
				w.Header().Set("Docker-Content-Digest", "sha256:"+hexID(cmp.Or(reg.remote[tag], "manifest-"+tag)))
			}
			if r.Method == http.MethodGet {
				reg.gets++
				arch := reg.arch[tag]
				if arch == "" {
					arch = runtime.GOARCH
				}
				_, _ = fmt.Fprintf(w, `{"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"platform":{"os":"linux","architecture":"%s"}}]}`, arch)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(reg.srv.Close)
	return reg
}

func (reg *tagRegistry) host() string { return strings.TrimPrefix(reg.srv.URL, "https://") }

type tagRig struct {
	*rig
	reg   *tagRegistry
	image string
	sick  map[string]bool
	dead  map[string]bool
}

func newTagRig(t *testing.T, tune ...func(*Deps)) *tagRig {
	reg := newTagRegistry(t, "1.0.0", "1.0.1", "1.0.2-rc1", "1.1.0", "1.1.1-alpine", "2.0.0", "latest")
	tr := &tagRig{rig: newRig(t, tune...), reg: reg, sick: map[string]bool{}, dead: map[string]bool{}}
	tr.s.reg.http = reg.srv.Client()
	tr.s.reg.creds = nil
	tr.image = reg.host() + "/org/app"
	tr.runner.Register(jobs.Kind{Name: JobCheckUpdates, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		return tr.s.RunCheckUpdates(ctx, run)
	}})
	tr.docker.mu.Lock()
	tr.docker.before = func(op string, c *container.InspectResponse) int {
		if op == "start" && c != nil && tr.dead[c.Image] {
			return http.StatusInternalServerError
		}
		if op == "inspect" && c != nil && c.State.Running {
			status := container.Healthy
			if tr.sick[c.Config.Image] || tr.sick[c.Image] {
				status = container.Unhealthy
			}
			c.State.Health = &container.Health{Status: status, Log: []*container.HealthcheckResult{{ExitCode: 1, Output: "probe"}}}
		}
		return 0
	}
	tr.docker.mu.Unlock()
	return tr
}

func (tr *tagRig) ref(tag string) string { return tr.image + ":" + tag }

func (tr *tagRig) start(name, tag string, labels map[string]string) {
	img := tr.docker.image(tr.ref(tag), fakeImage{digests: []string{tr.image + "@sha256:" + hexID("manifest-"+tag)}})
	tr.docker.add(container.InspectResponse{Name: name, Image: img.id, Config: &container.Config{Image: tr.ref(tag), Labels: labels, Healthcheck: &container.HealthConfig{Test: []string{"CMD", "true"}}}})
}

func (tr *tagRig) offerPull(tag string) {
	tr.docker.mu.Lock()
	defer tr.docker.mu.Unlock()
	tr.docker.pulled = &fakeImage{id: "sha256:" + hexID("pulled-"+tag), digests: []string{tr.image + "@sha256:" + hexID("manifest-"+tag)}}
}

func (tr *tagRig) check() {
	tr.t.Helper()
	j, err := tr.runner.Submit(tr.t.Context(), jobs.Spec{Kind: JobCheckUpdates, Target: "images", LockKey: "containers:updates"})
	if err != nil {
		tr.t.Fatal(err)
	}
	if j = tr.wait(j); j.Status != jobs.StatusSucceeded {
		tr.t.Fatalf("check: %s", j.Error)
	}
}

func (tr *tagRig) item(name string) ContainerUpdateItem {
	tr.t.Helper()
	ov, err := tr.s.Updates(tr.t.Context())
	if err != nil {
		tr.t.Fatal(err)
	}
	for _, it := range ov.Items {
		if it.Name == name {
			return it
		}
	}
	tr.t.Fatalf("no update item %s", name)
	return ContainerUpdateItem{}
}

func (tr *tagRig) policy(name, when, follow string) {
	tr.t.Helper()
	if _, err := tr.s.SetPolicy(tr.t.Context(), name, when, follow); err != nil {
		tr.t.Fatal(err)
	}
}

func (tr *tagRig) invariants(step, name, tag string) {
	tr.t.Helper()
	names := tr.docker.names()
	if slices.ContainsFunc(names, func(n string) bool { return strings.Contains(n, backupMarker) }) {
		tr.t.Fatalf("%s: backup container left: %v", step, names)
	}
	c := tr.docker.get(name)
	if c == nil || c.Config.Image != tr.ref(tag) || !c.State.Running {
		tr.t.Fatalf("%s: %s should run %s: %+v", step, name, tag, c)
	}
	it := tr.item(name)
	if it.Tag != tag || it.TargetTag == "2.0.0" || it.NewestTag == "2.0.0" || it.TargetTag == "1.0.2-rc1" {
		tr.t.Fatalf("%s: item %+v", step, it)
	}
}

func TestTagUpdateSequence(t *testing.T) {
	tr := newTagRig(t)
	tr.start("web", "1.0.0", nil)
	tr.check()
	if it := tr.item("web"); it.Follow != FollowDigest || it.Kind != "" || it.TargetTag != "" || it.Status != "current" {
		t.Fatalf("digest policy offers no tag: %+v", it)
	}

	tr.policy("web", "notify", FollowPatch)
	tr.check()
	it := tr.item("web")
	if it.Status != "update" || it.Kind != "tag" || it.TargetTag != "1.0.1" || it.NewestTag != "1.1.0" {
		t.Fatalf("patch: %+v", it)
	}
	tr.invariants("patch offered", "web", "1.0.0")

	tr.sick[tr.ref("1.0.1")] = true
	tr.offerPull("1.0.1")
	if j := tr.update("web"); j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "unhealthy") {
		t.Fatalf("unhealthy update: %s %s", j.Status, j.Error)
	}
	tr.invariants("rolled back", "web", "1.0.0")
	if failed, err := tr.s.FailedUpdates(t.Context(), time.Now().Add(-time.Hour)); err != nil || len(failed) != 1 || failed[0].Target != "1.0.1" || !strings.Contains(failed[0].Reason, "unhealthy") {
		t.Fatalf("failed updates %+v %v", failed, err)
	}
	it = tr.item("web")
	if it.Kind == "tag" || !slices.Contains(it.Skipped, "1.0.1") {
		t.Fatalf("skipped tag still offered: %+v", it)
	}

	tr.check()
	if it := tr.item("web"); it.Kind == "tag" || !slices.Contains(it.Skipped, "1.0.1") {
		t.Fatalf("a new check brings the skipped tag back: %+v", it)
	}

	tr.policy("web", "notify", FollowMinor)
	if it := tr.item("web"); it.TargetTag != "1.1.0" {
		t.Fatalf("minor: %+v", it)
	}
	if _, _, err := tr.s.submitUpdate(t.Context(), tr.runner, "web", "2.0.0", false, false); err == nil {
		t.Fatal("a major version was accepted")
	}
	tr.offerPull("1.1.0")
	if j := tr.update("web"); j.Status != jobs.StatusSucceeded {
		t.Fatalf("minor update: %s", j.Error)
	}
	tr.invariants("minor applied", "web", "1.1.0")
	tr.check()
	if it := tr.item("web"); it.Kind == "tag" || it.Status != "current" {
		t.Fatalf("after the newest minor: %+v", it)
	}
}

func TestTagWindowUpdatesOnlyWindowPolicy(t *testing.T) {
	tr := newTagRig(t)
	tr.start("a", "1.0.0", nil)
	tr.start("b", "1.0.0", nil)
	tr.policy("a", "window", FollowMinor)
	tr.policy("b", "notify", FollowMinor)
	tr.check()
	ids, err := tr.s.WindowUpdates(t.Context(), tr.runner)
	if err != nil || len(ids) != 1 {
		t.Fatalf("%v %v", ids, err)
	}
	j, err := tr.runner.Get(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	var p UpdateParams
	if err := json.Unmarshal(j.Params, &p); err != nil || p.Tag != "1.1.0" || j.Target != "a" {
		t.Fatalf("window job %s %+v %v", j.Target, p, err)
	}
}

func TestTagCandidateNeedsHostPlatform(t *testing.T) {
	tr := newTagRig(t)
	tr.reg.arch["1.1.0"] = "s390x-none"
	tr.start("web", "1.0.0", nil)
	tr.policy("web", "notify", FollowMinor)
	tr.check()
	if it := tr.item("web"); it.TargetTag != "1.0.1" {
		t.Fatalf("a tag without the host platform is offered: %+v", it)
	}
}

func TestTagNotFollowed(t *testing.T) {
	tr := newTagRig(t, func(d *Deps) {
		d.StackManaged = func(context.Context, StackRef) error { return nil }
		d.StackLibrary = func(_ context.Context, ref StackRef) bool { return ref.Project == "lib" }
	})
	img := tr.docker.image(tr.ref("latest"), fakeImage{digests: []string{tr.image + "@sha256:" + hexID("manifest-latest")}})
	tr.docker.add(container.InspectResponse{Name: "edge", Image: img.id, Config: &container.Config{Image: tr.ref("latest")}})
	tr.start("lib-web-1", "1.0.0", map[string]string{LabelProject: "lib", LabelService: "web"})
	tr.policy("edge", "notify", FollowMinor)
	tr.policy("lib-web-1", "notify", FollowMinor)
	tr.check()
	for name, note := range map[string]string{"edge": noteNotVersion, "lib-web-1": noteLibrary} {
		it := tr.item(name)
		if it.Kind == "tag" || it.TagNote != note {
			t.Fatalf("%s: %+v", name, it)
		}
		if _, _, err := tr.s.submitUpdate(t.Context(), tr.runner, name, "1.1.0", false, false); err == nil {
			t.Fatalf("%s: tag update accepted", name)
		}
	}
}

func TestStackTagUpdateRollsBack(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	var tr *tagRig
	tr = newTagRig(t, func(d *Deps) {
		d.StackManaged = func(context.Context, StackRef) error { return nil }
		d.StackRetag = func(_ context.Context, _ io.Writer, ref StackRef, service, from, oldTag, newTag, _ string) (func(context.Context) error, error) {
			project := ref.Project
			mu.Lock()
			calls = append(calls, fmt.Sprintf("retag %s %s→%s", service, oldTag, newTag))
			mu.Unlock()
			if !strings.HasSuffix(from, ":"+oldTag) {
				return nil, errors.New("from")
			}
			swap := func(tag string) {
				tr.docker.mu.Lock()
				for id, c := range tr.docker.ctrs {
					if c.Config.Labels[LabelProject] == project && c.Config.Labels[labelOneoff] == "False" {
						delete(tr.docker.ctrs, id)
					}
				}
				tr.docker.mu.Unlock()
				tr.start(project+"-"+service+"-1", tag, map[string]string{LabelProject: project, LabelService: service, labelOneoff: "False"})
			}
			swap(newTag)
			return func(context.Context) error {
				mu.Lock()
				calls = append(calls, "undo")
				mu.Unlock()
				swap(oldTag)
				return nil
			}, nil
		}
	})
	labels := map[string]string{LabelProject: "st", LabelService: "web", labelOneoff: "False"}
	tr.start("st-web-1", "1.0.0", labels)
	tr.docker.add(container.InspectResponse{Name: "st-web-run-1", Image: tr.docker.get("st-web-1").Image, State: &container.State{Status: container.StateExited, ExitCode: 1}, Config: &container.Config{Image: tr.ref("1.0.0"), Labels: map[string]string{LabelProject: "st", LabelService: "web", labelOneoff: "True"}}})
	tr.policy("st-web-1", "notify", FollowPatch)
	tr.check()
	tr.sick[tr.ref("1.0.1")] = true
	tr.offerPull("1.0.1")
	if j := tr.update("st-web-1"); j.Status != jobs.StatusFailed {
		t.Fatalf("unhealthy stack update: %s", j.Status)
	}
	tr.invariants("stack rolled back", "st-web-1", "1.0.0")
	if got := strings.Join(calls, ", "); got != "retag web 1.0.0→1.0.1, undo" {
		t.Fatalf("calls: %s", got)
	}
	if it := tr.item("st-web-1"); !slices.Contains(it.Skipped, "1.0.1") {
		t.Fatalf("not skipped: %+v", it)
	}

	tr.policy("st-web-1", "notify", FollowMinor)
	tr.offerPull("1.1.0")
	if j := tr.update("st-web-1"); j.Status != jobs.StatusSucceeded {
		t.Fatalf("healthy stack update next to an exited one-off container: %s", j.Error)
	}
	tr.invariants("stack updated", "st-web-1", "1.1.0")
}

func TestSecurityCheckKeepsAnInUseTag(t *testing.T) {
	var tr *tagRig
	unheld := false
	tr = newTagRig(t, func(d *Deps) {
		d.Fixable = func(_ context.Context, _ func(string, ...any), _, image string) (map[string]bool, error) {
			if strings.HasSuffix(image, ":1.1.0") {
				unheld = unheld || !tr.s.isHeld("docker", tr.ref("1.1.0"))
				return map[string]bool{}, nil
			}
			return map[string]bool{"CVE-1|openssl": true}, nil
		}
	})
	tr.start("web", "1.0.0", nil)
	tr.start("api", "1.1.0", nil)
	inUse := tr.docker.get("api").Image
	tr.policy("web", "notify", FollowSecurity)
	tr.offerPull("1.1.0")
	tr.check()
	if it := tr.item("web"); it.Kind != "security" || it.TargetTag != "1.1.0" {
		t.Fatalf("security offer: %+v", it)
	}
	if im := tr.docker.findImage(tr.ref("1.1.0")); im == nil || im.id != inUse {
		t.Fatalf("the daily check moved an in-use tag to the scanned image: %+v", im)
	}
	if unheld {
		t.Fatal("the candidate tag was scanned without a hold")
	}
}

func TestSettleKeepsANewerMark(t *testing.T) {
	tr := newTagRig(t)
	tr.start("web", "1.0.0", nil)
	h := tr.s.runtimes(t.Context())[0]
	_, first, err := tr.s.markTag(t.Context(), h, tr.ref("1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	_, second, err := tr.s.markTag(t.Context(), h, tr.ref("1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	first()
	if raw, _ := tr.st.Q.GetSetting(t.Context(), pendingTagsKey); !strings.Contains(raw, "1.0.0") {
		t.Fatalf("an older settle dropped a newer mark: %q", raw)
	}
	second()
	if raw, _ := tr.st.Q.GetSetting(t.Context(), pendingTagsKey); strings.Contains(raw, "1.0.0") {
		t.Fatalf("the mark outlives its settle: %q", raw)
	}
}

func TestInterruptedUpdateTagIsRestored(t *testing.T) {
	var tr *tagRig
	var journal string
	tr = newTagRig(t, func(d *Deps) {
		d.CheckImage = func(ctx context.Context, _ func(string, ...any), _, _, _ string) error {
			raw, err := tr.st.Q.GetSetting(ctx, pendingTagsKey)
			if err != nil {
				return err
			}
			journal = raw
			return nil
		}
	})
	tr.start("web", "1.0.0", nil)
	old := tr.docker.get("web").Image
	next := "sha256:" + hexID("pulled-v2")
	tr.pullImage(next, "manifest-1.0.0-v2")
	tr.reg.mu.Lock()
	tr.reg.remote["1.0.0"] = "manifest-1.0.0-v2"
	tr.reg.mu.Unlock()
	if j := tr.update("web"); j.Status != jobs.StatusSucceeded {
		t.Fatalf("update %s: %s", j.Status, j.Error)
	}
	if !strings.Contains(journal, old) {
		t.Fatalf("the tag was not recorded before the pull: %q", journal)
	}
	if raw, _ := tr.st.Q.GetSetting(t.Context(), pendingTagsKey); strings.Contains(raw, old) {
		t.Fatalf("the record outlives the update: %s", raw)
	}
	replay := func() {
		t.Helper()
		if err := tr.st.Q.SetSetting(t.Context(), db.SetSettingParams{Key: pendingTagsKey, Value: journal, UpdatedAt: store.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	tr.docker.mu.Lock()
	tr.docker.untag(tr.ref("1.0.0"))
	tr.docker.images[next].tags = append(tr.docker.images[next].tags, tr.ref("1.0.0"))
	tr.docker.mu.Unlock()
	pass := func(want string) {
		t.Helper()
		if left := tr.s.recoverPass(t.Context(), tr.runner, time.Now().Add(time.Minute)); left != 0 {
			t.Fatalf("left %d", left)
		}
		if im := tr.docker.findImage(tr.ref("1.0.0")); im == nil || im.id != want {
			t.Fatalf("the tag points at %+v after the recovery, want %s", im, shortID(want))
		}
	}
	replay()
	pass(next)
	if raw, _ := tr.st.Q.GetSetting(t.Context(), pendingTagsKey); strings.Contains(raw, old) {
		t.Fatalf("a tag a container runs keeps its record: %s", raw)
	}

	tr.docker.mu.Lock()
	tr.docker.find("web").Image = old
	tr.docker.mu.Unlock()
	replay()
	release := tr.s.hold("docker", tr.ref("1.0.0"))
	pass(next)
	release()
	if raw, _ := tr.st.Q.GetSetting(t.Context(), pendingTagsKey); !strings.Contains(raw, old) {
		t.Fatalf("a held tag lost its record: %q", raw)
	}
	pass(old)
	if raw, _ := tr.st.Q.GetSetting(t.Context(), pendingTagsKey); strings.Contains(raw, old) {
		t.Fatalf("the record outlives the recovery: %s", raw)
	}
}

func TestSecurityTagOffer(t *testing.T) {
	var mu sync.Mutex
	scans := map[string]int{}
	findings := map[string]map[string]bool{}
	tr := newTagRig(t, func(d *Deps) {
		d.Fixable = func(_ context.Context, _ func(string, ...any), _, image string) (map[string]bool, error) {
			mu.Lock()
			defer mu.Unlock()
			scans[image]++
			return findings[image], nil
		}
	})
	tr.start("web", "1.0.0", nil)
	running := tr.docker.get("web").Image
	mu.Lock()
	findings[running] = map[string]bool{"CVE-1|openssl": true, "CVE-2|zlib": true}
	findings[tr.ref("1.1.0")] = map[string]bool{"CVE-2|zlib": true}
	mu.Unlock()
	scanned := func() int {
		mu.Lock()
		defer mu.Unlock()
		n := 0
		for _, c := range scans {
			n += c
		}
		return n
	}

	tr.check()
	if n := scanned(); n != 0 {
		t.Fatalf("digest policy scanned %d images", n)
	}

	tr.policy("web", "notify", FollowSecurity)
	tr.offerPull("1.1.0")
	tr.check()
	it := tr.item("web")
	if it.Kind != "security" || it.TargetTag != "1.1.0" || it.SecurityFixes != 1 || it.SecurityCheckedAt == nil {
		t.Fatalf("security offer: %+v", it)
	}
	if im := tr.docker.findImage(tr.ref("1.1.0")); im != nil {
		t.Fatalf("the scanned candidate was kept: %+v", im)
	}
	if n := scanned(); n != 2 {
		t.Fatalf("scans %v", scans)
	}

	tr.check()
	if n := scanned(); n != 2 {
		t.Fatalf("a fresh result was scanned again: %v", scans)
	}

	rebuilt := tr.docker.image("", fakeImage{digests: []string{tr.image + "@sha256:" + hexID("manifest-1.0.0")}})
	mu.Lock()
	findings[rebuilt.id] = map[string]bool{"CVE-2|zlib": true}
	mu.Unlock()
	tr.docker.mu.Lock()
	tr.docker.find("web").Image = rebuilt.id
	tr.docker.mu.Unlock()
	if it := tr.item("web"); it.Kind == "security" || it.SecurityTag != "" {
		t.Fatalf("a result for another image is offered: %+v", it)
	}
	tr.check()
	if it := tr.item("web"); it.Kind == "security" || scanned() != 4 {
		t.Fatalf("the new image is not rescanned or 1.1.0 fixes nothing for it: %+v %v", it, scans)
	}
	tr.docker.mu.Lock()
	tr.docker.find("web").Image = running
	tr.docker.mu.Unlock()
	tr.check()
	if it := tr.item("web"); it.Kind != "security" || scanned() != 6 {
		t.Fatalf("back on the first image: %+v %v", it, scans)
	}

	tr.policy("web", "notify", FollowPatch)
	if it := tr.item("web"); it.Kind != "security" || it.TargetTag != "1.1.0" {
		t.Fatalf("patch policy takes the security tag over 1.0.1: %+v", it)
	}

	tr.reg.mu.Lock()
	tr.reg.tags = append(tr.reg.tags, "1.2.0")
	tr.reg.mu.Unlock()
	mu.Lock()
	findings[tr.ref("1.2.0")] = map[string]bool{"CVE-3|libc": true, "CVE-4|curl": true}
	mu.Unlock()
	tr.offerPull("1.2.0")
	tr.check()
	if it := tr.item("web"); it.Kind == "security" || it.SecurityTag != "" || it.TargetTag != "1.0.1" {
		t.Fatalf("a candidate that adds more than it fixes is offered: %+v", it)
	}
}

func TestTagRecoveryWaitsAndGivesUp(t *testing.T) {
	tr := newTagRig(t)
	tr.start("web", "1.0.0", nil)
	old := tr.docker.get("web").Image
	next := tr.docker.image(tr.ref("1.0.1"), fakeImage{}).id
	future := time.Now().Add(time.Minute)
	journal := func(previous string) {
		t.Helper()
		m := map[string]pendingTag{checkKey("docker", tr.ref("1.0.1")): {Runtime: "docker", Image: tr.ref("1.0.1"), Previous: previous, At: time.Now().Add(-time.Hour)}}
		if err := store.SaveJSON(t.Context(), tr.st.Q, pendingTagsKey, m); err != nil {
			t.Fatal(err)
		}
	}
	pending := func() bool {
		raw, _ := tr.st.Q.GetSetting(t.Context(), pendingTagsKey)
		return strings.Contains(raw, "1.0.1")
	}
	points := func(step, want string) {
		t.Helper()
		if im := tr.docker.findImage(tr.ref("1.0.1")); im == nil || im.id != want {
			t.Fatalf("%s: the tag points at %+v, want %s", step, im, shortID(want))
		}
	}

	journal("sha256:" + hexID("gone"))
	if left := tr.s.recoverPass(t.Context(), tr.runner, future); left != 0 {
		t.Fatalf("a gone previous image: left %d", left)
	}
	points("gone previous", next)
	if pending() {
		t.Fatal("a record with a gone previous image stays forever")
	}

	journal(old)
	if _, err := tr.s.beginSwap(t.Context(), "docker", *tr.docker.get("web"), "web", false, nil); err != nil {
		t.Fatal(err)
	}
	release, ok := tr.runner.TryHold(containerLock("docker", "web"))
	if !ok {
		t.Fatal("hold")
	}
	if left := tr.s.recoverPass(t.Context(), tr.runner, future); left == 0 {
		t.Fatal("an open swap must keep the tag record pending")
	}
	points("open swap", next)
	if !pending() {
		t.Fatal("the tag record is dropped while its swap is open")
	}
	release()
	if left := tr.s.recoverPass(t.Context(), tr.runner, future); left != 0 {
		t.Fatalf("after the swap: left %d", left)
	}
	points("after the swap", old)
	if pending() {
		t.Fatal("the record outlives the recovery")
	}
}
