package apps

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/go-chi/chi/v5"
	"github.com/go-git/go-git/v5/plumbing"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func (r *remoteRig) goLive(t *testing.T, commit plumbing.Hash) {
	t.Helper()
	ctx := t.Context()
	rel, err := r.svc.NewRelease(ctx, r.id, ReleaseRequest{Trigger: "manual", Actor: "t", Ref: "main", Commit: commit.String()})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.deps.Store.Q.FinishAppRelease(ctx, db.FinishAppReleaseParams{Status: "succeeded", ID: rel.ID}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.deps.Store.Q.SetAppCurrentRelease(ctx, db.SetAppCurrentReleaseParams{CurrentRelease: rel.ID, ID: r.id}); err != nil {
		t.Fatal(err)
	}
}

func (r *remoteRig) spec(t *testing.T, edit func(*AppSpec)) {
	t.Helper()
	row, err := r.svc.row(t.Context(), r.id)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := r.svc.spec(row)
	if err != nil {
		t.Fatal(err)
	}
	edit(&sp)
	raw, _ := json.Marshal(sp)
	if n, err := r.svc.deps.Store.Q.SetAppSpec(t.Context(), db.SetAppSpecParams{Spec: string(raw), UpdatedAt: nextStamp(row.UpdatedAt), ID: r.id, Base: row.UpdatedAt}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func TestDeployPlanSequence(t *testing.T) {
	r := newRemoteRig(t)
	ctx := t.Context()
	plan := func(step, ref string) *AppDeployPlan {
		t.Helper()
		p, err := r.svc.DeployPlan(ctx, r.id, ref)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if p.Builder != "railpack" || p.Port != 3000 || p.Health == "" || p.Strategy == "" {
			t.Fatalf("%s: plan %+v", step, p)
		}
		return p
	}
	head := r.commit(t, "first")
	p := plan("first deploy", "")
	if p.Current != nil || p.Downtime || p.Same || p.Health != "tcp" || p.HealthTimeout != defaultHealthTimeout || p.Target.Ref != "main" || p.Target.Commit != head.String() || p.Target.Error != "" {
		t.Fatalf("first deploy: %+v", p)
	}
	r.goLive(t, head)
	p = plan("live head", "")
	if p.Current == nil || p.Current.Commit != head.String() || !p.Same {
		t.Fatalf("live head: %+v %+v", p, p.Current)
	}
	next := r.commit(t, "second")
	p = plan("new commit", "")
	if p.Same || p.Target.Commit != next.String() || p.Current.Commit != head.String() {
		t.Fatalf("new commit: %+v", p)
	}
	r.spec(t, func(sp *AppSpec) {
		run := &sp.Run
		run.Strategy, run.Release, run.Health = "recreate", "php artisan migrate --force", "/up"
	})
	p = plan("recreate with migrations", "")
	if !p.Downtime || p.ReleaseCommand != "php artisan migrate --force" || p.Health != "/up" {
		t.Fatalf("recreate: %+v", p)
	}
	for _, st := range []string{stateGone, stateDown} {
		r.svc.live.set(r.id, st)
		if p = plan("recreate, live container "+st, ""); p.Downtime {
			t.Fatalf("%s: nothing served, yet downtime: %+v", st, p)
		}
	}
	r.svc.live.set(r.id, stateAlive)
	if _, err := r.repo.CreateTag("v2.0.0", head, nil); err != nil {
		t.Fatal(err)
	}
	if p = plan("another ref", "v2.0.0"); p.Target.Ref != "v2.0.0" || p.Target.Commit != head.String() || !p.Same {
		t.Fatalf("tag ref: %+v", p.Target)
	}
	if p = plan("full ref", "refs/tags/v2.0.0"); p.Target.Commit != head.String() || p.Target.Error != "" || p.Target.Ref != "refs/tags/v2.0.0" {
		t.Fatalf("full ref: %+v", p.Target)
	}
	if p = plan("missing ref", "nope"); p.Target.Commit != "" || !strings.Contains(p.Target.Error, "nope") {
		t.Fatalf("missing ref: %+v", p.Target)
	}
	r.source(t, func(src *AppSource) { src.Trigger, src.Branch = "tag", "v*" })
	if _, err := r.repo.CreateTag("v2.1.0", next, nil); err != nil {
		t.Fatal(err)
	}
	if p = plan("tag trigger", ""); p.Target.Ref != "v2.1.0" || p.Target.Commit != next.String() {
		t.Fatalf("tag trigger: %+v", p.Target)
	}
	if err := r.repo.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("release"), head)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.repo.CreateTag("release", next, nil); err != nil {
		t.Fatal(err)
	}
	if p = plan("tag trigger, ref is a branch and a tag", "release"); p.Target.Commit != next.String() {
		t.Fatalf("tag trigger takes the tag like the clone does: %+v", p.Target)
	}
	r.source(t, func(src *AppSource) { src.Trigger, src.Branch = "branch", "main" })
	if p = plan("branch trigger, ref is a branch and a tag", "release"); p.Target.Commit != head.String() {
		t.Fatalf("branch trigger takes the branch: %+v", p.Target)
	}
	r.source(t, func(src *AppSource) { src.Trigger, src.Branch, src.URL = "branch", "main", r.dir+"-gone" })
	if p = plan("repository gone", ""); p.Target.Commit != "" || p.Target.Error == "" || p.Current == nil {
		t.Fatalf("repository gone: %+v", p)
	}
	if _, err := r.svc.NewRelease(ctx, r.id, ReleaseRequest{Trigger: "manual", Actor: "t"}); err != nil {
		t.Fatal(err)
	}
	if p = plan("queued release", ""); p.Pending == nil || p.Pending.Ref != "main" {
		t.Fatalf("queued: %+v", p.Pending)
	}
	for _, c := range []struct {
		image string
		same  bool
	}{{"ghcr.io/acme/shop:1", false}, {"ghcr.io/acme/shop@sha256:" + strings.Repeat("a", 64), true}} {
		r.spec(t, func(sp *AppSpec) { sp.Build = AppBuild{Builder: BuilderImage, Image: c.image} })
		r.goLive(t, head)
		p, err := r.svc.DeployPlan(ctx, r.id, "")
		if err != nil {
			t.Fatal(err)
		}
		if p.Target.Image != c.image || p.Current == nil || p.Current.Ref != c.image || p.Same != c.same {
			t.Fatalf("image %s: same %v, target %+v", c.image, p.Same, p.Target)
		}
	}
	r.spec(t, func(sp *AppSpec) { sp.Run.Port, sp.Run.Health, sp.Run.HealthTimeout = 0, "", 60 })
	if p, err := r.svc.DeployPlan(ctx, r.id, ""); err != nil || p.Health != "" || p.HealthTimeout != 0 {
		t.Fatalf("no port, no health wait: %+v %v", p, err)
	}
}

func TestDeployDryRunStartsNothing(t *testing.T) {
	r := newRemoteRig(t)
	head := r.commit(t, "first")
	scopes := []string{"*", auth.ScopeSudo}
	mux := chi.NewMux()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			pr := &auth.Principal{Source: auth.SourceToken, Actor: "t", Scopes: scopes}
			next.ServeHTTP(w, req.WithContext(auth.WithPrincipal(req.Context(), pr)))
		})
	})
	tapi := humatest.Wrap(t, humachi.New(mux, huma.DefaultConfig("t", "1")))
	Register(api.NewRegistry(tapi, audit.NewRecorder(r.svc.deps.Store)), r.svc, r.svc.runner)
	count := func() int {
		rels, err := r.svc.deps.Store.Q.ListAppReleases(t.Context(), db.ListAppReleasesParams{AppID: r.id, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		list, err := r.svc.runner.List(t.Context(), jobs.ListFilter{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		return len(rels) + len(list)
	}
	res := tapi.Post("/apps/" + r.id + "/deploy?dry_run=true")
	var out struct {
		JobID  string         `json:"job_id"`
		Status string         `json:"status"`
		Plan   *AppDeployPlan `json:"plan"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || res.Code != http.StatusAccepted {
		t.Fatalf("dry run %d: %s", res.Code, res.Body)
	}
	if out.JobID != "" || out.Status != "dry_run" || out.Plan == nil || out.Plan.Target.Commit != head.String() || count() != 0 {
		t.Fatalf("dry run started something: %+v, %d rows", out, count())
	}
	if res := tapi.Post("/apps/"+r.id+"/deploy?dry_run=true", map[string]any{"ref": "bad ref"}); res.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid ref: %d %s", res.Code, res.Body)
	}
	scopes = []string{"*"}
	if res := tapi.Post("/apps/"+r.id+"/deploy?dry_run=true", map[string]any{"ref": "main"}); res.Code != http.StatusForbidden {
		t.Fatalf("another ref without sudo: %d %s", res.Code, res.Body)
	}
	scopes = []string{"*", auth.ScopeSudo}
	if res := tapi.Post("/apps/" + r.id + "/deploy"); res.Code != http.StatusAccepted || count() != 2 {
		t.Fatalf("real deploy: %d %s, %d rows", res.Code, res.Body, count())
	}
}
