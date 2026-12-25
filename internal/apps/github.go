package apps

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/randutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/upstream"
)

const (
	GitHubHookID     = "github-app"
	AuthGitHubApp    = "github_app"
	githubSetting    = "apps.github_app"
	githubSealCtx    = "apps-github-app"
	githubAPIBase    = upstream.GitHubAPI
	githubPendingKey = "apps.github_pending"
	githubStateTTL   = 30 * time.Minute
	githubTokenSkew  = 5 * time.Minute
)

var (
	ErrGitHubNotConfigured = errors.New("the GitHub App is not set up")
	ErrGitHubState         = errors.New("the GitHub App setup expired, start it again")
	ErrGitHubNoInstall     = errors.New("the GitHub App is not installed on this repository")
	ErrGitHubNotFound      = errors.New("GitHub answered 404: the repository or branch is gone, or the App has no access to it")
)

type githubStatusError struct {
	Path    string
	Code    int
	Message string
}

func (e *githubStatusError) Error() string {
	return fmt.Sprintf("GitHub %s: %d %s", e.Path, e.Code, e.Message)
}

type githubSecrets struct {
	ID            int64  `json:"id"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	Owner         string `json:"owner"`
	HTMLURL       string `json:"html_url"`
	ClientID      string `json:"client_id"`
	WebhookSecret string `json:"webhook_secret"`
	PEM           string `json:"pem"`
	Webhook       bool   `json:"webhook"`
	CreatedAt     string `json:"created_at"`
}

type GitHubApp struct {
	Configured bool       `json:"configured"`
	ID         int64      `json:"id,omitempty"`
	Name       string     `json:"name,omitempty"`
	Slug       string     `json:"slug,omitempty"`
	Owner      string     `json:"owner,omitempty"`
	HTMLURL    string     `json:"html_url,omitempty"`
	InstallURL string     `json:"install_url,omitempty"`
	Webhook    bool       `json:"webhook" doc:"GitHub was told to deliver webhooks; the panel polls repositories every minute either way, so a delivery that does not arrive only delays a deploy"`
	SelfSigned bool       `json:"self_signed,omitempty" doc:"The panel certificate is self-signed, so GitHub refuses deliveries; polling keeps auto deploy working"`
	CreatedAt  *time.Time `json:"created_at,omitempty"`
}

type GitHubManifest struct {
	URL      string         `json:"url" doc:"POST the manifest field to this GitHub URL from the browser"`
	Manifest map[string]any `json:"manifest"`
}

type GitHubRepo struct {
	FullName      string `json:"full_name"`
	CloneURL      string `json:"clone_url"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
	Account       string `json:"account"`
}

type githubToken struct {
	token   string
	expires time.Time
}

type githubPending struct {
	Expires time.Time `json:"expires"`
	Webhook bool      `json:"webhook"`
}

type githubCached struct {
	etag string
	body []byte
}

type githubRepoRef struct {
	install int64
	id      int64
	full    string
	clone   string
}

type githubState struct {
	mu     sync.Mutex
	tokens map[string]githubToken
	repos  map[string]githubRepoRef
	etags  map[string]githubCached
	client *http.Client
	api    string
}

func newGitHubState() *githubState {
	return &githubState{
		tokens: map[string]githubToken{}, repos: map[string]githubRepoRef{}, etags: map[string]githubCached{},
		client: &http.Client{Timeout: 20 * time.Second}, api: githubAPIBase,
	}
}

func (g *githubState) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	clear(g.tokens)
	clear(g.repos)
	clear(g.etags)
}

func (s *Service) loadPending(ctx context.Context) (map[string]githubPending, error) {
	out := map[string]githubPending{}
	if _, err := store.LoadJSON(ctx, s.deps.Store.Q, githubPendingKey, &out); err != nil && !errors.Is(err, store.ErrDamaged) {
		return nil, err
	}
	now := time.Now()
	for k, p := range out {
		if now.After(p.Expires) {
			delete(out, k)
		}
	}
	return out, nil
}

func (s *Service) savePending(ctx context.Context, p map[string]githubPending) error {
	return store.SaveJSON(ctx, s.deps.Store.Q, githubPendingKey, p)
}

func (s *Service) githubSecrets(ctx context.Context) (*githubSecrets, error) {
	raw, err := s.deps.Store.Q.GetSetting(ctx, githubSetting)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrGitHubNotConfigured
	}
	if err != nil {
		return nil, err
	}
	sealed, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, err
	}
	plain, err := s.deps.Box.Open(sealed, githubSealCtx)
	if err != nil {
		return nil, err
	}
	var g githubSecrets
	return &g, json.Unmarshal(plain, &g)
}

func (s *Service) GitHubApp(ctx context.Context) (*GitHubApp, error) {
	g, err := s.githubSecrets(ctx)
	if errors.Is(err, ErrGitHubNotConfigured) {
		return &GitHubApp{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := &GitHubApp{Configured: true, ID: g.ID, Name: g.Name, Slug: g.Slug, Owner: g.Owner, HTMLURL: g.HTMLURL, InstallURL: g.HTMLURL + "/installations/new", Webhook: g.Webhook, SelfSigned: s.selfSigned()}
	if t, err := time.Parse(time.RFC3339, g.CreatedAt); err == nil {
		out.CreatedAt = &t
	}
	return out, nil
}

func (s *Service) GitHubManifest(ctx context.Context, origin, org, hookBase string) (*GitHubManifest, error) {
	u, err := url.Parse(strings.TrimRight(origin, "/"))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, invalid("origin", "an http(s) panel URL is required")
	}
	if hookBase == "" {
		hookBase = u.Scheme + "://" + u.Host
	}
	hb, err := url.Parse(strings.TrimRight(hookBase, "/"))
	if err != nil || (hb.Scheme != "https" && hb.Scheme != "http") || hb.Host == "" {
		return nil, invalid("webhook_base", "an http(s) URL is required")
	}
	webhook := publicHost(hb.Hostname())
	if org != "" && !validGitHubName(org) {
		return nil, invalid("org", "invalid organization name")
	}
	state := randutil.Token(24)
	s.gh.mu.Lock()
	defer s.gh.mu.Unlock()
	pending, err := s.loadPending(ctx)
	if err != nil {
		return nil, err
	}
	pending[state] = githubPending{Expires: time.Now().Add(githubStateTTL), Webhook: webhook}
	if err := s.savePending(ctx, pending); err != nil {
		return nil, err
	}
	name := "Ingrest " + s.deps.Hostname()
	if len(name) > 34 {
		name = name[:34]
	}
	manifest := map[string]any{
		"name":            name,
		"url":             u.String(),
		"redirect_url":    u.String() + "/deploy?github_state=" + url.QueryEscape(state),
		"setup_url":       u.String() + "/deploy?new=1",
		"setup_on_update": true,
		"public":          false,
		"hook_attributes": map[string]any{
			"url":    hb.String() + WebhookPath + GitHubHookID,
			"active": webhook,
		},
		"default_permissions": map[string]string{"contents": "read", "metadata": "read", "statuses": "write", "pull_requests": "write"},
		"default_events":      []string{"push", "pull_request"},
	}
	target := "https://github.com/settings/apps/new?state=" + url.QueryEscape(state)
	if org != "" {
		target = "https://github.com/organizations/" + url.PathEscape(org) + "/settings/apps/new?state=" + url.QueryEscape(state)
	}
	return &GitHubManifest{URL: target, Manifest: manifest}, nil
}

var privateSuffixes = []string{".lan", ".local", ".localhost", ".internal", ".home", ".home.arpa", ".test", ".example", ".invalid", ".corp", ".intranet", ".private", ".localdomain", ".ts.net"}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

func publicHost(h string) bool {
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if ip, err := netip.ParseAddr(h); err == nil {
		ip = ip.Unmap()
		return ip.IsGlobalUnicast() && !ip.IsPrivate() && !cgnat.Contains(ip)
	}
	if h == "" || h == "localhost" || !strings.Contains(h, ".") {
		return false
	}
	for _, suf := range privateSuffixes {
		if strings.HasSuffix(h, suf) {
			return false
		}
	}
	return true
}

func validGitHubName(v string) bool {
	if len(v) == 0 || len(v) > 39 {
		return false
	}
	for _, r := range v {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

func (s *Service) GitHubConvert(ctx context.Context, code, state string) (*GitHubApp, error) {
	s.gh.mu.Lock()
	states, err := s.loadPending(ctx)
	if err != nil {
		s.gh.mu.Unlock()
		return nil, err
	}
	pending, ok := states[state]
	delete(states, state)
	err = s.savePending(ctx, states)
	s.gh.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrGitHubState
	}
	var res struct {
		ID            int64  `json:"id"`
		Slug          string `json:"slug"`
		Name          string `json:"name"`
		HTMLURL       string `json:"html_url"`
		ClientID      string `json:"client_id"`
		WebhookSecret string `json:"webhook_secret"`
		PEM           string `json:"pem"`
		Owner         struct {
			Login string `json:"login"`
		} `json:"owner"`
	}
	if err := s.gh.call(ctx, http.MethodPost, s.gh.api+"/app-manifests/"+url.PathEscape(code)+"/conversions", "", &res); err != nil {
		return nil, err
	}
	if _, err := parseGitHubKey(res.PEM); err != nil {
		return nil, err
	}
	g := githubSecrets{
		ID: res.ID, Slug: res.Slug, Name: res.Name, Owner: res.Owner.Login, HTMLURL: res.HTMLURL, ClientID: res.ClientID,
		WebhookSecret: res.WebhookSecret, PEM: res.PEM, Webhook: pending.Webhook, CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if err := s.saveGitHub(ctx, &g); err != nil {
		return nil, err
	}
	s.gh.reset()
	return s.GitHubApp(ctx)
}

func (s *Service) saveGitHub(ctx context.Context, g *githubSecrets) error {
	plain, err := json.Marshal(g)
	if err != nil {
		return err
	}
	sealed, err := s.deps.Box.Seal(plain, githubSealCtx)
	if err != nil {
		return err
	}
	return s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: githubSetting, Value: base64.StdEncoding.EncodeToString(sealed), UpdatedAt: store.Now()})
}

func (s *Service) DeleteGitHubApp(ctx context.Context) error {
	s.gh.reset()
	return s.deps.Store.Q.DeleteSetting(ctx, githubSetting)
}

func parseGitHubKey(p string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(p))
	if block == nil {
		return nil, errors.New("GitHub returned no private key")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("the GitHub App key is not RSA")
	}
	return rk, nil
}

func githubJWT(g *githubSecrets, now time.Time) (string, error) {
	key, err := parseGitHubKey(g.PEM)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	head := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": strconv.FormatInt(g.ID, 10)})
	if err != nil {
		return "", err
	}
	unsigned := head + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return unsigned + "." + enc.EncodeToString(sig), nil
}

func (g *githubState) call(ctx context.Context, method, endpoint, bearer string, out any) error {
	return g.do(ctx, method, endpoint, bearer, nil, false, out)
}

func (g *githubState) get(ctx context.Context, endpoint, bearer string, out any) error {
	return g.do(ctx, http.MethodGet, endpoint, bearer, nil, true, out)
}

func (g *githubState) do(ctx context.Context, method, endpoint, bearer string, payload any, cache bool, out any) error {
	var reqBody io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		reqBody = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reqBody)
	if err != nil {
		return err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	var cached githubCached
	if cache {
		g.mu.Lock()
		cached = g.etags[endpoint]
		g.mu.Unlock()
		if cached.etag != "" {
			req.Header.Set("If-None-Match", cached.etag)
		}
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusNotModified && cached.etag != "" {
		body = cached.body
	} else if cache && resp.StatusCode == http.StatusOK {
		if etag := resp.Header.Get("ETag"); etag != "" {
			g.mu.Lock()
			g.etags[endpoint] = githubCached{etag: etag, body: body}
			g.mu.Unlock()
		}
	}
	if resp.StatusCode == http.StatusNotFound {
		return ErrGitHubNotFound
	}
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotModified {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &e)
		return &githubStatusError{Path: strings.TrimPrefix(endpoint, g.api), Code: resp.StatusCode, Message: e.Message}
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(bytes.NewReader(body)).Decode(out)
}

var (
	githubTokenPerms   = map[string]string{"contents": "read", "metadata": "read", "statuses": "write", "pull_requests": "read"}
	githubCommentPerms = map[string]string{"metadata": "read", "pull_requests": "write"}
	githubMetaPerms    = map[string]string{"metadata": "read"}
)

func (s *Service) installationToken(ctx context.Context, g *githubSecrets, installation int64) (string, error) {
	return s.scopedToken(ctx, g, installation, 0, nil, "")
}

func (s *Service) scopedToken(ctx context.Context, g *githubSecrets, installation, repoID int64, perms map[string]string, scope string) (string, error) {
	key := strconv.FormatInt(installation, 10) + "/" + strconv.FormatInt(repoID, 10) + scope
	s.gh.mu.Lock()
	t, ok := s.gh.tokens[key]
	s.gh.mu.Unlock()
	if ok && time.Until(t.expires) > githubTokenSkew {
		return t.token, nil
	}
	jwt, err := githubJWT(g, time.Now())
	if err != nil {
		return "", err
	}
	var res struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	var payload any
	switch {
	case repoID != 0:
		payload = map[string]any{"repository_ids": []int64{repoID}, "permissions": perms}
	case perms != nil:
		payload = map[string]any{"permissions": perms}
	}
	if err := s.gh.do(ctx, http.MethodPost, fmt.Sprintf("%s/app/installations/%d/access_tokens", s.gh.api, installation), jwt, payload, false, &res); err != nil {
		return "", err
	}
	s.gh.mu.Lock()
	s.gh.tokens[key] = githubToken{token: res.Token, expires: res.ExpiresAt}
	s.gh.mu.Unlock()
	return res.Token, nil
}

func (s *Service) GitHubRepoToken(ctx context.Context, cloneURL string) (string, error) {
	return s.repoToken(ctx, cloneURL, githubTokenPerms, "")
}

func (s *Service) GitHubCommentToken(ctx context.Context, cloneURL string) (string, error) {
	return s.repoToken(ctx, cloneURL, githubCommentPerms, "#comment")
}

func (s *Service) repoToken(ctx context.Context, cloneURL string, perms map[string]string, scope string) (string, error) {
	tok, _, err := s.repoTokenRef(ctx, cloneURL, perms, scope)
	return tok, err
}

func (s *Service) repoTokenRef(ctx context.Context, cloneURL string, perms map[string]string, scope string) (string, githubRepoRef, error) {
	g, err := s.githubSecrets(ctx)
	if err != nil {
		return "", githubRepoRef{}, err
	}
	host, repo := repoPath(cloneURL)
	if host != "github.com" || strings.Count(repo, "/") != 1 {
		return "", githubRepoRef{}, invalid("spec.source.url", "the GitHub App needs a https://github.com/owner/repo URL")
	}
	ref, err := s.githubRepo(ctx, g, repo)
	if err != nil {
		return "", ref, err
	}
	tok, err := s.scopedToken(ctx, g, ref.install, ref.id, perms, scope)
	return tok, ref, err
}

func (s *Service) githubRepo(ctx context.Context, g *githubSecrets, repo string) (githubRepoRef, error) {
	key := strings.ToLower(repo)
	s.gh.mu.Lock()
	cached, ok := s.gh.repos[key]
	s.gh.mu.Unlock()
	if ok {
		if ref, err := s.lookupRepo(ctx, g, repo, cached.install); err == nil {
			s.cacheRepo(key, ref)
			return ref, nil
		}
		s.gh.mu.Lock()
		delete(s.gh.repos, key)
		s.gh.mu.Unlock()
	}
	jwt, err := githubJWT(g, time.Now())
	if err != nil {
		return githubRepoRef{}, err
	}
	var inst struct {
		ID int64 `json:"id"`
	}
	if err := s.gh.call(ctx, http.MethodGet, s.gh.api+"/repos/"+repo+"/installation", jwt, &inst); err != nil {
		if errors.Is(err, ErrGitHubNotFound) {
			return githubRepoRef{}, ErrGitHubNoInstall
		}
		return githubRepoRef{}, err
	}
	ref, err := s.lookupRepo(ctx, g, repo, inst.ID)
	if err != nil {
		return ref, err
	}
	s.cacheRepo(key, ref)
	return ref, nil
}

func (s *Service) lookupRepo(ctx context.Context, g *githubSecrets, repo string, install int64) (githubRepoRef, error) {
	tok, err := s.scopedToken(ctx, g, install, 0, githubMetaPerms, "#meta")
	if err != nil {
		return githubRepoRef{}, err
	}
	var res struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
		CloneURL string `json:"clone_url"`
	}
	if err := s.gh.get(ctx, s.gh.api+"/repos/"+repo, tok, &res); err != nil {
		return githubRepoRef{}, err
	}
	if res.ID == 0 || res.FullName == "" {
		return githubRepoRef{}, fmt.Errorf("GitHub returned no id for %s", repo)
	}
	return githubRepoRef{install: install, id: res.ID, full: res.FullName, clone: res.CloneURL}, nil
}

func (s *Service) cacheRepo(key string, ref githubRepoRef) {
	s.gh.mu.Lock()
	s.gh.repos[key] = ref
	s.gh.mu.Unlock()
}

func (s *Service) followRename(ctx context.Context, row db.App, sp *AppSpec, ref githubRepoRef) (bool, error) {
	_, repo := repoPath(sp.Source.URL)
	if ref.clone == "" || strings.EqualFold(ref.full, repo) {
		return false, nil
	}
	next := *sp
	next.Source.URL = ref.clone
	raw, err := json.Marshal(next)
	if err != nil {
		return false, err
	}
	n, err := s.deps.Store.Q.SetAppSpec(ctx, db.SetAppSpecParams{Spec: string(raw), UpdatedAt: nextStamp(row.UpdatedAt), ID: row.ID, Base: row.UpdatedAt})
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, ErrStale
	}
	*sp = next
	slog.Info("github repository renamed", "app", row.Name, "from", repo, "to", ref.full)
	s.publish(row.ID, "update")
	return true, nil
}

func (s *Service) GitHubBranches(ctx context.Context, repo string) ([]string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !validGitHubName(owner) || !validRepoName(name) {
		return nil, invalid("repo", "owner/name is required")
	}
	tok, err := s.GitHubRepoToken(ctx, "https://github.com/"+repo)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for page := 1; page <= 20; page++ {
		var res []struct {
			Name string `json:"name"`
		}
		if err := s.gh.call(ctx, http.MethodGet, fmt.Sprintf("%s/repos/%s/branches?per_page=100&page=%d", s.gh.api, repo, page), tok, &res); err != nil {
			return nil, err
		}
		for _, b := range res {
			out = append(out, b.Name)
		}
		if len(res) < 100 {
			break
		}
	}
	return out, nil
}

func validRepoName(v string) bool {
	if v == "" || len(v) > 100 || v == "." || v == ".." {
		return false
	}
	for _, r := range v {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != '.' {
			return false
		}
	}
	return true
}

func (s *Service) GitHubRepos(ctx context.Context) ([]GitHubRepo, error) {
	g, err := s.githubSecrets(ctx)
	if err != nil {
		return nil, err
	}
	jwt, err := githubJWT(g, time.Now())
	if err != nil {
		return nil, err
	}
	type installation struct {
		ID      int64 `json:"id"`
		Account struct {
			Login string `json:"login"`
		} `json:"account"`
	}
	var installs []installation
	for page := 1; page <= 10; page++ {
		var res []installation
		if err := s.gh.call(ctx, http.MethodGet, fmt.Sprintf("%s/app/installations?per_page=100&page=%d", s.gh.api, page), jwt, &res); err != nil {
			return nil, err
		}
		installs = append(installs, res...)
		if len(res) < 100 {
			break
		}
	}
	out := []GitHubRepo{}
	for _, in := range installs {
		tok, err := s.installationToken(ctx, g, in.ID)
		if err != nil {
			slog.Warn("github installation skipped", "account", in.Account.Login, "err", err)
			continue
		}
		for page := 1; page <= 10; page++ {
			var res struct {
				Total        int `json:"total_count"`
				Repositories []struct {
					FullName      string `json:"full_name"`
					CloneURL      string `json:"clone_url"`
					DefaultBranch string `json:"default_branch"`
					Private       bool   `json:"private"`
				} `json:"repositories"`
			}
			if err := s.gh.call(ctx, http.MethodGet, fmt.Sprintf("%s/installation/repositories?per_page=100&page=%d", s.gh.api, page), tok, &res); err != nil {
				slog.Warn("github installation skipped", "account", in.Account.Login, "err", err)
				break
			}
			for _, r := range res.Repositories {
				out = append(out, GitHubRepo{FullName: r.FullName, CloneURL: r.CloneURL, DefaultBranch: r.DefaultBranch, Private: r.Private, Account: in.Account.Login})
			}
			if len(res.Repositories) < 100 {
				break
			}
		}
	}
	return out, nil
}

func (s *Service) GitHubWebhook(ctx context.Context, r *http.Request, body []byte) ([]*HookResult, error) {
	g, err := s.githubSecrets(ctx)
	if err != nil {
		return nil, ErrSignature
	}
	if !VerifySignature(r, body, g.WebhookSecret) {
		return nil, ErrSignature
	}
	ev := HookEvent(r)
	if ev == "ping" {
		return []*HookResult{{Status: "ok", Reason: "pong"}}, nil
	}
	var p struct {
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	rows, err := s.deps.Store.Q.ListApps(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := []*HookResult{}
	for _, row := range rows {
		if row.ParentID != "" {
			continue
		}
		sp, err := s.spec(row)
		if err != nil || sp.Source.Auth != AuthGitHubApp {
			continue
		}
		if _, repo := repoPath(sp.Source.URL); !strings.EqualFold(repo, p.Repository.FullName) {
			continue
		}
		res, err := s.dispatchHook(ctx, row, ev, body)
		if err != nil {
			slog.Warn("github webhook", "app", row.Name, "err", err)
			res = &HookResult{Status: "error", Reason: "the event could not be processed"}
		}
		res.Owner = row.ID
		if res.App == "" {
			res.App = row.ID
		}
		out = append(out, res)
	}
	if len(out) == 0 {
		out = append(out, &HookResult{Status: "ignored", Reason: "no app for " + p.Repository.FullName})
	}
	return out, nil
}
