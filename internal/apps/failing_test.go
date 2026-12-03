package apps

import (
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestFailingFollowsReleases(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	key, _, err := svc.CreateKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: validSpec(), KeyID: key})
	if err != nil {
		t.Fatal(err)
	}
	release := func() db.AppRelease {
		t.Helper()
		rel, err := svc.NewRelease(ctx, a.ID, ReleaseRequest{Trigger: "manual", Actor: "test"})
		if err != nil {
			t.Fatal(err)
		}
		return rel
	}
	finish := func(rel db.AppRelease, status, msg string) {
		t.Helper()
		if err := svc.deps.Store.Q.FinishAppRelease(ctx, db.FinishAppReleaseParams{Status: status, Error: msg, FinishedAt: nullTime(store.Now()), ID: rel.ID}); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(step string, seq int) {
		t.Helper()
		got, err := svc.Failing(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if seq == 0 && len(got) != 0 || seq != 0 && (len(got) != 1 || got[0].Seq != seq || got[0].AppID != a.ID || got[0].Name != "shop") {
			t.Fatalf("%s: %+v, want seq %d", step, got, seq)
		}
	}
	prKey, _, err := svc.CreateKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pr, err := svc.Create(ctx, AppInput{Name: "shop-pr-1", Spec: validSpec(), KeyID: prKey})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.deps.Store.DB.ExecContext(ctx, "UPDATE apps SET parent_id = ? WHERE id = ?", a.ID, pr.ID); err != nil {
		t.Fatal(err)
	}
	prRel, err := svc.NewRelease(ctx, pr.ID, ReleaseRequest{Trigger: "manual", Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	finish(prRel, "failed", "preview build failed")
	expect("no releases", 0)
	r1 := release()
	expect("queued", 0)
	finish(r1, "failed", "build failed")
	expect("failed", int(r1.Seq))
	r2 := release()
	expect("a new deploy keeps the failure until it settles", int(r1.Seq))
	finish(r2, "succeeded", "")
	expect("success resolves", 0)
	r3 := release()
	finish(r3, "failed", "health check")
	expect("next failure", int(r3.Seq))
	r4 := release()
	finish(r4, "canceled", "")
	expect("cancel by the owner resolves", 0)
}
