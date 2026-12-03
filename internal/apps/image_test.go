package apps

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/distribution/reference"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func imageSpec(sp *AppSpec) {
	sp.Build = AppBuild{Builder: BuilderImage, Image: "ghcr.io/acme/shop:1"}
}

func digestOf(c string) string { return strings.Repeat(c, 64) }

func (r *deployRig) hook(t *testing.T) (*HookResult, *db.AppRelease) {
	t.Helper()
	res, err := r.svc.dispatchHook(t.Context(), r.row(t), "push", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "queued" {
		return res, nil
	}
	job, err := r.svc.submitDeploy(t.Context(), r.app.ID, res.Release, "webhook")
	if err != nil {
		t.Fatal(err)
	}
	r.wait(t, job)
	rel, err := r.svc.deps.Store.Q.GetAppRelease(t.Context(), res.Release)
	if err != nil {
		t.Fatal(err)
	}
	return res, &rel
}

func (r *deployRig) manual(t *testing.T) db.AppRelease {
	t.Helper()
	rel, err := r.svc.NewRelease(t.Context(), r.app.ID, ReleaseRequest{Trigger: "manual", Actor: "t"})
	if err != nil {
		t.Fatal(err)
	}
	job, err := r.svc.submitDeploy(t.Context(), r.app.ID, rel.ID, "t")
	if err != nil {
		t.Fatal(err)
	}
	r.wait(t, job)
	out, err := r.svc.deps.Store.Q.GetAppRelease(t.Context(), rel.ID)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (r *deployRig) live(t *testing.T) db.AppRelease {
	t.Helper()
	rel, err := r.svc.deps.Store.Q.GetAppRelease(t.Context(), r.row(t).CurrentRelease)
	if err != nil {
		t.Fatal(err)
	}
	return rel
}

func TestImageBuilderEditSequence(t *testing.T) {
	r := newDeployRig(t, imageSpec)
	ctx := t.Context()
	d := r.docker
	d.remote = digestOf("1")

	first := r.manual(t)
	r.invariants(t, "first deploy")
	if first.Status != "succeeded" || first.CommitSha != digestOf("1") || first.Ref != "ghcr.io/acme/shop:1" {
		t.Fatalf("first release %+v", first)
	}
	if first.Image != "ingrest-app/shop:"+strconv.FormatInt(first.Seq, 10)+"-1111111" || !slices.Contains(d.tags, "docker.io/ingrest-app/shop:"+strconv.FormatInt(first.Seq, 10)+"-1111111") {
		t.Fatalf("image %q, tags %v", first.Image, d.tags)
	}
	if got := d.pulls; len(got) != 1 || got[0] != "ghcr.io/acme/shop:1" {
		t.Fatalf("pulls %v", got)
	}
	if len(d.refs) != 0 || !slices.Contains(d.untagged, "ghcr.io/acme/shop:1") || !slices.Contains(d.untagged, "ghcr.io/acme/shop@sha256:"+digestOf("1")) {
		t.Fatalf("pull refs left behind: refs %v untagged %v", d.refs, d.untagged)
	}

	d.remote = digestOf("9")
	if res, err := r.svc.dispatchHook(ctx, r.row(t), "ping", nil); err != nil || res.Status != "ok" || len(d.pulls) != 1 {
		t.Fatalf("ping: %+v %v, pulls %v", res, err, d.pulls)
	}
	d.remote = digestOf("1")

	res, rel := r.hook(t)
	r.invariants(t, "same digest")
	if res.Status != "ignored" || rel != nil || len(d.pulls) != 1 {
		t.Fatalf("same digest: %+v, pulls %v", res, d.pulls)
	}

	d.remote = digestOf("2")
	res, rel = r.hook(t)
	r.invariants(t, "new digest")
	if res.Status != "queued" || rel.Status != "succeeded" || rel.CommitSha != digestOf("2") {
		t.Fatalf("new digest: %+v %+v", res, rel)
	}
	if last := d.pulls[len(d.pulls)-1]; last != "ghcr.io/acme/shop@sha256:"+digestOf("2") {
		t.Fatalf("webhook pull not pinned: %s", last)
	}
	if r.live(t).ID != rel.ID {
		t.Fatal("new digest is not live")
	}

	pulls := len(d.pulls)
	back, err := r.svc.NewRelease(ctx, r.app.ID, ReleaseRequest{Trigger: "manual", Actor: "t", From: first.ID})
	if err != nil {
		t.Fatal(err)
	}
	job, err := r.svc.submitDeploy(ctx, r.app.ID, back.ID, "t")
	if err != nil {
		t.Fatal(err)
	}
	r.wait(t, job)
	r.invariants(t, "rollback")
	if len(d.pulls) != pulls || r.live(t).Image != first.Image {
		t.Fatalf("rollback pulled again or did not restore: pulls %v live %s", d.pulls, r.live(t).Image)
	}

	a, err := r.svc.Get(ctx, r.app.ID)
	if err != nil {
		t.Fatal(err)
	}
	sp := a.Spec
	sp.Build.Image = "ghcr.io/acme/shop:2"
	if _, err := r.svc.Update(ctx, r.app.ID, AppInput{Spec: sp}); err != nil {
		t.Fatal(err)
	}
	d.remote = digestOf("3")
	d.refs["ghcr.io/acme/shop:2"] = true
	two := r.manual(t)
	r.invariants(t, "new tag")
	if two.Status != "succeeded" || two.Ref != "ghcr.io/acme/shop:2" || two.CommitSha != digestOf("3") {
		t.Fatalf("new tag release %+v", two)
	}
	if !d.refs["ghcr.io/acme/shop:2"] || d.refs["ghcr.io/acme/shop@sha256:"+digestOf("3")] {
		t.Fatalf("own tag removed or pull digest kept: %v", d.refs)
	}
	delete(d.refs, "ghcr.io/acme/shop:2")

	d.remote = digestOf("5")
	res, err = r.svc.dispatchHook(ctx, r.row(t), EventDeploy, nil)
	if err != nil || res.Status != "queued" {
		t.Fatalf("queue before image change: %+v %v", res, err)
	}
	sp.Build.Image = "ghcr.io/acme/shop:3"
	if _, err := r.svc.Update(ctx, r.app.ID, AppInput{Spec: sp}); err != nil {
		t.Fatal(err)
	}
	d.remote = digestOf("6")
	job, err = r.svc.submitDeploy(ctx, r.app.ID, res.Release, "webhook")
	if err != nil {
		t.Fatal(err)
	}
	r.wait(t, job)
	r.invariants(t, "image changed while queued")
	stale, err := r.svc.deps.Store.Q.GetAppRelease(ctx, res.Release)
	if err != nil {
		t.Fatal(err)
	}
	if last := d.pulls[len(d.pulls)-1]; last != "ghcr.io/acme/shop:3" || stale.Ref != "ghcr.io/acme/shop:3" || stale.CommitSha != digestOf("6") || stale.Status != "succeeded" {
		t.Fatalf("stale pin: pull %s release %+v", last, stale)
	}
	two = stale

	d.pullErr = "manifest unknown"
	broken := r.manual(t)
	r.invariants(t, "failed pull")
	if broken.Status != "failed" || !strings.Contains(broken.Error, "manifest unknown") || r.live(t).ID != two.ID {
		t.Fatalf("failed pull: %+v, live %s", broken, r.live(t).ID)
	}
	d.pullErr = ""

	sp.Source.Trigger = "manual"
	if _, err := r.svc.Update(ctx, r.app.ID, AppInput{Spec: sp}); err != nil {
		t.Fatal(err)
	}
	d.remote = digestOf("4")
	if res, _ := r.hook(t); res.Status != "ignored" {
		t.Fatalf("manual trigger: %+v", res)
	}
	r.invariants(t, "manual trigger")
}

func TestImageBuilderNormalize(t *testing.T) {
	sp := validSpec()
	sp.Source = AppSource{URL: "git@github.com:acme/shop.git", Root: "web", Trigger: "branch", Branch: "dev"}
	sp.Build = AppBuild{Builder: BuilderImage, Image: " nginx ", Dockerfile: "Dockerfile", Command: "make"}
	sp.Preview = &AppPreview{Domain: "pr.example.com"}
	if err := sp.normalize(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sp.Build, AppBuild{Builder: BuilderImage, Image: "nginx:latest"}) {
		t.Fatalf("build %+v", sp.Build)
	}
	if !reflect.DeepEqual(sp.Source, AppSource{Provider: "git", Auth: "none", Trigger: "webhook"}) || sp.Preview != nil {
		t.Fatalf("source %+v preview %+v", sp.Source, sp.Preview)
	}
	for _, bad := range []string{"", "Bad Image", "nginx@sha256:" + digestOf("a")} {
		sp.Build = AppBuild{Builder: BuilderImage, Image: bad}
		if err := sp.normalize(); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	sp.Build = AppBuild{Builder: BuilderImage, Image: "nginx"}
	sp.Source.Trigger = "manual"
	if err := sp.normalize(); err != nil || sp.Source.Trigger != "manual" {
		t.Fatalf("manual: %v %+v", err, sp.Source)
	}
}

func TestPulledDigest(t *testing.T) {
	named, err := reference.ParseNormalizedNamed("ghcr.io/acme/shop:1")
	if err != nil {
		t.Fatal(err)
	}
	a, b := digestOf("a"), digestOf("b")
	digests := []string{"ghcr.io/acme/shop@sha256:" + a, "ghcr.io/acme/shop@sha256:" + b, "ghcr.io/other/shop@sha256:" + digestOf("c")}
	cases := []struct {
		name, streamed, pin string
		repo                []string
		want                string
	}{
		{"stream wins over the first repo digest", b, "", digests, b},
		{"pin found in repo digests", "", b, digests, b},
		{"pin missing", "", digestOf("d"), digests, ""},
		{"pin of another repository", "", digestOf("c"), digests, ""},
		{"single repo digest", "", "", digests[:1], a},
		{"ambiguous without stream", "", "", digests, ""},
		{"none", "", "", nil, ""},
	}
	for _, c := range cases {
		got, err := pulledDigest(named, c.repo, c.streamed, c.pin)
		if got != c.want || (c.want == "") != (err != nil) {
			t.Errorf("%s: %q %v", c.name, got, err)
		}
	}
}

func TestSwitchToImageDropsCredentials(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	keyID, _, _ := svc.CreateKey(ctx)
	tok := "status-token"
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: validSpec(), KeyID: keyID, Token: &tok})
	if err != nil {
		t.Fatal(err)
	}
	if a.DeployKey == "" || !a.HasToken {
		t.Fatalf("git app %+v", a)
	}
	sp := a.Spec
	sp.Build = AppBuild{Builder: BuilderImage, Image: "ghcr.io/acme/shop:1"}
	b, err := svc.Update(ctx, a.ID, AppInput{Spec: sp})
	if err != nil {
		t.Fatal(err)
	}
	if b.DeployKey != "" || b.HasToken {
		t.Fatalf("image app keeps git credentials: key %q token %v", b.DeployKey, b.HasToken)
	}
	if _, err := svc.deps.Store.Q.GetAppKey(ctx, keyID); err == nil {
		t.Fatal("unlinked deploy key not deleted")
	}
	back := validSpec()
	if _, err := svc.Update(ctx, a.ID, AppInput{Spec: back}); err == nil {
		t.Fatal("back to git with the deleted key")
	}
	key2, _, _ := svc.CreateKey(ctx)
	c, err := svc.Update(ctx, a.ID, AppInput{Spec: back, KeyID: key2})
	if err != nil || c.DeployKey == "" {
		t.Fatalf("back to git: %+v %v", c, err)
	}
	sp = c.Spec
	sp.Source.URL, sp.Source.Auth = "https://github.com/acme/shop.git", "none"
	d, err := svc.Update(ctx, a.ID, AppInput{Spec: sp})
	if err != nil || d.DeployKey != "" {
		t.Fatalf("public source keeps the key: %+v %v", d, err)
	}
}
