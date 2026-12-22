package apps

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var (
	testKeyOnce sync.Once
	testKeyPEM  string
)

func testGitHubKey(t *testing.T) string {
	t.Helper()
	testKeyOnce.Do(func() {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		testKeyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	})
	return testKeyPEM
}

type fakeGitHub struct {
	id      int64
	mu      sync.Mutex
	full    string
	aliases map[string]string
	head    string
	tags    []string
	pulls   int
	down    bool
	badAcct int64
}

func (g *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	if g.down {
		reply(http.StatusBadGateway, map[string]string{"message": "down"})
		return
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page == 0 {
		page = 1
	}
	path := r.URL.Path
	for old, now := range g.aliases {
		path = strings.Replace(path, "/repos/"+old, "/repos/"+now, 1)
	}
	repo := "/repos/" + g.full
	id := cmp.Or(g.id, 7)
	switch {
	case path == "/app/installations":
		reply(http.StatusOK, []map[string]any{{"id": 1, "account": map[string]string{"login": "acme"}}, {"id": 2, "account": map[string]string{"login": "bad"}}})
	case strings.HasSuffix(path, "/access_tokens"):
		var in struct {
			Repositories []string `json:"repositories"`
			IDs          []int64  `json:"repository_ids"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		_, name, _ := strings.Cut(g.full, "/")
		if len(in.Repositories) > 0 && in.Repositories[0] != name || len(in.IDs) > 0 && in.IDs[0] != id {
			reply(http.StatusUnprocessableEntity, map[string]string{"message": "no such repository"})
			return
		}
		if g.badAcct != 0 && strings.Contains(path, "/"+strconv.FormatInt(g.badAcct, 10)+"/") {
			reply(http.StatusForbidden, map[string]string{"message": "suspended"})
			return
		}
		reply(http.StatusCreated, map[string]any{"token": "tok", "expires_at": time.Now().Add(time.Hour)})
	case path == repo+"/installation":
		reply(http.StatusOK, map[string]any{"id": 1})
	case path == repo:
		reply(http.StatusOK, map[string]any{"id": id, "full_name": g.full, "clone_url": "https://github.com/" + g.full + ".git"})
	case strings.HasPrefix(path, repo+"/commits/"):
		reply(http.StatusOK, map[string]string{"sha": g.head})
	case path == repo+"/tags":
		out := []map[string]any{}
		from, to := (page-1)*100, min(page*100, len(g.tags))
		for i := from; i < to; i++ {
			out = append(out, map[string]any{"name": g.tags[i], "commit": map[string]string{"sha": fmt.Sprintf("%040d", i+1)}})
		}
		reply(http.StatusOK, out)
	case path == repo+"/pulls":
		out := []map[string]any{}
		from, to := (page-1)*100, min(page*100, g.pulls)
		for i := from; i < to; i++ {
			out = append(out, map[string]any{
				"number": i + 1, "title": "t", "html_url": "u", "user": map[string]string{"login": "ann"},
				"head": map[string]any{"ref": "b" + strconv.Itoa(i+1), "sha": strings.Repeat("a", 40), "repo": map[string]string{"full_name": g.full}},
				"base": map[string]any{"ref": "main", "repo": map[string]string{"full_name": g.full}},
			})
		}
		reply(http.StatusOK, out)
	case path == "/installation/repositories":
		reply(http.StatusOK, map[string]any{"repositories": []map[string]any{{"full_name": g.full, "clone_url": "https://github.com/" + g.full + ".git"}}})
	default:
		reply(http.StatusNotFound, map[string]string{"message": "Not Found"})
	}
}

func (g *fakeGitHub) set(f func(*fakeGitHub)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f(g)
}

type pollRig struct {
	svc *Service
	gh  *fakeGitHub
	id  string
}

func newPollRig(t *testing.T, tune func(*AppSpec)) *pollRig {
	t.Helper()
	svc := newTestService(t)
	ctx := t.Context()
	gh := &fakeGitHub{full: "acme/shop", head: strings.Repeat("1", 40)}
	srv := httptest.NewServer(http.HandlerFunc(gh.serve))
	t.Cleanup(srv.Close)
	svc.gh.api = srv.URL
	if err := svc.saveGitHub(ctx, &githubSecrets{ID: 42, PEM: testGitHubKey(t), WebhookSecret: "s"}); err != nil {
		t.Fatal(err)
	}
	svc.runner = jobs.NewRunner(svc.deps.Store, events.NewBroker(), 1)
	svc.runner.Register(jobs.Kind{Name: JobDeploy, Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
	svc.runner.Register(jobs.Kind{Name: JobDelete, Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
	sp := AppSpec{Source: AppSource{URL: "https://github.com/acme/shop.git", Auth: AuthGitHubApp}, Build: AppBuild{Builder: "railpack"}, Run: AppRun{Port: 3000}}
	if tune != nil {
		tune(&sp)
	}
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: sp})
	if err != nil {
		t.Fatal(err)
	}
	return &pollRig{svc: svc, gh: gh, id: a.ID}
}

func (r *pollRig) releases(t *testing.T) []db.AppRelease {
	t.Helper()
	rels, err := r.svc.deps.Store.Q.ListAppReleases(t.Context(), db.ListAppReleasesParams{AppID: r.id, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return rels
}

func (r *pollRig) poll(t *testing.T) {
	t.Helper()
	if err := r.svc.Poll(t.Context(), false); err != nil {
		t.Fatal(err)
	}
}

func TestPollBranchSequence(t *testing.T) {
	r := newPollRig(t, nil)
	r.poll(t)
	if len(r.releases(t)) != 0 {
		t.Fatal("the first poll must only record the head")
	}
	r.gh.set(func(g *fakeGitHub) { g.head = strings.Repeat("2", 40) })
	r.poll(t)
	if got := r.releases(t); len(got) != 1 || got[0].CommitSha != strings.Repeat("2", 40) {
		t.Fatalf("new commit: %+v", got)
	}
	r.poll(t)
	if len(r.releases(t)) != 1 {
		t.Fatal("the same head deployed twice")
	}

	row, _ := r.svc.row(t.Context(), r.id)
	sp, _ := r.svc.spec(row)
	sp.Source.Branch = "stable"
	r.gh.set(func(g *fakeGitHub) { g.head = strings.Repeat("3", 40) })
	if _, err := r.svc.Update(t.Context(), r.id, AppInput{Name: "shop", Spec: sp}); err != nil {
		t.Fatal(err)
	}
	r.poll(t)
	if len(r.releases(t)) != 1 {
		t.Fatal("changing the branch deployed on its own")
	}
	r.gh.set(func(g *fakeGitHub) { g.head = strings.Repeat("4", 40) })
	r.poll(t)
	if got := r.releases(t); len(got) != 2 || got[0].Ref != "stable" {
		t.Fatalf("push to the new branch: %+v", got)
	}
}

func TestPollTagsPicksNewest(t *testing.T) {
	r := newPollRig(t, func(sp *AppSpec) { sp.Source.Trigger, sp.Source.Branch = "tag", "v*" })
	r.gh.set(func(g *fakeGitHub) { g.tags = []string{"v1.8"} })
	r.poll(t)
	if len(r.releases(t)) != 0 {
		t.Fatal("the first poll must only record tags")
	}
	r.gh.set(func(g *fakeGitHub) { g.tags = []string{"v1.9", "v1.10", "v1.8", "other"} })
	r.poll(t)
	got := r.releases(t)
	if len(got) != 1 || got[0].Ref != "v1.10" {
		t.Fatalf("tags: %+v", got)
	}
}

func TestPollTagsReadsAllPages(t *testing.T) {
	r := newPollRig(t, func(sp *AppSpec) { sp.Source.Trigger, sp.Source.Branch = "tag", "v*" })
	var tags []string
	for i := range 150 {
		tags = append(tags, fmt.Sprintf("x%d", i))
	}
	r.gh.set(func(g *fakeGitHub) { g.tags = tags })
	r.poll(t)
	r.gh.set(func(g *fakeGitHub) { g.tags = append(tags, "v2.0") })
	r.poll(t)
	if got := r.releases(t); len(got) != 1 || got[0].Ref != "v2.0" {
		t.Fatalf("tag on the second page: %+v", got)
	}
}

func TestFailedFirstPollDoesNotDeployOldTags(t *testing.T) {
	r := newPollRig(t, func(sp *AppSpec) { sp.Source.Trigger, sp.Source.Branch = "tag", "v*" })
	r.gh.set(func(g *fakeGitHub) { g.tags, g.down = []string{"v1.0", "v1.1"}, true })
	if err := r.svc.Poll(t.Context(), false); err == nil {
		t.Fatal("poll must report the failure")
	}
	r.gh.set(func(g *fakeGitHub) { g.down = false })
	r.poll(t)
	if len(r.releases(t)) != 0 {
		t.Fatalf("old tags deployed after a failed first poll: %+v", r.releases(t))
	}
}

func TestPollFailuresReachTheApp(t *testing.T) {
	r := newPollRig(t, nil)
	board := drift.New()
	r.svc.deps.Drift = board
	r.poll(t)
	r.gh.set(func(g *fakeGitHub) { g.down = true })
	for i := 1; i <= pollFailLimit; i++ {
		err := r.svc.Poll(t.Context(), false)
		if err == nil {
			t.Fatal("poll must report the failure")
		}
		a, err := r.svc.Get(t.Context(), r.id)
		if err != nil {
			t.Fatal(err)
		}
		visible := a.PollError != "" && len(board.List()) == 1
		if visible != (i == pollFailLimit) {
			t.Fatalf("failure %d: error %q, drift %v", i, a.PollError, board.List())
		}
	}
	r.gh.set(func(g *fakeGitHub) { g.down = false; g.head = strings.Repeat("2", 40) })
	r.poll(t)
	a, _ := r.svc.Get(t.Context(), r.id)
	if a.PollError != "" || len(board.List()) != 0 {
		t.Fatalf("not cleared: %q %v", a.PollError, board.List())
	}
	if len(r.releases(t)) != 1 {
		t.Fatal("a commit pushed during the outage must deploy")
	}
}

func TestPollFollowsRename(t *testing.T) {
	r := newPollRig(t, nil)
	r.poll(t)
	r.gh.set(func(g *fakeGitHub) {
		g.full = "acme/store"
		g.aliases = map[string]string{"acme/shop": "acme/store"}
		g.head = strings.Repeat("2", 40)
	})
	r.svc.gh.reset()
	r.poll(t)
	row, _ := r.svc.row(t.Context(), r.id)
	sp, _ := r.svc.spec(row)
	if sp.Source.URL != "https://github.com/acme/store.git" {
		t.Fatalf("url %s", sp.Source.URL)
	}
	if len(r.releases(t)) != 0 {
		t.Fatal("a rename must not deploy on its own")
	}
	r.gh.set(func(g *fakeGitHub) { g.head = strings.Repeat("3", 40) })
	r.poll(t)
	if len(r.releases(t)) != 1 {
		t.Fatal("polling must go on under the new name")
	}
}

func TestPollDoesNotCloseBeyondTheLastPage(t *testing.T) {
	r := newPollRig(t, func(sp *AppSpec) {
		sp.Preview = &AppPreview{Enabled: true, Domain: "preview.example.com", Limit: 2000}
	})
	r.gh.set(func(g *fakeGitHub) { g.pulls = 1500 })
	r.poll(t)
	st, err := r.svc.loadPoll(t.Context(), r.id)
	if err != nil || len(st.Pulls) != pollMaxPages*100 {
		t.Fatalf("seen %d %v", len(st.Pulls), err)
	}
	ctx := t.Context()
	st.Pulls["1400"] = strings.Repeat("a", 40)
	if err := r.svc.savePoll(ctx, r.id, st); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.deps.Store.Q.InsertPreviewApp(ctx, db.InsertPreviewAppParams{ID: "01990000-0000-7000-8000-000000000001", NodeID: "local", Name: "shop-pr-1400", Spec: "{}", WebhookSecret: []byte("x"), ParentID: r.id, PreviewNumber: 1400, Preview: "{}"}); err != nil {
		t.Fatal(err)
	}
	r.poll(t)
	if _, err := r.svc.deps.Store.Q.GetPreviewApp(ctx, db.GetPreviewAppParams{ParentID: r.id, PreviewNumber: 1400}); err != nil {
		t.Fatal(err)
	}
	jobsList, err := r.svc.runner.List(ctx, jobs.ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jobsList {
		if j.Kind == JobDelete {
			t.Fatalf("a preview beyond the last page was closed: %+v", j)
		}
	}
}

func TestPreviewLimitRetriedWhenASlotFrees(t *testing.T) {
	r := newPollRig(t, func(sp *AppSpec) {
		sp.Preview = &AppPreview{Enabled: true, Domain: "preview.example.com", Limit: 1}
	})
	r.poll(t)
	r.gh.set(func(g *fakeGitHub) { g.pulls = 2 })
	r.poll(t)
	rows, _ := r.svc.deps.Store.Q.ListPreviewApps(t.Context(), r.id)
	if len(rows) != 1 {
		t.Fatalf("previews %d", len(rows))
	}
	st, _ := r.svc.loadPoll(t.Context(), r.id)
	if len(st.Pulls) != 1 {
		t.Fatalf("the refused pull request must stay unseen: %v", st.Pulls)
	}
	if err := r.svc.deps.Store.Q.DeleteApp(t.Context(), rows[0].ID); err != nil {
		t.Fatal(err)
	}
	r.poll(t)
	rows, _ = r.svc.deps.Store.Q.ListPreviewApps(t.Context(), r.id)
	if len(rows) != 1 || rows[0].PreviewNumber != 2 {
		t.Fatalf("slot freed: %+v", rows)
	}
}

func TestMetaEventDoesNotRevivePreview(t *testing.T) {
	r := newPollRig(t, func(sp *AppSpec) {
		sp.Preview = &AppPreview{Enabled: true, Domain: "preview.example.com", Limit: 3}
	})
	row, _ := r.svc.row(t.Context(), r.id)
	res, err := r.svc.handlePull(t.Context(), row, &prEvent{Action: "meta", PreviewInfo: PreviewInfo{Number: 5, Ref: "x"}}, "t")
	if err != nil || res.Status != "ignored" {
		t.Fatalf("%+v %v", res, err)
	}
	if rows, _ := r.svc.deps.Store.Q.ListPreviewApps(t.Context(), r.id); len(rows) != 0 {
		t.Fatal("an edit created a preview")
	}
}

func TestPreviewNameCollisions(t *testing.T) {
	r := newPollRig(t, func(sp *AppSpec) {
		sp.Preview = &AppPreview{Enabled: true, Domain: "preview.example.com", Limit: 3}
	})
	if _, err := r.svc.Create(t.Context(), AppInput{Name: "shop-pr-7", Spec: validSpec(), KeyID: mustKey(t, r.svc)}); err != nil {
		t.Fatal(err)
	}
	row, _ := r.svc.row(t.Context(), r.id)
	res, err := r.svc.handlePull(t.Context(), row, &prEvent{Action: "open", PreviewInfo: PreviewInfo{Number: 7, Ref: "x"}}, "t")
	if err != nil || res.Status != "ignored" || !strings.Contains(res.Reason, "taken") {
		t.Fatalf("%+v %v", res, err)
	}
	long1 := strings.Repeat("a", 38) + "bc"
	long2 := strings.Repeat("a", 38) + "bd"
	if previewName(long1, 7) == previewName(long2, 7) {
		t.Fatal("two parents truncate to the same preview name")
	}
	if got := previewName(long1, 7); len(got) > 40 || !nameRe.MatchString(got) {
		t.Fatalf("name %q", got)
	}
}

func mustKey(t *testing.T, s *Service) string {
	t.Helper()
	k, _, err := s.CreateKey(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestConcurrentOpenCreatesOnePreview(t *testing.T) {
	r := newPollRig(t, func(sp *AppSpec) {
		sp.Preview = &AppPreview{Enabled: true, Domain: "preview.example.com", Limit: 3}
	})
	row, _ := r.svc.row(t.Context(), r.id)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := r.svc.handlePull(context.Background(), row, &prEvent{Action: "open", PreviewInfo: PreviewInfo{Number: 9, Ref: "x"}, SHA: strings.Repeat("c", 40)}, "t"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if rows, _ := r.svc.deps.Store.Q.ListPreviewApps(t.Context(), r.id); len(rows) != 1 {
		t.Fatalf("previews %d", len(rows))
	}
}

func TestGitHubReposSkipsBadInstallation(t *testing.T) {
	r := newPollRig(t, nil)
	r.gh.set(func(g *fakeGitHub) { g.badAcct = 2 })
	repos, err := r.svc.GitHubRepos(t.Context())
	if err != nil || len(repos) != 1 || repos[0].Account != "acme" {
		t.Fatalf("%+v %v", repos, err)
	}
}

func TestSetupStateSurvivesRestart(t *testing.T) {
	r := newPollRig(t, nil)
	if _, err := r.svc.GitHubManifest(t.Context(), "https://panel.acme.com", "", ""); err != nil {
		t.Fatal(err)
	}
	pending, err := r.svc.loadPending(t.Context())
	if err != nil || len(pending) != 1 {
		t.Fatalf("%v %v", pending, err)
	}
	var state string
	for k := range pending {
		state = k
	}
	restarted := NewService(r.svc.deps)
	after, err := restarted.loadPending(t.Context())
	if err != nil || !after[state].Webhook {
		t.Fatalf("after restart %v %v", after, err)
	}
	if _, err := restarted.GitHubConvert(t.Context(), "code", "wrong"); !errors.Is(err, ErrGitHubState) {
		t.Fatalf("unknown state: %v", err)
	}
	pending[state] = githubPending{Expires: time.Now().Add(-time.Minute)}
	if err := restarted.savePending(t.Context(), pending); err != nil {
		t.Fatal(err)
	}
	if got, _ := restarted.loadPending(t.Context()); len(got) != 0 {
		t.Fatalf("expired state kept: %v", got)
	}
}

func TestServicesDoNotShareGitHubCaches(t *testing.T) {
	a, b := newGitHubState(), newGitHubState()
	a.repos["x"] = githubRepoRef{install: 1, id: 2}
	if len(b.repos) != 0 {
		t.Fatal("shared state")
	}
	a.reset()
	if len(a.repos) != 0 {
		t.Fatal("reset left entries")
	}
}

func TestValidRef(t *testing.T) {
	for _, ok := range []string{"main", "feature/#123", "fix/user@host", "a=b!c%d", "ветка/1", "release-1.2", "refs/pull/7/head"} {
		if !validRef(ok, false) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "a..b", "a b", "a~1", "a^", "a:b", "a?", "a[", "a\\b", "/a", "a/", "a//b", ".a", "a/.b", "a.lock", "a.lock/b", "a.", "@", "a@{1", "-a", "a*", "a\x7fb", strings.Repeat("a", 201)} {
		if validRef(bad, false) {
			t.Errorf("%q accepted", bad)
		}
	}
	if !validRef("v*", true) || validRef("v*", false) {
		t.Error("the star belongs to tag patterns only")
	}
}

func TestSSHPasswordRefused(t *testing.T) {
	if _, err := checkURL("ssh://git:hunter2@host/repo.git"); err == nil {
		t.Fatal("password accepted")
	}
	if _, err := checkURL("ssh://git@host/repo.git"); err != nil {
		t.Fatal(err)
	}
}

func TestStatusAPIKeepsPort(t *testing.T) {
	r := newStatusReporter(AppSource{Provider: "gitea", URL: "https://git.example.com:3000/acme/shop"}, "t", "s", "a", "", nil)
	if r.api != "https://git.example.com:3000/api/v1" {
		t.Fatalf("api %s", r.api)
	}
	r = newStatusReporter(AppSource{Provider: "gitlab", URL: "git@gitlab.example.com:acme/shop.git"}, "t", "s", "a", "", nil)
	if r.api != "https://gitlab.example.com/api/v4" {
		t.Fatalf("api %s", r.api)
	}
}

func TestStatusRefusalReachesTheLog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	defer srv.Close()
	var lines []string
	r := &statusReporter{api: srv.URL, kind: "gitea", repo: "a/b", sha: "s", client: srv.Client(), warn: func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }}
	r.pending(t.Context())
	if len(lines) != 1 || !strings.Contains(lines[0], "403") {
		t.Fatalf("log %v", lines)
	}
}

func TestStatusUsesFreshGitHubToken(t *testing.T) {
	r := newPollRig(t, nil)
	row, _ := r.svc.row(t.Context(), r.id)
	sp, _ := r.svc.spec(row)
	d := &deployRun{s: r.svc, app: row, spec: sp, status: &statusReporter{token: "expired"}}
	d.refreshStatusToken(t.Context())
	if d.status.token != "tok" {
		t.Fatalf("token %q", d.status.token)
	}
}

func TestSecretStaysSecretWithoutNewValue(t *testing.T) {
	s := newTestService(t)
	old := []EnvVar{{Key: "API", Value: "v", Secret: true, Scope: "runtime"}}
	if _, err := s.mergeEnv(old, []AppEnvInput{{Key: "API"}}); err == nil {
		t.Fatal("a secret turned plain without a new value")
	}
	nv := "new"
	got, err := s.mergeEnv(old, []AppEnvInput{{Key: "API", Value: &nv}})
	if err != nil || got[0].Value != "new" || got[0].Secret {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = s.mergeEnv(old, []AppEnvInput{{Key: "API", Secret: true}})
	if err != nil || got[0].Value != "v" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestStoredTokenDroppedForNewHost(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	tok := "ghp_secret"
	sp := AppSpec{Source: AppSource{URL: "https://github.com/acme/shop", Auth: "token"}, Build: AppBuild{Builder: "railpack"}, Run: AppRun{Port: 3000}}
	a, err := s.Create(ctx, AppInput{Name: "shop", Token: &tok, Spec: sp})
	if err != nil {
		t.Fatal(err)
	}
	sp.Source.URL = "https://github.com/acme/other"
	if _, err := s.Update(ctx, a.ID, AppInput{Name: "shop", Spec: sp}); err != nil {
		t.Fatalf("same host: %v", err)
	}
	sp.Source.URL = "https://evil.example/acme/shop"
	if _, err := s.Update(ctx, a.ID, AppInput{Name: "shop", Spec: sp}); err == nil {
		t.Fatal("the stored token went to another host")
	}
	nt := "new"
	if _, err := s.Update(ctx, a.ID, AppInput{Name: "shop", Spec: sp, Token: &nt}); err != nil {
		t.Fatal(err)
	}
}

func TestCheckoutFindsTheOtherRefKind(t *testing.T) {
	dir, _ := testRepo(t)
	tag := func(args ...string) {
		t.Helper()
		c := execGit(t, dir, args...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	tag("tag", "v1.0")
	for _, src := range []AppSource{{URL: dir, Auth: "none"}, {URL: dir, Auth: "none", Trigger: "tag"}} {
		out := filepath.Join(t.TempDir(), "w")
		if err := os.MkdirAll(out, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := Checkout(t.Context(), out, src, "v1.0", &Credentials{}, nil); err != nil {
			t.Fatalf("tag, trigger %q: %v", src.Trigger, err)
		}
		out = filepath.Join(t.TempDir(), "w")
		if _, err := Checkout(t.Context(), out, src, "master-missing", &Credentials{}, nil); !errors.Is(err, errRefNotFound) {
			t.Fatalf("missing ref: %v", err)
		}
	}
}

func TestHostKeyChangeIsReported(t *testing.T) {
	c := &Credentials{HostKey: "ssh-ed25519 AAAA"}
	key, err := generateTestHostKey()
	if err != nil {
		t.Fatal(err)
	}
	err = c.hostKeyCallback("", nil, key)
	if !errors.Is(err, errHostKeyChanged) || strings.Contains(err.Error(), "clear the pinned key") {
		t.Fatalf("%v", err)
	}
}

func execGit(t *testing.T, dir string, args ...string) *exec.Cmd {
	t.Helper()
	c := exec.CommandContext(t.Context(), "git", args...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	return c
}

func generateTestHostKey() (ssh.PublicKey, error) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return ssh.NewPublicKey(pub)
}

func TestPollBacksOffWhileWebhooksArrive(t *testing.T) {
	r := newPollRig(t, nil)
	ctx := t.Context()
	now := time.Now()
	r.svc.now = func() time.Time { return now }
	deliver := func(source string, code int, at time.Time) {
		RecordDelivery(ctx, r.svc.deps.Store.Q, DeliveryTarget{App: r.id}, HookDelivery{At: at, Source: source, Event: "push", Status: "accepted", Code: code})
	}
	polls := func(step string, want bool) {
		t.Helper()
		r.gh.set(func(g *fakeGitHub) { g.down = true })
		err := r.svc.Poll(ctx, false)
		r.gh.set(func(g *fakeGitHub) { g.down = false })
		if (err != nil) != want {
			t.Fatalf("%s: polled=%v, want %v", step, err != nil, want)
		}
		if want {
			r.poll(t)
		}
	}
	r.poll(t)
	polls("no webhook yet", true)
	deliver("github", http.StatusUnauthorized, now)
	polls("only a refused webhook", true)
	deliver("token", http.StatusAccepted, now)
	polls("a token hook is not GitHub", true)
	deliver("github", http.StatusAccepted, now.Add(-webhookAliveFor-time.Minute))
	polls("webhook older than a day", true)
	deliver("github", http.StatusAccepted, now)
	polls("live webhook, fresh poll", false)
	r.gh.set(func(g *fakeGitHub) { g.down = true })
	if err := r.svc.Poll(ctx, true); err == nil {
		t.Fatal("manual run skipped an app with a live webhook")
	}
	r.gh.set(func(g *fakeGitHub) { g.down = false })
	r.poll(t)
	polls("live webhook after a manual run", false)
	now = now.Add(pollWithWebhook - time.Minute)
	polls("live webhook, poll not due", false)
	now = now.Add(2 * time.Minute)
	polls("live webhook, poll due", true)
	polls("polled again just now", false)
	row, _ := r.svc.row(ctx, r.id)
	sp, _ := r.svc.spec(row)
	sp.Source.Branch = "stable"
	if _, err := r.svc.Update(ctx, r.id, AppInput{Name: "shop", Spec: sp}); err != nil {
		t.Fatal(err)
	}
	polls("source changed", true)
	r.gh.set(func(g *fakeGitHub) { g.head = strings.Repeat("5", 40) })
	now = now.Add(webhookAliveFor)
	r.poll(t)
	if got := r.releases(t); len(got) != 1 || got[0].CommitSha != strings.Repeat("5", 40) {
		t.Fatalf("webhooks stopped, poll deploys again: %+v", got)
	}
}

func TestFollowRenameKeepsConcurrentEdits(t *testing.T) {
	r := newPollRig(t, nil)
	r.poll(t)
	r.gh.set(func(g *fakeGitHub) {
		g.full = "acme/store"
		g.aliases = map[string]string{"acme/shop": "acme/store"}
	})
	r.svc.gh.reset()
	ctx := t.Context()
	read := func() (db.App, *AppSpec) {
		row, err := r.svc.row(ctx, r.id)
		if err != nil {
			t.Fatal(err)
		}
		sp, err := r.svc.spec(row)
		if err != nil {
			t.Fatal(err)
		}
		return row, &sp
	}
	stale, staleSpec := read()
	edited, sp := read()
	sp.Source.Branch = "release"
	raw, _ := json.Marshal(sp)
	if n, err := r.svc.deps.Store.Q.SetAppSpec(ctx, db.SetAppSpecParams{Spec: string(raw), UpdatedAt: nextStamp(edited.UpdatedAt), ID: r.id, Base: edited.UpdatedAt}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err := r.svc.appToken(ctx, stale, staleSpec); !errors.Is(err, ErrStale) {
		t.Fatalf("rename from a stale row: %v", err)
	}
	if staleSpec.Source.URL != "https://github.com/acme/shop.git" {
		t.Fatalf("a stale rename changed the caller's spec: %s", staleSpec.Source.URL)
	}
	if _, now := read(); now.Source.Branch != "release" || now.Source.URL != "https://github.com/acme/shop.git" {
		t.Fatalf("after a stale rename: branch %s url %s", now.Source.Branch, now.Source.URL)
	}
	fresh, freshSpec := read()
	if _, err := r.svc.appToken(ctx, fresh, freshSpec); err != nil || freshSpec.Source.URL != "https://github.com/acme/store.git" {
		t.Fatalf("rename: url %s, %v", freshSpec.Source.URL, err)
	}
	after, now := read()
	if now.Source.Branch != "release" || now.Source.URL != "https://github.com/acme/store.git" {
		t.Fatalf("after the rename: branch %s url %s", now.Source.Branch, now.Source.URL)
	}
	if !after.UpdatedAt.After(fresh.UpdatedAt) {
		t.Fatalf("the rename kept updated_at %s: an edit from the old base would undo it", after.UpdatedAt)
	}
}

func TestAppStampsOnlyMoveForward(t *testing.T) {
	r := newPollRig(t, nil)
	ctx := t.Context()
	prev, err := r.svc.row(ctx, r.id)
	if err != nil {
		t.Fatal(err)
	}
	steps := []func() error{
		func() error { _, err := r.svc.SetPaused(ctx, r.id, true); return err },
		func() error { _, err := r.svc.RotateWebhookSecret(ctx, r.id); return err },
		func() error { _, err := r.svc.SetPaused(ctx, r.id, false); return err },
		func() error { _, err := r.svc.RotateWebhookSecret(ctx, r.id); return err },
	}
	for i, step := range steps {
		if err := step(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		now, err := r.svc.row(ctx, r.id)
		if err != nil {
			t.Fatal(err)
		}
		if !now.UpdatedAt.After(prev.UpdatedAt) {
			t.Fatalf("step %d kept updated_at %s: an edit from the old base would pass", i, now.UpdatedAt)
		}
		sp, _ := r.svc.spec(now)
		raw, _ := json.Marshal(sp)
		if n, err := r.svc.deps.Store.Q.SetAppSpec(ctx, db.SetAppSpecParams{Spec: string(raw), UpdatedAt: nextStamp(prev.UpdatedAt), ID: r.id, Base: prev.UpdatedAt}); err != nil || n != 0 {
			t.Fatalf("step %d: a write from the old base went through: %d %v", i, n, err)
		}
		prev = now
	}
}

func TestPollOnlyAppsWithWork(t *testing.T) {
	r := newPollRig(t, nil)
	ctx := t.Context()
	steps := []struct {
		name   string
		edit   func(*AppSpec)
		polled bool
	}{
		{"branch", func(*AppSpec) {}, true},
		{"manual", func(sp *AppSpec) { sp.Source.Trigger = "manual" }, false},
		{"manual with previews", func(sp *AppSpec) {
			sp.Preview = &AppPreview{Enabled: true, Domain: "preview.example.com"}
		}, true},
		{"manual, previews off", func(sp *AppSpec) { sp.Preview.Enabled = false }, false},
		{"tag", func(sp *AppSpec) { sp.Source.Trigger, sp.Source.Branch = "tag", "v*" }, true},
		{"manual again", func(sp *AppSpec) { sp.Source.Trigger, sp.Source.Branch = "manual", "main" }, false},
		{"branch again", func(sp *AppSpec) { sp.Source.Trigger = "branch" }, true},
	}
	for _, st := range steps {
		row, err := r.svc.row(ctx, r.id)
		if err != nil {
			t.Fatal(err)
		}
		sp, err := r.svc.spec(row)
		if err != nil {
			t.Fatal(err)
		}
		st.edit(&sp)
		if _, err := r.svc.Update(ctx, r.id, AppInput{Name: "shop", Spec: sp}); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		for _, manual := range []bool{false, true} {
			if err := r.svc.deps.Store.Q.DeleteSetting(ctx, pollSettingPrefix+r.id); err != nil {
				t.Fatal(err)
			}
			if err := r.svc.Poll(ctx, manual); err != nil {
				t.Fatalf("%s: %v", st.name, err)
			}
			prev, err := r.svc.loadPoll(ctx, r.id)
			if err != nil {
				t.Fatal(err)
			}
			if (prev != nil) != st.polled {
				t.Fatalf("%s (manual run %v): polled=%v, want %v", st.name, manual, prev != nil, st.polled)
			}
		}
		if got := r.releases(t); len(got) != 0 {
			t.Fatalf("%s: an edit deployed on its own: %+v", st.name, got)
		}
	}
}

func TestPollStateDroppedWhenNothingToPoll(t *testing.T) {
	r := newPollRig(t, func(sp *AppSpec) {
		sp.Source.Trigger = "manual"
		sp.Preview = &AppPreview{Enabled: true, Domain: "preview.example.com"}
	})
	ctx := t.Context()
	board := drift.New()
	r.svc.deps.Drift = board
	previews := func(step string, want int) {
		t.Helper()
		rows, err := r.svc.deps.Store.Q.ListApps(ctx, "local")
		if err != nil {
			t.Fatal(err)
		}
		got := 0
		for _, row := range rows {
			if row.ParentID == r.id {
				got++
			}
		}
		if got != want {
			t.Fatalf("%s: %d previews, want %d", step, got, want)
		}
	}
	edit := func(f func(*AppSpec)) {
		t.Helper()
		row, _ := r.svc.row(ctx, r.id)
		sp, _ := r.svc.spec(row)
		f(&sp)
		if _, err := r.svc.Update(ctx, r.id, AppInput{Name: "shop", Spec: sp}); err != nil {
			t.Fatal(err)
		}
	}
	r.gh.set(func(g *fakeGitHub) { g.pulls = 1 })
	r.poll(t)
	previews("first poll records open pulls", 0)
	r.gh.set(func(g *fakeGitHub) { g.down = true })
	for range pollFailLimit {
		_ = r.svc.Poll(ctx, false)
	}
	if a, _ := r.svc.Get(ctx, r.id); a.PollError == "" || len(board.List()) != 1 {
		t.Fatalf("failures not shown: %q %v", a.PollError, board.List())
	}
	r.gh.set(func(g *fakeGitHub) { g.down = false })
	edit(func(sp *AppSpec) { sp.Preview.Enabled = false })
	r.poll(t)
	if a, _ := r.svc.Get(ctx, r.id); a.PollError != "" || len(board.List()) != 0 {
		t.Fatalf("failures kept after polling stopped: %q %v", a.PollError, board.List())
	}
	if st, err := r.svc.loadPoll(ctx, r.id); err != nil || st != nil {
		t.Fatalf("poll state kept: %+v %v", st, err)
	}
	r.gh.set(func(g *fakeGitHub) { g.pulls = 3 })
	edit(func(sp *AppSpec) { sp.Preview.Enabled = true })
	r.poll(t)
	previews("previews back on record pulls opened meanwhile", 0)
	r.gh.set(func(g *fakeGitHub) { g.pulls = 4 })
	r.poll(t)
	previews("a pull opened after that", 1)
}

func TestGitHubRenameSequence(t *testing.T) {
	r := newPollRig(t, func(sp *AppSpec) { sp.Source.Trigger = "manual" })
	ctx := t.Context()
	const oldURL, newURL, lastURL = "https://github.com/acme/shop.git", "https://github.com/acme/store.git", "https://github.com/acme/outlet.git"
	load := func() (db.App, AppSpec) {
		t.Helper()
		row, err := r.svc.row(ctx, r.id)
		if err != nil {
			t.Fatal(err)
		}
		sp, err := r.svc.spec(row)
		if err != nil {
			t.Fatal(err)
		}
		return row, sp
	}
	stored := func(step, want string) {
		t.Helper()
		if _, sp := load(); sp.Source.URL != want {
			t.Fatalf("%s: stored url %s, want %s", step, sp.Source.URL, want)
		}
	}
	reads := func(step string, urls ...string) {
		t.Helper()
		for _, u := range urls {
			if _, err := r.svc.GitHubRepoToken(ctx, u); err != nil {
				t.Fatalf("%s: repo token for %s: %v", step, u, err)
			}
			if _, err := r.svc.GitHubCommentToken(ctx, u); err != nil {
				t.Fatalf("%s: comment token for %s: %v", step, u, err)
			}
		}
		row, _ := load()
		if cred, err := r.svc.credentials(ctx, row); err != nil || cred.Token == "" {
			t.Fatalf("%s: credentials %+v %v", step, cred, err)
		}
	}
	rename := func(to string) {
		r.gh.set(func(g *fakeGitHub) {
			if g.aliases == nil {
				g.aliases = map[string]string{}
			}
			for old := range g.aliases {
				g.aliases[old] = to
			}
			g.aliases[g.full] = to
			g.full = to
		})
	}

	reads("before the rename", oldURL)
	rename("acme/store")
	reads("warm cache", oldURL)
	stored("warm cache", oldURL)
	r.svc.gh.reset()
	reads("cold cache", oldURL, newURL)
	stored("reads never write", oldURL)

	row, sp := load()
	d := &deployRun{s: r.svc, app: row, src: row, spec: sp}
	if cred, err := r.svc.deployCredentials(ctx, d); err != nil || cred.Token == "" {
		t.Fatalf("deploy credentials: %+v %v", cred, err)
	}
	if d.spec.Source.URL != newURL {
		t.Fatalf("deploy url %s", d.spec.Source.URL)
	}
	stored("deploy follows the rename", newURL)

	rename("acme/outlet")
	r.svc.gh.reset()
	d = &deployRun{s: r.svc, app: row, src: row, spec: sp}
	d.spec.Source.URL = newURL
	if cred, err := r.svc.deployCredentials(ctx, d); err != nil || cred.Token == "" {
		t.Fatalf("deploy with a stale row: %+v %v", cred, err)
	}
	stored("a stale row does not write", newURL)
	row, sp = load()
	d = &deployRun{s: r.svc, app: row, src: row, spec: sp}
	if _, err := r.svc.deployCredentials(ctx, d); err != nil {
		t.Fatal(err)
	}
	stored("fresh row", lastURL)
	reads("warm cache, last name", lastURL)
	r.gh.set(func(g *fakeGitHub) { g.id = 8 })
	reads("repository recreated under the same name", lastURL)
	if len(r.releases(t)) != 0 {
		t.Fatal("a rename must not deploy on its own")
	}
}

func TestWarmCacheSeesRenameAndNewRepo(t *testing.T) {
	r := newPollRig(t, nil)
	ctx := t.Context()
	r.poll(t)
	url := func() string {
		t.Helper()
		row, err := r.svc.row(ctx, r.id)
		if err != nil {
			t.Fatal(err)
		}
		sp, err := r.svc.spec(row)
		if err != nil {
			t.Fatal(err)
		}
		return sp.Source.URL
	}
	r.gh.set(func(g *fakeGitHub) {
		g.full = "acme/store"
		g.aliases = map[string]string{"acme/shop": "acme/store"}
	})
	r.poll(t)
	if got := url(); got != "https://github.com/acme/store.git" {
		t.Fatalf("warm cache missed the rename: %s", got)
	}

	other, err := r.svc.Create(ctx, AppInput{Name: "shop2", Spec: AppSpec{Source: AppSource{URL: "https://github.com/acme/shop.git", Auth: AuthGitHubApp, Trigger: "manual"}, Build: AppBuild{Builder: "railpack"}, Run: AppRun{Port: 3000}}})
	if err != nil {
		t.Fatal(err)
	}
	r.gh.set(func(g *fakeGitHub) { g.full, g.id, g.aliases = "acme/shop", 9, nil })
	row, err := r.svc.row(ctx, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := r.svc.spec(row)
	if err != nil {
		t.Fatal(err)
	}
	d := &deployRun{s: r.svc, app: row, src: row, spec: sp}
	if cred, err := r.svc.deployCredentials(ctx, d); err != nil || cred.Token == "" {
		t.Fatalf("new repository under the old name: %+v %v", cred, err)
	}
	if d.spec.Source.URL != "https://github.com/acme/shop.git" {
		t.Fatalf("a new repository under the old name was moved to %s", d.spec.Source.URL)
	}
}

func TestPollStateDroppedWithGitHubApp(t *testing.T) {
	r := newPollRig(t, nil)
	ctx := t.Context()
	board := drift.New()
	r.svc.deps.Drift = board
	r.poll(t)
	r.gh.set(func(g *fakeGitHub) { g.down = true })
	for range pollFailLimit {
		_ = r.svc.Poll(ctx, false)
	}
	if len(board.List()) != 1 {
		t.Fatalf("failures not shown: %v", board.List())
	}
	if err := r.svc.DeleteGitHubApp(ctx); err != nil {
		t.Fatal(err)
	}
	r.poll(t)
	if a, _ := r.svc.Get(ctx, r.id); a.PollError != "" || len(board.List()) != 0 {
		t.Fatalf("failures kept after the GitHub App was removed: %q %v", a.PollError, board.List())
	}
}
