package apps

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type ImportKey struct {
	ID      string
	Public  string
	Private []byte
}

type ImportApp struct {
	ID              string
	Name            string
	Spec            AppSpec
	Env             []EnvVar
	Token           string
	Key             *ImportKey
	HostKey         string
	WebhookSecret   string
	PreviewPassword string
	Paused          bool
}

type ImportedApp struct {
	App   *App
	Notes []string
}

func (s *Service) CheckImport(ctx context.Context, in ImportApp) error {
	return s.checkImport(ctx, &in)
}

func (s *Service) checkImport(ctx context.Context, in *ImportApp) error {
	if !nameRe.MatchString(in.Name) {
		return invalid("name", "use lowercase letters, digits and dashes, up to 40 characters")
	}
	in.Spec.Run.fillExternal(noExternal)
	if err := in.Spec.normalize(); err != nil {
		return err
	}
	if err := s.checkRuntime(ctx, &in.Spec); err != nil {
		return err
	}
	switch {
	case in.Spec.Source.Auth == "key" && (in.Key == nil || len(in.Key.Private) == 0):
		return invalid("key_id", "the deploy key did not come with the app")
	case in.Spec.Source.Auth == "token" && in.Token == "":
		return invalid("token", "the access token did not come with the app")
	case in.WebhookSecret == "":
		return invalid("webhook_secret", "the webhook secret did not come with the app")
	}
	rows, err := s.deps.Store.Q.ListApps(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(rows, func(r db.App) bool { return r.Name == in.Name }) {
		return ErrExists
	}
	if s.deps.CheckSite != nil && (in.Spec.Run.Domain != "" || in.Spec.Static()) {
		return s.deps.CheckSite(ctx, SiteRef{App: in.Name, Domain: in.Spec.Run.Domain, Static: staticRef(in.Spec)})
	}
	return nil
}

func (s *Service) Import(ctx context.Context, in ImportApp) (*ImportedApp, error) {
	if err := s.checkImport(ctx, &in); err != nil {
		return nil, err
	}
	s.keysMu.Lock()
	defer s.keysMu.Unlock()
	rows, err := s.deps.Store.Q.ListApps(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(rows, func(r db.App) bool { return r.Name == in.Name }) {
		return nil, ErrExists
	}
	out := &ImportedApp{}
	id := in.ID
	if !store.ValidID(id) || slices.ContainsFunc(rows, func(r db.App) bool { return r.ID == id }) {
		id = uuid.Must(uuid.NewV7()).String()
		out.Notes = append(out.Notes, "the app id is taken here: it gets a new one, so its webhook URL changes")
	}
	sealedEnv, err := s.sealEnv(id, in.Env)
	if err != nil {
		return nil, err
	}
	var token []byte
	if in.Token != "" {
		if token, err = s.deps.Box.Seal([]byte(in.Token), "app-token:"+id); err != nil {
			return nil, err
		}
	}
	secret, err := s.deps.Box.Seal([]byte(in.WebhookSecret), "app-webhook:"+id)
	if err != nil {
		return nil, err
	}
	var previewPw []byte
	if in.PreviewPassword != "" {
		if previewPw, err = s.deps.Box.Seal([]byte(in.PreviewPassword), previewPasswordCtx(id)); err != nil {
			return nil, err
		}
	}
	if in.Spec.Preview != nil && in.Spec.Preview.Enabled && in.Spec.Preview.Password && len(previewPw) == 0 {
		in.Spec.Preview.Enabled = false
		out.Notes = append(out.Notes, "previews are off: their password did not come with the app")
	}
	spec, err := json.Marshal(in.Spec)
	if err != nil {
		return nil, err
	}
	var key *db.InsertAppKeyParams
	if in.Spec.Source.Auth == "key" {
		kid := in.Key.ID
		if _, err := s.deps.Store.Q.GetAppKey(ctx, kid); !store.ValidID(kid) || err == nil {
			kid = uuid.Must(uuid.NewV7()).String()
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		sealed, err := s.deps.Box.Seal(in.Key.Private, "app-key:"+kid)
		if err != nil {
			return nil, err
		}
		key = &db.InsertAppKeyParams{ID: kid, NodeID: store.LocalNode, PublicKey: strings.TrimSpace(in.Key.Public), PrivateKey: sealed, CreatedAt: store.Now()}
	}
	now := store.Now()
	err = s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		row := db.InsertAppParams{
			ID: id, NodeID: store.LocalNode, Name: in.Name, Spec: string(spec), Env: sealedEnv, Token: token, WebhookSecret: secret,
			PreviewPassword: previewPw, CreatedAt: now, UpdatedAt: now,
		}
		if key != nil {
			if err := q.InsertAppKey(ctx, *key); err != nil {
				return err
			}
			row.KeyID, row.HostKey = sql.NullString{String: key.ID, Valid: true}, strings.TrimSpace(in.HostKey)
		}
		if err := q.InsertApp(ctx, row); err != nil {
			return err
		}
		if in.Paused {
			if _, err := q.SetAppPaused(ctx, db.SetAppPausedParams{Paused: 1, UpdatedAt: now, ID: id, Base: now}); err != nil {
				return err
			}
		}
		return nil
	})
	if store.IsUniqueViolation(err) {
		return nil, ErrExists
	}
	if err != nil {
		return nil, err
	}
	s.publish(id, "create")
	if out.App, err = s.Get(ctx, id); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) Deploy(ctx context.Context, id string, req ReleaseRequest) (string, error) {
	rel, err := s.NewRelease(ctx, id, req)
	if err != nil {
		return "", err
	}
	return s.submitDeploy(ctx, id, rel.ID, req.Actor)
}

func (s *Service) ImportGitHubApp(ctx context.Context, plain []byte) (bool, error) {
	if _, err := s.githubSecrets(ctx); err == nil {
		return false, nil
	} else if !errors.Is(err, ErrGitHubNotConfigured) {
		return false, err
	}
	var g githubSecrets
	if err := json.Unmarshal(plain, &g); err != nil {
		return false, err
	}
	if err := s.saveGitHub(ctx, &g); err != nil {
		return false, err
	}
	s.gh.reset()
	return true, nil
}
