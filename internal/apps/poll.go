package apps

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/systasks"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	pollSettingPrefix     = "apps.poll."
	filteredSettingPrefix = "apps.filtered."
	pollActor             = "git-poll"
	pollRemoteEvery       = 5 * time.Minute
	pollFailLimit         = 3
	pollWithWebhook       = 15 * time.Minute
	webhookAliveFor       = 24 * time.Hour
	pollMaxPages          = 10
)

type pollState struct {
	Source string            `json:"source,omitempty"`
	Head   string            `json:"head,omitempty"`
	Tags   []string          `json:"tags,omitempty"`
	Pulls  map[string]string `json:"pulls"`
	Failed int               `json:"failed,omitempty"`
	Error  string            `json:"error,omitempty"`
	At     time.Time         `json:"at,omitzero"`
}

func pollSource(src AppSource) string {
	return src.URL + "\n" + src.Trigger + "\n" + src.Branch
}

func pollRepo(source string) string {
	repo, _, _ := strings.Cut(source, "\n")
	return repo
}

func (s *Service) PollTask() systasks.Task {
	return systasks.Task{Key: "apps.github_poll", Every: time.Minute, First: time.Minute, Pausable: true, Run: s.Poll}
}

func pollable(sp AppSpec) bool {
	if sp.Prebuilt() || sp.Source.URL == "" {
		return false
	}
	if sp.Source.Trigger == "branch" || sp.Source.Trigger == "tag" {
		return true
	}
	return sp.Source.Auth == AuthGitHubApp && sp.Preview != nil && sp.Preview.Enabled
}

func (s *Service) Poll(ctx context.Context, manual bool) error {
	if s.runner == nil {
		return nil
	}
	var errs []error
	_, err := s.githubSecrets(ctx)
	github, noGitHub := err == nil, errors.Is(err, ErrGitHubNotConfigured)
	if err != nil && !noGitHub {
		errs = append(errs, err)
	}
	rows, err := s.deps.Store.Q.ListApps(ctx, store.LocalNode)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, row := range rows {
		if row.ParentID != "" {
			continue
		}
		sp, err := s.spec(row)
		if err != nil {
			continue
		}
		app := sp.Source.Auth == AuthGitHubApp
		if app && !github {
			if noGitHub {
				s.dropPoll(ctx, row.ID)
			}
			continue
		}
		if !pollable(sp) {
			s.dropPoll(ctx, row.ID)
			continue
		}
		prev, err := s.loadPoll(ctx, row.ID)
		if err == nil && !manual && s.pollRecent(ctx, row.ID, prev, sp.Source, app) {
			continue
		}
		if err == nil {
			err = s.pollApp(ctx, row, sp, prev)
		}
		if errors.Is(err, ErrStale) {
			continue
		}
		if err != nil {
			s.pollFailed(ctx, row, pollSource(sp.Source), err)
			errs = append(errs, fmt.Errorf("%s: %w", row.Name, err))
		}
	}
	return errors.Join(errs...)
}

func pollKey(id string) string { return "app_poll." + id }

func (s *Service) dropPoll(ctx context.Context, id string) {
	if st, err := s.loadPoll(ctx, id); err != nil || st == nil {
		return
	}
	store.LogErr("drop app poll state", s.deps.Store.Q.DeleteSetting(ctx, pollSettingPrefix+id))
	s.deps.Drift.Clear(pollKey(id))
	s.publish(id, "update")
}

func (s *Service) pollRecent(ctx context.Context, id string, st *pollState, src AppSource, app bool) bool {
	if st == nil || st.Failed > 0 || st.Source != pollSource(src) {
		return false
	}
	age := s.now().Sub(st.At)
	if !app && age < pollRemoteEvery {
		return true
	}
	return age < pollWithWebhook && s.webhookAlive(ctx, id, src.Provider)
}

func (s *Service) webhookAlive(ctx context.Context, id, provider string) bool {
	rows, err := s.deps.Store.Q.ListAppHookDeliveries(ctx, db.ListAppHookDeliveriesParams{AppID: sql.NullString{String: id, Valid: true}, Limit: 20})
	if err != nil {
		return false
	}
	for _, d := range rows {
		if (d.Source == provider || provider == "git" && d.Source != "test") && d.Code >= 200 && d.Code < 300 && s.now().Sub(d.At) < webhookAliveFor {
			return true
		}
	}
	return false
}

func (s *Service) pollFailed(ctx context.Context, row db.App, source string, cause error) {
	st, err := s.loadPoll(ctx, row.ID)
	if err != nil {
		slog.Warn("app poll state", "app", row.Name, "err", err)
		return
	}
	if st == nil {
		st = &pollState{}
	} else if st.Source == "" {
		st.Source = source
	}
	st.Failed++
	st.Error = textx.Clip(cause.Error(), 300)
	if err := s.savePoll(ctx, row.ID, st); err != nil {
		slog.Warn("app poll state", "app", row.Name, "err", err)
	}
	if st.Failed >= pollFailLimit && s.deps.Drift != nil {
		s.deps.Drift.Set(drift.Item{Key: pollKey(row.ID), Code: "app_poll", Args: []string{row.Name, st.Error}, Link: "/deploy/" + row.ID})
	}
	s.publish(row.ID, "update")
}

func (s *Service) pollError(ctx context.Context, id string) string {
	st, err := s.loadPoll(ctx, id)
	if err != nil || st == nil || st.Failed < pollFailLimit {
		return ""
	}
	return st.Error
}

func (s *Service) loadPoll(ctx context.Context, id string) (*pollState, error) {
	var st pollState
	found, err := store.LoadJSON(ctx, s.deps.Store.Q, pollSettingPrefix+id, &st)
	switch {
	case errors.Is(err, store.ErrDamaged):
		return nil, s.deps.Store.Q.DeleteSetting(ctx, pollSettingPrefix+id)
	case err != nil || !found:
		return nil, err
	}
	return &st, nil
}

func (s *Service) savePoll(ctx context.Context, id string, st *pollState) error {
	return store.SaveJSON(ctx, s.deps.Store.Q, pollSettingPrefix+id, st)
}

func (s *Service) released(ctx context.Context, appID, commit string) bool {
	rels, err := s.deps.Store.Q.ListAppReleases(ctx, db.ListAppReleasesParams{AppID: appID, Limit: 5})
	if err != nil {
		return false
	}
	return slices.ContainsFunc(rels, func(r db.AppRelease) bool { return r.CommitSha == commit && r.JobID != "" })
}

func (s *Service) latestCommit(ctx context.Context, appID, branch string) string {
	rel, err := s.deps.Store.Q.LatestAppRelease(ctx, appID)
	if err != nil || rel.Ref != branch {
		return ""
	}
	return rel.CommitSha
}

func refPath(ref string) string {
	return strings.ReplaceAll(url.PathEscape(ref), "%2F", "/")
}

func (s *Service) appToken(ctx context.Context, row db.App, sp *AppSpec) (string, error) {
	tok, ref, err := s.repoTokenRef(ctx, sp.Source.URL, githubTokenPerms, "")
	if err != nil {
		return "", err
	}
	_, err = s.followRename(ctx, row, sp, ref)
	if errors.Is(err, ErrStale) {
		return tok, err
	}
	if err != nil {
		slog.Warn("follow a renamed repository", "app", row.Name, "err", err)
	}
	return tok, nil
}

func (s *Service) pollHead(ctx context.Context, row db.App, sp AppSpec, repo, tok string, st *pollState, first bool) (*HookResult, error) {
	var c struct {
		SHA string `json:"sha"`
	}
	if err := s.gh.get(ctx, s.gh.api+"/repos/"+repo+"/commits/"+refPath(sp.Source.Branch), tok, &c); err != nil {
		return nil, err
	}
	return s.headMoved(ctx, row, sp, st, first, c.SHA)
}

func (s *Service) headMoved(ctx context.Context, row db.App, sp AppSpec, st *pollState, first bool, sha string) (*HookResult, error) {
	head := st.Head
	st.Head = sha
	if first || head == "" {
		head = s.latestCommit(ctx, row.ID, sp.Source.Branch)
	}
	if head == "" || sha == "" || sha == head || row.Paused != 0 || s.released(ctx, row.ID, sha) {
		return nil, nil
	}
	rel, err := s.NewRelease(ctx, row.ID, ReleaseRequest{Trigger: "webhook", Actor: pollActor, Ref: sp.Source.Branch, Commit: sha, Auto: true})
	if _, ok := skipped(err); ok {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	slog.Info("app poll", "app", row.Name, "ref", sp.Source.Branch, "commit", short(sha))
	return &HookResult{App: row.ID, Release: rel.ID}, nil
}

func (s *Service) pollTags(ctx context.Context, row db.App, sp AppSpec, repo, tok string, st *pollState, known []string, first bool) (*HookResult, error) {
	all := map[string]string{}
	for page := 1; page <= pollMaxPages; page++ {
		var tags []struct {
			Name   string `json:"name"`
			Commit struct {
				SHA string `json:"sha"`
			} `json:"commit"`
		}
		if err := s.gh.get(ctx, fmt.Sprintf("%s/repos/%s/tags?per_page=100&page=%d", s.gh.api, repo, page), tok, &tags); err != nil {
			return nil, err
		}
		for _, t := range tags {
			all[t.Name] = t.Commit.SHA
		}
		if len(tags) < 100 {
			break
		}
	}
	return s.newTag(ctx, row, sp, st, known, first, all)
}

func (s *Service) newTag(ctx context.Context, row db.App, sp AppSpec, st *pollState, known []string, first bool, all map[string]string) (*HookResult, error) {
	var fresh []string
	st.Tags = []string{}
	for name := range all {
		if m, _ := path.Match(sp.Source.Branch, name); !m {
			continue
		}
		st.Tags = append(st.Tags, name)
		if !slices.Contains(known, name) {
			fresh = append(fresh, name)
		}
	}
	slices.Sort(st.Tags)
	if first || len(fresh) == 0 || row.Paused != 0 {
		return nil, nil
	}
	tag := latestTag(fresh, sp.Source.Branch)
	if s.released(ctx, row.ID, all[tag]) {
		return nil, nil
	}
	rel, err := s.NewRelease(ctx, row.ID, ReleaseRequest{Trigger: "webhook", Actor: pollActor, Ref: tag, Commit: all[tag], Auto: true})
	if _, ok := skipped(err); ok {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	slog.Info("app poll", "app", row.Name, "tag", tag, "commit", short(all[tag]))
	return &HookResult{App: row.ID, Release: rel.ID}, nil
}

func (s *Service) pollRemote(ctx context.Context, row db.App, sp AppSpec, st *pollState, first bool) (*HookResult, error) {
	cred, err := s.credentials(ctx, row)
	if err != nil {
		return nil, err
	}
	refs, err := RemoteHashes(ctx, sp.Source, cred)
	if err != nil {
		return nil, err
	}
	if sp.Source.Trigger == "tag" {
		tags := map[string]string{}
		for name, sha := range refs {
			if t, ok := strings.CutPrefix(name, "refs/tags/"); ok {
				tags[t] = sha
			}
		}
		return s.newTag(ctx, row, sp, st, st.Tags, first, tags)
	}
	sha, ok := refs["refs/heads/"+sp.Source.Branch]
	if !ok {
		return nil, fmt.Errorf("branch %s is not in the repository", sp.Source.Branch)
	}
	return s.headMoved(ctx, row, sp, st, first, sha)
}

func (s *Service) pollApp(ctx context.Context, row db.App, sp AppSpec, prev *pollState) error {
	if sp.Source.Auth != AuthGitHubApp {
		return s.pollGeneric(ctx, row, sp, prev)
	}
	tok, err := s.appToken(ctx, row, &sp)
	if err != nil {
		return err
	}
	_, repo := repoPath(sp.Source.URL)
	source := pollSource(sp.Source)
	first := prev == nil || prev.Source != "" && prev.Source != source || prev.Source == "" && prev.Failed > 0
	st := &pollState{Source: source, At: s.now()}
	if prev != nil && !first {
		st.Head, st.Tags = prev.Head, prev.Tags
	}
	if prev != nil && prev.Source != "" && pollRepo(prev.Source) != pollRepo(source) {
		prev = nil
	}
	var result *HookResult
	switch sp.Source.Trigger {
	case "branch":
		result, err = s.pollHead(ctx, row, sp, repo, tok, st, first)
	case "tag":
		result, err = s.pollTags(ctx, row, sp, repo, tok, st, st.Tags, first)
	}
	if err != nil {
		return err
	}
	var results []*HookResult
	if result != nil {
		results = append(results, result)
	}
	if sp.Preview != nil && sp.Preview.Enabled {
		res, pulls, err := s.pollPulls(ctx, row, repo, tok, prev)
		results = append(results, res...)
		if err != nil {
			return errors.Join(err, s.submitHooks(ctx, results, pollActor))
		}
		st.Pulls = pulls
	}
	if err := s.submitHooks(ctx, results, pollActor); err != nil {
		return err
	}
	if s.deps.Drift != nil {
		s.deps.Drift.Clear(pollKey(row.ID))
	}
	return s.savePoll(ctx, row.ID, st)
}

func (s *Service) pollGeneric(ctx context.Context, row db.App, sp AppSpec, prev *pollState) error {
	source := pollSource(sp.Source)
	first := prev == nil || prev.Source != source
	st := &pollState{Source: source, At: s.now()}
	if !first {
		st.Head, st.Tags = prev.Head, prev.Tags
	}
	result, err := s.pollRemote(ctx, row, sp, st, first)
	if err != nil {
		return err
	}
	if result != nil {
		if err := s.submitHooks(ctx, []*HookResult{result}, pollActor); err != nil {
			return err
		}
	}
	if s.deps.Drift != nil {
		s.deps.Drift.Clear(pollKey(row.ID))
	}
	return s.savePoll(ctx, row.ID, st)
}

func (s *Service) pollPulls(ctx context.Context, row db.App, repo, tok string, prev *pollState) ([]*HookResult, map[string]string, error) {
	var prs []ghPR
	complete := false
	for page := 1; page <= pollMaxPages && !complete; page++ {
		var res []ghPR
		if err := s.gh.get(ctx, fmt.Sprintf("%s/repos/%s/pulls?state=open&per_page=100&page=%d", s.gh.api, repo, page), tok, &res); err != nil {
			return nil, nil, err
		}
		prs = append(prs, res...)
		complete = len(res) < 100
	}
	pulls := map[string]string{}
	var out []*HookResult
	for _, pr := range prs {
		key := strconv.Itoa(pr.Number)
		pulls[key] = pr.Head.SHA
		if prev == nil || prev.Pulls == nil || prev.Pulls[key] == pr.Head.SHA {
			continue
		}
		if cur, err := s.deps.Store.Q.GetPreviewApp(ctx, db.GetPreviewAppParams{ParentID: row.ID, PreviewNumber: int64(pr.Number)}); err == nil && s.released(ctx, cur.ID, pr.Head.SHA) {
			continue
		}
		ev := &prEvent{Action: "update"}
		if _, seen := prev.Pulls[key]; !seen {
			ev.Action = "open"
		}
		fillGitHubPR(ev, pr.Number, pr)
		if err := checkPR(ev); err != nil {
			continue
		}
		res, err := s.handlePull(ctx, row, ev, pollActor)
		if err != nil {
			return out, nil, err
		}
		if res.Retry {
			delete(pulls, key)
		}
		out = append(out, res)
	}
	if prev != nil {
		for key, sha := range prev.Pulls {
			if _, open := pulls[key]; open {
				continue
			}
			if !complete {
				pulls[key] = sha
				continue
			}
			if slices.ContainsFunc(prs, func(pr ghPR) bool { return strconv.Itoa(pr.Number) == key }) {
				continue
			}
			n, _ := strconv.Atoi(key)
			res, err := s.handlePull(ctx, row, &prEvent{Action: "close", PreviewInfo: PreviewInfo{Number: n}}, pollActor)
			if err != nil {
				return out, nil, err
			}
			out = append(out, res)
		}
	}
	return out, pulls, nil
}

func (s *Service) submitHooks(ctx context.Context, results []*HookResult, actor string) error {
	var errs []error
	for _, res := range results {
		errs = append(errs, s.submitHook(ctx, res, actor))
	}
	return errors.Join(errs...)
}

func (s *Service) submitHook(ctx context.Context, res *HookResult, actor string) error {
	switch {
	case res.Remove:
		j, err := s.submitDelete(ctx, DeleteParams{AppID: res.App, Site: true}, actor)
		if err != nil {
			return err
		}
		res.JobID = j.ID
	case res.Release != "":
		jid, err := s.submitDeploy(ctx, res.App, res.Release, actor)
		if err != nil {
			return err
		}
		res.JobID = jid
	}
	return nil
}
