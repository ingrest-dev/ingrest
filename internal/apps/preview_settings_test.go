package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func pullInto(action string, n int, base, sha string) []byte {
	b := ghPullBody(action, n, "acme/shop")
	b = bytes.Replace(b, []byte(`"ref":"main"`), []byte(`"ref":"`+base+`"`), 1)
	return bytes.ReplaceAll(b, []byte("1111111111111111111111111111111111111111"), []byte(sha))
}

func TestPreviewBaseBranchSequence(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	keyID, _, _ := svc.CreateKey(ctx)
	sp := validSpec()
	sp.Preview = &AppPreview{Enabled: true, Domain: "preview.example.com", Branches: []string{" main ", "release/*", "main", ""}}
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: sp, KeyID: keyID})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.Spec.Preview.Branches, []string{"main", "release/*"}) {
		t.Fatalf("branches %v", a.Spec.Preview.Branches)
	}
	parent, _ := svc.row(ctx, a.ID)
	pull := func(action string, n int, base, sha string) *HookResult {
		t.Helper()
		ev, err := parsePullEvent("pull_request", pullInto(action, n, base, sha))
		if err != nil {
			t.Fatal(err)
		}
		res, err := svc.handlePull(ctx, parent, ev, "webhook")
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	sha := func(c string) string { return strings.Repeat(c, 40) }
	steps := []struct {
		name, action string
		n            int
		base, sha    string
		want         string
	}{
		{"into main", "opened", 1, "main", sha("a"), "queued"},
		{"into a release branch", "opened", 2, "release/1.2", sha("b"), "queued"},
		{"into dev", "opened", 3, "dev", sha("c"), "ignored"},
		{"dev again on push", "synchronize", 3, "dev", sha("d"), "ignored"},
		{"existing preview after its base moved to dev", "synchronize", 1, "dev", sha("e"), "queued"},
	}
	for i, s := range steps {
		res := pull(s.action, s.n, s.base, s.sha)
		coalesced := s.want == "queued" && strings.Contains(res.Reason, "deploys the newest commit")
		if res.Status != s.want && !coalesced {
			t.Fatalf("step %d %s: %+v", i, s.name, res)
		}
		if s.want == "ignored" && (!strings.Contains(res.Reason, "into "+s.base) || !res.Retry) {
			t.Fatalf("step %d %s: reason %q retry %v", i, s.name, res.Reason, res.Retry)
		}
	}
	list, _ := svc.deps.Store.Q.ListPreviewApps(ctx, a.ID)
	if len(list) != 2 {
		t.Fatalf("previews %d", len(list))
	}
	for i, bad := range []string{"a..b", "[", "-x"} {
		sp := validSpec()
		sp.Preview = &AppPreview{Enabled: true, Domain: "p.example.com", Branches: []string{"ok", bad}}
		var fe *fielderr.Error
		if err := sp.normalize(); !errors.As(err, &fe) || fe.Field != "spec.preview.branches[1]" {
			t.Fatalf("bad %d %q: %v", i, bad, err)
		}
	}
}

func TestPreviewEnvSequence(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	keyID, _, _ := svc.CreateKey(ctx)
	v := func(s string) *string { return &s }
	on, off := true, false
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: validSpec(), KeyID: keyID, Env: []AppEnvInput{
		{Key: "PLAIN", Value: v("1")},
		{Key: "TOKEN", Value: v("s"), Secret: true},
		{Key: "DATABASE_URL", Value: v("postgres://x")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	passed := func() []string {
		t.Helper()
		row, _ := svc.row(ctx, a.ID)
		env, err := svc.env(row)
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, e := range previewEnv(env, &AppPreview{Database: true}, func(string, ...any) {}) {
			keys = append(keys, e.Key)
		}
		return keys
	}
	shown := func() map[string]bool {
		got, err := svc.Get(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, e := range got.Env {
			m[e.Key] = e.Preview
		}
		return m
	}
	steps := []struct {
		name string
		env  []AppEnvInput
		want []string
	}{
		{"defaults: plain yes, secret no", nil, []string{"PLAIN", "DATABASE_URL"}},
		{"secret turned on", []AppEnvInput{{Key: "PLAIN"}, {Key: "TOKEN", Secret: true, Preview: &on}, {Key: "DATABASE_URL"}}, []string{"PLAIN", "TOKEN", "DATABASE_URL"}},
		{"omitted flags keep the choice", []AppEnvInput{{Key: "PLAIN"}, {Key: "TOKEN", Secret: true}, {Key: "DATABASE_URL"}}, []string{"PLAIN", "TOKEN", "DATABASE_URL"}},
		{"plain turned off", []AppEnvInput{{Key: "PLAIN", Preview: &off}, {Key: "TOKEN", Secret: true}, {Key: "DATABASE_URL"}}, []string{"TOKEN", "DATABASE_URL"}},
		{"secret value rotated keeps the flag", []AppEnvInput{{Key: "PLAIN"}, {Key: "TOKEN", Value: v("t"), Secret: true}, {Key: "DATABASE_URL"}}, []string{"TOKEN", "DATABASE_URL"}},
		{"renamed variable starts from defaults", []AppEnvInput{{Key: "PLAIN"}, {Key: "TOKEN2", Value: v("t"), Secret: true}, {Key: "DATABASE_URL"}}, []string{"DATABASE_URL"}},
	}
	for i, s := range steps {
		if s.env != nil {
			if _, err := svc.Update(ctx, a.ID, AppInput{Spec: validSpec(), Env: s.env}); err != nil {
				t.Fatalf("step %d %s: %v", i, s.name, err)
			}
		}
		if got := passed(); !slices.Equal(got, s.want) {
			t.Fatalf("step %d %s: passed %v", i, s.name, got)
		}
		for k, p := range shown() {
			if p != slices.Contains(s.want, k) {
				t.Fatalf("step %d %s: %s shown as preview=%v", i, s.name, k, p)
			}
		}
	}
	var logged []string
	env := []EnvVar{{Key: "DATABASE_URL", Value: "x"}, {Key: "S", Secret: true}, {Key: "P"}}
	out := previewEnv(env, &AppPreview{}, func(f string, a ...any) { logged = append(logged, f) })
	if len(out) != 1 || out[0].Key != "P" || len(logged) != 2 {
		t.Fatalf("no database: %v %v", out, logged)
	}
}

type accessCalls struct {
	mu    sync.Mutex
	calls map[string]SiteAccess
}

func (c *accessCalls) set(_ context.Context, siteID string, acc SiteAccess, _ string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls[siteID] = acc
	return nil
}

func TestPreviewAccessSequence(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	calls := &accessCalls{calls: map[string]SiteAccess{}}
	svc.deps.SiteAccess = calls.set
	keyID, _, _ := svc.CreateKey(ctx)
	spec := func(allow []string, password bool) AppSpec {
		sp := validSpec()
		sp.Preview = &AppPreview{Enabled: true, Domain: "preview.example.com", Allow: allow, Password: password}
		return sp
	}
	v := func(s string) *string { return &s }
	if _, err := svc.Create(ctx, AppInput{Name: "shop", Spec: spec(nil, true), KeyID: keyID}); err == nil || !strings.Contains(err.Error(), "password") {
		t.Fatalf("password on without a password: %v", err)
	}
	if _, err := svc.Create(ctx, AppInput{Name: "shop", Spec: spec(nil, true), KeyID: keyID, PreviewPassword: v("short")}); err == nil {
		t.Fatal("short password accepted")
	}
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: spec([]string{"203.0.113.7", "198.51.100.9/24"}, true), KeyID: keyID, PreviewPassword: v("first-secret")})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.Spec.Preview.Allow, []string{"203.0.113.7", "198.51.100.0/24"}) {
		t.Fatalf("allow %v", a.Spec.Preview.Allow)
	}
	raw, _ := json.Marshal(a)
	if bytes.Contains(raw, []byte("first-secret")) || bytes.Contains(raw, []byte("preview_password")) {
		t.Fatalf("password leaks: %s", raw)
	}
	parent, _ := svc.row(ctx, a.ID)
	ev, _ := parsePullEvent("pull_request", ghPullBody("opened", 4, "acme/shop"))
	res, err := svc.handlePull(ctx, parent, ev, "webhook")
	if err != nil || res.Status != "queued" {
		t.Fatalf("open %+v %v", res, err)
	}
	if err := svc.deps.Store.Q.SetAppSite(ctx, db.SetAppSiteParams{SiteID: "site-4", ID: res.App}); err != nil {
		t.Fatal(err)
	}
	access := func() SiteAccess {
		t.Helper()
		row, _ := svc.row(ctx, a.ID)
		sp, _ := svc.spec(row)
		acc, err := svc.previewAccess(row, sp.Preview)
		if err != nil {
			t.Fatal(err)
		}
		return acc
	}
	steps := []struct {
		name     string
		in       AppInput
		password string
		allow    []string
		refresh  bool
		fails    bool
	}{
		{"start", AppInput{}, "first-secret", []string{"203.0.113.7", "198.51.100.0/24"}, false, false},
		{"same settings, password omitted", AppInput{Spec: spec([]string{"203.0.113.7", "198.51.100.0/24"}, true)}, "first-secret", []string{"203.0.113.7", "198.51.100.0/24"}, false, false},
		{"new password", AppInput{Spec: spec([]string{"203.0.113.7", "198.51.100.0/24"}, true), PreviewPassword: v("second-secret")}, "second-secret", []string{"203.0.113.7", "198.51.100.0/24"}, true, false},
		{"allow list changed", AppInput{Spec: spec([]string{"192.0.2.1"}, true)}, "second-secret", []string{"192.0.2.1"}, true, false},
		{"password removed while on", AppInput{Spec: spec([]string{"192.0.2.1"}, true), PreviewPassword: v("")}, "second-secret", []string{"192.0.2.1"}, false, true},
		{"password turned off", AppInput{Spec: spec([]string{"192.0.2.1"}, false)}, "", []string{"192.0.2.1"}, true, false},
		{"access off", AppInput{Spec: spec(nil, false)}, "", nil, true, false},
		{"password back on keeps the stored one", AppInput{Spec: spec(nil, true)}, "second-secret", nil, true, false},
	}
	for i, s := range steps {
		clear(calls.calls)
		if i > 0 {
			_, err := svc.Update(ctx, a.ID, s.in)
			if s.fails != (err != nil) {
				t.Fatalf("step %d %s: %v", i, s.name, err)
			}
		}
		acc := access()
		if acc.Password != s.password || !slices.Equal(acc.Allow, s.allow) || (acc.Password != "") != (acc.User == previewUser) {
			t.Fatalf("step %d %s: access %+v", i, s.name, acc)
		}
		got, ok := calls.calls["site-4"]
		if ok != s.refresh || ok && (got.Password != acc.Password || !slices.Equal(got.Allow, acc.Allow)) {
			t.Fatalf("step %d %s: refresh %v %+v", i, s.name, ok, got)
		}
	}
	svc.deps.SiteAccess = func(context.Context, string, SiteAccess, string) error { return errors.New("edge down") }
	if _, err := svc.Update(ctx, a.ID, AppInput{Spec: spec([]string{"192.0.2.2"}, true)}); err == nil || !strings.Contains(err.Error(), "edge down") {
		t.Fatalf("refresh failure hidden: %v", err)
	}
	if err := svc.deps.Store.Q.SetAppPreviewPassword(ctx, db.SetAppPreviewPasswordParams{ID: a.ID}); err != nil {
		t.Fatal(err)
	}
	row, _ := svc.row(ctx, a.ID)
	sp, _ := svc.spec(row)
	if acc, err := svc.previewAccess(row, sp.Preview); err == nil {
		t.Fatalf("password on without a stored one opens previews: %+v", acc)
	}
}

func TestPreviewCommentSequence(t *testing.T) {
	for _, kind := range []string{"github", "gitlab", "gitea"} {
		t.Run(kind, func(t *testing.T) {
			var mu sync.Mutex
			comments := map[string]string{}
			next := 100
			var log []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				var body struct {
					Body string `json:"body"`
				}
				b, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(b, &body)
				log = append(log, r.Method+" "+r.URL.Path)
				id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
				switch r.Method {
				case http.MethodPost:
					next++
					id = strconv.Itoa(next)
					comments[id] = body.Body
					_, _ = w.Write([]byte(`{"id":` + id + `}`))
				case http.MethodPatch, http.MethodPut:
					if _, ok := comments[id]; !ok {
						http.NotFound(w, r)
						return
					}
					comments[id] = body.Body
					_, _ = w.Write([]byte(`{}`))
				}
			}))
			defer srv.Close()
			r := &statusReporter{kind: kind, api: srv.URL, repo: "acme/shop", token: "t", client: srv.Client()}
			create, update := "POST /repos/acme/shop/issues/7/comments", "PATCH /repos/acme/shop/issues/comments/101"
			if kind == "gitlab" {
				create, update = "POST /projects/acme/shop/merge_requests/7/notes", "PUT /projects/acme/shop/merge_requests/7/notes/101"
			}
			want := []string{create, update, update, update, create, strings.Replace(update, "101", "102", 1), strings.Replace(update, "101", "102", 1)}
			id := r.postComment(t.Context(), 7, "", previewComment("shop", "https://p", strings.Repeat("a", 40), true), true)
			if id != "101" || !strings.Contains(comments["101"], "https://p") {
				t.Fatalf("create %q %v", id, comments)
			}
			id = r.postComment(t.Context(), 7, id, previewComment("shop", "https://p", strings.Repeat("b", 40), false), true)
			if id != "101" || !strings.Contains(comments["101"], "failed") || len(comments) != 1 {
				t.Fatalf("update %q %v", id, comments)
			}
			id = r.postComment(t.Context(), 7, id, previewComment("shop", "https://p", strings.Repeat("c", 40), true), true)
			if id != "101" || !strings.Contains(comments["101"], "ccccccc") {
				t.Fatalf("update again %q %v", id, comments)
			}
			delete(comments, "101")
			id = r.postComment(t.Context(), 7, id, previewComment("shop", "https://p", strings.Repeat("d", 40), true), true)
			if id != "102" {
				t.Fatalf("recreate after delete %q", id)
			}
			id = r.postComment(t.Context(), 7, id, previewRemovedComment("shop"), false)
			if id != "102" || comments["102"] != previewRemovedComment("shop") || !strings.Contains(comments["102"], "`shop`") {
				t.Fatalf("removed %q %v", id, comments)
			}
			delete(comments, "102")
			if id = r.postComment(t.Context(), 7, id, "removed", false); id != "102" || len(comments) != 0 {
				t.Fatalf("a removal note must not create a comment: %q %v", id, comments)
			}
			if !slices.Equal(log, want) {
				t.Fatalf("calls %v", log)
			}
		})
	}
	var nilReporter *statusReporter
	if nilReporter.postComment(t.Context(), 1, "x", "b", true) != "x" {
		t.Fatal("nil reporter")
	}
}

func TestPreviewRemovedCommentNamesThePreview(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	got := map[string]string{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Body string `json:"body"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		got[r.Method+" "+r.URL.Path] = body.Body
		_, _ = w.Write([]byte(`{"id":55}`))
	}))
	defer srv.Close()
	old := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	defer func() { http.DefaultTransport = old }()
	sp := validSpec()
	sp.Source = AppSource{Provider: "gitea", URL: srv.URL + "/acme/shop.git", Auth: "token", Branch: "main"}
	parent, err := svc.Create(ctx, AppInput{Name: "shop", Spec: sp, Token: new("t")})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"shop-pr-7", "shop-pr-8"} {
		clear(got)
		svc.commentRemoved(ctx, db.App{ParentID: parent.ID, Name: name, Preview: `{"number":7,"branch":"f","ref":"f","comment":"55"}`}, t.Logf)
		if body := got["PATCH /api/v1/repos/acme/shop/issues/comments/55"]; body != previewRemovedComment(name) {
			t.Fatalf("%s: removal note %v", name, got)
		}
	}
}

func TestPreviewsGoWithTheParentSource(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	svc.runner = jobs.NewRunner(svc.deps.Store, events.NewBroker(), 1)
	svc.runner.Register(jobs.Kind{Name: JobDelete, Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
	keyID, _, _ := svc.CreateKey(ctx)
	sp := validSpec()
	sp.Preview = &AppPreview{Enabled: true, Domain: "preview.example.com"}
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: sp, KeyID: keyID})
	if err != nil {
		t.Fatal(err)
	}
	open := func(n int) {
		t.Helper()
		parent, _ := svc.row(ctx, a.ID)
		ev, _ := parsePullEvent("pull_request", ghPullBody("opened", n, "acme/shop"))
		if res, err := svc.handlePull(ctx, parent, ev, "webhook"); err != nil || res.App == "" {
			t.Fatalf("open #%d: %+v %v", n, res, err)
		}
	}
	deletes := func() []string {
		t.Helper()
		rows, err := svc.deps.Store.DB.QueryContext(ctx, "SELECT target FROM jobs WHERE kind = ? ORDER BY target", JobDelete)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	update := func(step string, edit func(*AppSpec), want []string) {
		t.Helper()
		cur, _ := svc.Get(ctx, a.ID)
		next := cur.Spec
		edit(&next)
		if _, err := svc.Update(ctx, a.ID, AppInput{Spec: next}); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if got := deletes(); !slices.Equal(got, want) {
			t.Fatalf("%s: delete jobs %v, want %v", step, got, want)
		}
		svc.SweepPreviews(ctx)
		if got := deletes(); !slices.Equal(got, want) {
			t.Fatalf("%s: sweep queued %v, want %v", step, got, want)
		}
	}
	open(1)
	open(2)
	update("domain changed", func(s *AppSpec) { s.Run.Domain = "shop2.example.com" }, nil)
	update("previews off", func(s *AppSpec) { s.Preview.Enabled = false }, nil)
	update("previews on again", func(s *AppSpec) { s.Preview.Enabled = true }, nil)
	update("same repo over https", func(s *AppSpec) {
		s.Source.URL, s.Source.Auth = "https://github.com/ACME/shop.git", "none"
	}, nil)
	update("another repo", func(s *AppSpec) { s.Source.URL = "https://github.com/acme/blog.git" }, []string{"shop-pr-1", "shop-pr-2"})

	key2, _, _ := svc.CreateKey(ctx)
	b, err := svc.Create(ctx, AppInput{Name: "blog", Spec: sp, KeyID: key2})
	if err != nil {
		t.Fatal(err)
	}
	bp, _ := svc.row(ctx, b.ID)
	ev, _ := parsePullEvent("pull_request", ghPullBody("opened", 5, "acme/shop"))
	if res, err := svc.handlePull(ctx, bp, ev, "webhook"); err != nil || res.App == "" {
		t.Fatalf("open blog #5: %+v %v", res, err)
	}
	bs := b.Spec
	bs.Source, bs.Build, bs.Preview = AppSource{}, AppBuild{Builder: BuilderImage, Image: "traefik/whoami:v1.11.0"}, nil
	if _, err := svc.Update(ctx, b.ID, AppInput{Spec: bs}); err != nil {
		t.Fatal(err)
	}
	if got := deletes(); !slices.Equal(got, []string{"blog-pr-5", "shop-pr-1", "shop-pr-2"}) {
		t.Fatalf("switch to an image: delete jobs %v", got)
	}

	if _, err := svc.deps.Store.DB.ExecContext(ctx, "DELETE FROM jobs"); err != nil {
		t.Fatal(err)
	}
	open(3)
	cur, _ := svc.Get(ctx, a.ID)
	img := cur.Spec
	img.Source, img.Build, img.Preview = AppSource{}, AppBuild{Builder: BuilderImage, Image: "traefik/whoami:v1.11.0"}, nil
	raw, _ := json.Marshal(img)
	if _, err := svc.deps.Store.DB.ExecContext(ctx, "UPDATE apps SET spec = ? WHERE id = ?", string(raw), a.ID); err != nil {
		t.Fatal(err)
	}
	svc.SweepPreviews(ctx)
	if got := deletes(); len(got) != 0 {
		t.Fatalf("a preview with a deploy in flight was removed: %v", got)
	}
	if _, err := svc.deps.Store.DB.ExecContext(ctx, "UPDATE app_releases SET status = 'succeeded'"); err != nil {
		t.Fatal(err)
	}
	svc.SweepPreviews(ctx)
	if got := deletes(); !slices.Contains(got, "shop-pr-3") {
		t.Fatalf("an orphan left by an older panel is not swept: %v", got)
	}
}
