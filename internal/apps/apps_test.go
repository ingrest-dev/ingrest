package apps

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/httpx/httpxtest"
	"github.com/ingrest-dev/ingrest/internal/sshd"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"golang.org/x/crypto/ssh"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type oneRuntime struct{}

func (oneRuntime) Runtimes(context.Context) ([]engine.Runtime, []engine.Probe) {
	return []engine.Runtime{fakeRuntime{}}, nil
}

func (o oneRuntime) All(ctx context.Context) ([]engine.Runtime, []engine.Probe) {
	return o.Runtimes(ctx)
}

type fakeRuntime struct{ engine.Runtime }

func (fakeRuntime) Kind() engine.Kind { return engine.Docker }
func (fakeRuntime) Name() string      { return "docker" }
func (fakeRuntime) User() string      { return "" }

func newTestService(t *testing.T) *Service {
	t.Helper()
	st := storetest.Open(t)
	box, err := secrets.New(make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(Deps{Engines: oneRuntime{}, Store: st, Box: box, Hostname: func() string { return "test" }, Data: t.TempDir(), SitesRoot: t.TempDir()})
	svc.ports = testPorts
	return svc
}

var testPorts = newPortBook()

type unreadableRow struct {
	db.DBTX
	table, id string
}

func (u *unreadableRow) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if strings.Contains(query, "FROM "+u.table+" WHERE id") && len(args) == 1 && args[0] == u.id {
		return u.DBTX.QueryRowContext(ctx, "SELECT * FROM "+u.table+"_unreadable")
	}
	return u.DBTX.QueryRowContext(ctx, query, args...)
}

func unreadable(s *Service, table, id string) func() {
	real := s.deps.Store
	broken := *real
	broken.Q = db.New(&unreadableRow{DBTX: real.DB, table: table, id: id})
	s.deps.Store = &broken
	return func() { s.deps.Store = real }
}

func validSpec() AppSpec {
	return AppSpec{
		Source: AppSource{Provider: "github", URL: "git@github.com:acme/shop.git", Auth: "key"},
		Build:  AppBuild{Builder: "railpack"},
		Run:    AppRun{Port: 3000, Domain: "shop.example.com"},
	}
}

func TestSpecNormalize(t *testing.T) {
	sp := validSpec()
	if err := sp.normalize(); err != nil {
		t.Fatal(err)
	}
	if sp.Source.Trigger != "branch" || sp.Source.Branch != "main" || sp.Run.Strategy != "zero" || sp.Run.Keep != defaultKeep || sp.Run.Drain != defaultDrain {
		t.Fatalf("defaults %+v", sp)
	}
	st := AppSpec{Source: AppSource{URL: "https://example.com/acme/site", Auth: "none", Root: "apps/web/"}, Build: AppBuild{Builder: "static", Command: "npm run build"}, Run: AppRun{Port: 80, Strategy: "zero"}}
	if err := st.normalize(); err != nil {
		t.Fatal(err)
	}
	if st.Run.Port != 0 || st.Run.Strategy != "" || st.Build.Output != "dist" || st.Build.Image == "" || st.Source.Root != "apps/web" {
		t.Fatalf("static %+v", st)
	}
	for _, c := range []struct {
		mut   func(*AppSpec)
		field string
	}{
		{func(s *AppSpec) { s.Source.URL = "https://github.com/acme/shop" }, "spec.source.url"},
		{func(s *AppSpec) { s.Source.URL = "file:///etc" }, "spec.source.url"},
		{func(s *AppSpec) { s.Source.URL = "https://u:p@github.com/acme/shop"; s.Source.Auth = "token" }, "spec.source.url"},
		{func(s *AppSpec) { s.Source.Branch = "a..b" }, "spec.source.branch"},
		{func(s *AppSpec) { s.Source.Root = "../etc" }, "spec.source.root"},
		{func(s *AppSpec) { s.Build.Dockerfile = "/../../x" }, "spec.build.dockerfile"},
		{func(s *AppSpec) { s.Build.Builder = "static" }, "spec.build.command"},
		{func(s *AppSpec) { s.Run.Port = 0 }, "spec.run.port"},
		{func(s *AppSpec) { s.Run.Health = "health" }, "spec.run.health"},
		{func(s *AppSpec) { s.Run.Domain = "*.example.com" }, "spec.run.domain"},
		{func(s *AppSpec) { s.Run.Network = "host" }, "spec.run.network"},
		{func(s *AppSpec) { s.Run.Network = "a b" }, "spec.run.network"},
		{func(s *AppSpec) { s.Run.Keep = 1 }, "spec.run.keep"},
		{func(s *AppSpec) { s.Build.Install = "a\nb" }, "spec.build.command"},
	} {
		sp := validSpec()
		c.mut(&sp)
		err := sp.normalize()
		var fe *fielderr.Error
		if !errors.As(err, &fe) || fe.Field != c.field {
			t.Fatalf("want %s, got %v", c.field, err)
		}
	}
}

func TestLatestTag(t *testing.T) {
	tags := []string{"v1.2.0", "v1.10.0", "v1.9.3", "release-2", "v2.0.0-rc1"}
	if got := latestTag(tags, "v1.*"); got != "v1.10.0" {
		t.Fatalf("got %s", got)
	}
	if got := latestTag(tags, "v*"); got != "v2.0.0-rc1" {
		t.Fatalf("got %s", got)
	}
	if got := latestTag(tags, "x*"); got != "" {
		t.Fatalf("got %s", got)
	}
}

func TestGenerateKey(t *testing.T) {
	pub, priv, err := sshd.GenerateKey("ingrest@test")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(pub, "ssh-ed25519 ") || !strings.HasSuffix(pub, " ingrest@test") {
		t.Fatalf("public %q", pub)
	}
	signer, err := ssh.ParsePrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))); !strings.HasPrefix(pub, got) {
		t.Fatal("key pair mismatch")
	}
}

func testRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "web", "index.html"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("web/index.html"); err != nil {
		t.Fatal(err)
	}
	sig := &object.Signature{Name: "Ivan", Email: "ivan@example.com", When: time.Now()}
	h, err := wt.Commit("feat: first page\n\nbody", &git.CommitOptions{Author: sig})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, plumbing.NewBranchReferenceName("master"))); err != nil {
		t.Fatal(err)
	}
	head, err := repo.Head()
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("main"), head.Hash())); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreateTag("v1.0.0", h, nil); err != nil {
		t.Fatal(err)
	}
	return dir, h.String()
}

func TestCheckout(t *testing.T) {
	dir, sha := testRepo(t)
	src := AppSource{URL: dir, Auth: "none", Trigger: "branch", Branch: "main"}
	refs, err := ListRefs(t.Context(), src, &Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	if !refs.Found || refs.Default != "master" || len(refs.Tags) != 1 || refs.Tags[0] != "v1.0.0" {
		t.Fatalf("refs %+v", refs)
	}
	out := filepath.Join(t.TempDir(), "src")
	c, err := Checkout(t.Context(), out, src, "main", &Credentials{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.SHA != sha || c.Message != "feat: first page" || c.Author != "Ivan" {
		t.Fatalf("commit %+v", c)
	}
	if b, err := os.ReadFile(filepath.Join(out, "web", "index.html")); err != nil || string(b) != "hi" {
		t.Fatalf("file %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(out, ".git")); !os.IsNotExist(err) {
		t.Fatal(".git was kept")
	}
	src.Trigger, src.Branch = "tag", "v*"
	tag, err := ResolveTag(t.Context(), src, &Credentials{})
	if err != nil || tag != "v1.0.0" {
		t.Fatalf("tag %q %v", tag, err)
	}
	if _, err := Checkout(t.Context(), filepath.Join(t.TempDir(), "x"), AppSource{URL: dir, Auth: "none", Trigger: "branch"}, "missing", &Credentials{}, nil); err == nil {
		t.Fatal("missing branch cloned")
	}
}

func TestCreateUpdateEnv(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	keyID, pub, err := svc.CreateKey(ctx)
	if err != nil || !strings.HasSuffix(pub, "ingrest@test") {
		t.Fatalf("key %q %v", pub, err)
	}
	secret, plain := "s3cr3t-value", "1"
	in := AppInput{Name: "shop", Spec: validSpec(), KeyID: keyID, Env: []AppEnvInput{{Key: "API_KEY", Value: &secret, Secret: true}, {Key: "DEBUG", Value: &plain, Scope: "both"}}}
	a, err := svc.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if a.DeployKey != pub || a.Spec.Run.Runtime != "docker" || a.Status != "new" || a.WebhookURL != WebhookPath+a.ID || a.Kind != "container" {
		t.Fatalf("app %+v", a)
	}
	if a.Env[0].Value != "" || a.Env[1].Value != "1" {
		t.Fatalf("env view %+v", a.Env)
	}
	if in.KeyID, _, err = svc.CreateKey(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, in); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate: %v", err)
	}
	upd := AppInput{Spec: validSpec(), Env: []AppEnvInput{{Key: "API_KEY", Secret: true}, {Key: "NEW"}}}
	var fe *fielderr.Error
	if _, err := svc.Update(ctx, a.ID, upd); !errors.As(err, &fe) || fe.Field != "env[1].value" {
		t.Fatalf("new var without value: %v", err)
	}
	v := "x"
	upd.Env[1].Value = &v
	if _, err := svc.Update(ctx, a.ID, upd); err != nil {
		t.Fatal(err)
	}
	row, err := svc.row(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	env, err := svc.env(row)
	if err != nil || len(env) != 2 || env[0].Value != secret || env[1].Value != "x" {
		t.Fatalf("stored env %+v %v", env, err)
	}
	static := AppSpec{Source: validSpec().Source, Build: AppBuild{Builder: "static", Command: "npm run build"}}
	if _, err := svc.Update(ctx, a.ID, AppInput{Spec: static}); !errors.As(err, &fe) || fe.Field != "spec.build.builder" {
		t.Fatalf("kind switch: %v", err)
	}
}

func TestReleasesAndRollbackGuard(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	keyID, _, _ := svc.CreateKey(ctx)
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: validSpec(), KeyID: keyID})
	if err != nil {
		t.Fatal(err)
	}
	r1, err := svc.NewRelease(ctx, a.ID, ReleaseRequest{Trigger: "manual", Actor: "admin"})
	if err != nil || r1.Seq != 1 || r1.Ref != "main" {
		t.Fatalf("release %+v %v", r1, err)
	}
	if _, err := svc.NewRelease(ctx, a.ID, ReleaseRequest{Trigger: "rollback", From: r1.ID}); err == nil {
		t.Fatal("rollback to an unfinished release")
	}
	q := svc.deps.Store.Q
	_ = q.SetAppReleaseArtifact(ctx, db.SetAppReleaseArtifactParams{Image: "ingrest-app/shop:1-abc", ID: r1.ID})
	_ = q.FinishAppRelease(ctx, db.FinishAppReleaseParams{Status: "succeeded", FinishedAt: nullTime(store.Now()), ID: r1.ID})
	r2, _ := svc.NewRelease(ctx, a.ID, ReleaseRequest{Trigger: "manual"})
	_ = q.SetAppCurrentRelease(ctx, db.SetAppCurrentReleaseParams{CurrentRelease: r2.ID, ID: a.ID})
	rb, err := svc.NewRelease(ctx, a.ID, ReleaseRequest{Trigger: "rollback", From: r1.ID})
	if err != nil || rb.Image != "ingrest-app/shop:1-abc" || rb.SourceRelease != r1.ID || rb.Seq != 3 {
		t.Fatalf("rollback %+v %v", rb, err)
	}
	list, err := svc.Releases(ctx, a.ID, 10)
	if err != nil || len(list) != 3 || !list[1].Current || !list[2].Available {
		t.Fatalf("list %+v %v", list, err)
	}
	got, _ := svc.Get(ctx, a.ID)
	if got.Status != "building" || got.Latest.ID != rb.ID {
		t.Fatalf("status %s", got.Status)
	}
}

func sign(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

func TestWebhook(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	keyID, _, _ := svc.CreateKey(ctx)
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: validSpec(), KeyID: keyID})
	if err != nil {
		t.Fatal(err)
	}
	secret, err := svc.WebhookSecret(ctx, a.ID)
	if err != nil || !strings.HasPrefix(secret, "whsec_") {
		t.Fatalf("secret %q %v", secret, err)
	}
	body, _ := json.Marshal(map[string]any{"ref": "refs/heads/main", "after": "0123456789abcdef0123456789abcdef01234567"})
	req := func(h map[string]string, b []byte) (*HookResult, error) {
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, WebhookPath+a.ID, bytes.NewReader(b))
		for k, v := range h {
			r.Header.Set(k, v)
		}
		return svc.Webhook(ctx, a.ID, r, b)
	}
	if _, err := req(map[string]string{"X-Hub-Signature-256": "sha256=" + sign("wrong", body)}, body); !errors.Is(err, ErrSignature) {
		t.Fatalf("bad signature: %v", err)
	}
	if _, err := req(nil, body); !errors.Is(err, ErrSignature) {
		t.Fatalf("unsigned: %v", err)
	}
	res, err := req(map[string]string{"X-GitHub-Event": "ping", "X-Hub-Signature-256": "sha256=" + sign(secret, body)}, body)
	if err != nil || res.Status != "ok" {
		t.Fatalf("ping %+v %v", res, err)
	}
	res, err = req(map[string]string{"X-GitHub-Event": "push", "X-Hub-Signature-256": "sha256=" + sign(secret, body)}, body)
	if err != nil || res.Status != "queued" || res.Release == "" {
		t.Fatalf("push %+v %v", res, err)
	}
	other, _ := json.Marshal(map[string]any{"ref": "refs/heads/dev", "after": "abc"})
	res, err = req(map[string]string{"X-Gitea-Event": "push", "X-Gitea-Signature": sign(secret, other)}, other)
	if err != nil || res.Status != "ignored" {
		t.Fatalf("other branch %+v %v", res, err)
	}
	newer, _ := json.Marshal(map[string]any{"ref": "refs/heads/main", "after": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})
	first, _ := svc.deps.Store.Q.LatestAppRelease(ctx, a.ID)
	if err := svc.deps.Store.Q.StartAppRelease(ctx, db.StartAppReleaseParams{Status: "building", StartedAt: nullTime(store.Now()), ID: first.ID}); err != nil {
		t.Fatal(err)
	}
	res, err = req(map[string]string{"X-Gitlab-Event": "Push Hook", "X-Gitlab-Token": secret}, newer)
	if err != nil || res.Status != "queued" {
		t.Fatalf("gitlab %+v %v", res, err)
	}
	if _, err := svc.SetPaused(ctx, a.ID, true); err != nil {
		t.Fatal(err)
	}
	res, err = req(map[string]string{"X-Gitlab-Token": secret}, body)
	if err != nil || res.Status != "ignored" {
		t.Fatalf("paused %+v %v", res, err)
	}
	if _, err := svc.SetPaused(ctx, a.ID, false); err != nil {
		t.Fatal(err)
	}
	tokenReq := func(h map[string]string, query string) (*HookResult, error) {
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, WebhookPath+a.ID+query, nil)
		for k, v := range h {
			r.Header.Set(k, v)
		}
		return svc.Webhook(ctx, a.ID, r, nil)
	}
	clearQueue := func(step string) {
		t.Helper()
		rels, _ := svc.deps.Store.Q.ListAppReleases(ctx, db.ListAppReleasesParams{AppID: a.ID, Limit: 50})
		for _, rel := range rels {
			if rel.Status == "queued" || rel.Status == "building" {
				svc.CancelRelease(ctx, rel.ID, step)
			}
		}
	}
	clearQueue("before token")
	res, err = tokenReq(map[string]string{"X-Ingrest-Token": secret}, "")
	if err != nil || res.Status != "queued" {
		t.Fatalf("token header %+v %v", res, err)
	}
	if rel, _ := svc.deps.Store.Q.GetAppRelease(ctx, res.Release); rel.Ref != "main" || rel.CommitSha != "" || rel.Trigger != "webhook" {
		t.Fatalf("token release %+v", rel)
	}
	clearQueue("after token header")
	res, err = tokenReq(nil, "?token="+secret)
	if err != nil || res.Status != "queued" {
		t.Fatalf("token query %+v %v", res, err)
	}
	clearQueue("after token query")
	if _, err := tokenReq(map[string]string{"X-Ingrest-Token": secret + "x"}, ""); !errors.Is(err, ErrSignature) {
		t.Fatalf("wrong token: %v", err)
	}
	if _, err := tokenReq(nil, "?token="); !errors.Is(err, ErrSignature) {
		t.Fatalf("empty token: %v", err)
	}
	devPush, _ := json.Marshal(map[string]any{"ref": "refs/heads/dev", "after": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"})
	tr := httptest.NewRequestWithContext(ctx, http.MethodPost, WebhookPath+a.ID+"?token="+secret, bytes.NewReader(devPush))
	if res, err := svc.Webhook(ctx, a.ID, tr, devPush); err != nil || res.Status != "ignored" {
		t.Fatalf("token with a push to another branch deployed: %+v %v", res, err)
	}
	res, err = tokenReq(map[string]string{"X-Ingrest-Token": secret, "X-GitHub-Event": "ping"}, "")
	if err != nil || res.Status != "ok" {
		t.Fatalf("token with provider event %+v %v", res, err)
	}
	sp := validSpec()
	sp.Source.Trigger, sp.Source.Branch = "tag", "v*"
	if _, err := svc.Update(ctx, a.ID, AppInput{Spec: sp}); err != nil {
		t.Fatal(err)
	}
	res, err = tokenReq(map[string]string{"X-Ingrest-Token": secret}, "")
	if err != nil || res.Status != "ignored" {
		t.Fatalf("token on a tag trigger %+v %v", res, err)
	}
	if _, err := svc.RotateWebhookSecret(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := req(map[string]string{"X-Gitlab-Token": secret}, body); !errors.Is(err, ErrSignature) {
		t.Fatalf("old secret accepted: %v", err)
	}
	if _, err := tokenReq(nil, "?token="+secret); !errors.Is(err, ErrSignature) {
		t.Fatalf("old token accepted: %v", err)
	}
}

func TestParsePush(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef01234567"
	cases := []struct {
		name, body string
		want       []PushRef
	}{
		{"github branch", `{"ref":"refs/heads/main","after":"` + sha + `"}`, []PushRef{{Ref: "refs/heads/main", Commit: sha}}},
		{"github delete", `{"ref":"refs/heads/main","after":"0000000000000000000000000000000000000000"}`, []PushRef{{Ref: "refs/heads/main", Commit: "0000000000000000000000000000000000000000", Deleted: true}}},
		{"gitea deleted flag", `{"ref":"refs/tags/v1","deleted":true}`, []PushRef{{Ref: "refs/tags/v1", Deleted: true}}},
		{"bitbucket branch", `{"push":{"changes":[{"new":{"type":"branch","name":"main","target":{"hash":"` + sha + `"}},"old":{"type":"branch","name":"main","target":{"hash":"x"}}}]}}`, []PushRef{{Ref: "refs/heads/main", Commit: sha}}},
		{"bitbucket tag", `{"push":{"changes":[{"new":{"type":"tag","name":"v1.2","target":{"hash":"` + sha + `"}},"old":null}]}}`, []PushRef{{Ref: "refs/tags/v1.2", Commit: sha}}},
		{"bitbucket delete", `{"push":{"changes":[{"new":null,"old":{"type":"branch","name":"dev","target":{"hash":"x"}}}]}}`, []PushRef{{Ref: "refs/heads/dev", Deleted: true}}},
		{"bitbucket several", `{"push":{"changes":[{"new":{"type":"branch","name":"dev","target":{"hash":"a"}}},{"new":{"type":"branch","name":"main","target":{"hash":"b"}}}]}}`, []PushRef{{Ref: "refs/heads/dev", Commit: "a"}, {Ref: "refs/heads/main", Commit: "b"}}},
		{"bitbucket empty", `{"push":{"changes":[]}}`, []PushRef{}},
		{"bitbucket message", `{"push":{"changes":[{"new":{"type":"branch","name":"main","target":{"hash":"b"}},"commits":[{"message":"fix [skip ci]"},{"message":"older"}]}]}}`, []PushRef{{Ref: "refs/heads/main", Commit: "b", Message: "fix [skip ci]"}}},
		{"github files", `{"ref":"refs/heads/main","after":"` + sha + `","head_commit":{"id":"` + sha + `","message":"web: new page","added":["web/b.html"],"modified":[],"removed":[]},"commits":[{"id":"a1","message":"api: fix","added":[],"modified":["api/main.go"],"removed":[]},{"id":"` + sha + `","message":"web: new page","added":["web/b.html"],"modified":[],"removed":[]}]}`, []PushRef{{Ref: "refs/heads/main", Commit: sha, Message: "web: new page", Files: []string{"api/main.go", "web/b.html"}, Complete: true}}},
		{"github tag without commits", `{"ref":"refs/tags/v1","after":"` + sha + `","commits":[]}`, []PushRef{{Ref: "refs/tags/v1", Commit: sha}}},
		{"gitlab truncated", `{"ref":"refs/heads/main","checkout_sha":"c2","total_commits_count":25,"commits":[{"id":"c1","message":"one","added":[],"modified":["a"],"removed":[]},{"id":"c2","message":"two","added":["b"],"modified":[],"removed":[]}]}`, []PushRef{{Ref: "refs/heads/main", Commit: "c2", Message: "two", Files: []string{"a", "b"}}}},
		{"gitea complete", `{"ref":"refs/heads/main","after":"g1","total_commits":1,"head_commit":{"id":"g1","message":"docs"},"commits":[{"id":"g1","message":"docs","added":[],"modified":["README.md"],"removed":[]}]}`, []PushRef{{Ref: "refs/heads/main", Commit: "g1", Message: "docs", Files: []string{"README.md"}, Complete: true}}},
		{"commit without file lists", `{"ref":"refs/heads/main","after":"h1","commits":[{"id":"h1","message":"x"}]}`, []PushRef{{Ref: "refs/heads/main", Commit: "h1", Message: "x"}}},
	}
	for _, c := range cases {
		got, err := ParsePush([]byte(c.body))
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v %v", c.name, got, err)
		}
	}
	if _, err := ParsePush([]byte("not json")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad json: %v", err)
	}
}

func TestHookAuthTokenWithoutPayload(t *testing.T) {
	for _, body := range []string{"", "{}", `{"ref":""}`, "not json"} {
		for _, q := range []string{"?token=s", ""} {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/hooks/git/x"+q, strings.NewReader(body))
			if q == "" {
				r.Header.Set("X-Ingrest-Token", "s")
			}
			if ev, ok := HookAuth(r, []byte(body), "s"); ev != EventDeploy || !ok {
				t.Errorf("body %q query %q: %q %v", body, q, ev, ok)
			}
		}
	}
}

func TestHookAuth(t *testing.T) {
	body := []byte(`{"push":{"changes":[{"new":{"type":"branch","name":"dev","target":{"hash":"a"}}}]}}`)
	secret := "whsec_x"
	cases := []struct {
		name, query string
		h           map[string]string
		event       string
		ok          bool
	}{
		{"bitbucket push", "", map[string]string{"X-Hub-Signature": "sha256=" + sign(secret, body), "X-Event-Key": "repo:push"}, "push", true},
		{"bitbucket ping", "", map[string]string{"X-Hub-Signature": "sha256=" + sign(secret, body), "X-Event-Key": "diagnostics:ping"}, "ping", true},
		{"bitbucket pull request", "", map[string]string{"X-Hub-Signature": "sha256=" + sign(secret, body), "X-Event-Key": "pullrequest:created"}, "pullrequest:created", true},
		{"sha1 signature", "", map[string]string{"X-Hub-Signature": "sha1=" + sign(secret, body)}, "", false},
		{"bare hex in X-Hub-Signature", "", map[string]string{"X-Hub-Signature": sign(secret, body)}, "", false},
		{"signed without event", "", map[string]string{"X-Hub-Signature-256": "sha256=" + sign(secret, body)}, "push", true},
		{"token header with a push payload", "", map[string]string{"X-Ingrest-Token": secret}, "push", true},
		{"token with gitea event", "", map[string]string{"X-Ingrest-Token": secret, "X-Gitea-Event": "push"}, "push", true},
		{"sha1 hub signature next to a gitea one", "", map[string]string{"X-Hub-Signature": "sha1=" + sign(secret, body), "X-Gitea-Signature": sign(secret, body), "X-Gitea-Event": "push"}, "push", true},
		{"token with a bitbucket payload and no event header", "?token=" + secret, nil, "push", true},
		{"wrong token", "?token=nope", nil, "", false},
		{"nothing", "", nil, "", false},
	}
	for _, c := range cases {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/hooks/git/x"+c.query, bytes.NewReader(body))
		for k, v := range c.h {
			r.Header.Set(k, v)
		}
		ev, ok := HookAuth(r, body, secret)
		if ev != c.event || ok != c.ok {
			t.Errorf("%s: %q %v", c.name, ev, ok)
		}
		if _, ok := HookAuth(r, body, ""); ok {
			t.Errorf("%s: accepted with an empty secret", c.name)
		}
	}
}

func TestEmptySecretNeverVerifies(t *testing.T) {
	body := []byte(`{"ref":"refs/heads/main"}`)
	for _, h := range [][2]string{{"X-Hub-Signature-256", "sha256=" + sign("", body)}, {"X-Gitea-Signature", sign("", body)}, {"X-Gitlab-Token", ""}} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", bytes.NewReader(body))
		r.Header.Set(h[0], h[1])
		if VerifySignature(r, body, "") {
			t.Fatalf("%s accepted with an empty secret", h[0])
		}
	}
}

func TestPushEventCommit(t *testing.T) {
	for _, c := range []struct{ body, want string }{
		{`{"after":"tagobject","head_commit":{"id":"commit"}}`, "commit"},
		{`{"after":"tagobject","checkout_sha":"commit"}`, "commit"},
		{`{"after":"plain","head_commit":null}`, "plain"},
	} {
		var ev pushEvent
		if err := json.Unmarshal([]byte(c.body), &ev); err != nil || ev.commit() != c.want {
			t.Fatalf("%s: %q %v", c.body, ev.commit(), err)
		}
	}
}

func TestHookHandlerBeforeBody(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	keyID, _, _ := svc.CreateKey(ctx)
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: validSpec(), KeyID: keyID})
	if err != nil {
		t.Fatal(err)
	}
	call := func(path string, body io.Reader) int {
		w := httptest.NewRecorder()
		if httpxtest.Aborted(http.HandlerFunc(svc.HookHandler), w, httptest.NewRequestWithContext(ctx, http.MethodPost, path, body)) {
			return 0
		}
		return w.Code
	}
	read := false
	probe := readerFunc(func([]byte) (int, error) { read = true; return 0, io.EOF })
	if got := call(WebhookPath+"01a18391-c0b9-787d-a79b-438002cd77e3", probe); got != 0 || read {
		t.Fatalf("unknown app: %d, body read %v", got, read)
	}
	if got := call(WebhookPath+GitHubHookID, probe); got != 0 || read {
		t.Fatalf("no GitHub App: %d, body read %v", got, read)
	}
	if got := call(WebhookPath+a.ID, io.LimitReader(zeroReader{}, MaxHookBody+1)); got != http.StatusRequestEntityTooLarge {
		t.Fatalf("large body: %d", got)
	}
	if got := call(WebhookPath+a.ID, readerFunc(func([]byte) (int, error) { return 0, errors.New("reset") })); got != http.StatusBadRequest {
		t.Fatalf("read error: %d", got)
	}
	if got := call(WebhookPath+a.ID, strings.NewReader("{}")); got != http.StatusUnauthorized {
		t.Fatalf("unsigned: %d", got)
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestStaticDockerfile(t *testing.T) {
	df := staticDockerfile(AppBuild{Image: "node:26.14.0-alpine", Install: "npm ci", Command: "npm run build", Output: "dist"}, []EnvVar{{Key: "VITE_API", Value: "x"}}, []EnvVar{{Key: "NPM_TOKEN", Value: "SECRETVAL"}})
	for _, want := range []string{
		"FROM node:26.14.0-alpine AS build",
		"ARG VITE_API\nENV VITE_API=${VITE_API}",
		`RUN --mount=type=secret,id=NPM_TOKEN,env=NPM_TOKEN ["/bin/sh","-c","npm ci"]`,
		"FROM scratch\nCOPY --from=build /app/dist/ /",
	} {
		if !strings.Contains(df, want) {
			t.Fatalf("missing %q in\n%s", want, df)
		}
	}
	if strings.Contains(df, "SECRETVAL") {
		t.Fatal("secret value in Dockerfile")
	}
}

func TestMaskSecrets(t *testing.T) {
	m := maskSecrets([]string{"supersecret", "ab"})
	if got := string(m([]byte("token=supersecret ab"))); got != "token=•••••• ab" {
		t.Fatalf("got %q", got)
	}
}

type hookStep struct {
	name   string
	before func(t *testing.T, r db.AppRelease)
	commit string
	want   string
	active int
}

func TestAutoReleaseSequence(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	keyID, _, _ := svc.CreateKey(ctx)
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: validSpec(), KeyID: keyID})
	if err != nil {
		t.Fatal(err)
	}
	q := svc.deps.Store.Q
	finish := func(status string) func(*testing.T, db.AppRelease) {
		return func(t *testing.T, r db.AppRelease) {
			if err := q.FinishAppRelease(ctx, db.FinishAppReleaseParams{Status: status, FinishedAt: nullTime(store.Now()), ID: r.ID}); err != nil {
				t.Fatal(err)
			}
			if status == "succeeded" {
				if err := q.SetAppCurrentRelease(ctx, db.SetAppCurrentReleaseParams{CurrentRelease: r.ID, ID: a.ID}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	start := func(t *testing.T, r db.AppRelease) {
		if err := q.StartAppRelease(ctx, db.StartAppReleaseParams{Status: "building", StartedAt: nullTime(store.Now()), ID: r.ID}); err != nil {
			t.Fatal(err)
		}
	}
	steps := []hookStep{
		{name: "first push", commit: "aaa", want: "new", active: 1},
		{name: "redelivery while queued", commit: "aaa", want: "skip", active: 1},
		{name: "newer push joins the queued release", commit: "bbb", want: "skip", active: 1},
		{name: "redelivery of the newer push", commit: "bbb", want: "skip", active: 1},
		{name: "same commit while building", before: start, commit: "bbb", want: "skip", active: 1},
		{name: "newer push while building", commit: "ccc", want: "new", active: 2},
		{name: "same commit as queued", commit: "ccc", want: "skip", active: 2},
		{name: "first one goes live", before: func(t *testing.T, _ db.AppRelease) {
			list, _ := q.ListAppReleases(ctx, db.ListAppReleasesParams{AppID: a.ID, Limit: 10})
			finish("succeeded")(t, list[1])
			finish("succeeded")(t, list[0])
		}, commit: "bbb", want: "new", active: 1},
		{name: "live commit is not rebuilt", before: func(t *testing.T, r db.AppRelease) {
			finish("succeeded")(t, r)
		}, commit: "bbb", want: "skip", active: 0},
		{name: "failed commit can be retried", before: func(*testing.T, db.AppRelease) {}, commit: "ddd", want: "new", active: 1},
		{name: "retry after failure", before: finish("failed"), commit: "ddd", want: "new", active: 1},
	}
	for _, st := range steps {
		last, _ := q.LatestAppRelease(ctx, a.ID)
		if st.before != nil {
			st.before(t, last)
		}
		_, err := svc.NewRelease(ctx, a.ID, ReleaseRequest{Trigger: "webhook", Ref: "main", Commit: st.commit, Auto: true})
		var skip *skipError
		switch {
		case st.want == "skip" && !errors.As(err, &skip):
			t.Fatalf("%s: not skipped: %v", st.name, err)
		case st.want == "new" && err != nil:
			t.Fatalf("%s: %v", st.name, err)
		}
		list, _ := q.ListAppReleases(ctx, db.ListAppReleasesParams{AppID: a.ID, Limit: 50})
		active := 0
		for _, r := range list {
			if activeStatus(r.Status) {
				active++
			}
		}
		if active != st.active {
			t.Fatalf("%s: %d active releases, want %d", st.name, active, st.active)
		}
	}
	if _, err := svc.NewRelease(ctx, a.ID, ReleaseRequest{Trigger: "manual", Ref: "main", Commit: "ddd"}); err != nil {
		t.Fatalf("manual deploy is never skipped: %v", err)
	}
}

func TestLiveCommitDeployedAgainWhenAnotherIsInProgress(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	keyID, _, _ := svc.CreateKey(ctx)
	a, _ := svc.Create(ctx, AppInput{Name: "shop", Spec: validSpec(), KeyID: keyID})
	q := svc.deps.Store.Q
	live, _ := svc.NewRelease(ctx, a.ID, ReleaseRequest{Trigger: "webhook", Ref: "main", Commit: "aaa"})
	_ = q.FinishAppRelease(ctx, db.FinishAppReleaseParams{Status: "succeeded", FinishedAt: nullTime(store.Now()), ID: live.ID})
	_ = q.SetAppCurrentRelease(ctx, db.SetAppCurrentReleaseParams{CurrentRelease: live.ID, ID: a.ID})
	next, _ := svc.NewRelease(ctx, a.ID, ReleaseRequest{Trigger: "webhook", Ref: "main", Commit: "bbb"})
	_ = q.StartAppRelease(ctx, db.StartAppReleaseParams{Status: "building", StartedAt: nullTime(store.Now()), ID: next.ID})
	if _, err := svc.NewRelease(ctx, a.ID, ReleaseRequest{Trigger: "webhook", Ref: "main", Commit: "aaa", Auto: true}); err != nil {
		t.Fatalf("force push back to the live commit was dropped: %v", err)
	}
}

func TestPollRetriesFailedSubmit(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	keyID, _, _ := svc.CreateKey(ctx)
	a, _ := svc.Create(ctx, AppInput{Name: "shop", Spec: validSpec(), KeyID: keyID})
	rel, _ := svc.NewRelease(ctx, a.ID, ReleaseRequest{Trigger: "webhook", Ref: "main", Commit: "aaa"})
	svc.CancelRelease(ctx, rel.ID, "submit failed")
	if svc.released(ctx, a.ID, "aaa") {
		t.Fatal("a release that never got a job blocks the retry")
	}
	if err := svc.deps.Store.Q.CreateJob(ctx, db.CreateJobParams{ID: "j", NodeID: store.LocalNode, Kind: JobDeploy, Status: "failed", Params: "{}", CreatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetReleaseJob(ctx, rel.ID, "j"); err != nil {
		t.Fatal(err)
	}
	if !svc.released(ctx, a.ID, "aaa") {
		t.Fatal("a commit that was built counts as released")
	}
}

func TestCommitStatus(t *testing.T) {
	var got struct {
		path, auth string
		body       map[string]string
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.path, got.auth = r.URL.RequestURI(), r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got.body)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	r := newStatusReporter(AppSource{Provider: "gitea", URL: "https://git.example.com/acme/shop.git"}, "tok", "abc123", "shop", "", nil)
	r.api, r.client = srv.URL, srv.Client()
	r.pending(t.Context())
	if got.path != "/repos/acme/shop/statuses/abc123" || got.auth != "token tok" || got.body["state"] != "pending" || got.body["context"] != "ingrest/shop" {
		t.Fatalf("gitea %+v", got)
	}
	for name, send := range map[string]func(string){
		"failure": func(m string) { r.finish(t.Context(), false, m) },
		"skip":    func(m string) { r.skipped(t.Context(), m) },
	} {
		send("x" + strings.Repeat("é", 100))
		if d := got.body["description"]; d == "" || strings.ContainsRune(d, utf8.RuneError) {
			t.Fatalf("%s cut inside a character: %q", name, d)
		}
	}
	g := newStatusReporter(AppSource{Provider: "gitlab", URL: "git@gitlab.com:group/sub/shop.git"}, "tok", "abc123", "shop", "", nil)
	g.api, g.client = srv.URL, srv.Client()
	g.finish(t.Context(), false, "boom")
	if !strings.HasPrefix(got.path, "/projects/group%2Fsub%2Fshop/statuses/abc123?") || !strings.Contains(got.path, "state=failed") {
		t.Fatalf("gitlab %s", got.path)
	}
	bb := newStatusReporter(AppSource{Provider: "bitbucket", URL: "git@bitbucket.org:acme/shop.git"}, "tok", "abc123", "shop", "", nil)
	bb.api, bb.client = srv.URL, srv.Client()
	for _, step := range []struct {
		run   func()
		state string
	}{
		{func() { bb.pending(t.Context()) }, "INPROGRESS"},
		{func() { bb.finish(t.Context(), true, "") }, "SUCCESSFUL"},
		{func() { bb.finish(t.Context(), false, "boom") }, "FAILED"},
	} {
		step.run()
		if got.path != "/repositories/acme/shop/commit/abc123/statuses/build" || got.auth != "Bearer tok" || got.body["state"] != step.state ||
			got.body["key"] != "ingrest-shop" || got.body["url"] != "https://bitbucket.org/acme/shop/commits/abc123" {
			t.Fatalf("bitbucket %s: %+v", step.state, got)
		}
	}
	if newStatusReporter(AppSource{Provider: "git", URL: "git@x:y.git"}, "tok", "a", "s", "", nil) != nil {
		t.Fatal("generic git has no status API")
	}
}

func TestBitbucketStatusStaysOnItsCloud(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://bitbucket.org/acme/shop.git":                true,
		"https://Bitbucket.org/acme/shop.git":                true,
		"https://www.bitbucket.org/acme/shop.git":            true,
		"git@bitbucket.org:acme/shop.git":                    true,
		"ssh://git@altssh.bitbucket.org:443/acme/shop.git":   true,
		"https://bitbucket.example.com/scm/acme/shop.git":    false,
		"https://bitbucket.org.example.com/acme/shop.git":    false,
		"ssh://git@bitbucket.example.com:7999/acme/shop.git": false,
		"git@bitbucket.example.com:acme/shop.git":            false,
	} {
		r := newStatusReporter(AppSource{Provider: "bitbucket", URL: raw}, "tok", "abc123", "shop", "", nil)
		if (r != nil) != want {
			t.Errorf("%s: reporter %v, want %v", raw, r != nil, want)
		}
		if want {
			continue
		}
		r.pending(t.Context())
		r.finish(t.Context(), true, "")
		r.skipped(t.Context(), "")
		if id := r.postComment(t.Context(), 1, "7", "x", true); id != "7" {
			t.Errorf("%s: comment id %q", raw, id)
		}
	}
}

func TestFailStaleReleases(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	keyID, _, _ := svc.CreateKey(ctx)
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: validSpec(), KeyID: keyID})
	if err != nil {
		t.Fatal(err)
	}
	q := svc.deps.Store.Q
	job := func(id, status string) {
		if err := q.CreateJob(ctx, db.CreateJobParams{ID: id, NodeID: store.LocalNode, Kind: "apps.deploy", Status: status, Params: "{}", CreatedAt: store.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	job("j-run", "running")
	job("j-queued", "queued")
	building, _ := svc.NewRelease(ctx, a.ID, ReleaseRequest{Trigger: "manual"})
	_ = q.StartAppRelease(ctx, db.StartAppReleaseParams{Status: "building", StartedAt: nullTime(store.Now()), ID: building.ID})
	_ = svc.SetReleaseJob(ctx, building.ID, "j-run")
	queued, _ := svc.NewRelease(ctx, a.ID, ReleaseRequest{Trigger: "manual"})
	_ = svc.SetReleaseJob(ctx, queued.ID, "j-queued")
	rows, err := q.FailStaleAppReleases(ctx, nullTime(store.Now()))
	if err != nil || len(rows) != 1 || rows[0].ID != building.ID {
		t.Fatalf("%+v %v", rows, err)
	}
	if r, _ := q.GetAppRelease(ctx, queued.ID); r.Status != "queued" {
		t.Fatalf("queued release %s", r.Status)
	}
}

func TestListRefsReturnsRefsOnBadCredentials(t *testing.T) {
	refs, err := ListRefs(t.Context(), AppSource{URL: "git@example.com:o/r.git", Auth: "key"}, &Credentials{})
	if err == nil || refs == nil {
		t.Fatalf("refs %v, err %v", refs, err)
	}
}

func TestUpdateRefusesStaleEdit(t *testing.T) {
	r := newDeployRig(t, nil)
	row := r.row(t)
	edit := updateEditor(t, r, row)
	base := row.UpdatedAt
	if err := edit(3001, &base); err != nil {
		t.Fatal(err)
	}
	next := savedPort(t, r, "edit A", 3001)
	if !next.After(base) {
		t.Fatalf("edit A kept updated_at %v", next)
	}
	if err := edit(3002, &base); !errors.Is(err, ErrStale) {
		t.Fatalf("edit B from the same base: %v", err)
	}
	if got := savedPort(t, r, "stale edit B", 3001); !got.Equal(next) {
		t.Fatalf("stale edit B moved updated_at to %v", got)
	}
	if err := edit(3002, &next); err != nil {
		t.Fatalf("edit B from the new base: %v", err)
	}
	savedPort(t, r, "edit B", 3002)
	if err := edit(3003, nil); err != nil {
		t.Fatalf("edit without a base: %v", err)
	}
	savedPort(t, r, "edit without a base", 3003)
}

func TestConcurrentUpdatesFromOneBase(t *testing.T) {
	r := newDeployRig(t, nil)
	row := r.row(t)
	edit := updateEditor(t, r, row)
	base := row.UpdatedAt
	for round := range 10 {
		ports := []int{4000 + 2*round, 4001 + 2*round}
		errs := make([]error, len(ports))
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i, port := range ports {
			wg.Go(func() {
				<-start
				errs[i] = edit(port, &base)
			})
		}
		close(start)
		wg.Wait()
		winner := -1
		for i, err := range errs {
			switch {
			case err == nil && winner == -1:
				winner = i
			case errors.Is(err, ErrStale):
			default:
				t.Fatalf("round %d: edits from one base: %v", round, errs)
			}
		}
		if winner == -1 {
			t.Fatalf("round %d: both edits were refused", round)
		}
		next := savedPort(t, r, fmt.Sprintf("round %d", round), ports[winner])
		if !next.After(base) {
			t.Fatalf("round %d: updated_at stayed %v", round, next)
		}
		base = next
	}
}

func updateEditor(t *testing.T, r *deployRig, row db.App) func(int, *time.Time) error {
	t.Helper()
	spec, err := r.svc.spec(row)
	if err != nil {
		t.Fatal(err)
	}
	return func(port int, base *time.Time) error {
		sp := spec
		sp.Run.Port = port
		_, err := r.svc.Update(t.Context(), row.ID, AppInput{Name: row.Name, Spec: sp, Base: base})
		return err
	}
}

func savedPort(t *testing.T, r *deployRig, step string, port int) time.Time {
	t.Helper()
	row := r.row(t)
	sp, err := r.svc.spec(row)
	if err != nil {
		t.Fatal(err)
	}
	if sp.Run.Port != port {
		t.Fatalf("%s: saved port %d, want %d", step, sp.Run.Port, port)
	}
	return row.UpdatedAt
}

func TestBitbucketEditSequence(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	tok := "bb-token"
	sp := validSpec()
	sp.Source = AppSource{URL: "https://bitbucket.org/acme/shop.git", Auth: "token"}
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: sp, Token: &tok})
	if err != nil {
		t.Fatal(err)
	}
	if a.Spec.Source.Provider != "bitbucket" || tokenUser(a.Spec.Source.Provider) != "x-token-auth" {
		t.Fatalf("provider %q", a.Spec.Source.Provider)
	}
	secret, err := svc.WebhookSecret(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	sha := "0123456789abcdef0123456789abcdef01234567"
	hook := func(event, body string) (*HookResult, error) {
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, WebhookPath+a.ID, strings.NewReader(body))
		r.Header.Set("X-Event-Key", event)
		r.Header.Set("X-Hub-Signature", "sha256="+sign(secret, []byte(body)))
		return svc.Webhook(ctx, a.ID, r, []byte(body))
	}
	push := func(branch, hash string) string {
		return `{"push":{"changes":[{"new":{"type":"branch","name":"` + branch + `","target":{"hash":"` + hash + `"}}}]}}`
	}
	steps := []struct {
		name, event, body, status string
	}{
		{"ping", "diagnostics:ping", `{}`, "ok"},
		{"other branch", "repo:push", push("dev", sha), "ignored"},
		{"pull request", "pullrequest:created", `{}`, "ignored"},
		{"branch deleted", "repo:push", `{"push":{"changes":[{"new":null,"old":{"type":"branch","name":"main","target":{"hash":"x"}}}]}}`, "ignored"},
		{"push", "repo:push", push("main", sha), "queued"},
		{"same commit", "repo:push", push("main", sha), "ignored"},
	}
	for _, st := range steps {
		res, err := hook(st.event, st.body)
		if err != nil || res.Status != st.status {
			t.Fatalf("%s: %+v %v", st.name, res, err)
		}
		if st.status == "queued" {
			rel, _ := svc.deps.Store.Q.GetAppRelease(ctx, res.Release)
			if rel.CommitSha != sha || rel.Ref != "main" {
				t.Fatalf("%s: release %+v", st.name, rel)
			}
		}
	}
	sp = a.Spec
	sp.Source.Provider = "gitlab"
	b, err := svc.Update(ctx, a.ID, AppInput{Spec: sp})
	if err != nil || b.Spec.Source.Provider != "gitlab" {
		t.Fatalf("explicit provider kept: %+v %v", b, err)
	}
}

func TestHookHandlerWithTheStoreDown(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	keyID, _, _ := svc.CreateKey(ctx)
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: validSpec(), KeyID: keyID})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.deps.Store.Close(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{a.ID, GitHubHookID} {
		w := httptest.NewRecorder()
		if httpxtest.Aborted(http.HandlerFunc(svc.HookHandler), w, httptest.NewRequestWithContext(ctx, http.MethodPost, WebhookPath+id, strings.NewReader("{}"))) || w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s with the store down: %d", id, w.Code)
		}
	}
}

func TestCreateChecksSiteName(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	var asked []string
	svc.deps.CheckSite = func(_ context.Context, ref SiteRef) error {
		asked = append(asked, ref.App+":"+ref.Static)
		if ref.Domain != "" && strings.HasPrefix(ref.App, "ingrest-") {
			return fielderr.New(ErrInvalid, "name", "%s is reserved", ref.App)
		}
		return nil
	}
	count := func(step string, want int) {
		t.Helper()
		list, err := svc.List(ctx)
		if err != nil || len(list) != want {
			t.Fatalf("%s: %d apps, %v", step, len(list), err)
		}
	}
	static := validSpec()
	static.Build = AppBuild{Builder: "static", Command: "bun run build"}
	var fe *fielderr.Error
	if _, err := svc.Create(ctx, AppInput{Name: "ingrest-site", Spec: static, KeyID: mustKey(t, svc)}); !errors.As(err, &fe) || fe.Field != "name" {
		t.Fatalf("reserved static: %v", err)
	}
	count("after the reserved static app", 0)
	noSite := validSpec()
	noSite.Run.Domain = ""
	if _, err := svc.Create(ctx, AppInput{Name: "ingrest-worker", Spec: noSite, KeyID: mustKey(t, svc)}); err != nil {
		t.Fatalf("app without a site: %v", err)
	}
	count("after the app without a site", 1)
	if _, err := svc.Create(ctx, AppInput{Name: "landing", Spec: static, KeyID: mustKey(t, svc)}); err != nil {
		t.Fatalf("renamed static: %v", err)
	}
	count("after the renamed static app", 2)
	if _, err := svc.Create(ctx, AppInput{Name: "landing", Spec: static, KeyID: mustKey(t, svc)}); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate static: %v", err)
	}
	count("after the duplicate", 2)
	internal := static
	internal.Run.Domain = ""
	if _, err := svc.Create(ctx, AppInput{Name: "ingrest-docs", Spec: internal, KeyID: mustKey(t, svc)}); err != nil {
		t.Fatalf("static without a site: %v", err)
	}
	count("after the static app without a site", 3)
	if !slices.Equal(asked, []string{"ingrest-site:current", "landing:current", "ingrest-docs:current"}) {
		t.Fatalf("checked %v", asked)
	}
}
