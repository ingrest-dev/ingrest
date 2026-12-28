package apps

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/textx"
	"github.com/ingrest-dev/ingrest/internal/upstream"
)

type statusReporter struct {
	api     string
	kind    string
	repo    string
	token   string
	sha     string
	context string
	target  string
	comment string
	client  *http.Client
	warn    func(string, ...any)
}

func repoPath(raw string) (host, repo string) {
	if m := scpRe.FindStringSubmatch(raw); m != nil {
		host, repo = m[2], m[3]
	} else if u, err := url.Parse(raw); err == nil {
		host, repo = u.Hostname(), strings.TrimPrefix(u.Path, "/")
	}
	return host, strings.TrimSuffix(strings.Trim(repo, "/"), ".git")
}

func apiHost(raw, host string) string {
	if u, err := url.Parse(raw); err == nil && u.Scheme == "https" && u.Host != "" {
		return u.Host
	}
	return host
}

func bitbucketCloud(host string) bool {
	switch strings.ToLower(host) {
	case "bitbucket.org", "www.bitbucket.org", "altssh.bitbucket.org":
		return true
	}
	return false
}

func newStatusReporter(src AppSource, token, sha, app, target string, warn func(string, ...any)) *statusReporter {
	if token == "" || src.Provider == "git" {
		return nil
	}
	host, repo := repoPath(src.URL)
	if host == "" || repo == "" || src.Provider == "bitbucket" && !bitbucketCloud(host) {
		return nil
	}
	r := &statusReporter{kind: src.Provider, repo: repo, token: token, sha: sha, context: "ingrest/" + app, target: target, client: &http.Client{Timeout: 5 * time.Second}, warn: warn}
	host = apiHost(src.URL, host)
	switch src.Provider {
	case "github":
		r.api = upstream.GitHubAPI
		if host != "github.com" {
			r.api = "https://" + host + "/api/v3"
		}
	case "gitlab":
		r.api = "https://" + host + "/api/v4"
	case "gitea":
		r.api = "https://" + host + "/api/v1"
	case "bitbucket":
		r.api = upstream.BitbucketAPI
		if r.target == "" {
			r.target = "https://bitbucket.org/" + repo + "/commits/" + sha
		}
	}
	return r
}

func (r *statusReporter) pending(ctx context.Context) {
	if r != nil {
		r.send(ctx, "pending", "Deploying")
	}
}

func (r *statusReporter) finish(ctx context.Context, ok bool, msg string) {
	if r == nil {
		return
	}
	if ok {
		r.send(ctx, "success", "Deployed")
		return
	}
	msg = textx.Cut(msg, 120)
	r.send(ctx, "failure", "Deploy failed: "+msg)
}

func (r *statusReporter) skipped(ctx context.Context, reason string) {
	if r == nil {
		return
	}
	reason = textx.Cut(reason, 120)
	r.send(ctx, "success", "Skipped: "+reason)
}

func (r *statusReporter) send(ctx context.Context, state, desc string) {
	var (
		endpoint string
		body     any
	)
	switch r.kind {
	case "gitlab":
		gl := map[string]string{"pending": "running", "success": "success", "failure": "failed"}[state]
		q := url.Values{"state": {gl}, "name": {r.context}, "description": {desc}}
		if r.target != "" {
			q.Set("target_url", r.target)
		}
		endpoint = fmt.Sprintf("%s/projects/%s/statuses/%s?%s", r.api, url.PathEscape(r.repo), r.sha, q.Encode())
	case "bitbucket":
		bb := map[string]string{"pending": "INPROGRESS", "success": "SUCCESSFUL", "failure": "FAILED"}[state]
		endpoint = fmt.Sprintf("%s/repositories/%s/commit/%s/statuses/build", r.api, r.repo, r.sha)
		body = map[string]string{"key": strings.ReplaceAll(r.context, "/", "-"), "state": bb, "name": r.context, "description": desc, "url": r.target}
	default:
		endpoint = fmt.Sprintf("%s/repos/%s/statuses/%s", r.api, r.repo, r.sha)
		m := map[string]string{"state": state, "context": r.context, "description": desc}
		if r.target != "" {
			m["target_url"] = r.target
		}
		body = m
	}
	code, status, _, err := r.call(ctx, http.MethodPost, endpoint, r.token, body)
	if err != nil {
		r.warned("could not report the commit status: %v", err)
		return
	}
	if code >= 300 {
		r.warned("%s refused the commit status: %s; check the token permissions", r.kind, status)
	}
}

func (r *statusReporter) call(ctx context.Context, method, endpoint, token string, body any) (int, string, []byte, error) {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, &buf)
	if err != nil {
		return 0, "", nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	switch r.kind {
	case "gitlab":
		req.Header.Set("PRIVATE-TOKEN", token)
	case "github", "bitbucket":
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/vnd.github+json")
	default:
		req.Header.Set("Authorization", "token "+token)
	}
	res, err := r.client.Do(req)
	if err != nil {
		return 0, "", nil, err
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	return res.StatusCode, res.Status, out, nil
}

func (r *statusReporter) postComment(ctx context.Context, number int, id, text string, orCreate bool) string {
	if r == nil || r.kind == "bitbucket" || number <= 0 {
		return id
	}
	token := r.token
	if r.comment != "" {
		token = r.comment
	}
	var create, update, method string
	switch r.kind {
	case "gitlab":
		create = fmt.Sprintf("%s/projects/%s/merge_requests/%d/notes", r.api, url.PathEscape(r.repo), number)
		update, method = create+"/"+id, http.MethodPut
	default:
		create = fmt.Sprintf("%s/repos/%s/issues/%d/comments", r.api, r.repo, number)
		update, method = fmt.Sprintf("%s/repos/%s/issues/comments/%s", r.api, r.repo, id), http.MethodPatch
	}
	body := map[string]string{"body": text}
	if id != "" {
		code, status, _, err := r.call(ctx, method, update, token, body)
		switch {
		case err != nil:
			r.warned("could not update the pull request comment: %v", err)
			return id
		case code < 300:
			return id
		case code != http.StatusNotFound:
			r.warned("%s refused to update the pull request comment: %s", r.kind, status)
			return id
		}
	}
	if !orCreate {
		return id
	}
	code, status, out, err := r.call(ctx, http.MethodPost, create, token, body)
	if err != nil {
		r.warned("could not comment on the pull request: %v", err)
		return id
	}
	if code >= 300 {
		r.warned("%s refused the pull request comment: %s; check the token permissions", r.kind, status)
		return id
	}
	var res struct {
		ID json.Number `json:"id"`
	}
	if json.Unmarshal(out, &res) != nil || res.ID == "" {
		return id
	}
	return res.ID.String()
}

func previewRemovedComment(app string) string {
	return fmt.Sprintf("**Preview** of `%s` was removed.", app)
}

func previewComment(app, address, sha string, ok bool) string {
	if ok {
		return fmt.Sprintf("**Preview** of `%s` is ready: %s\n\nCommit `%s`, updated on every push.", app, address, short(sha))
	}
	return fmt.Sprintf("**Preview** of `%s`: the deploy of commit `%s` failed; the deploy log is in the panel. The last good version, if there is one, stays at %s", app, short(sha), address)
}

func (r *statusReporter) warned(format string, args ...any) {
	if r.warn != nil {
		r.warn("warning: "+format, args...)
		return
	}
	slog.Warn("commit status", "repo", r.repo, "detail", fmt.Sprintf(format, args...))
}

func nullTime(t time.Time) sql.NullTime { return sql.NullTime{Time: t, Valid: true} }
