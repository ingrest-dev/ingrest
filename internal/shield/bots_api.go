package shield

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
)

type ShieldBotProvider struct {
	Name     string `json:"name"`
	Prefixes int    `json:"prefixes"`
	Error    string `json:"error,omitempty"`
}

type ShieldBots struct {
	UpdatedAt  *time.Time          `json:"updated_at,omitempty"`
	Providers  []ShieldBotProvider `json:"providers" doc:"Crawlers whose published address ranges verify the user agent"`
	Categories []string            `json:"categories"`
}

type shieldBotsOut struct {
	Body ShieldBots
}

type shieldPreviewIn struct {
	Hours int `query:"hours" default:"24" minimum:"1" maximum:"72"`
	Body  struct {
		Sites      []string          `json:"sites,omitempty" doc:"Site ids; empty checks every site"`
		Conditions []ShieldCondition `json:"conditions" minItems:"1" maxItems:"8"`
		Name       string            `json:"name,omitempty" maxLength:"80" doc:"Ignored, like the other rule fields: a create body previews as is"`
		Disabled   bool              `json:"disabled,omitempty" doc:"Ignored"`
		LogOnly    bool              `json:"log_only,omitempty" doc:"Ignored"`
		Action     string            `json:"action,omitempty" enum:"allow,block,limit,challenge" doc:"Ignored"`
		Ban        bool              `json:"ban,omitempty" doc:"Ignored"`
		Limit      *ShieldLimit      `json:"limit,omitempty" doc:"Ignored"`
	}
}

type shieldPreviewOut struct {
	Body RulePreview
}

var errBotsRender = errors.New("render crawler address ranges")

func (s *Service) Bots() ShieldBots {
	b := LoadBots(s.deps.BotsFile)
	out := ShieldBots{UpdatedAt: b.UpdatedAt, Providers: []ShieldBotProvider{}, Categories: BotCategories}
	for name := range BotProviders {
		out.Providers = append(out.Providers, ShieldBotProvider{Name: name, Prefixes: len(b.Providers[name]), Error: b.Errors[name]})
	}
	slices.SortFunc(out.Providers, func(a, b ShieldBotProvider) int {
		if a.Name < b.Name {
			return -1
		}
		return 1
	})
	return out
}

func usesBots(cfg Config) bool {
	return slices.ContainsFunc(cfg.Rules, func(r ShieldRule) bool { return !r.Disabled && hasField(r.Conditions, "bot") })
}

func wantsTrusted(cfg Config) bool {
	if cfg.Attack != nil {
		return true
	}
	for _, m := range cfg.Sites {
		if m == ModeChallenge {
			return true
		}
	}
	return slices.ContainsFunc(cfg.Rules, func(r ShieldRule) bool {
		return !r.Disabled && (hasField(r.Conditions, "country") || hasField(r.Conditions, "asn"))
	})
}

func (s *Service) BotsEvery() time.Duration {
	ctx := context.Background()
	cfg, err := s.Config(ctx)
	if err == nil && s.trustedBots(ctx) && wantsTrusted(cfg) && len(LoadBots(s.deps.BotsFile).Trusted) == 0 {
		return botsRetry
	}
	return botsEvery
}

func (s *Service) trustedBots(ctx context.Context) bool {
	return s.deps.TrustedBots != nil && s.deps.TrustedBots(ctx)
}

func (s *Service) TrustedBotsChanged(ctx context.Context) error {
	cfg, err := s.Config(ctx)
	if err != nil {
		return err
	}
	if s.deps.BotsNow != nil && s.trustedBots(ctx) && wantsTrusted(cfg) && len(LoadBots(s.deps.BotsFile).Trusted) == 0 {
		s.deps.BotsNow()
	}
	return s.Refresh(ctx, "shield: trusted bots setting changed")
}

func (s *Service) UpdateBots(ctx context.Context, manual bool) error {
	if s.deps.BotsFile == "" {
		return nil
	}
	cfg, err := s.Config(ctx)
	if err != nil {
		return err
	}
	used := usesBots(cfg) || s.trustedBots(ctx) && wantsTrusted(cfg)
	if !used && !manual {
		return nil
	}
	s.botsMu.Lock()
	defer s.botsMu.Unlock()
	prev, perr := os.ReadFile(s.deps.BotsFile)
	changed, err := UpdateBots(ctx, s.deps.BotsFile, nil, s.deps.Now().UTC())
	if !changed || !used {
		return err
	}
	if rerr := s.Refresh(context.WithoutCancel(ctx), "shield: bot address ranges"); rerr != nil {
		rerr = fmt.Errorf("%w: %w", errBotsRender, rerr)
		switch {
		case perr == nil:
			rerr = errors.Join(rerr, fsutil.WriteFileAtomic(s.deps.BotsFile, prev, 0o600))
		case errors.Is(perr, fs.ErrNotExist):
			rerr = errors.Join(rerr, os.Remove(s.deps.BotsFile))
		}
		return errors.Join(rerr, err)
	}
	return err
}

func registerBots(r *api.Registry, s *Service, tag string) {
	api.Register(r, api.Op{
		ID: "getShieldBots", Method: http.MethodGet, Path: "/shield/bots", Tag: tag, Scope: "shield:read", ReadOnly: true,
		Summary:     "Bot categories and verified crawler ranges",
		Description: "The bot condition matches categories from the user agent; verified and fake compare search and AI crawlers with their published address ranges, refreshed daily; crawlers of a provider without ranges get only their category.",
	}, func(_ context.Context, _ *struct{}) (*shieldBotsOut, error) {
		return &shieldBotsOut{Body: s.Bots()}, nil
	})
	api.Register(r, api.Op{
		ID: "updateShieldBots", Method: http.MethodPost, Path: "/shield/bots/update", Tag: tag, Scope: "shield:write", External: true,
		Summary: "Download crawler address ranges now",
	}, func(ctx context.Context, _ *struct{}) (*shieldBotsOut, error) {
		err := s.UpdateBots(ctx, true)
		out := &shieldBotsOut{Body: s.Bots()}
		if err != nil && (out.Body.UpdatedAt == nil || errors.Is(err, errBotsRender)) {
			return nil, apiErr(err)
		}
		return out, nil
	})
	api.Register(r, api.Op{
		ID: "previewShieldRule", Method: http.MethodPost, Path: "/shield/rules/preview", Tag: tag, Scope: "shield:read", ReadOnly: true,
		Summary:     "Match rule conditions against recent traffic",
		Description: "Reads the access log of the last hours and counts the requests the conditions would match. Header conditions are not in the log and count as matching.",
	}, func(ctx context.Context, in *shieldPreviewIn) (*shieldPreviewOut, error) {
		res, err := s.PreviewRule(ctx, ShieldRule{Sites: in.Body.Sites, Conditions: in.Body.Conditions}, in.Hours)
		if err != nil {
			return nil, apiErr(err)
		}
		return &shieldPreviewOut{Body: *res}, nil
	})
}
