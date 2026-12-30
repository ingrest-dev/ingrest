package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/netmatch"
	"github.com/ingrest-dev/ingrest/internal/randutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const TokenPrefix = "igt_"

var (
	ErrTokenInvalid = errors.New("token invalid, expired or not allowed from this address")
	scopeRe         = regexp.MustCompile(`^(\*|[a-z][a-z0-9-]{0,31}:(read|write)|\*:(read|write)|mcp:destructive|sudo|backups:device)$`)
)

const maxSources = 64

type TokenSpec struct {
	Name      string
	Scopes    []string
	Sources   []string
	Blocked   []string
	ExpiresAt *time.Time
	Grant     string
	App       string
}

type Token struct {
	ID         string
	Name       string
	Prefix     string
	Scopes     []string
	Sources    []string
	Blocked    []string
	ExpiresAt  *time.Time
	Grant      string
	App        string
	LastUsedAt *time.Time
	LastUsedIP string
	CreatedAt  time.Time
}

type RefusedError struct {
	TokenID string
	Name    string
	Grant   string
}

func (e *RefusedError) Error() string { return ErrTokenInvalid.Error() }

func (e *RefusedError) Is(target error) bool { return target == ErrTokenInvalid }

func NormalizeSources(list []string) ([]string, error) {
	out := make([]string, 0, len(list))
	for _, e := range list {
		n, err := netmatch.Normalize(e)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	if len(out) > maxSources {
		return nil, fmt.Errorf("at most %d sources", maxSources)
	}
	return out, nil
}

func (spec *TokenSpec) normalize() error {
	spec.Name = strings.TrimSpace(spec.Name)
	if spec.Name == "" || utf8.RuneCountInString(spec.Name) > 64 {
		return errors.New("name must be 1 to 64 characters")
	}
	if len(spec.Scopes) == 0 {
		return errors.New("at least one scope is required")
	}
	for _, s := range spec.Scopes {
		if !scopeRe.MatchString(s) {
			return fmt.Errorf("invalid scope %q", s)
		}
	}
	if spec.App == "" && slices.Contains(spec.Scopes, ScopeBackupsDevice) {
		return errors.New("scope " + ScopeBackupsDevice + " is only for a connected app")
	}
	var err error
	if spec.Sources, err = NormalizeSources(spec.Sources); err != nil {
		return err
	}
	if spec.Blocked, err = NormalizeSources(spec.Blocked); err != nil {
		return err
	}
	if spec.ExpiresAt != nil {
		t := spec.ExpiresAt.UTC().Truncate(time.Second)
		if !t.After(store.Now()) {
			return errors.New("expiry must be in the future")
		}
		spec.ExpiresAt = &t
	}
	return nil
}

func (s *Service) CreateToken(ctx context.Context, spec TokenSpec) (string, *Token, error) {
	if err := spec.normalize(); err != nil {
		return "", nil, err
	}
	raw := TokenPrefix + randutil.Token(32)
	scopes, _ := json.Marshal(spec.Scopes)
	cidrs, _ := json.Marshal(spec.Sources)
	blocked, _ := json.Marshal(spec.Blocked)
	now := store.Now()
	id := uuid.Must(uuid.NewV7()).String()
	err := s.st.Q.CreateAPIToken(ctx, db.CreateAPITokenParams{
		ID:             id,
		Name:           spec.Name,
		Prefix:         raw[:len(TokenPrefix)+6],
		TokenHash:      hashToken(raw),
		Scopes:         string(scopes),
		AllowedCidrs:   string(cidrs),
		BlockedSources: string(blocked),
		ExpiresAt:      nullTimePtr(spec.ExpiresAt),
		GrantID:        nullString(spec.Grant),
		App:            spec.App,
		CreatedAt:      now,
	})
	if err != nil {
		return "", nil, err
	}
	t, err := s.GetToken(ctx, id)
	return raw, t, err
}

func (s *Service) GetToken(ctx context.Context, id string) (*Token, error) {
	row, err := s.st.Q.GetAPIToken(ctx, id)
	if err != nil {
		return nil, notFound(err)
	}
	return tokenFromRow(row)
}

func (s *Service) ListTokens(ctx context.Context) ([]Token, error) {
	rows, err := s.st.Q.ListAPITokens(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Token, 0, len(rows))
	for _, r := range rows {
		t, err := tokenFromRow(r)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, nil
}

func (s *Service) UpdateToken(ctx context.Context, id string, spec TokenSpec) (*Token, error) {
	old, err := s.GetToken(ctx, id)
	if err != nil {
		return nil, err
	}
	spec.App = old.App
	if err := spec.normalize(); err != nil {
		return nil, err
	}
	scopes, _ := json.Marshal(spec.Scopes)
	cidrs, _ := json.Marshal(spec.Sources)
	blocked, _ := json.Marshal(spec.Blocked)
	n, err := s.st.Q.UpdateAPIToken(ctx, db.UpdateAPITokenParams{
		Name: spec.Name, Scopes: string(scopes), AllowedCidrs: string(cidrs), BlockedSources: string(blocked),
		ExpiresAt: nullTimePtr(spec.ExpiresAt), ID: id,
	})
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, ErrNotFound
	}
	return s.GetToken(ctx, id)
}

func (s *Service) DeleteToken(ctx context.Context, id string) error {
	n, err := s.st.Q.DeleteAPIToken(ctx, id)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Service) TokenPrincipal(ctx context.Context, raw string, ip netip.Addr) (*Principal, error) {
	if !strings.HasPrefix(raw, TokenPrefix) || len(raw) > 128 {
		return nil, ErrTokenInvalid
	}
	row, err := s.st.Q.GetAPITokenByHash(ctx, hashToken(raw))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTokenInvalid
	}
	if err != nil {
		return nil, err
	}
	t, err := tokenFromRow(row)
	if err != nil {
		return nil, err
	}
	now := store.Now()
	if t.ExpiresAt != nil && now.After(*t.ExpiresAt) {
		return nil, ErrTokenInvalid
	}
	if !s.AddrAllowed(t.Sources, t.Blocked, ip) {
		return nil, &RefusedError{TokenID: t.ID, Name: t.Name, Grant: t.Grant}
	}
	moved := t.LastUsedIP != ip.String()
	cred := t.ID
	if t.Grant != "" {
		cred = t.Grant
	}
	_, reported := s.reported.LoadOrStore(cred, struct{}{})
	if t.LastUsedAt == nil || now.Sub(*t.LastUsedAt) >= s.touchGap || moved {
		err := s.st.Q.TouchAPIToken(ctx, db.TouchAPITokenParams{
			LastUsedAt: store.NullTime(now), LastUsedIP: nullString(ip.String()), ID: t.ID,
		})
		if err != nil {
			return nil, err
		}
	}
	p := &Principal{Source: SourceToken, Actor: "token:" + t.Name, TokenID: t.ID, TokenName: t.Name, Grant: t.Grant, Scopes: t.Scopes, IP: ip, NewAddr: moved || !reported}
	if t.ExpiresAt != nil {
		p.TokenEnds = *t.ExpiresAt
	}
	return p, nil
}

func (s *Service) TokenActive(ctx context.Context, p *Principal) bool {
	row, err := s.st.Q.GetAPIToken(ctx, p.TokenID)
	if err != nil {
		return false
	}
	t, err := tokenFromRow(row)
	if err != nil || t.ExpiresAt != nil && store.Now().After(*t.ExpiresAt) {
		return false
	}
	if !s.AddrAllowed(t.Sources, t.Blocked, p.IP) {
		return false
	}
	return slices.Equal(slices.Sorted(slices.Values(t.Scopes)), slices.Sorted(slices.Values(p.Scopes)))
}

func (s *Service) GrantActive(ctx context.Context, id string) bool {
	g, err := s.st.Q.GetOAuthGrant(ctx, id)
	return err == nil && store.Now().Before(g.ExpiresAt)
}

func (s *Service) SetSourceResolver(r netmatch.Resolver) { s.sources.Store(&r) }

func (s *Service) AddrAllowed(allow, blocked []string, ip netip.Addr) bool {
	if len(allow) == 0 && len(blocked) == 0 {
		return true
	}
	var r netmatch.Resolver
	if p := s.sources.Load(); p != nil {
		r = *p
	}
	if len(blocked) > 0 && netmatch.Match(blocked, ip, r) {
		return false
	}
	return len(allow) == 0 || netmatch.Match(allow, ip, r)
}

func tokenFromRow(r db.APIToken) (*Token, error) {
	t := &Token{ID: r.ID, Name: r.Name, Prefix: r.Prefix, Grant: r.GrantID.String, App: r.App, CreatedAt: r.CreatedAt}
	if err := json.Unmarshal([]byte(r.Scopes), &t.Scopes); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(r.AllowedCidrs), &t.Sources); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(r.BlockedSources), &t.Blocked); err != nil {
		return nil, err
	}
	if r.ExpiresAt.Valid {
		t.ExpiresAt = &r.ExpiresAt.Time
	}
	if r.LastUsedAt.Valid {
		t.LastUsedAt = &r.LastUsedAt.Time
	}
	t.LastUsedIP = r.LastUsedIP.String
	return t, nil
}
