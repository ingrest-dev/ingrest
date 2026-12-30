package coreapi

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

type tokenItem struct {
	ID             string     `json:"id"`
	Name           string     `json:"name"`
	Prefix         string     `json:"prefix"`
	Scopes         []string   `json:"scopes"`
	AllowedCIDRs   []string   `json:"allowed_cidrs" doc:"Deprecated: the same list as sources"`
	Sources        []string   `json:"sources" doc:"The token works only from these sources; empty allows any. IP addresses, CIDRs, @country:XX, @asn:NNN (GeoIP databases) or @list:<id> of a firewall source list"`
	BlockedSources []string   `json:"blocked_sources" doc:"The token never works from these sources, even when sources match. IP addresses, CIDRs, @country:XX, @asn:NNN (GeoIP databases) or @list:<id> of a firewall source list"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
	LastUsedAt     *time.Time `json:"last_used_at,omitempty"`
	LastUsedIP     string     `json:"last_used_ip,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	App            string     `json:"app,omitempty" enum:"darwin,windows,linux" doc:"Platform of the Ingrest Desktop app that got this token by pairing; empty for tokens made by hand"`
}

type tokenSpecBody struct {
	Name           string     `json:"name" minLength:"1" maxLength:"64"`
	Scopes         []string   `json:"scopes" minItems:"1" maxItems:"100"`
	AllowedCIDRs   []string   `json:"allowed_cidrs,omitempty" maxItems:"64" doc:"Deprecated: used as sources when sources is absent"`
	Sources        []string   `json:"sources,omitempty" maxItems:"64" doc:"The token works only from these sources; empty allows any, an update without it keeps them. IP addresses, CIDRs, @country:XX, @asn:NNN (GeoIP databases) or @list:<id> of a firewall source list"`
	BlockedSources []string   `json:"blocked_sources,omitempty" maxItems:"64" doc:"The token never works from these sources; an update without it keeps them. IP addresses, CIDRs, @country:XX, @asn:NNN (GeoIP databases) or @list:<id> of a firewall source list"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
}

type tokenCreateIn struct {
	Body tokenSpecBody
}

type tokenUpdateIn struct {
	ID   string `path:"id" format:"uuid"`
	Body tokenSpecBody
}

type tokenOut struct {
	Body tokenItem
}

type tokenCreatedOut struct {
	Body struct {
		Token string    `json:"token" doc:"Shown only once"`
		Item  tokenItem `json:"item"`
	}
}

type tokensOut struct {
	Body struct {
		Items []tokenItem `json:"items"`
	}
}

type scopesOut struct {
	Body struct {
		Scopes []string `json:"scopes"`
	}
}

func availableScopes(r *api.Registry) []string {
	out := []string{"*", "*:read", "*:write", auth.ScopeMCPDestructive, auth.ScopeSudo}
	areas := slices.DeleteFunc(r.Scopes(), func(s string) bool { return s == auth.ScopeBackupsDevice })
	sort.Strings(areas)
	return append(out, areas...)
}

func (b tokenSpecBody) spec(r *api.Registry) (auth.TokenSpec, error) {
	known := availableScopes(r)
	for _, s := range b.Scopes {
		if s != auth.ScopeBackupsDevice && !slices.Contains(known, s) && !slices.Contains(known, toWrite(s)) {
			return auth.TokenSpec{}, api.BadRequest("invalid_scope", "unknown scope "+s)
		}
	}
	sources := b.Sources
	if sources == nil {
		sources = b.AllowedCIDRs
	}
	return auth.TokenSpec{Name: b.Name, Scopes: b.Scopes, Sources: sources, Blocked: b.BlockedSources, ExpiresAt: b.ExpiresAt}, nil
}

func toWrite(scope string) string {
	if n := len(scope); n > 5 && scope[n-5:] == ":read" {
		return scope[:n-5] + ":write"
	}
	if n := len(scope); n > 6 && scope[n-6:] == ":write" {
		return scope[:n-6] + ":read"
	}
	return scope
}

func toTokenItem(t *auth.Token) tokenItem {
	return tokenItem{
		ID: t.ID, Name: t.Name, Prefix: t.Prefix, Scopes: t.Scopes, AllowedCIDRs: t.Sources, Sources: t.Sources, BlockedSources: t.Blocked,
		ExpiresAt: t.ExpiresAt, LastUsedAt: t.LastUsedAt, LastUsedIP: t.LastUsedIP, CreatedAt: t.CreatedAt, App: t.App,
	}
}

func apiToken(ctx context.Context, d Deps, id string) (*auth.Token, error) {
	t, err := d.Auth.GetToken(ctx, id)
	if err != nil {
		return nil, err
	}
	if t.Grant != "" {
		return nil, auth.ErrNotFound
	}
	return t, nil
}

func registerTokens(r *api.Registry, d Deps) {
	tag := "Tokens"
	api.Register(r, api.Op{
		ID: "listTokenScopes", Method: http.MethodGet, Path: "/tokens/scopes", Tag: tag, SessionOnly: true, ReadOnly: true,
		Summary: "List scopes that can be granted to tokens",
	},
		func(context.Context, *empty) (*scopesOut, error) {
			out := &scopesOut{}
			out.Body.Scopes = availableScopes(r)
			return out, nil
		})

	api.Register(r, api.Op{
		ID: "listTokens", Method: http.MethodGet, Path: "/tokens", Tag: tag, SessionOnly: true, ReadOnly: true,
		Summary: "List API tokens",
	},
		func(ctx context.Context, _ *empty) (*tokensOut, error) {
			list, err := d.Auth.ListTokens(ctx)
			if err != nil {
				return nil, err
			}
			out := &tokensOut{}
			out.Body.Items = make([]tokenItem, 0, len(list))
			for i := range list {
				out.Body.Items = append(out.Body.Items, toTokenItem(&list[i]))
			}
			return out, nil
		})

	api.Register(r, api.Op{
		ID: "createToken", Method: http.MethodPost, Path: "/tokens", Tag: tag, SessionOnly: true, Sudo: true, Status: http.StatusCreated,
		Summary: "Create an API token",
	},
		func(ctx context.Context, in *tokenCreateIn) (*tokenCreatedOut, error) {
			spec, err := in.Body.spec(r)
			if err != nil {
				return nil, err
			}
			raw, t, err := d.Auth.CreateToken(ctx, spec)
			if err != nil {
				return nil, api.BadRequest("invalid_token", err.Error())
			}
			audit.SetTarget(ctx, t.ID)
			audit.Detail(ctx, "name", t.Name)
			audit.Detail(ctx, "scopes", t.Scopes)
			auditSources(ctx, t.Sources, t.Blocked)
			out := &tokenCreatedOut{}
			out.Body.Token, out.Body.Item = raw, toTokenItem(t)
			return out, nil
		})

	api.Register(r, api.Op{
		ID: "getToken", Method: http.MethodGet, Path: "/tokens/{id}", Tag: tag, SessionOnly: true, ReadOnly: true,
		Summary: "Get an API token",
	},
		func(ctx context.Context, in *idIn) (*tokenOut, error) {
			t, err := apiToken(ctx, d, in.ID)
			if err != nil {
				return nil, err
			}
			return &tokenOut{Body: toTokenItem(t)}, nil
		})

	api.Register(r, api.Op{
		ID: "updateToken", Method: http.MethodPut, Path: "/tokens/{id}", Tag: tag, SessionOnly: true, Sudo: true, Idempotent: true,
		Summary: "Update an API token",
	},
		func(ctx context.Context, in *tokenUpdateIn) (*tokenOut, error) {
			spec, err := in.Body.spec(r)
			if err != nil {
				return nil, err
			}
			was, err := apiToken(ctx, d, in.ID)
			if err != nil {
				return nil, err
			}
			if in.Body.Sources == nil && in.Body.AllowedCIDRs == nil {
				spec.Sources = was.Sources
			}
			if in.Body.BlockedSources == nil {
				spec.Blocked = was.Blocked
			}
			t, err := d.Auth.UpdateToken(ctx, in.ID, spec)
			if err != nil {
				if errors.Is(err, auth.ErrNotFound) {
					return nil, err
				}
				return nil, api.BadRequest("invalid_token", err.Error())
			}
			audit.Detail(ctx, "name", t.Name)
			audit.Detail(ctx, "scopes", t.Scopes)
			auditSources(ctx, t.Sources, t.Blocked)
			audit.Detail(ctx, "added", slices.DeleteFunc(slices.Clone(t.Scopes), func(sc string) bool { return slices.Contains(was.Scopes, sc) }))
			return &tokenOut{Body: toTokenItem(t)}, nil
		})

	api.Register(r, api.Op{
		ID: "deleteToken", Method: http.MethodDelete, Path: "/tokens/{id}", Tag: tag, SessionOnly: true, Destructive: true, Idempotent: true,
		Summary: "Revoke an API token",
	},
		func(ctx context.Context, in *idIn) (*empty, error) {
			if _, err := apiToken(ctx, d, in.ID); err != nil {
				return nil, err
			}
			return nil, d.Auth.DeleteToken(ctx, in.ID)
		})
}

func auditSources(ctx context.Context, sources, blocked []string) {
	if len(sources) > 0 {
		audit.Detail(ctx, "sources", sources)
	}
	if len(blocked) > 0 {
		audit.Detail(ctx, "blocked_sources", blocked)
	}
}
