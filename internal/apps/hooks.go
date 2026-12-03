package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/httpx"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type DeleteParams struct {
	AppID   string `json:"app_id"`
	Site    bool   `json:"site"`
	Force   bool   `json:"force,omitempty"`
	Volumes bool   `json:"volumes,omitempty"`
}

func (s *Service) stopDeploys(ctx context.Context, appID string) error {
	if s.runner == nil {
		return nil
	}
	rels, err := s.deps.Store.Q.ListAppReleases(ctx, db.ListAppReleasesParams{AppID: appID, Limit: 100})
	if err != nil {
		return err
	}
	for _, rel := range rels {
		if rel.JobID == "" || !activeStatus(rel.Status) {
			continue
		}
		if err := s.runner.Cancel(ctx, rel.JobID); err != nil {
			slog.Debug("cancel preview deploy", "job", rel.JobID, "err", err)
		}
		for {
			j, err := s.runner.Get(ctx, rel.JobID)
			if errors.Is(err, jobs.ErrNotFound) {
				break
			}
			if err != nil {
				return err
			}
			if j.Done() {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	return nil
}

func (s *Service) removeRuntimeObjects(ctx context.Context, run *jobs.Run, r db.App, sp AppSpec, rels []db.AppRelease, p DeleteParams) error {
	force := p.Force
	rt, err := s.runtimeOf(ctx, sp.Run.Runtime)
	var cli *client.Client
	if err == nil {
		cli, err = engine.APIOf(rt)
	}
	if err != nil {
		if !force {
			return fmt.Errorf("the container runtime is not available, nothing was deleted: %w; delete with force to leave containers and images behind", err)
		}
		run.Logf("warning: the container runtime is not available, containers and images of %s stay on the server: %v", r.Name, err)
		return nil
	}
	list, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", LabelApp+"="+r.ID)})
	if err != nil {
		if !force {
			return err
		}
		run.Logf("warning: could not list the containers of %s, they stay on the server: %v", r.Name, err)
		return nil
	}
	for _, c := range list.Items {
		run.Logf("Removing container %s", strings.TrimPrefix(firstName(c.Names), "/"))
		if _, err := cli.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
			return err
		}
	}
	seen := map[string]bool{}
	for _, rel := range rels {
		if rel.Image == "" || seen[rel.Image] {
			continue
		}
		seen[rel.Image] = true
		if removeImage(ctx, cli, rel.Image, run.Logf) {
			run.Logf("Removed image %s", rel.Image)
		}
	}
	vols, err := cli.VolumeList(ctx, client.VolumeListOptions{Filters: client.Filters{}.Add("label", LabelApp+"="+r.ID)})
	if err != nil {
		run.Logf("warning: could not list the volumes of %s: %v", r.Name, err)
		return nil
	}
	for _, v := range vols.Items {
		if !p.Volumes {
			run.Logf("Kept volume %s", v.Name)
			continue
		}
		if _, err := cli.VolumeRemove(ctx, v.Name, client.VolumeRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
			return fmt.Errorf("remove volume %s: %w", v.Name, err)
		}
		run.Logf("Removed volume %s", v.Name)
	}
	return nil
}

func (s *Service) RunDelete(ctx context.Context, run *jobs.Run, p DeleteParams) error {
	r, err := s.row(ctx, p.AppID)
	if err != nil {
		return err
	}
	if r.ParentID == "" {
		children, err := s.deps.Store.Q.ListPreviewApps(ctx, r.ID)
		if err != nil {
			return err
		}
		for _, c := range children {
			run.Logf("Removing preview %s", c.Name)
			if err := s.stopDeploys(ctx, c.ID); err != nil {
				return fmt.Errorf("preview %s: %w", c.Name, err)
			}
			if err := s.RunDelete(ctx, run, DeleteParams{AppID: c.ID, Site: true, Force: p.Force}); err != nil {
				return fmt.Errorf("preview %s: %w", c.Name, err)
			}
		}
	}
	sp, err := s.spec(r)
	if err != nil {
		return err
	}
	rels, err := s.deps.Store.Q.ListAppReleases(ctx, db.ListAppReleasesParams{AppID: r.ID, Limit: 10000})
	if err != nil {
		return err
	}
	if sp.Compose() {
		if err := s.deleteCompose(ctx, run, r, sp, rels, p); err != nil {
			return err
		}
	}
	if !sp.Static() {
		if err := s.removeRuntimeObjects(ctx, run, r, sp, rels, p); err != nil {
			return err
		}
	}
	if p.Site && r.SiteID != "" && s.deps.DeleteSite != nil {
		run.Logf("Removing site %s", r.Name)
		if err := s.deps.DeleteSite(ctx, r.SiteID, run.Actor()); err != nil {
			return fmt.Errorf("remove site: %w", err)
		}
	}
	if sp.Static() {
		dir := filepath.Join(s.deps.SitesRoot, r.Name)
		_ = os.Remove(filepath.Join(dir, "current"))
		if err := os.RemoveAll(filepath.Join(dir, "releases")); err != nil {
			return err
		}
		_ = os.Remove(dir)
		run.Logf("Removed releases from %s", dir)
	}
	if err := os.RemoveAll(filepath.Join(s.deps.Data, "apps", r.ID)); err != nil {
		run.Logf("warning: could not remove the app data: %v", err)
	}
	if err := s.deps.Store.Q.DeleteSetting(ctx, pollSettingPrefix+r.ID); err != nil {
		run.Logf("warning: could not remove the poll state: %v", err)
	}
	if err := s.deps.Store.Q.DeleteSetting(ctx, filteredSettingPrefix+r.ID); err != nil {
		run.Logf("warning: could not remove the filtered push state: %v", err)
	}
	s.commentRemoved(ctx, r, run.Logf)
	if err := s.deps.Store.Q.DeleteApp(ctx, r.ID); err != nil {
		return err
	}
	if r.KeyID.Valid {
		if err := s.deps.Store.Q.DeleteAppKey(ctx, r.KeyID.String); err != nil {
			run.Logf("warning: could not remove the deploy key: %v", err)
		}
	}
	if s.deps.Drift != nil {
		s.deps.Drift.Clear("app." + r.ID)
		s.deps.Drift.Clear("app_poll." + r.ID)
	}
	s.live.forget(r.ID)
	run.Logf("App %s deleted", r.Name)
	s.publish(r.ID, "delete")
	if r.ParentID != "" {
		s.publish(r.ParentID, "update")
	}
	return nil
}

func firstName(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

type HookResult struct {
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	App     string `json:"app,omitempty"`
	Release string `json:"release,omitempty"`
	JobID   string `json:"job_id,omitempty"`
	Owner   string `json:"-"`
	Remove  bool   `json:"-"`
	Retry   bool   `json:"-"`
}

var ErrSignature = errors.New("invalid signature")

func (s *Service) Webhook(ctx context.Context, id string, r *http.Request, body []byte) (*HookResult, error) {
	row, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	secret, err := s.WebhookSecret(ctx, id)
	if err != nil {
		return nil, err
	}
	event, ok := HookAuth(r, body, secret)
	if !ok {
		return nil, ErrSignature
	}
	return s.dispatchHook(ctx, row, event, body)
}

func (s *Service) dispatchHook(ctx context.Context, row db.App, event string, body []byte) (*HookResult, error) {
	if row.ParentID != "" {
		return &HookResult{Status: "ignored", Reason: "previews have no webhook"}, nil
	}
	if event == "ping" || event == "system hook" {
		return &HookResult{Status: "ok", Reason: "pong"}, nil
	}
	if sp, err := s.spec(row); err == nil && sp.Prebuilt() {
		return s.imageHook(ctx, row, sp)
	}
	switch event {
	case "pull_request", "merge request hook":
		return s.pullRequest(ctx, row, event, body)
	case EventDeploy:
		return s.deployHook(ctx, row)
	case "push", "push hook", "tag push hook":
	default:
		return &HookResult{Status: "ignored", Reason: "event " + event}, nil
	}
	refs, err := ParsePush(body)
	if err != nil {
		return nil, err
	}
	if row.Paused != 0 {
		return &HookResult{Status: "ignored", Reason: "auto deploy is paused"}, nil
	}
	sp, err := s.spec(row)
	if err != nil {
		return nil, err
	}
	base := s.liveTrees(ctx, row, sp.Source)
	reason := "no pushed ref"
	for _, p := range refs {
		ref, why := matchPush(sp.Source, p)
		if why == "" {
			var same bool
			why, same = pushFilter(sp.Source, p, base)
			if why != "" && sp.Source.Trigger == "branch" {
				s.seenHead(ctx, row.ID, sp.Source, p.Commit)
			}
			if same {
				s.saveFiltered(ctx, row, sp.Source, p.Commit)
			}
		}
		if why == "" {
			return s.queueHook(ctx, row, ref, p.Commit)
		}
		reason = why
	}
	return &HookResult{Status: "ignored", Reason: reason}, nil
}

type filteredHead struct {
	Release string   `json:"release"`
	Commit  string   `json:"commit"`
	Paths   []string `json:"paths"`
}

func (s *Service) liveTrees(ctx context.Context, row db.App, src AppSource) []string {
	if row.CurrentRelease == "" {
		return nil
	}
	rel, err := s.deps.Store.Q.GetAppRelease(ctx, row.CurrentRelease)
	if err != nil || rel.CommitSha == "" {
		return nil
	}
	out := []string{rel.CommitSha}
	var f filteredHead
	if _, err := store.LoadJSON(ctx, s.deps.Store.Q, filteredSettingPrefix+row.ID, &f); err == nil && f.Release == row.CurrentRelease && f.Commit != "" && slices.Equal(f.Paths, src.watched()) {
		out = append(out, f.Commit)
	}
	return out
}

func (s *Service) saveFiltered(ctx context.Context, row db.App, src AppSource, commit string) {
	if row.CurrentRelease == "" || commit == "" {
		return
	}
	store.LogErr("save filtered head", store.SaveJSON(ctx, s.deps.Store.Q, filteredSettingPrefix+row.ID, filteredHead{Release: row.CurrentRelease, Commit: commit, Paths: src.watched()}))
}

func (s *Service) seenHead(ctx context.Context, id string, src AppSource, commit string) {
	st, err := s.loadPoll(ctx, id)
	if err != nil || st == nil || st.Source != pollSource(src) || commit == "" {
		return
	}
	st.Head = commit
	store.LogErr("save poll state", s.savePoll(ctx, id, st))
}

func pushFilter(src AppSource, p PushRef, base []string) (string, bool) {
	if skipCI(p.Message) {
		return "the commit message asks to skip CI", false
	}
	if w := src.watched(); w != nil && p.Complete && p.Before != "" && slices.Contains(base, p.Before) && !touches(p.Files, w) {
		return "no changes under " + strings.Join(w, ", "), true
	}
	return "", false
}

func matchPush(src AppSource, p PushRef) (string, string) {
	if p.Deleted {
		return "", "ref deleted"
	}
	switch src.Trigger {
	case "branch":
		if p.Ref == "refs/heads/"+src.Branch {
			return src.Branch, ""
		}
	case "tag":
		name, ok := strings.CutPrefix(p.Ref, "refs/tags/")
		if m, _ := path.Match(src.Branch, name); ok && m {
			return name, ""
		}
	default:
		return "", "manual deploys only"
	}
	return "", "push to " + p.Ref
}

func (s *Service) deployHook(ctx context.Context, row db.App) (*HookResult, error) {
	if row.Paused != 0 {
		return &HookResult{Status: "ignored", Reason: "auto deploy is paused"}, nil
	}
	sp, err := s.spec(row)
	if err != nil {
		return nil, err
	}
	if sp.Source.Trigger != "branch" {
		return &HookResult{Status: "ignored", Reason: "a token deploy needs a branch trigger"}, nil
	}
	return s.queueHook(ctx, row, sp.Source.Branch, "")
}

func (s *Service) imageHook(ctx context.Context, row db.App, sp AppSpec) (*HookResult, error) {
	if sp.Source.Trigger != "webhook" {
		return &HookResult{Status: "ignored", Reason: "manual deploys only"}, nil
	}
	if row.Paused != 0 {
		return &HookResult{Status: "ignored", Reason: "auto deploy is paused"}, nil
	}
	digest, err := s.ImageDigest(ctx, sp)
	if err != nil {
		slog.Warn("app webhook digest", "app", row.Name, "image", sp.Build.Image, "err", err)
	}
	return s.queueHook(ctx, row, sp.Build.Image, digest)
}

func (s *Service) queueHook(ctx context.Context, row db.App, ref, commit string) (*HookResult, error) {
	rel, err := s.NewRelease(ctx, row.ID, ReleaseRequest{Trigger: "webhook", Actor: "webhook", Ref: ref, Commit: commit, Auto: true})
	if res, ok := skipped(err); ok {
		return res, nil
	}
	if err != nil {
		return nil, err
	}
	slog.Info("app webhook", "app", row.Name, "ref", ref, "commit", short(commit))
	return &HookResult{Status: "queued", App: row.ID, Release: rel.ID}, nil
}

var (
	ErrHookTooLarge = errors.New("payload too large")
	errHookBusy     = errors.New("too many deliveries at once")
)

const hookReadChunk = 4 << 10

type byteBudget struct {
	mu   sync.Mutex
	used int64
	max  int64
}

func (b *byteBudget) take(n int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.used+n > b.max {
		return false
	}
	b.used += n
	return true
}

func (b *byteBudget) give(n int64) {
	b.mu.Lock()
	b.used -= n
	b.mu.Unlock()
}

var hookMemory = &byteBudget{max: 64 << 20}

func readHookBody(r io.Reader, budget *byteBudget) (body []byte, held int64, err error) {
	for {
		if len(body) == cap(body) {
			size := min(max(2*cap(body), hookReadChunk), MaxHookBody+hookReadChunk)
			if !budget.take(int64(size)) {
				return nil, held, errHookBusy
			}
			grown := make([]byte, len(body), size)
			copy(grown, body)
			budget.give(int64(cap(body)))
			held += int64(size - cap(body))
			body = grown
		}
		n, rerr := r.Read(body[len(body):cap(body)])
		body = body[:len(body)+n]
		if len(body) > MaxHookBody {
			return nil, held, ErrHookTooLarge
		}
		if errors.Is(rerr, io.EOF) {
			return body, held, nil
		}
		if rerr != nil {
			return nil, held, rerr
		}
	}
}

func (s *Service) hookKnown(ctx context.Context, id string) (bool, error) {
	var err error
	if id == GitHubHookID {
		if _, err = s.githubSecrets(ctx); errors.Is(err, ErrGitHubNotConfigured) {
			return false, nil
		}
	} else if _, err = s.row(ctx, id); errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

var (
	hookWorkTimeout = 30 * time.Second
	hookWork        = make(chan struct{}, 8)
	hookWorkWait    = 10 * time.Second
)

func (s *Service) HookHandler(w http.ResponseWriter, req *http.Request) {
	start := time.Now()
	id := strings.TrimPrefix(req.URL.Path, WebhookPath)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), hookWorkTimeout)
	defer cancel()
	known := false
	if req.Method == http.MethodPost && id != "" && !strings.Contains(id, "/") {
		var err error
		if known, err = s.hookKnown(ctx, id); err != nil {
			slog.Error("app webhook lookup", "err", err)
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	if !known {
		httpx.Deny(w, req)
		return
	}
	target := DeliveryTarget{}
	if id != GitHubHookID {
		target.App = id
	}
	fail := func(code int, status, reason string) {
		d := NewDelivery(req, start)
		d.Result(code, status, reason, "", "")
		RecordDelivery(ctx, s.deps.Store.Q, target, d)
		http.Error(w, reason, code)
	}
	body, held, err := readHookBody(req.Body, hookMemory)
	defer hookMemory.give(held)
	switch {
	case errors.Is(err, errHookBusy):
		_ = http.NewResponseController(w).SetReadDeadline(time.Now())
		fail(http.StatusServiceUnavailable, "failed", err.Error())
		return
	case errors.Is(err, ErrHookTooLarge):
		fail(http.StatusRequestEntityTooLarge, "refused", err.Error())
		return
	case err != nil:
		fail(http.StatusBadRequest, "refused", "could not read the payload")
		return
	}
	cancel()
	ctx, cancel = context.WithTimeout(context.WithoutCancel(req.Context()), hookWorkTimeout)
	defer cancel()
	wait, stop := context.WithTimeout(ctx, hookWorkWait)
	select {
	case hookWork <- struct{}{}:
		stop()
		defer func() { <-hookWork }()
	case <-wait.Done():
		stop()
		fail(http.StatusServiceUnavailable, "failed", errHookBusy.Error())
		return
	}
	var results []*HookResult
	if id == GitHubHookID {
		results, err = s.GitHubWebhook(ctx, req, body)
	} else {
		var res *HookResult
		res, err = s.Webhook(ctx, id, req, body)
		if res != nil {
			res.Owner = id
			if res.App == "" {
				res.App = id
			}
		}
		results = []*HookResult{res}
	}
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrSignature):
		fail(http.StatusUnauthorized, "refused", "invalid signature")
		return
	case errors.Is(err, ErrInvalid):
		fail(http.StatusBadRequest, "refused", err.Error())
		return
	case err != nil:
		slog.Warn("app webhook", "app", id, "err", err)
		fail(http.StatusInternalServerError, "failed", "internal error")
		return
	}
	if err := s.submitHooks(ctx, results, "webhook"); err != nil {
		slog.Warn("app webhook submit", "app", id, "err", err)
		for _, res := range results {
			if res.JobID == "" && (res.Release != "" || res.Remove) {
				res.Status, res.Reason = "error", "the deploy could not be started"
			}
		}
		s.recordResults(req, start, results, http.StatusInternalServerError)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.recordResults(req, start, results, http.StatusAccepted)
	var out any = results
	if id != GitHubHookID {
		out = results[0]
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Service) recordResults(req *http.Request, start time.Time, results []*HookResult, code int) {
	for _, res := range results {
		d := NewDelivery(req, start)
		d.Result(code, res.Status, res.Reason, res.Release, res.JobID)
		for _, app := range slices.Compact([]string{res.Owner, res.App}) {
			if app != "" {
				RecordDelivery(req.Context(), s.deps.Store.Q, DeliveryTarget{App: app}, d)
			}
		}
	}
}
