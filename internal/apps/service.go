package apps

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/compose"
	"github.com/ingrest-dev/ingrest/internal/sshd"

	"github.com/ingrest-dev/ingrest/internal/drift"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/registries"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type Runtimes interface {
	Runtimes(ctx context.Context) ([]engine.Runtime, []engine.Probe)
	All(ctx context.Context) ([]engine.Runtime, []engine.Probe)
}

type SiteRef struct {
	App         string
	Domain      string
	TLS         bool
	Certificate string
	Static      string
	SPA         bool
	Address     string
	Routes      []SiteRoute
	Access      *SiteAccess
	Actor       string
}

type SiteAccess struct {
	Allow    []string
	User     string
	Password string
}

type ComposeRunner interface {
	Run(ctx context.Context, inv compose.Invocation) error
}

type SiteRoute struct {
	Path    string
	Address string
}

type Deps struct {
	Engines    Runtimes
	Store      *store.Store
	Box        *secrets.Box
	Broker     *events.Broker
	Hostname   func() string
	Data       string
	Run        string
	SitesRoot  string
	EnsureSite func(ctx context.Context, siteID string, ref SiteRef) (string, error)
	DeleteSite func(ctx context.Context, siteID, actor string) error
	CheckSite  func(ctx context.Context, ref SiteRef) error
	SiteAccess func(ctx context.Context, siteID string, acc SiteAccess, actor string) error
	SelfSigned func() bool
	CheckImage func(ctx context.Context, logf func(string, ...any), runtime, image, subject string) error
	Drift      *drift.Board
	Registries func(ctx context.Context) ([]registries.Auth, error)
	AppsRoot   string
	Compose    ComposeRunner
}

type Service struct {
	deps        Deps
	runner      *jobs.Runner
	healthPause time.Duration
	gh          *githubState
	mu          sync.Mutex
	buildSem    chan struct{}
	builderUsed time.Time
	now         func() time.Time
	ports       *portBook
	live        liveStates
	chown       compose.ChownFunc
	pullLocks   sync.Map
	keysMu      sync.Mutex
}

func NewService(deps Deps) *Service {
	if deps.Hostname == nil {
		deps.Hostname = func() string { h, _ := os.Hostname(); return h }
	}
	s := &Service{gh: newGitHubState(), healthPause: time.Second, buildSem: make(chan struct{}, 1), now: time.Now, ports: newPortBook(), deps: deps}
	if os.Geteuid() == 0 {
		s.chown = compose.Lchown
	}
	return s
}

func (s *Service) selfSigned() bool {
	return s.deps.SelfSigned != nil && s.deps.SelfSigned()
}

func (s *Service) SiteLinked(ctx context.Context, siteID string) (bool, error) {
	rows, err := s.deps.Store.Q.ListApps(ctx, store.LocalNode)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(rows, func(a db.App) bool { return a.SiteID == siteID }), nil
}

func (s *Service) row(ctx context.Context, id string) (db.App, error) {
	r, err := s.deps.Store.Q.GetApp(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

func (s *Service) spec(r db.App) (AppSpec, error) {
	var sp AppSpec
	err := json.Unmarshal([]byte(r.Spec), &sp)
	return sp, err
}

func (s *Service) env(r db.App) ([]EnvVar, error) {
	return secrets.OpenList[EnvVar](s.deps.Box, r.Env, "app-env:"+r.ID)
}

func (s *Service) credentials(ctx context.Context, r db.App) (*Credentials, error) {
	c := &Credentials{HostKey: r.HostKey}
	if sp, err := s.spec(r); err == nil && sp.Source.Auth == AuthGitHubApp {
		if c.Token, err = s.GitHubRepoToken(ctx, sp.Source.URL); err != nil {
			return nil, err
		}
		return c, nil
	}
	if len(r.Token) > 0 {
		t, err := s.deps.Box.Open(r.Token, "app-token:"+r.ID)
		if err != nil {
			return nil, err
		}
		c.Token = string(t)
	}
	if r.KeyID.Valid {
		k, err := s.deps.Store.Q.GetAppKey(ctx, r.KeyID.String)
		if err != nil {
			return nil, err
		}
		if c.PrivateKey, err = s.deps.Box.Open(k.PrivateKey, "app-key:"+k.ID); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func (s *Service) List(ctx context.Context) ([]App, error) {
	rows, err := s.deps.Store.Q.ListApps(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := make([]App, 0, len(rows))
	for _, r := range rows {
		a, err := s.view(ctx, r)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, nil
}

func (s *Service) Get(ctx context.Context, id string) (*App, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.view(ctx, r)
}

func (s *Service) view(ctx context.Context, r db.App) (*App, error) {
	sp, err := s.spec(r)
	if err != nil {
		return nil, err
	}
	env, err := s.env(r)
	if err != nil {
		return nil, err
	}
	a := &App{
		ID: r.ID, NodeID: r.NodeID, Name: r.Name, Kind: "container", Spec: sp, Env: make([]AppEnvItem, 0, len(env)),
		HostKey: r.HostKey, HasToken: len(r.Token) > 0, WebhookURL: WebhookPath + r.ID, Paused: r.Paused != 0, SiteID: r.SiteID,
		Status: "new", CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, ParentID: r.ParentID, Preview: previewOf(r),
	}
	if a.Preview != nil {
		a.WebhookURL = ""
	}
	switch {
	case sp.Static():
		a.Kind = "static"
	case sp.Compose():
		a.Kind = "compose"
		if s.deps.AppsRoot != "" {
			a.Dir = s.appFiles(r.Name)
		}
	}
	for _, e := range env {
		it := AppEnvItem{Key: e.Key, Scope: e.Scope, Secret: e.Secret, Preview: e.inPreview()}
		if !e.Secret {
			it.Value = e.Value
		}
		a.Env = append(a.Env, it)
	}
	if r.KeyID.Valid {
		if k, err := s.deps.Store.Q.GetAppKey(ctx, r.KeyID.String); err == nil {
			a.DeployKey = k.PublicKey
		}
	}
	if sp.Source.Auth == AuthGitHubApp && r.ParentID == "" {
		a.PollError = s.pollError(ctx, r.ID)
	}
	a.SelfSigned = s.selfSigned()
	if r.CurrentRelease != "" {
		if rel, err := s.deps.Store.Q.GetAppRelease(ctx, r.CurrentRelease); err == nil {
			v := releaseView(rel, r.CurrentRelease)
			a.Current = &v
			a.Status = "live"
			if st := s.live.get(r.ID); st == stateGone || st == stateDown {
				a.Status, a.ContainerState = "stopped", st
			}
		}
	}
	if rel, err := s.deps.Store.Q.LatestAppRelease(ctx, r.ID); err == nil {
		v := releaseView(rel, r.CurrentRelease)
		a.Latest = &v
		switch rel.Status {
		case "queued", "building", "deploying":
			a.Status = "building"
		case "failed":
			if a.Current == nil {
				a.Status = "failed"
			}
		}
	}
	return a, nil
}

func releaseView(r db.AppRelease, current string) AppRelease {
	v := AppRelease{
		ID: r.ID, Seq: int(r.Seq), Trigger: r.Trigger, Actor: r.Actor, Ref: r.Ref, Commit: r.CommitSha, Message: r.Message, Author: r.Author,
		Status: r.Status, Builder: r.Builder, Image: r.Image, Container: r.Container, Address: r.Address, RollbackOf: r.SourceRelease,
		Current: r.ID == current, Available: r.Pruned == 0 && r.Status == "succeeded" && (r.Image != "" || r.Path != ""), JobID: r.JobID, Error: r.Error, CreatedAt: r.CreatedAt,
	}
	if r.StartedAt.Valid {
		t := r.StartedAt.Time
		v.StartedAt = &t
	}
	if r.FinishedAt.Valid {
		t := r.FinishedAt.Time
		v.FinishedAt = &t
	}
	return v
}

func (s *Service) Releases(ctx context.Context, id string, limit int) ([]AppRelease, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	rows, err := s.deps.Store.Q.ListAppReleases(ctx, db.ListAppReleasesParams{AppID: id, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]AppRelease, 0, len(rows))
	for _, rel := range rows {
		out = append(out, releaseView(rel, r.CurrentRelease))
	}
	return out, nil
}

func (s *Service) KeyPair(ctx context.Context, id string) (public string, private []byte, err error) {
	k, err := s.deps.Store.Q.GetAppKey(ctx, id)
	if err != nil {
		return "", nil, invalid("key_id", "unknown deploy key")
	}
	private, err = s.deps.Box.Open(k.PrivateKey, "app-key:"+k.ID)
	return k.PublicKey, private, err
}

func (s *Service) CreateKey(ctx context.Context) (id, public string, err error) {
	host := s.deps.Hostname()
	if host == "" {
		host = "panel"
	}
	pub, priv, err := sshd.GenerateKey("ingrest@" + host)
	if err != nil {
		return "", "", err
	}
	id = uuid.Must(uuid.NewV7()).String()
	sealed, err := s.deps.Box.Seal(priv, "app-key:"+id)
	if err != nil {
		return "", "", err
	}
	err = s.deps.Store.Q.InsertAppKey(ctx, db.InsertAppKeyParams{ID: id, NodeID: store.LocalNode, PublicKey: pub, PrivateKey: sealed, CreatedAt: store.Now()})
	return id, pub, err
}

func (s *Service) PruneKeys(ctx context.Context) error {
	s.keysMu.Lock()
	defer s.keysMu.Unlock()
	return s.deps.Store.Q.PruneAppKeys(ctx, store.Now().Add(-24*time.Hour))
}

type SourceCheck struct {
	AppID   string    `json:"app_id,omitempty" format:"uuid" doc:"Existing app whose stored key and token are used when the request omits them"`
	Source  AppSource `json:"source"`
	KeyID   string    `json:"key_id,omitempty" format:"uuid"`
	Token   *string   `json:"token,omitempty" maxLength:"1024"`
	HostKey string    `json:"host_key,omitempty" maxLength:"2048"`
}

func (s *Service) CheckSource(ctx context.Context, in SourceCheck) (*SourceRefs, error) {
	src := in.Source
	if err := src.normalize(); err != nil {
		return nil, err
	}
	cred, err := s.sourceCred(ctx, in)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	refs, err := ListRefs(ctx, src, cred)
	if err != nil {
		return refs, &SourceError{Err: err, HostKey: refs.HostKey}
	}
	return refs, nil
}

func (s *Service) sourceCred(ctx context.Context, in SourceCheck) (*Credentials, error) {
	src := in.Source
	cred := &Credentials{HostKey: in.HostKey}
	if in.AppID != "" {
		r, err := s.row(ctx, in.AppID)
		if err != nil {
			return nil, err
		}
		if cred, err = s.credentials(ctx, r); err != nil {
			return nil, err
		}
		if sp, err := s.spec(r); err != nil || !sameHost(sp.Source.URL, src.URL) {
			cred.Token = ""
		}
		if in.HostKey != "" || src.Auth != "key" {
			cred.HostKey = in.HostKey
		}
	}
	if in.Token != nil {
		cred.Token = *in.Token
	}
	if src.Auth == AuthGitHubApp {
		tok, err := s.GitHubRepoToken(ctx, src.URL)
		if err != nil {
			return nil, err
		}
		cred.Token = tok
	}
	if in.KeyID != "" {
		if err := s.freeKey(ctx, in.KeyID, in.AppID); err != nil {
			return nil, err
		}
		k, err := s.deps.Store.Q.GetAppKey(ctx, in.KeyID)
		if err != nil {
			return nil, invalid("key_id", "unknown deploy key")
		}
		if cred.PrivateKey, err = s.deps.Box.Open(k.PrivateKey, "app-key:"+k.ID); err != nil {
			return nil, err
		}
	}
	return cred, nil
}

func (s *Service) freeKey(ctx context.Context, keyID, appID string) error {
	rows, err := s.deps.Store.Q.ListApps(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.KeyID.Valid && r.KeyID.String == keyID && r.ID != appID {
			return invalid("key_id", "the deploy key belongs to another app")
		}
	}
	return nil
}

type SourceError struct {
	Err     error
	HostKey string
}

func (e *SourceError) Error() string { return e.Err.Error() }

func (e *SourceError) Unwrap() error { return e.Err }

func sameHost(a, b string) bool {
	ha, _ := repoPath(a)
	hb, _ := repoPath(b)
	return strings.EqualFold(apiHost(a, ha), apiHost(b, hb))
}

func (s *Service) mergeEnv(old []EnvVar, in []AppEnvInput) ([]EnvVar, error) {
	if len(in) > maxEnv {
		return nil, invalid("env", "at most %d variables", maxEnv)
	}
	prev := map[string]EnvVar{}
	for _, e := range old {
		prev[e.Key] = e
	}
	seen := map[string]bool{}
	out := make([]EnvVar, 0, len(in))
	for i, e := range in {
		e.Key = strings.TrimSpace(e.Key)
		if !envKeyRe.MatchString(e.Key) {
			return nil, invalid("env["+strconv.Itoa(i)+"].key", "use letters, digits and underscores, not starting with a digit")
		}
		if seen[e.Key] {
			return nil, invalid("env["+strconv.Itoa(i)+"].key", "%s is set twice", e.Key)
		}
		seen[e.Key] = true
		scope := e.Scope
		if scope == "" {
			scope = "runtime"
		}
		if !slices.Contains([]string{"runtime", "build", "both"}, scope) {
			return nil, invalid("env["+strconv.Itoa(i)+"].scope", "unknown scope")
		}
		v := EnvVar{Key: e.Key, Scope: scope, Secret: e.Secret, Preview: e.Preview}
		if p, ok := prev[e.Key]; ok && v.Preview == nil && p.Preview != nil {
			v.Preview = p.Preview
		}
		if e.Value != nil {
			v.Value = *e.Value
		} else if p, ok := prev[e.Key]; ok {
			if p.Secret && !e.Secret {
				return nil, invalid("env["+strconv.Itoa(i)+"].value", "enter a new value to make %s a plain variable", e.Key)
			}
			v.Value = p.Value
		} else {
			return nil, invalid("env["+strconv.Itoa(i)+"].value", "value is required for a new variable")
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Service) sealEnv(id string, env []EnvVar) ([]byte, error) {
	return secrets.SealList(s.deps.Box, env, "app-env:"+id)
}

func NewWebhookSecret() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return "whsec_" + hex.EncodeToString(b)
}

func (s *Service) checkRuntime(ctx context.Context, sp *AppSpec) error {
	if sp.Static() {
		return nil
	}
	if sp.Run.Runtime == "" {
		list, _ := s.deps.Engines.Runtimes(ctx)
		if len(list) == 0 {
			return invalid("spec.run.runtime", "no container runtime available")
		}
		sp.Run.Runtime = list[0].Name()
		return nil
	}
	if _, err := s.runtimeOf(ctx, sp.Run.Runtime); err != nil {
		return invalid("spec.run.runtime", "runtime %s is not available", sp.Run.Runtime)
	}
	return nil
}

func (s *Service) Create(ctx context.Context, in AppInput) (*App, error) {
	in.Name = strings.TrimSpace(in.Name)
	if !nameRe.MatchString(in.Name) {
		return nil, invalid("name", "use lowercase letters, digits and dashes, up to 40 characters")
	}
	in.Spec.Run.fillExternal(noExternal)
	if err := in.Spec.normalize(); err != nil {
		return nil, err
	}
	if err := s.checkRuntime(ctx, &in.Spec); err != nil {
		return nil, err
	}
	if s.deps.CheckSite != nil && (in.Spec.Run.Domain != "" || in.Spec.Static()) {
		rows, err := s.deps.Store.Q.ListApps(ctx, store.LocalNode)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(rows, func(r db.App) bool { return r.Name == in.Name }) {
			return nil, ErrExists
		}
		if err := s.deps.CheckSite(ctx, SiteRef{App: in.Name, Domain: in.Spec.Run.Domain, Static: staticRef(in.Spec)}); err != nil {
			return nil, err
		}
	}
	id := uuid.Must(uuid.NewV7()).String()
	env, err := s.mergeEnv(nil, in.Env)
	if err != nil {
		return nil, err
	}
	sealedEnv, err := s.sealEnv(id, env)
	if err != nil {
		return nil, err
	}
	var keyID sql.NullString
	if in.Spec.Source.Auth == "key" {
		if in.KeyID == "" {
			return nil, invalid("key_id", "generate a deploy key first")
		}
		s.keysMu.Lock()
		defer s.keysMu.Unlock()
		if err := s.freeKey(ctx, in.KeyID, ""); err != nil {
			return nil, err
		}
		if _, err := s.deps.Store.Q.GetAppKey(ctx, in.KeyID); err != nil {
			return nil, invalid("key_id", "unknown deploy key")
		}
		keyID = sql.NullString{String: in.KeyID, Valid: true}
	}
	var token []byte
	if in.Spec.Source.Auth == "token" {
		if in.Token == nil || *in.Token == "" {
			return nil, invalid("token", "enter an access token")
		}
	}
	if in.Token != nil && *in.Token != "" {
		if token, err = s.deps.Box.Seal([]byte(*in.Token), "app-token:"+id); err != nil {
			return nil, err
		}
	}
	secret, err := s.deps.Box.Seal([]byte(NewWebhookSecret()), "app-webhook:"+id)
	if err != nil {
		return nil, err
	}
	spec, err := json.Marshal(in.Spec)
	if err != nil {
		return nil, err
	}
	hostKey := ""
	if in.Spec.Source.Auth == "key" {
		hostKey = strings.TrimSpace(in.HostKey)
	}
	previewPw, err := s.sealPreviewPassword(id, nil, in.PreviewPassword, in.Spec.Preview)
	if err != nil {
		return nil, err
	}
	now := store.Now()
	err = s.deps.Store.Q.InsertApp(ctx, db.InsertAppParams{
		ID: id, NodeID: store.LocalNode, Name: in.Name, Spec: string(spec), Env: sealedEnv, Token: token, KeyID: keyID, HostKey: hostKey,
		WebhookSecret: secret, PreviewPassword: previewPw, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			return nil, ErrExists
		}
		return nil, err
	}
	s.publish(id, "create")
	return s.Get(ctx, id)
}

func nextStamp(prev time.Time) time.Time {
	if now := store.Now(); now.After(prev) {
		return now
	}
	return prev.Add(time.Second)
}

func (s *Service) Update(ctx context.Context, id string, in AppInput) (*App, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	if r.ParentID != "" {
		return nil, invalid("spec", "a preview follows the settings of its app; edit that app instead")
	}
	if in.Base != nil && !r.UpdatedAt.Equal(*in.Base) {
		return nil, ErrStale
	}
	old, err := s.spec(r)
	if err != nil {
		return nil, err
	}
	if err := in.Spec.normalize(); err != nil {
		return nil, err
	}
	if in.Spec.Compose() {
		kept := noExternal
		if old.Source.URL == in.Spec.Source.URL {
			kept = external{old.Run.ExtVolumes, old.Run.ExtNetworks}
		}
		in.Spec.Run.fillExternal(kept)
	}
	if old.Static() != in.Spec.Static() {
		return nil, invalid("spec.build.builder", "an app cannot switch between static and container builds; create a new app")
	}
	if old.Compose() != in.Spec.Compose() {
		return nil, invalid("spec.build.builder", "an app cannot switch to or from compose; create a new app")
	}
	if !in.Spec.Static() && old.Run.Runtime != "" && in.Spec.Run.Runtime == "" {
		in.Spec.Run.Runtime = old.Run.Runtime
	}
	if err := s.checkRuntime(ctx, &in.Spec); err != nil {
		return nil, err
	}
	if !in.Spec.Static() && old.Run.Runtime != "" && in.Spec.Run.Runtime != old.Run.Runtime && r.CurrentRelease != "" {
		return nil, invalid("spec.run.runtime", "the runtime of a deployed app cannot change")
	}
	prev, err := s.env(r)
	if err != nil {
		return nil, err
	}
	env := prev
	if in.Env != nil {
		if env, err = s.mergeEnv(prev, in.Env); err != nil {
			return nil, err
		}
	}
	sealedEnv, err := s.sealEnv(id, env)
	if err != nil {
		return nil, err
	}
	token := r.Token
	if in.Token == nil && !sameHost(old.Source.URL, in.Spec.Source.URL) {
		token = nil
	}
	if in.Token != nil {
		token = nil
		if *in.Token != "" {
			if token, err = s.deps.Box.Seal([]byte(*in.Token), "app-token:"+id); err != nil {
				return nil, err
			}
		}
	}
	if in.Spec.Source.Auth == "token" && len(token) == 0 {
		return nil, invalid("token", "enter an access token")
	}
	keyID := r.KeyID
	if in.KeyID != "" {
		s.keysMu.Lock()
		defer s.keysMu.Unlock()
		if err := s.freeKey(ctx, in.KeyID, id); err != nil {
			return nil, err
		}
		if _, err := s.deps.Store.Q.GetAppKey(ctx, in.KeyID); err != nil {
			return nil, invalid("key_id", "unknown deploy key")
		}
		keyID = sql.NullString{String: in.KeyID, Valid: true}
	}
	if in.Spec.Source.Auth != "key" {
		keyID = sql.NullString{}
	}
	if in.Spec.Prebuilt() {
		token = nil
	}
	if in.Spec.Source.Auth == "key" && !keyID.Valid {
		return nil, invalid("key_id", "generate a deploy key first")
	}
	setHostKey := in.HostKey != "" || old.Source.URL != in.Spec.Source.URL || in.Spec.Source.Auth != "key"
	previewPw, err := s.sealPreviewPassword(id, r.PreviewPassword, in.PreviewPassword, in.Spec.Preview)
	if err != nil {
		return nil, err
	}
	spec, err := json.Marshal(in.Spec)
	if err != nil {
		return nil, err
	}
	err = s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		n, err := q.UpdateApp(ctx, db.UpdateAppParams{Spec: string(spec), Env: sealedEnv, Token: token, KeyID: keyID, UpdatedAt: nextStamp(r.UpdatedAt), ID: id, Base: r.UpdatedAt})
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrStale
		}
		if setHostKey {
			if err := q.SetAppHostKey(ctx, db.SetAppHostKeyParams{HostKey: strings.TrimSpace(in.HostKey), ID: id}); err != nil {
				return err
			}
		}
		if in.PreviewPassword == nil {
			return nil
		}
		return q.SetAppPreviewPassword(ctx, db.SetAppPreviewPasswordParams{PreviewPassword: previewPw, ID: id})
	})
	if err != nil {
		return nil, err
	}
	var accessErr error
	switch {
	case previewsLost(old, in.Spec):
		if err := s.dropPreviews(ctx, id); err != nil {
			return nil, fmt.Errorf("the settings are saved, but the old previews could not be removed: %w", err)
		}
	case in.PreviewPassword != nil || previewAccessKey(old.Preview) != previewAccessKey(in.Spec.Preview):
		accessErr = s.refreshPreviewAccess(ctx, id)
	}
	if r.KeyID.Valid && r.KeyID != keyID {
		store.LogErr("drop the old deploy key", s.deps.Store.Q.DeleteAppKey(ctx, r.KeyID.String))
	}
	s.publish(id, "update")
	if accessErr != nil {
		return nil, fmt.Errorf("the settings are saved, but running previews keep their old access until their next deploy: %w", accessErr)
	}
	return s.Get(ctx, id)
}

func (s *Service) SetPaused(ctx context.Context, id string, paused bool) (*App, error) {
	v := int64(0)
	if paused {
		v = 1
	}
	if err := s.stamped(ctx, id, func(r db.App) (int64, error) {
		return s.deps.Store.Q.SetAppPaused(ctx, db.SetAppPausedParams{Paused: v, UpdatedAt: nextStamp(r.UpdatedAt), ID: id, Base: r.UpdatedAt})
	}); err != nil {
		return nil, err
	}
	s.publish(id, "update")
	return s.Get(ctx, id)
}

func (s *Service) WebhookSecret(ctx context.Context, id string) (string, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return "", err
	}
	raw, err := s.deps.Box.Open(r.WebhookSecret, "app-webhook:"+id)
	return string(raw), err
}

func (s *Service) RotateWebhookSecret(ctx context.Context, id string) (string, error) {
	if _, err := s.row(ctx, id); err != nil {
		return "", err
	}
	secret := NewWebhookSecret()
	sealed, err := s.deps.Box.Seal([]byte(secret), "app-webhook:"+id)
	if err != nil {
		return "", err
	}
	return secret, s.stamped(ctx, id, func(r db.App) (int64, error) {
		return s.deps.Store.Q.SetAppWebhookSecret(ctx, db.SetAppWebhookSecretParams{WebhookSecret: sealed, UpdatedAt: nextStamp(r.UpdatedAt), ID: id, Base: r.UpdatedAt})
	})
}

func (s *Service) stamped(ctx context.Context, id string, write func(db.App) (int64, error)) error {
	for range 5 {
		r, err := s.row(ctx, id)
		if err != nil {
			return err
		}
		n, err := write(r)
		if err != nil || n > 0 {
			return err
		}
	}
	return ErrStale
}

func (s *Service) publish(id, action string) {
	if s.deps.Broker != nil {
		s.deps.Broker.Publish(TopicApps, "app", AppEvent{ID: id, Action: action})
	}
}

const TopicApps = "apps"

type AppEvent struct {
	ID      string `json:"id"`
	Action  string `json:"action"`
	Release string `json:"release,omitempty"`
	Status  string `json:"status,omitempty"`
}

type Failure struct {
	AppID string
	Name  string
	Seq   int
	Error string
}

func (s *Service) Failing(ctx context.Context) ([]Failure, error) {
	rows, err := s.deps.Store.Q.ListApps(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := []Failure{}
	for _, r := range rows {
		if r.ParentID != "" {
			continue
		}
		rel, err := s.deps.Store.Q.LastSettledAppRelease(ctx, r.ID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if rel.Status == "failed" {
			out = append(out, Failure{AppID: r.ID, Name: r.Name, Seq: int(rel.Seq), Error: rel.Error})
		}
	}
	return out, nil
}
