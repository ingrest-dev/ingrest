package containers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/distribution/reference"
	"github.com/moby/moby/api/types/container"

	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func (tr *tagRig) failures() []string {
	tr.t.Helper()
	failed, err := tr.s.FailedUpdates(tr.t.Context(), time.Now().Add(-time.Hour))
	if err != nil {
		tr.t.Fatal(err)
	}
	var out []string
	for _, f := range failed {
		out = append(out, f.Target)
	}
	return out
}

func (tr *tagRig) pullImage(id, seed string) {
	tr.docker.mu.Lock()
	defer tr.docker.mu.Unlock()
	tr.docker.pulled = &fakeImage{id: id, digests: []string{tr.image + "@sha256:" + hexID(seed)}}
}

func TestDigestFailureHoldsTheWindow(t *testing.T) {
	tr := newTagRig(t)
	tr.start("web", "1.0.0", nil)
	old := tr.docker.get("web").Image
	tr.policy("web", "window", FollowDigest)
	tr.reg.mu.Lock()
	tr.reg.remote["1.0.0"] = "manifest-1.0.0-v2"
	tr.reg.mu.Unlock()
	tr.check()
	if it := tr.item("web"); it.Status != "update" || it.Kind != "digest" {
		t.Fatalf("new digest: %+v", it)
	}

	next := "sha256:" + hexID("pulled-v2")
	tr.sick[next] = true
	tr.pullImage(next, "manifest-1.0.0-v2")
	if j := tr.update("web"); j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "unhealthy") {
		t.Fatalf("unhealthy digest update: %s %s", j.Status, j.Error)
	}
	key := "1.0.0@" + shortID(hexID("manifest-1.0.0-v2"))
	step := func(name string, image string, held bool) {
		t.Helper()
		if c := tr.docker.get("web"); c == nil || c.Image != image || !c.State.Running {
			t.Fatalf("%s: web should run %s: %+v", name, shortID(image), c)
		}
		if im := tr.docker.findImage(tr.ref("1.0.0")); im == nil || im.id != image {
			t.Fatalf("%s: the tag points at %+v", name, im)
		}
		it := tr.item("web")
		if slices.Contains(it.Skipped, key) != held || it.held != held {
			t.Fatalf("%s: held %v: %+v", name, held, it)
		}
		ids, err := tr.s.WindowUpdates(t.Context(), tr.runner)
		if err != nil || len(ids) > 0 != (it.Status == "update" && !held) {
			t.Fatalf("%s: window jobs %v %v for %+v", name, ids, err, it)
		}
		for _, id := range ids {
			tr.wait(&jobs.Job{ID: id})
		}
	}
	step("rolled back", old, true)
	tr.check()
	step("checked again", old, true)
	if got := tr.failures(); !slices.Equal(got, []string{key}) {
		t.Fatalf("failures %v", got)
	}

	delete(tr.sick, next)
	tr.pullImage(next, "manifest-1.0.0-v2")
	if j := tr.update("web"); j.Status != jobs.StatusSucceeded {
		t.Fatalf("manual retry: %s", j.Error)
	}
	if got := tr.failures(); len(got) != 0 {
		t.Fatalf("a success keeps the failure: %v", got)
	}
	tr.check()
	if it := tr.item("web"); it.Status != "current" || len(it.Skipped) > 0 {
		t.Fatalf("after the retry: %+v", it)
	}
}

func TestStackDigestRollbackKeepsTheRunningImage(t *testing.T) {
	var tr *tagRig
	var mu sync.Mutex
	var ups []string
	tr = newTagRig(t, func(d *Deps) {
		d.StackManaged = func(context.Context, StackRef) error { return nil }
		d.StackID = func(_ context.Context, ref StackRef) (string, bool) { return "id-" + ref.Project, true }
		d.StackUpdate = func(_ context.Context, _ io.Writer, ref StackRef, service string) error {
			project := ref.Project
			tr.docker.mu.Lock()
			im := tr.docker.findImage(tr.ref("1.0.0"))
			for id, c := range tr.docker.ctrs {
				if c.Config.Labels[LabelProject] == project && c.Config.Labels[labelOneoff] == "False" {
					delete(tr.docker.ctrs, id)
				}
			}
			tr.docker.mu.Unlock()
			mu.Lock()
			ups = append(ups, shortID(im.id))
			mu.Unlock()
			tr.docker.add(container.InspectResponse{Name: project + "-" + service + "-1", Image: im.id, Config: &container.Config{Image: tr.ref("1.0.0"), Labels: map[string]string{LabelProject: project, LabelService: service, labelOneoff: "False"}}})
			return nil
		}
	})
	tr.start("st-web-1", "1.0.0", map[string]string{LabelProject: "st", LabelService: "web", labelOneoff: "False"})
	old := tr.docker.get("st-web-1").Image
	next := "sha256:" + hexID("pulled-v2")
	tr.pullImage(next, "manifest-1.0.0-v2")
	tr.docker.mu.Lock()
	tr.docker.addImage(tr.ref("1.0.0"), *tr.docker.pulled)
	tr.docker.mu.Unlock()
	tr.reg.mu.Lock()
	tr.reg.remote["1.0.0"] = "manifest-1.0.0-v2"
	tr.reg.mu.Unlock()
	tr.policy("st-web-1", "window", FollowDigest)
	tr.check()
	if it := tr.item("st-web-1"); it.Status != "pulled" || it.Kind != "digest" {
		t.Fatalf("pulled ahead: %+v", it)
	}

	tr.sick[next] = true
	ids, err := tr.s.WindowUpdates(t.Context(), tr.runner)
	if err != nil || len(ids) != 1 {
		t.Fatalf("window %v %v", ids, err)
	}
	j := tr.wait(&jobs.Job{ID: ids[0]})
	if j.Status != jobs.StatusFailed {
		t.Fatalf("window update %s: %s", j.Status, j.Error)
	}
	if got := tr.s.lockFor(t.Context(), "docker", "st-web-1", StackRef{Runtime: "docker", Project: "st"}); got != "stack:id-st" {
		t.Fatalf("lock %s", got)
	}
	if c := tr.docker.get("st-web-1"); c == nil || c.Image != old {
		t.Fatalf("rollback runs %+v, want %s", c, shortID(old))
	}
	if im := tr.docker.findImage(tr.ref("1.0.0")); im == nil || im.id != old {
		t.Fatalf("the tag points at %+v after the rollback", im)
	}
	if got := strings.Join(ups, " "); got != shortID(next)+" "+shortID(old) {
		t.Fatalf("compose ups %s", got)
	}
}

func TestStackDigestRollbackWhenTheOldImageGoes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after func(tr *tagRig, old string)
		ups   int
		kept  bool
	}{
		{name: "dangling prune during verify", ups: 2, kept: true, after: func(tr *tagRig, _ string) {
			zero := time.Duration(0)
			if _, err := tr.s.Prune(tr.t.Context(), []string{PruneDangling, PruneImages}, PruneOptions{MinAge: &zero}); err != nil {
				tr.t.Error(err)
			}
		}},
		{name: "old image removed outside", ups: 1, after: func(tr *tagRig, old string) {
			tr.docker.mu.Lock()
			delete(tr.docker.images, old)
			tr.docker.mu.Unlock()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tr *tagRig
			var old string
			ups := 0
			tr = newTagRig(t, func(d *Deps) {
				d.StackManaged = func(context.Context, StackRef) error { return nil }
				d.StackID = func(_ context.Context, ref StackRef) (string, bool) { return "id-" + ref.Project, true }
				d.StackUpdate = func(_ context.Context, _ io.Writer, ref StackRef, service string) error {
					project := ref.Project
					tr.docker.mu.Lock()
					im := tr.docker.findImage(tr.ref("1.0.0"))
					for id, c := range tr.docker.ctrs {
						if c.Config.Labels[LabelProject] == project {
							delete(tr.docker.ctrs, id)
						}
					}
					tr.docker.mu.Unlock()
					if im == nil {
						return errors.New("no such image")
					}
					tr.docker.add(container.InspectResponse{Name: project + "-" + service + "-1", Image: im.id, Config: &container.Config{Image: tr.ref("1.0.0"), Labels: map[string]string{LabelProject: project, LabelService: service, labelOneoff: "False"}}})
					if ups++; ups == 1 {
						tc.after(tr, old)
					}
					return nil
				}
			})
			tr.start("st-web-1", "1.0.0", map[string]string{LabelProject: "st", LabelService: "web", labelOneoff: "False"})
			old = tr.docker.get("st-web-1").Image
			next := "sha256:" + hexID("pulled-v2")
			tr.pullImage(next, "manifest-1.0.0-v2")
			tr.reg.mu.Lock()
			tr.reg.remote["1.0.0"] = "manifest-1.0.0-v2"
			tr.reg.mu.Unlock()
			tr.sick[next] = true
			j := tr.update("st-web-1")
			if j.Status != jobs.StatusFailed {
				t.Fatalf("update %s: %s", j.Status, j.Error)
			}
			if ups != tc.ups {
				t.Fatalf("compose ups %d, want %d: %s", ups, tc.ups, j.Error)
			}
			if c := tr.docker.get("st-web-1"); tc.kept && (c == nil || c.Image != old) {
				t.Fatalf("rollback runs %+v, want %s", c, shortID(old))
			}
			if !tc.kept && !strings.Contains(j.Error, "rollback failed") {
				t.Fatalf("a lost rollback is not reported: %s", j.Error)
			}
		})
	}
}

func TestUpdatesReportContainersTheyCannotRead(t *testing.T) {
	tr := newTagRig(t)
	tr.start("good", "1.0.0", nil)
	tr.start("bad", "1.0.0", nil)
	bad := tr.docker.get("bad").ID
	tr.docker.mu.Lock()
	tr.docker.before = func(op string, c *container.InspectResponse) int {
		if op == "inspect" && c != nil && c.ID == bad {
			return http.StatusInternalServerError
		}
		return 0
	}
	tr.docker.mu.Unlock()
	ov, err := tr.s.Updates(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Items) != 1 || ov.Items[0].Name != "good" {
		t.Fatalf("items %+v", ov.Items)
	}
	if len(ov.Warnings) != 1 || !strings.Contains(ov.Warnings[0], shortID(bad)) {
		t.Fatalf("a container that could not be read is dropped silently: %v", ov.Warnings)
	}
}

func TestUpdateWithAFailedCommitKeepsTheNewImage(t *testing.T) {
	tr := newTagRig(t)
	ctx := t.Context()
	tr.start("web", "1.0.0", nil)
	next := "sha256:" + hexID("pulled-v2")
	tr.pullImage(next, "manifest-1.0.0-v2")
	tr.reg.mu.Lock()
	tr.reg.remote["1.0.0"] = "manifest-1.0.0-v2"
	tr.reg.mu.Unlock()
	if _, err := tr.st.DB.ExecContext(ctx, "CREATE TRIGGER no_commit BEFORE UPDATE ON container_swaps WHEN NEW.phase = 'done' BEGIN SELECT RAISE(FAIL, 'disk full'); END"); err != nil {
		t.Fatal(err)
	}
	if j := tr.update("web"); j.Status == jobs.StatusSucceeded {
		t.Fatal("a failed commit reported success")
	}
	if im := tr.docker.findImage(tr.ref("1.0.0")); im == nil || im.id != next {
		t.Fatalf("the tag went back while the new container runs: %+v", im)
	}
	if got := tr.failures(); len(got) != 0 {
		t.Fatalf("a failed commit blamed the image: %v", got)
	}
	if _, err := tr.st.DB.ExecContext(ctx, "DROP TRIGGER no_commit"); err != nil {
		t.Fatal(err)
	}
	if left := tr.s.recoverPass(ctx, tr.runner, time.Now().Add(-time.Hour)); left != 0 {
		t.Fatalf("left %d", left)
	}
	if c := tr.docker.get("web"); c == nil || c.Image != next {
		t.Fatalf("web runs %+v, want the new image", c)
	}
	if len(tr.swaps()) != 0 {
		t.Fatalf("a verified swap waits for a restart: %+v", tr.swaps())
	}
}

func TestTagMoveToTheSameImageRecreates(t *testing.T) {
	tr := newTagRig(t)
	tr.start("web", "1.0.0", nil)
	tr.policy("web", "notify", FollowPatch)
	tr.check()
	tr.docker.mu.Lock()
	tr.docker.pulled = tr.docker.findImage(tr.ref("1.0.0"))
	tr.docker.mu.Unlock()
	if j := tr.updateTo("web", "1.0.1"); j.Status != jobs.StatusSucceeded {
		t.Fatalf("update: %s", j.Error)
	}
	if c := tr.docker.get("web"); c == nil || c.Config.Image != tr.ref("1.0.1") {
		t.Fatalf("still on the old tag: %+v", c)
	}
}

func TestOnlyImageFailuresAreRecorded(t *testing.T) {
	var refuse error
	tr := newTagRig(t, func(d *Deps) {
		d.CheckImage = func(context.Context, func(string, ...any), string, string, string) error { return refuse }
	})
	tr.start("web", "1.0.0", nil)
	tr.policy("web", "notify", FollowMinor)
	tr.check()

	refuse = errors.New("the scanner is not reachable")
	tr.offerPull("1.1.0")
	if j := tr.update("web"); j.Status != jobs.StatusFailed {
		t.Fatalf("scanner down: %s", j.Status)
	}
	if got := tr.failures(); len(got) != 0 {
		t.Fatalf("a scanner outage is recorded: %v", got)
	}
	if it := tr.item("web"); it.TargetTag != "1.1.0" {
		t.Fatalf("after the outage: %+v", it)
	}

	refuse = ImageRefused(errors.New("2 vulnerabilities at or above high"))
	if j := tr.update("web"); j.Status != jobs.StatusFailed || !errors.Is(refuse, ErrImageRefused) {
		t.Fatalf("refused: %s", j.Status)
	}
	if got := tr.failures(); !slices.Equal(got, []string{"1.1.0"}) {
		t.Fatalf("failures %v", got)
	}
	if it := tr.item("web"); it.TargetTag != "1.0.1" {
		t.Fatalf("after the refusal: %+v", it)
	}
	tr.invariants("refused", "web", "1.0.0")
}

func TestPolicyChangeAsksForACheck(t *testing.T) {
	tr := newTagRig(t)
	tr.start("web", "1.0.0", nil)
	for _, c := range []struct {
		when, follow string
		recheck      bool
	}{
		{"notify", FollowDigest, false},
		{"notify", FollowPatch, true},
		{"window", FollowPatch, false},
		{"window", FollowMinor, true},
		{"notify", FollowDigest, false},
	} {
		it, err := tr.s.SetPolicy(t.Context(), "web", c.when, c.follow)
		if err != nil || it.recheck != c.recheck {
			t.Fatalf("%s/%s: recheck %v %v", c.when, c.follow, it.recheck, err)
		}
	}
}

func TestHeldImageIsNotDropped(t *testing.T) {
	tr := newTagRig(t)
	ref := tr.ref("1.1.0")
	tr.docker.image(ref, fakeImage{})
	h, err := tr.s.handle(t.Context(), "docker")
	if err != nil {
		t.Fatal(err)
	}
	run := &jobs.Run{}
	release := tr.s.hold("docker", ref)
	tr.s.dropUnused(t.Context(), run, h, ref)
	if tr.docker.findImage(ref) == nil {
		t.Fatal("an image held by an update was removed")
	}
	release()
	tr.s.dropUnused(t.Context(), run, h, ref)
	if tr.docker.findImage(ref) != nil {
		t.Fatal("an unused candidate was kept")
	}
}

func TestStartFailureOfTheNewImageIsRecorded(t *testing.T) {
	tr := newTagRig(t)
	tr.start("web", "1.0.0", nil)
	tr.policy("web", "window", FollowPatch)
	tr.check()
	tr.offerPull("1.0.1")
	tr.dead["sha256:"+hexID("pulled-1.0.1")] = true
	if j := tr.update("web"); j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "injected start failure") {
		t.Fatalf("dead image: %s %s", j.Status, j.Error)
	}
	tr.invariants("rolled back", "web", "1.0.0")
	if got := tr.failures(); !slices.Equal(got, []string{"1.0.1"}) {
		t.Fatalf("failures %v", got)
	}
	if ids, err := tr.s.WindowUpdates(t.Context(), tr.runner); err != nil || len(ids) != 0 {
		t.Fatalf("the window retries a dead tag: %v %v", ids, err)
	}
}

func TestStartFailureWithAFailedRollbackIsNotRecorded(t *testing.T) {
	tr := newTagRig(t)
	tr.start("web", "1.0.0", nil)
	tr.policy("web", "window", FollowPatch)
	tr.check()
	tr.offerPull("1.0.1")
	tr.docker.mu.Lock()
	old := tr.docker.find("web").Image
	tr.docker.mu.Unlock()
	tr.dead[old] = true
	tr.dead["sha256:"+hexID("pulled-1.0.1")] = true
	if j := tr.update("web"); j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "rollback failed") {
		t.Fatalf("both images dead: %s %s", j.Status, j.Error)
	}
	if got := tr.failures(); len(got) != 0 {
		t.Fatalf("the new image is blamed although the old one does not start either: %v", got)
	}
	if it := tr.item("web"); it.TargetTag != "1.0.1" {
		t.Fatalf("after the failed rollback: %+v", it)
	}
}

func TestComposeThatCannotBeEditedGetsNoTagOffer(t *testing.T) {
	tr := newTagRig(t, func(d *Deps) {
		d.StackManaged = func(context.Context, StackRef) error { return nil }
		d.StackCanTag = func(_ context.Context, ref StackRef, _, _, _ string) error {
			project := ref.Project
			switch project {
			case "vars":
				return errors.New("the image of service web uses a variable")
			case "pending":
				return fmt.Errorf("%w: its newest version is pending", ErrStackUnapplied)
			}
			return nil
		}
	})
	tr.start("vars-web-1", "1.0.0", map[string]string{LabelProject: "vars", LabelService: "web", labelOneoff: "False"})
	tr.start("plain-web-1", "1.0.0", map[string]string{LabelProject: "plain", LabelService: "web", labelOneoff: "False"})
	tr.policy("vars-web-1", "window", FollowMinor)
	tr.start("pending-web-1", "1.0.0", map[string]string{LabelProject: "pending", LabelService: "web", labelOneoff: "False"})
	tr.policy("plain-web-1", "notify", FollowMinor)
	tr.policy("pending-web-1", "window", FollowMinor)
	tr.check()
	if it := tr.item("pending-web-1"); it.TagNote != noteUnapplied || it.TargetTag != "" {
		t.Fatalf("unapplied stack: %+v", it)
	}
	if it := tr.item("vars-web-1"); it.TagNote != noteCompose || it.Kind == "tag" || it.TargetTag != "" {
		t.Fatalf("variable image: %+v", it)
	}
	if it := tr.item("plain-web-1"); it.TagNote != "" || it.TargetTag != "1.1.0" {
		t.Fatalf("plain image: %+v", it)
	}
	if _, _, err := tr.s.submitUpdate(t.Context(), tr.runner, "vars-web-1", "1.1.0", false, false); err == nil || !strings.Contains(err.Error(), "compose file") {
		t.Fatalf("tag move accepted: %v", err)
	}
}

func TestLongTagListKeepsThePatchLine(t *testing.T) {
	tags := []string{"1.0.0", "1.0.1", "1.0.2"}
	for i := 1; i <= maxNewerTags+20; i++ {
		tags = append(tags, "1."+strconv.Itoa(i)+".0")
	}
	tr := newTagRig(t)
	tr.reg.mu.Lock()
	tr.reg.tags = tags
	tr.reg.mu.Unlock()
	tr.start("web", "1.0.0", nil)
	tr.policy("web", "notify", FollowPatch)
	tr.check()
	if it := tr.item("web"); it.TargetTag != "1.0.2" || it.NewestTag != "1."+strconv.Itoa(maxNewerTags+20)+".0" {
		t.Fatalf("patch line dropped: target %s newest %s", it.TargetTag, it.NewestTag)
	}
}

func TestPlatformCheckCoversTheFallbackAndIsCached(t *testing.T) {
	tr := newTagRig(t)
	tr.reg.arch["1.0.1"] = "s390x-none"
	tr.start("web", "1.0.0", nil)
	tr.reg.mu.Lock()
	tr.reg.tags = []string{"1.0.0", "1.0.1", "1.0.2"}
	tr.reg.mu.Unlock()
	tr.policy("web", "notify", FollowPatch)
	tr.check()
	if it := tr.item("web"); it.TargetTag != "1.0.2" {
		t.Fatalf("offer: %+v", it)
	}
	ref, _, _ := parseTagged(tr.ref("1.0.0"))
	tr.s.recordFailure(t.Context(), nil, "docker", ref, "1.0.2", verifyFailed("unhealthy"))
	tr.check()
	if it := tr.item("web"); it.TargetTag != "" || it.Kind == "tag" {
		t.Fatalf("a tag without the host platform is offered after a skip: %+v", it)
	}
	tr.reg.mu.Lock()
	before := tr.reg.gets
	tr.reg.mu.Unlock()
	tr.check()
	tr.reg.mu.Lock()
	after := tr.reg.gets
	tr.reg.mu.Unlock()
	if after != before {
		t.Fatalf("unchanged tags fetched their index again: %d GETs", after-before)
	}
}

func TestTagListOutageKeepsTheOffer(t *testing.T) {
	tr := newTagRig(t)
	tr.start("web", "1.0.0", nil)
	tr.policy("web", "notify", FollowMinor)
	tr.check()
	tr.reg.mu.Lock()
	tr.reg.down = true
	tr.reg.mu.Unlock()
	tr.check()
	if it := tr.item("web"); it.TargetTag != "1.1.0" || it.TagsError == "" {
		t.Fatalf("outage: %+v", it)
	}
	tr.reg.mu.Lock()
	tr.reg.down = false
	tr.reg.tags = []string{"1.0.0"}
	tr.reg.mu.Unlock()
	tr.check()
	if it := tr.item("web"); it.TargetTag != "" || it.TagsError != "" {
		t.Fatalf("after recovery: %+v", it)
	}
}

func TestDigestOnlyUpdateIgnoresTheOffer(t *testing.T) {
	tr := newTagRig(t)
	tr.start("web", "1.0.0", nil)
	tr.policy("web", "notify", FollowMinor)
	tr.check()
	if _, _, err := tr.s.submitUpdate(t.Context(), tr.runner, "web", "1.1.0", true, false); err == nil {
		t.Fatal("a tag with digest-only was accepted")
	}
	_, j, err := tr.s.submitUpdate(t.Context(), tr.runner, "web", "", true, false)
	if err != nil {
		t.Fatal(err)
	}
	var p UpdateParams
	if err := json.Unmarshal(j.Params, &p); err != nil || p.Tag != "" {
		t.Fatalf("params %+v %v", p, err)
	}
	tr.wait(j)
	if c := tr.docker.get("web"); c.Config.Image != tr.ref("1.0.0") {
		t.Fatalf("moved to %s", c.Config.Image)
	}
}

func TestWindowUpdatesAStackServiceOnce(t *testing.T) {
	tr := newTagRig(t, func(d *Deps) {
		d.StackManaged = func(context.Context, StackRef) error { return nil }
	})
	labels := map[string]string{LabelProject: "st", LabelService: "web", labelOneoff: "False"}
	tr.start("st-web-1", "1.0.0", labels)
	tr.start("st-web-2", "1.0.0", labels)
	tr.policy("st-web-1", "window", FollowMinor)
	tr.policy("st-web-2", "window", FollowMinor)
	tr.check()
	ids, err := tr.s.WindowUpdates(t.Context(), tr.runner)
	if err != nil || len(ids) != 1 {
		t.Fatalf("replicas: %v %v", ids, err)
	}
}

func TestSecurityScansTheImageOfTheFollowingContainer(t *testing.T) {
	var mu sync.Mutex
	scanned := map[string]int{}
	tr := newTagRig(t, func(d *Deps) {
		d.Fixable = func(_ context.Context, _ func(string, ...any), _, image string) (map[string]bool, error) {
			mu.Lock()
			defer mu.Unlock()
			scanned[image]++
			if strings.HasPrefix(image, "sha256:") {
				return map[string]bool{"CVE-1|openssl": true}, nil
			}
			return nil, nil
		}
	})
	tr.start("a-old", "1.0.0", nil)
	stale := tr.docker.get("a-old").Image
	tr.start("b-new", "1.0.0", nil)
	current := tr.docker.get("b-new").Image
	if stale == current {
		t.Fatal("the rig gave both containers one image")
	}
	tr.policy("b-new", "notify", FollowSecurity)
	tr.offerPull("1.1.0")
	tr.check()
	mu.Lock()
	got := maps.Clone(scanned)
	mu.Unlock()
	if got[stale] != 0 || got[current] != 1 {
		t.Fatalf("scanned %v", got)
	}
	if it := tr.item("b-new"); it.Kind != "security" || it.TargetTag != "1.1.0" {
		t.Fatalf("offer: %+v", it)
	}
}

func TestTagMoveUpdatesTheStoredSpec(t *testing.T) {
	tr := newTagRig(t)
	tr.start("web", "1.0.0", nil)
	spec, _ := json.Marshal(ContainerForm{Name: "web", Image: tr.ref("1.0.0")})
	id := "01a20000-0000-7000-8000-000000000001"
	if err := tr.s.storeSpec(t.Context(), db.ContainerSpec{ID: id, Runtime: "docker", Name: "web", Spec: string(spec)}); err != nil {
		t.Fatal(err)
	}
	tr.docker.mu.Lock()
	tr.docker.find("web").Config.Labels = map[string]string{LabelSpec: id}
	tr.docker.mu.Unlock()
	tr.policy("web", "notify", FollowPatch)
	tr.check()
	tr.offerPull("1.0.1")
	if j := tr.update("web"); j.Status != jobs.StatusSucceeded {
		t.Fatalf("update: %s", j.Error)
	}
	if f := tr.form("web"); f.Image != tr.ref("1.0.1") {
		t.Fatalf("the edit form still says %s", f.Image)
	}
}

func TestHealthWaitCoversTheFirstProbe(t *testing.T) {
	for _, c := range []struct {
		hc   *container.HealthConfig
		want time.Duration
	}{
		{nil, 4 * time.Minute},
		{&container.HealthConfig{Interval: time.Second, Timeout: time.Second, Retries: 2}, 6 * time.Second},
		{&container.HealthConfig{Interval: time.Minute, Timeout: time.Minute, Retries: 5}, maxHealthWait},
		{&container.HealthConfig{StartPeriod: 10 * time.Minute, Interval: 5 * time.Minute, Timeout: 30 * time.Second, Retries: 3}, 15*time.Minute + 30*time.Second},
	} {
		if got := healthWait(c.hc); got != c.want {
			t.Fatalf("%+v: %s, want %s", c.hc, got, c.want)
		}
	}
}

func TestUpdatesTaskChecksOnlyForUserContainers(t *testing.T) {
	jobsOf := func(tr *tagRig) int {
		list, err := tr.runner.List(t.Context(), jobs.ListFilter{Kind: JobCheckUpdates, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	tr := newTagRig(t)
	tr.start("ingrest-edge", "1.0.0", map[string]string{LabelSystem: "true"})
	task := tr.s.UpdatesTask(tr.runner)
	if task.Key != "containers.updates" || task.Every != 24*time.Hour || !task.Pausable {
		t.Fatalf("task %+v", task)
	}
	for _, c := range []struct {
		manual bool
		want   int
	}{{false, 0}, {true, 1}} {
		if err := task.Run(t.Context(), c.manual); err != nil || jobsOf(tr) != c.want {
			t.Fatalf("system containers only, manual %v: %d jobs, %v", c.manual, jobsOf(tr), err)
		}
	}
	tr = newTagRig(t)
	tr.start("web", "1.0.0", nil)
	if err := tr.s.UpdatesTask(tr.runner).Run(t.Context(), false); err != nil || jobsOf(tr) != 1 {
		t.Fatalf("user container: %d jobs, %v", jobsOf(tr), err)
	}
}

func TestStackRollbackFailureBlamesTheImageOnlyWhenTheOldOneDidNotStart(t *testing.T) {
	undoErr := map[string]error{
		"edited": fmt.Errorf("%w: restore edited from its versions", ErrStackChanged),
		"broken": errors.New("compose up: service web failed to start"),
	}
	var tr *tagRig
	tr = newTagRig(t, func(d *Deps) {
		d.StackManaged = func(context.Context, StackRef) error { return nil }
		d.StackRetag = func(_ context.Context, _ io.Writer, ref StackRef, service, _, _, newTag, _ string) (func(context.Context) error, error) {
			project := ref.Project
			tr.docker.mu.Lock()
			for id, c := range tr.docker.ctrs {
				if c.Config.Labels[LabelProject] == project {
					delete(tr.docker.ctrs, id)
				}
			}
			tr.docker.mu.Unlock()
			tr.start(project+"-"+service+"-1", newTag, map[string]string{LabelProject: project, LabelService: service, labelOneoff: "False"})
			return func(context.Context) error { return undoErr[project] }, nil
		}
	})
	for _, project := range []string{"edited", "broken"} {
		tr.start(project+"-web-1", "1.0.0", map[string]string{LabelProject: project, LabelService: "web", labelOneoff: "False"})
		tr.policy(project+"-web-1", "notify", FollowPatch)
	}
	tr.check()
	tr.sick[tr.ref("1.0.1")] = true
	tr.offerPull("1.0.1")
	if j := tr.update("edited-web-1"); j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "rollback failed") {
		t.Fatalf("edited during the update: %s %s", j.Status, j.Error)
	}
	if got := tr.failures(); !slices.Equal(got, []string{"1.0.1"}) {
		t.Fatalf("an unhealthy tag is not recorded because the stack was edited: %v", got)
	}
	if err := tr.s.deps.Store.Q.DeleteImageSkip(t.Context(), db.DeleteImageSkipParams{NodeID: store.LocalNode, Runtime: "docker", Repo: tr.image, Tag: "1.0.1"}); err != nil {
		t.Fatal(err)
	}
	if j := tr.update("broken-web-1"); j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "rollback failed") {
		t.Fatalf("old image does not start: %s %s", j.Status, j.Error)
	}
	if got := tr.failures(); len(got) != 0 {
		t.Fatalf("the new tag is blamed although the old one does not start either: %v", got)
	}
}

func TestTagListsStayBounded(t *testing.T) {
	tags := []string{"1.0.0", "1.0.1-" + strings.Repeat("x", 200)}
	for i := 1; i <= 3*maxNewerTags; i++ {
		tags = append(tags, "1.0."+strconv.Itoa(i), "1."+strconv.Itoa(i)+".0")
	}
	tr := newTagRig(t)
	tr.reg.mu.Lock()
	tr.reg.tags = tags
	tr.reg.mu.Unlock()
	ref, err := reference.ParseNormalizedNamed(tr.ref("1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	newer, err := tr.s.newerTags(t.Context(), ref.(reference.NamedTagged), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(newer) > 2*maxNewerTags {
		t.Fatalf("kept %d newer tags", len(newer))
	}
	if slices.ContainsFunc(newer, func(s string) bool { return len(s) > 128 }) {
		t.Fatal("an overlong tag was kept")
	}
	if !slices.Contains(newer, "1.0."+strconv.Itoa(3*maxNewerTags)) {
		t.Fatal("the newest patch was dropped")
	}
}

func TestSharedComposeProjectResolvesByWorkingDir(t *testing.T) {
	var seen []StackRef
	s := &Service{deps: Deps{
		StackManaged: func(_ context.Context, ref StackRef) error {
			seen = append(seen, ref)
			switch ref.Dir {
			case "/srv/a/index":
				return nil
			case "/srv/c/index":
				return fmt.Errorf("%w: separate stack c", ErrStackJoint)
			}
			return errors.New("not found")
		},
		StackID: func(_ context.Context, ref StackRef) (string, bool) {
			return "id-" + ref.Dir, ref.Dir == "/srv/a/index"
		},
	}}
	ref, err := reference.ParseNormalizedNamed("nginx:1.29")
	if err != nil {
		t.Fatal(err)
	}
	tagged, _ := ref.(reference.NamedTagged)
	target := func(dir string) updTarget {
		return updTarget{ref: tagged, ins: container.InspectResponse{Config: &container.Config{Labels: map[string]string{LabelProject: "index", LabelService: "web", LabelWorkdir: dir}}}}
	}
	if _, why := s.updateBlock(t.Context(), "docker", target("/srv/a/index"), []string{"sha256:1"}); why != "" {
		t.Fatalf("imported dir blocked: %s", why)
	}
	if _, why := s.updateBlock(t.Context(), "docker", target("/srv/b/index"), []string{"sha256:1"}); !strings.Contains(why, "not managed") {
		t.Fatalf("other dir of the project: %q", why)
	}
	if _, why := s.updateBlock(t.Context(), "docker", target("/srv/c/index"), []string{"sha256:1"}); !strings.Contains(why, "separate stack c") {
		t.Fatalf("unseparated stack: %q", why)
	}
	if got := s.lockFor(t.Context(), "docker", "index-web-1", StackRef{Runtime: "docker", Project: "index", Dir: "/srv/b/index"}); got == "stack:id-/srv/a/index" {
		t.Fatalf("other dir took the stack lock %s", got)
	}
	if len(seen) != 3 || seen[1].Dir != "/srv/b/index" {
		t.Fatalf("refs %+v", seen)
	}
}
