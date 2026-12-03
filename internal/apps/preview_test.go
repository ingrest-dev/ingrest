package apps

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func ghPullBody(action string, n int, headRepo string) []byte {
	b, _ := json.Marshal(map[string]any{
		"action": action, "number": n,
		"pull_request": map[string]any{
			"title": "Add cart", "html_url": "https://github.com/acme/shop/pull/7", "user": map[string]any{"login": "ann"},
			"head": map[string]any{"ref": "feature/cart", "sha": "1111111111111111111111111111111111111111", "repo": map[string]any{"full_name": headRepo}},
			"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "acme/shop"}},
		},
	})
	return b
}

func TestParsePullEvent(t *testing.T) {
	ev, err := parsePullEvent("pull_request", ghPullBody("synchronize", 7, "acme/shop"))
	if err != nil || ev.Action != "update" || ev.Ref != "feature/cart" || ev.Fork || ev.Author != "ann" || ev.SHA == "" || ev.Base != "main" {
		t.Fatalf("github %+v %v", ev, err)
	}
	ev, err = parsePullEvent("pull_request", ghPullBody("opened", 7, "eve/shop"))
	if err != nil || ev.Action != "open" || !ev.Fork || ev.Ref != "refs/pull/7/head" {
		t.Fatalf("fork %+v %v", ev, err)
	}
	gl, _ := json.Marshal(map[string]any{
		"object_kind": "merge_request", "user": map[string]any{"username": "bob"},
		"object_attributes": map[string]any{
			"iid": 3, "action": "update", "title": "Fix", "url": "https://gitlab.com/acme/shop/-/merge_requests/3", "source_branch": "fix", "target_branch": "main",
			"source_project_id": 1, "target_project_id": 1, "oldrev": "aaa", "last_commit": map[string]any{"id": "2222222"},
		},
	})
	ev, err = parsePullEvent("merge request hook", gl)
	if err != nil || ev.Action != "update" || ev.Number != 3 || ev.Ref != "fix" || ev.SHA != "2222222" || ev.Author != "bob" {
		t.Fatalf("gitlab %+v %v", ev, err)
	}
	bad := ghPullBody("opened", 7, "acme/shop")
	bad = bytes.Replace(bad, []byte("feature/cart"), []byte("a..b"), 1)
	if _, err := parsePullEvent("pull_request", bad); err == nil {
		t.Fatal("bad ref accepted")
	}
	if got := previewName(strings.Repeat("a", 39), 1234); len(got) != 40 || !strings.HasSuffix(got, "-pr-1234") {
		t.Fatalf("name %q", got)
	}
}

func TestPreviewLifecycle(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	keyID, _, _ := svc.CreateKey(ctx)
	sp := validSpec()
	sp.Preview = &AppPreview{Enabled: true, Domain: "Preview.Example.com", Limit: 1}
	secretVal := "v"
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: sp, KeyID: keyID, Env: []AppEnvInput{{Key: "API", Value: &secretVal}}})
	if err != nil {
		t.Fatal(err)
	}
	if a.Spec.Preview.Domain != "preview.example.com" || a.Spec.Preview.Days != defaultPreviewDays {
		t.Fatalf("preview spec %+v", a.Spec.Preview)
	}
	secret, _ := svc.WebhookSecret(ctx, a.ID)
	hook := func(event string, b []byte) (*HookResult, error) {
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, WebhookPath+a.ID, bytes.NewReader(b))
		r.Header.Set("X-GitHub-Event", event)
		r.Header.Set("X-Hub-Signature-256", "sha256="+sign(secret, b))
		return svc.Webhook(ctx, a.ID, r, b)
	}
	res, err := hook("pull_request", ghPullBody("opened", 7, "eve/shop"))
	if err != nil || res.Status != "ignored" {
		t.Fatalf("fork %+v %v", res, err)
	}
	res, err = hook("pull_request", ghPullBody("opened", 7, "acme/shop"))
	if err != nil || res.Status != "queued" || res.App == a.ID || res.Release == "" {
		t.Fatalf("open %+v %v", res, err)
	}
	p, err := svc.Get(ctx, res.App)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "shop-pr-7" || p.ParentID != a.ID || p.Preview == nil || p.Preview.Domain != "shop-pr-7.preview.example.com" || p.Spec.Run.Domain != p.Preview.Domain ||
		p.Spec.Run.Strategy != "recreate" || p.Spec.Source.Branch != "feature/cart" || p.Spec.Preview != nil || p.WebhookURL != "" || p.Latest.Ref != "feature/cart" {
		t.Fatalf("preview %+v", p)
	}
	row, _ := svc.row(ctx, p.ID)
	src, psp, err := svc.source(ctx, row)
	if err != nil || src.ID != a.ID || psp.Run.Domain != p.Preview.Domain {
		t.Fatalf("source %v %+v", err, psp)
	}
	if env, err := svc.env(src); err != nil || len(env) != 1 {
		t.Fatalf("env %v %v", env, err)
	}
	if _, err := svc.Update(ctx, p.ID, AppInput{Spec: validSpec()}); err == nil {
		t.Fatal("preview update accepted")
	}
	res, err = hook("pull_request", ghPullBody("synchronize", 7, "acme/shop"))
	if err != nil || res.Status != "ignored" || res.App != p.ID {
		t.Fatalf("redelivery %+v %v", res, err)
	}
	moved := bytes.ReplaceAll(ghPullBody("synchronize", 7, "acme/shop"), []byte("1111111111"), []byte("2222222222"))
	if err := svc.deps.Store.Q.StartAppRelease(ctx, db.StartAppReleaseParams{Status: "building", StartedAt: nullTime(store.Now()), ID: p.Latest.ID}); err != nil {
		t.Fatal(err)
	}
	res, err = hook("pull_request", moved)
	if err != nil || res.Status != "queued" || res.App != p.ID {
		t.Fatalf("sync %+v %v", res, err)
	}
	res, err = hook("pull_request", ghPullBody("opened", 8, "acme/shop"))
	if err != nil || res.Status != "ignored" || !strings.Contains(res.Reason, "limit") {
		t.Fatalf("limit %+v %v", res, err)
	}
	res, err = hook("pull_request", ghPullBody("closed", 7, "acme/shop"))
	if err != nil || !res.Remove || res.App != p.ID {
		t.Fatalf("close %+v %v", res, err)
	}
	res, err = hook("pull_request", ghPullBody("closed", 9, "acme/shop"))
	if err != nil || res.Status != "ignored" {
		t.Fatalf("close unknown %+v %v", res, err)
	}
	info := *p.Preview
	info.ExpiresAt = store.Now().Add(-time.Hour)
	stamp := func() time.Time {
		t.Helper()
		r, err := svc.row(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		return r.UpdatedAt
	}
	for i := range 3 {
		before := stamp()
		if err := svc.savePreview(ctx, p.ID, sp, func(db.App, *PreviewInfo) *PreviewInfo { return &info }); err != nil {
			t.Fatal(err)
		}
		if after := stamp(); !after.After(before) {
			t.Fatalf("save %d: updated_at %v did not move past %v", i, after, before)
		}
	}
	stale, err := svc.row(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range []string{"first", "second"} {
		if err := svc.setPreviewComment(ctx, p.ID, c); err != nil {
			t.Fatal(err)
		}
		info.Title = fmt.Sprintf("title %d", i)
		if err := svc.savePreview(ctx, p.ID, sp, func(db.App, *PreviewInfo) *PreviewInfo { return &info }); err != nil {
			t.Fatal(err)
		}
		r, err := svc.row(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got := previewOf(r); got == nil || got.Comment != "" && got.Comment != c || got.Title != info.Title {
			t.Fatalf("step %d: preview %+v", i, got)
		}
		if err := svc.setPreviewComment(ctx, p.ID, c); err != nil {
			t.Fatal(err)
		}
		r, _ = svc.row(ctx, p.ID)
		if got := previewOf(r); got.Comment != c || got.Title != info.Title {
			t.Fatalf("step %d: comment write lost the preview: %+v", i, got)
		}
	}
	calls := 0
	err = svc.savePreview(ctx, p.ID, sp, func(_ db.App, old *PreviewInfo) *PreviewInfo {
		calls++
		if calls == 1 {
			r, _ := svc.row(ctx, p.ID)
			moved := *previewOf(r)
			moved.Comment = "written meanwhile"
			meta, _ := json.Marshal(moved)
			if n, err := svc.deps.Store.Q.SetAppPreview(ctx, db.SetAppPreviewParams{Spec: r.Spec, Preview: string(meta), UpdatedAt: nextStamp(r.UpdatedAt), ID: p.ID, Base: r.UpdatedAt}); err != nil || n != 1 {
				t.Fatalf("concurrent write: %d %v", n, err)
			}
		}
		next := info
		next.Comment = old.Comment
		return &next
	})
	if r, _ := svc.row(ctx, p.ID); err != nil || calls != 2 || previewOf(r).Comment != "written meanwhile" {
		t.Fatalf("a retried save did not start from the fresh row: calls %d, %+v, %v", calls, previewOf(r), err)
	}
	if n, err := svc.deps.Store.Q.SetAppPreview(ctx, db.SetAppPreviewParams{Spec: stale.Spec, Preview: stale.Preview, UpdatedAt: nextStamp(stale.UpdatedAt), ID: p.ID, Base: stale.UpdatedAt}); err != nil || n != 0 {
		t.Fatalf("a write over a stale row went through: %d %v", n, err)
	}
	rows, err := svc.deps.Store.Q.ListAllPreviewApps(ctx, store.LocalNode)
	if err != nil || len(rows) != 1 || previewOf(rows[0]).ExpiresAt.After(store.Now()) {
		t.Fatalf("expired rows %v %v", rows, err)
	}
	if _, err := svc.deps.Store.Q.GetPreviewApp(ctx, db.GetPreviewAppParams{ParentID: a.ID, PreviewNumber: 7}); err != nil {
		t.Fatal(err)
	}
	r, _ := svc.row(ctx, p.ID)
	if n, err := svc.deps.Store.Q.SetAppPreview(ctx, db.SetAppPreviewParams{Spec: r.Spec, Preview: "{damaged", UpdatedAt: nextStamp(r.UpdatedAt), ID: p.ID, Base: r.UpdatedAt}); err != nil || n != 1 {
		t.Fatalf("damage preview: %d %v", n, err)
	}
	if _, err := hook("pull_request", bytes.ReplaceAll(ghPullBody("synchronize", 7, "acme/shop"), []byte("1111111111"), []byte("3333333333"))); err != nil {
		t.Fatal(err)
	}
	r, _ = svc.row(ctx, p.ID)
	if got, err := svc.spec(r); previewOf(r) == nil || previewOf(r).Domain != p.Preview.Domain || previewOf(r).Address != p.Preview.Address || err != nil || got.Run.Domain != p.Preview.Domain {
		t.Fatalf("a damaged preview lost its domain: %+v %+v %v", previewOf(r), got.Run, err)
	}
	movedSp, err := svc.spec(r)
	if err != nil {
		t.Fatal(err)
	}
	movedSp.Run.Domain = "kept-pr-7.old.example.test"
	movedSpec, err := json.Marshal(movedSp)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := svc.deps.Store.Q.SetAppPreview(ctx, db.SetAppPreviewParams{Spec: string(movedSpec), Preview: "{damaged", UpdatedAt: nextStamp(r.UpdatedAt), ID: p.ID, Base: r.UpdatedAt}); err != nil || n != 1 {
		t.Fatalf("damage preview: %d %v", n, err)
	}
	if _, err := hook("pull_request", bytes.ReplaceAll(ghPullBody("synchronize", 7, "acme/shop"), []byte("1111111111"), []byte("4444444444"))); err != nil {
		t.Fatal(err)
	}
	r, _ = svc.row(ctx, p.ID)
	movedAddress := strings.SplitN(p.Preview.Address, "://", 2)[0] + "://" + movedSp.Run.Domain
	if got, err := svc.spec(r); previewOf(r) == nil || previewOf(r).Domain != movedSp.Run.Domain || previewOf(r).Address != movedAddress || err != nil || got.Run.Domain != movedSp.Run.Domain {
		t.Fatalf("a damaged preview did not keep the domain of its spec: %+v %+v %v", previewOf(r), got.Run, err)
	}
	for i, damage := range []struct{ spec, preview string }{{"{damaged", "{damaged"}, {string(movedSpec), `{"number":7}`}} {
		if n, err := svc.deps.Store.Q.SetAppPreview(ctx, db.SetAppPreviewParams{Spec: damage.spec, Preview: damage.preview, UpdatedAt: nextStamp(r.UpdatedAt), ID: p.ID, Base: r.UpdatedAt}); err != nil || n != 1 {
			t.Fatalf("damage %d: %d %v", i, n, err)
		}
		sha := []byte(fmt.Sprintf("55555555%02d", i))
		if _, err := hook("pull_request", bytes.ReplaceAll(ghPullBody("synchronize", 7, "acme/shop"), []byte("1111111111"), sha)); err != nil {
			t.Fatal(err)
		}
		r, _ = svc.row(ctx, p.ID)
		want, wantAddress := p.Preview.Domain, p.Preview.Address
		if i == 1 {
			want, wantAddress = movedSp.Run.Domain, movedAddress
		}
		if got, err := svc.spec(r); previewOf(r) == nil || previewOf(r).Domain != want || previewOf(r).Address != wantAddress || err != nil || got.Run.Domain != want {
			t.Fatalf("damage %d: the preview domain was not recovered: %+v %+v %v", i, previewOf(r), got.Run, err)
		}
	}
	var fe *fielderr.Error
	bad := validSpec()
	bad.Preview = &AppPreview{Enabled: true}
	if err := bad.normalize(); !errors.As(err, &fe) || fe.Field != "spec.preview.domain" {
		t.Fatalf("domain required: %v", err)
	}
}

func TestCheckoutPullRef(t *testing.T) {
	dir, _ := testRepo(t)
	repo, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	wt, _ := repo.Worktree()
	if err := os.WriteFile(filepath.Join(dir, "web", "index.html"), []byte("pr"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("web/index.html"); err != nil {
		t.Fatal(err)
	}
	h, err := wt.Commit("feat: pr change", &git.CommitOptions{Author: &object.Signature{Name: "Eve", When: time.Now()}})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Storer.SetReference(plumbing.NewHashReference("refs/pull/7/head", h)); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "src")
	c, err := Checkout(t.Context(), out, AppSource{URL: dir, Auth: "none", Trigger: "manual"}, "refs/pull/7/head", &Credentials{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.SHA != h.String() || c.Author != "Eve" {
		t.Fatalf("commit %+v", c)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "web", "index.html")); string(b) != "pr" {
		t.Fatalf("content %q", b)
	}
	if _, err := os.Stat(filepath.Join(out, ".git")); !os.IsNotExist(err) {
		t.Fatal(".git was kept")
	}
}
