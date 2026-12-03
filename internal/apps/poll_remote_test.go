package apps

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type remoteRig struct {
	svc  *Service
	repo *git.Repository
	dir  string
	id   string
	now  time.Time
}

func newRemoteRig(t *testing.T) *remoteRig {
	t.Helper()
	svc := newTestService(t)
	ctx := t.Context()
	dir, _ := testRepo(t)
	repo, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	svc.runner = jobs.NewRunner(svc.deps.Store, events.NewBroker(), 1)
	svc.runner.Register(jobs.Kind{Name: JobDeploy, Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
	sp := AppSpec{Source: AppSource{URL: "https://git.example.com/acme/shop.git", Auth: "none", Trigger: "branch", Branch: "main"}, Build: AppBuild{Builder: "railpack"}, Run: AppRun{Port: 3000}}
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: sp})
	if err != nil {
		t.Fatal(err)
	}
	r := &remoteRig{svc: svc, repo: repo, dir: dir, id: a.ID, now: time.Now()}
	svc.now = func() time.Time { return r.now }
	r.source(t, func(src *AppSource) { src.URL = dir })
	return r
}

func (r *remoteRig) source(t *testing.T, edit func(*AppSource)) {
	t.Helper()
	row, err := r.svc.row(t.Context(), r.id)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := r.svc.spec(row)
	if err != nil {
		t.Fatal(err)
	}
	edit(&sp.Source)
	raw, _ := json.Marshal(sp)
	if n, err := r.svc.deps.Store.Q.SetAppSpec(t.Context(), db.SetAppSpecParams{Spec: string(raw), UpdatedAt: nextStamp(row.UpdatedAt), ID: r.id, Base: row.UpdatedAt}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func (r *remoteRig) commit(t *testing.T, msg string) plumbing.Hash {
	t.Helper()
	wt, err := r.repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.dir, "web", "index.html"), []byte(msg), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("web/index.html"); err != nil {
		t.Fatal(err)
	}
	h, err := wt.Commit(msg, &git.CommitOptions{Author: &object.Signature{Name: "t", Email: "t@example.com", When: r.now}})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.repo.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("main"), h)); err != nil {
		t.Fatal(err)
	}
	return h
}

func (r *remoteRig) commits(t *testing.T) []string {
	t.Helper()
	rels, err := r.svc.deps.Store.Q.ListAppReleases(t.Context(), db.ListAppReleasesParams{AppID: r.id, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(rels))
	for _, rel := range rels {
		out = append(out, rel.CommitSha+" "+rel.Ref)
	}
	return out
}

func TestPollAnyGitServer(t *testing.T) {
	r := newRemoteRig(t)
	ctx := t.Context()
	var want []string
	expect := func(step string, wantErr bool) {
		t.Helper()
		err := r.svc.Poll(ctx, false)
		if (err != nil) != wantErr {
			t.Fatalf("%s: poll error %v", step, err)
		}
		got := r.commits(t)
		if len(got) != len(want) {
			t.Fatalf("%s: releases %v, want %v", step, got, want)
		}
		for i := range want {
			if got[len(got)-1-i] != want[i] {
				t.Fatalf("%s: releases %v, want %v", step, got, want)
			}
		}
	}
	expect("first poll records the head", false)
	h2 := r.commit(t, "second")
	r.now = r.now.Add(time.Minute)
	expect("new commit, poll not due", false)
	r.now = r.now.Add(pollRemoteEvery)
	want = append(want, h2.String()+" main")
	expect("new commit deployed once", false)
	r.now = r.now.Add(pollRemoteEvery)
	expect("same head", false)

	if err := r.repo.Storer.RemoveReference(plumbing.NewBranchReferenceName("main")); err != nil {
		t.Fatal(err)
	}
	for i := range pollFailLimit {
		r.now = r.now.Add(pollRemoteEvery)
		expect("branch gone", true)
		if got := r.svc.pollError(ctx, r.id) != ""; got != (i+1 >= pollFailLimit) {
			t.Fatalf("failure %d: poll error shown %v", i+1, got)
		}
	}
	if err := r.repo.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("main"), h2)); err != nil {
		t.Fatal(err)
	}
	r.now = r.now.Add(time.Minute)
	expect("branch back, failed polls are not throttled", false)
	if r.svc.pollError(ctx, r.id) != "" {
		t.Fatal("poll error kept after recovery")
	}
	h3 := r.commit(t, "third")
	if _, err := r.svc.SetPaused(ctx, r.id, true); err != nil {
		t.Fatal(err)
	}
	r.now = r.now.Add(pollRemoteEvery)
	expect("paused app does not deploy", false)
	if _, err := r.svc.SetPaused(ctx, r.id, false); err != nil {
		t.Fatal(err)
	}

	r.source(t, func(src *AppSource) { src.Trigger, src.Branch = "tag", "v*" })
	r.now = r.now.Add(time.Minute)
	expect("trigger changed: first poll again", false)
	tag, err := r.repo.CreateTag("v1.1.0", h3, &git.CreateTagOptions{Message: "release", Tagger: &object.Signature{Name: "t", Email: "t@example.com", When: r.now}})
	if err != nil {
		t.Fatal(err)
	}
	if tag.Hash() == h3 {
		t.Fatal("expected an annotated tag object")
	}
	r.now = r.now.Add(pollRemoteEvery)
	want = append(want, h3.String()+" v1.1.0")
	expect("new annotated tag deploys its commit", false)
	r.now = r.now.Add(pollRemoteEvery)
	expect("same tags", false)

	r.source(t, func(src *AppSource) { src.Trigger = "manual" })
	r.now = r.now.Add(pollRemoteEvery)
	r.commit(t, "fourth")
	expect("manual trigger is not polled", false)
}

func (r *remoteRig) write(t *testing.T, file, body, msg string) plumbing.Hash {
	t.Helper()
	wt, err := r.repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(r.dir, file)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add(file); err != nil {
		t.Fatal(err)
	}
	h, err := wt.Commit(msg, &git.CommitOptions{Author: &object.Signature{Name: "t", Email: "t@example.com", When: r.now}})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.repo.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("main"), h)); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestAutoDeploySkipsUnchangedPaths(t *testing.T) {
	r := newRemoteRig(t)
	ctx := t.Context()
	r.source(t, func(src *AppSource) { src.Root, src.Paths = "web", []string{"shared"} })
	runner := jobs.NewRunner(r.svc.deps.Store, events.NewBroker(), 1)
	runner.Register(jobs.Kind{Name: JobDeploy, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p DeployParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return nil, r.svc.RunDeploy(ctx, run, p)
	}})
	r.svc.runner = runner
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	head, err := r.repo.Head()
	if err != nil {
		t.Fatal(err)
	}
	c, err := r.repo.CommitObject(head.Hash())
	if err != nil {
		t.Fatal(err)
	}
	tree, err := watchTree(c, []string{"web", "shared"})
	if err != nil {
		t.Fatal(err)
	}
	live, err := r.svc.NewRelease(ctx, r.id, ReleaseRequest{Trigger: "manual", Actor: "t", Commit: head.Hash().String()})
	if err != nil {
		t.Fatal(err)
	}
	q := r.svc.deps.Store.Q
	if err := q.SetAppReleaseTree(ctx, db.SetAppReleaseTreeParams{SourceTree: tree, ID: live.ID}); err != nil {
		t.Fatal(err)
	}
	if err := q.FinishAppRelease(ctx, db.FinishAppReleaseParams{Status: "succeeded", FinishedAt: nullTime(store.Now()), ID: live.ID}); err != nil {
		t.Fatal(err)
	}
	if err := q.SetAppCurrentRelease(ctx, db.SetAppCurrentReleaseParams{CurrentRelease: live.ID, ID: r.id}); err != nil {
		t.Fatal(err)
	}
	deploy := func(trigger string, sha plumbing.Hash) db.AppRelease {
		t.Helper()
		rel, err := r.svc.NewRelease(ctx, r.id, ReleaseRequest{Trigger: trigger, Actor: "t", Ref: "main", Commit: sha.String()})
		if err != nil {
			t.Fatal(err)
		}
		job, err := r.svc.submitDeploy(ctx, r.id, rel.ID, "t")
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			j, err := runner.Get(ctx, job)
			if err != nil {
				t.Fatal(err)
			}
			if j.Done() {
				got, err := q.GetAppRelease(ctx, rel.ID)
				if err != nil {
					t.Fatal(err)
				}
				return got
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("deploy did not finish")
		return db.AppRelease{}
	}
	for _, step := range []struct {
		name, file, msg, trigger string
		skipped                  string
	}{
		{"change outside the paths", "README.md", "docs", "webhook", "no changes under web, shared"},
		{"same tree again", "api/main.go", "api", "webhook", "no changes under web, shared"},
		{"skip ci in the body", "web/index.html", "web: wip\n\n[skip ci]", "webhook", "skip CI"},
		{"manual deploy is never filtered", "notes.txt", "notes", "manual", ""},
		{"change under root", "web/about.html", "web: about", "webhook", ""},
		{"change under an extra path", "shared/lib.txt", "shared lib", "webhook", ""},
	} {
		sha := r.write(t, step.file, step.name, step.msg)
		rel := deploy(step.trigger, sha)
		if step.skipped != "" {
			if rel.Status != "skipped" || !strings.Contains(rel.Error, step.skipped) {
				t.Fatalf("%s: status %s %q", step.name, rel.Status, rel.Error)
			}
			continue
		}
		if rel.Status == "skipped" {
			t.Fatalf("%s: skipped: %s", step.name, rel.Error)
		}
		if rel.SourceTree == "" || rel.CommitSha != sha.String() {
			t.Fatalf("%s: tree %q commit %s", step.name, rel.SourceTree, rel.CommitSha)
		}
	}
	queued := r.write(t, "web/next.html", "next", "web: next")
	moved := r.write(t, "web/wip.html", "wip", "web: wip [skip ci]")
	if rel := deploy("webhook", queued); rel.Status == "skipped" || rel.CommitSha != moved.String() {
		t.Fatalf("branch moved to a skip ci commit: status %s %q commit %s", rel.Status, rel.Error, rel.CommitSha)
	}
}

func TestPollTagsAfterFailureWithoutTags(t *testing.T) {
	r := newRemoteRig(t)
	ctx := t.Context()
	r.source(t, func(src *AppSource) { src.Trigger, src.Branch = "tag", "r*" })
	poll := func(step string, wantErr bool) {
		t.Helper()
		r.now = r.now.Add(pollRemoteEvery)
		if err := r.svc.Poll(ctx, false); (err != nil) != wantErr {
			t.Fatalf("%s: poll error %v", step, err)
		}
	}
	poll("no tags yet", false)
	st, err := r.svc.loadPoll(ctx, r.id)
	if err != nil || st == nil {
		t.Fatalf("state %+v %v", st, err)
	}
	st.Failed, st.Error = 1, "network"
	if err := r.svc.savePoll(ctx, r.id, st); err != nil {
		t.Fatal(err)
	}
	head, err := r.repo.Head()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.repo.CreateTag("r1", head.Hash(), nil); err != nil {
		t.Fatal(err)
	}
	poll("tag pushed during the outage", false)
	if got := r.commits(t); len(got) != 1 || got[0] != head.Hash().String()+" r1" {
		t.Fatalf("releases %v", got)
	}
}

func TestWatchTreeGlobs(t *testing.T) {
	r := newRemoteRig(t)
	hash := func() string {
		t.Helper()
		head, err := r.repo.Head()
		if err != nil {
			t.Fatal(err)
		}
		c, err := r.repo.CommitObject(head.Hash())
		if err != nil {
			t.Fatal(err)
		}
		h, err := watchTree(c, []string{"web", "shared/*.css", "*.lock"})
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	prev := hash()
	for _, step := range []struct {
		file    string
		changed bool
	}{
		{"shared/app.js", false},
		{"shared/site.css", true},
		{"shared/deep/x.css", false},
		{"bun.lock", true},
		{"README.md", false},
		{"web/a.html", true},
		{"shared/site.css", true},
	} {
		r.write(t, step.file, step.file+prev, "c")
		got := hash()
		if (got != prev) != step.changed {
			t.Fatalf("%s: changed %v, want %v", step.file, got != prev, step.changed)
		}
		prev = got
	}
}

func TestPushFilterSequence(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	svc.runner = jobs.NewRunner(svc.deps.Store, events.NewBroker(), 1)
	svc.runner.Register(jobs.Kind{Name: JobDeploy, Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
	sp := validSpec()
	sp.Source.Trigger, sp.Source.Branch = "branch", "main"
	sp.Source.Root, sp.Source.Paths = "web", []string{"shared/*.css", "packages/*"}
	key, _, _ := svc.CreateKey(ctx)
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: sp, KeyID: key})
	if err != nil {
		t.Fatal(err)
	}
	q := svc.deps.Store.Q
	live := func(sha string) {
		t.Helper()
		id := uuid.Must(uuid.NewV7()).String()
		if err := q.InsertAppRelease(ctx, db.InsertAppReleaseParams{ID: id, AppID: a.ID, Seq: time.Now().UnixNano(), Trigger: "manual", CommitSha: sha, Status: "succeeded", CreatedAt: store.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := q.SetAppCurrentRelease(ctx, db.SetAppCurrentReleaseParams{CurrentRelease: id, ID: a.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.savePoll(ctx, a.ID, &pollState{Source: pollSource(sp.Source), Head: "a0"}); err != nil {
		t.Fatal(err)
	}
	push := func(before, sha, msg string, files []string, total int) string {
		c := map[string]any{"id": sha, "message": msg, "added": files, "modified": []string{}, "removed": []string{}}
		body, _ := json.Marshal(map[string]any{"ref": "refs/heads/main", "before": before, "after": sha, "head_commit": c, "commits": []any{c}, "total_commits_count": total})
		return string(body)
	}
	const accepted = "accepted"
	for i, step := range []struct {
		name, live, body, want string
	}{
		{"no live release fails open", "", push("a0", "a1", "docs", []string{"README.md"}, 1), accepted},
		{"outside root and paths", "a1", push("a1", "a2", "docs", []string{"README.md", "api/x.go"}, 1), "no changes under web, packages/*, shared/*.css"},
		{"push after a failed release fails open", "", push("a2", "a3", "docs", []string{"README.md"}, 1), accepted},
		{"under root", "a3", push("a3", "a4", "web", []string{"web/index.html"}, 1), accepted},
		{"matching glob path", "a4", push("a4", "a5", "style", []string{"shared/site.css"}, 1), accepted},
		{"glob does not match", "a5", push("a5", "a6", "js", []string{"shared/app.js"}, 1), "no changes under"},
		{"directory glob covers nested files", "a6", push("a6", "a7", "ui", []string{"packages/ui/button.tsx"}, 1), accepted},
		{"skip ci", "a7", push("a7", "a8", "web: wip [skip ci]", []string{"web/a.html"}, 1), "skip CI"},
		{"truncated list fails open", "a8", push("a8", "a9", "many", []string{"README.md"}, 40), accepted},
		{"before is not the live release", "a9", push("a3", "b1", "docs", []string{"README.md"}, 1), accepted},
		{"no file lists fails open", "b1", `{"ref":"refs/heads/main","before":"b1","after":"b2"}`, accepted},
		{"docs push on a new live release", "c0", push("c0", "c1", "docs", []string{"README.md"}, 1), "no changes under"},
		{"docs push after an ignored one", "=", push("c1", "c2", "docs", []string{"docs/a.md"}, 1), "no changes under"},
		{"a third one in the chain", "=", push("c2", "c3", "docs", []string{"docs/b.md"}, 1), "no changes under"},
		{"web push after the chain", "=", push("c3", "c4", "web", []string{"web/a.html"}, 1), accepted},
		{"the chain does not outlive its live release", "c9", push("c3", "c5", "docs", []string{"docs/c.md"}, 1), accepted},
		{"docs push before a path change", "d0", push("d0", "d1", "docs", []string{"docs/d.md"}, 1), "no changes under"},
		{"new watched paths break the chain", "paths", push("d1", "d2", "readme", []string{"README.md"}, 1), accepted},
	} {
		switch step.live {
		case "paths":
			row, err := svc.row(ctx, a.ID)
			if err != nil {
				t.Fatal(err)
			}
			cur, err := svc.spec(row)
			if err != nil {
				t.Fatal(err)
			}
			cur.Source.Paths = append(cur.Source.Paths, "docs/*")
			raw, _ := json.Marshal(cur)
			if _, err := svc.deps.Store.DB.ExecContext(ctx, "UPDATE apps SET spec = ? WHERE id = ?", string(raw), a.ID); err != nil {
				t.Fatal(err)
			}
		case "=":
		case "":
			if err := q.SetAppCurrentRelease(ctx, db.SetAppCurrentReleaseParams{ID: a.ID}); err != nil {
				t.Fatal(err)
			}
		default:
			live(step.live)
		}
		row, err := svc.row(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		res, err := svc.dispatchHook(ctx, row, "push", []byte(step.body))
		if err != nil {
			t.Fatalf("step %d %s: %v", i, step.name, err)
		}
		ok := res.Status == "queued" || strings.Contains(res.Reason, "deploys the newest commit")
		if step.want == accepted && !ok || step.want != accepted && (ok || !strings.Contains(res.Reason, step.want)) {
			t.Fatalf("step %d %s: %s %q", i, step.name, res.Status, res.Reason)
		}
		st, err := svc.loadPoll(ctx, a.ID)
		if err != nil || st == nil {
			t.Fatalf("step %d: state %v %v", i, st, err)
		}
		var head map[string]any
		_ = json.Unmarshal([]byte(step.body), &head)
		if step.want != accepted && st.Head != head["after"] {
			t.Fatalf("step %d %s: the poller would clone the ignored head again, state head %q", i, step.name, st.Head)
		}
	}
}

func TestGitHubPushWithoutTotal(t *testing.T) {
	commits := make([]any, githubMaxCommits)
	for i := range commits {
		commits[i] = map[string]any{"id": "c", "added": []string{"README.md"}}
	}
	for _, n := range []int{1, githubMaxCommits - 1, githubMaxCommits} {
		body, _ := json.Marshal(map[string]any{"ref": "refs/heads/main", "after": "c", "commits": commits[:n]})
		refs, err := ParsePush(body)
		if err != nil {
			t.Fatal(err)
		}
		if want := n < githubMaxCommits; refs[0].Complete != want {
			t.Fatalf("%d commits: complete %v", n, refs[0].Complete)
		}
	}
}

func TestPollGitProviderWithLiveWebhook(t *testing.T) {
	r := newRemoteRig(t)
	ctx := t.Context()
	polledAt := func() time.Time {
		t.Helper()
		st, err := r.svc.loadPoll(ctx, r.id)
		if err != nil || st == nil {
			t.Fatalf("state %+v %v", st, err)
		}
		return st.At
	}
	step := func(name string, after time.Duration, want bool) {
		t.Helper()
		before := polledAt()
		r.now = r.now.Add(after)
		if err := r.svc.Poll(ctx, false); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := !polledAt().Equal(before); got != want {
			t.Fatalf("%s: polled %v, want %v", name, got, want)
		}
	}
	if err := r.svc.Poll(ctx, false); err != nil {
		t.Fatal(err)
	}
	step("no webhook, every 5 minutes", pollRemoteEvery, true)
	RecordDelivery(ctx, r.svc.deps.Store.Q, DeliveryTarget{App: r.id}, HookDelivery{At: r.now, Source: "test", Event: "push", Status: "accepted", Code: 202})
	step("a test delivery does not count", pollRemoteEvery, true)
	RecordDelivery(ctx, r.svc.deps.Store.Q, DeliveryTarget{App: r.id}, HookDelivery{At: r.now, Source: "gitea", Event: "push", Status: "accepted", Code: 202})
	step("live gitea webhook slows polling", pollRemoteEvery, false)
	step("live webhook, poll due", pollWithWebhook-pollRemoteEvery, true)
}

func TestPollCatchesAPushBeforeTheFirstPoll(t *testing.T) {
	r := newRemoteRig(t)
	ctx := t.Context()
	q := r.svc.deps.Store.Q
	created := r.commit(t, "created").String()
	if err := q.InsertAppRelease(ctx, db.InsertAppReleaseParams{ID: uuid.Must(uuid.NewV7()).String(), AppID: r.id, Seq: 1, Trigger: "create", Ref: "main", CommitSha: created, Status: "succeeded", CreatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	pushed := r.commit(t, "pushed before the first poll").String()
	steps := []struct {
		name string
		edit func()
		want []string
	}{
		{"first poll deploys the missed push", nil, []string{pushed + " main", created + " main"}},
		{"same head", nil, []string{pushed + " main", created + " main"}},
		{"branch change only records the head", func() {
			r.source(t, func(src *AppSource) { src.Branch = "stable" })
			head, _ := r.repo.Head()
			if err := r.repo.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("stable"), head.Hash())); err != nil {
				t.Fatal(err)
			}
		}, []string{pushed + " main", created + " main"}},
	}
	for i, s := range steps {
		if s.edit != nil {
			s.edit()
		}
		r.now = r.now.Add(pollRemoteEvery)
		if err := r.svc.Poll(ctx, false); err != nil {
			t.Fatalf("step %d %s: %v", i, s.name, err)
		}
		if got := r.commits(t); !slices.Equal(got, s.want) {
			t.Fatalf("step %d %s: %v", i, s.name, got)
		}
	}
}
