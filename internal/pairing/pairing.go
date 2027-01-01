package pairing

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/randutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	Prefix   = "igp_"
	TTL      = 10 * time.Minute
	remember = time.Hour
)

const (
	StatusPending = "pending"
	StatusUsed    = "used"
	StatusExpired = "expired"
)

var (
	ErrUnknown = errors.New("unknown pairing code")
	ErrExpired = errors.New("the pairing code has expired")
	ErrUsed    = errors.New("the pairing code has been used")
)

var baseScopes = []string{"nodes:read", "alerts:read", "metrics:read", "events:read"}

type Deps struct {
	Auth *auth.Service
	Link func(ctx context.Context, origin string) (base, cert string, err error)
}

type code struct {
	id      string
	scopes  []string
	actor   string
	session string
	expires time.Time
	used    bool
	name    string
}

type Service struct {
	d     Deps
	now   func() time.Time
	mu    sync.Mutex
	codes map[string]*code
}

func New(d Deps) *Service { return &Service{d: d, now: store.Now, codes: map[string]*code{}} }

func hash(raw string) string { return textx.SHA256Hex([]byte(raw)) }

func (s *Service) sweep(now time.Time) {
	maps.DeleteFunc(s.codes, func(_ string, c *code) bool { return now.After(c.expires.Add(remember)) })
}

func (s *Service) Create(actor, session string, backups bool) (raw, id string, expires time.Time) {
	scopes := append([]string{}, baseScopes...)
	if backups {
		scopes = append(scopes, auth.ScopeBackupsDevice)
	}
	raw = Prefix + randutil.Token(32)
	now := s.now()
	c := &code{id: uuid.Must(uuid.NewV7()).String(), scopes: scopes, actor: actor, session: session, expires: now.Add(TTL)}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep(now)
	for _, old := range s.codes {
		if old.actor == actor && !old.used && old.expires.After(now) {
			old.expires = now
		}
	}
	s.codes[hash(raw)] = c
	return raw, c.id, c.expires
}

func (s *Service) Known(raw string) bool {
	if !strings.HasPrefix(raw, Prefix) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep(s.now())
	_, ok := s.codes[hash(raw)]
	return ok
}

func (s *Service) find(id string) *code {
	for _, c := range s.codes {
		if c.id == id {
			return c
		}
	}
	return nil
}

func (s *Service) Status(id string) (status, name string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.find(id)
	switch {
	case c == nil:
		return "", "", ErrUnknown
	case c.used:
		return StatusUsed, c.name, nil
	case !s.now().Before(c.expires):
		return StatusExpired, "", nil
	}
	return StatusPending, "", nil
}

func (s *Service) Cancel(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.find(id)
	if c == nil {
		return ErrUnknown
	}
	if now := s.now(); !c.used && c.expires.After(now) {
		c.expires = now
	}
	return nil
}

func (s *Service) Exchange(ctx context.Context, raw, name, platform string) (key string, t *auth.Token, actor string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.codes[hash(raw)]
	switch {
	case !ok:
		return "", nil, "", ErrUnknown
	case c.used:
		return "", nil, "", ErrUsed
	case !s.now().Before(c.expires), !s.d.Auth.SessionActive(ctx, c.session):
		return "", nil, "", ErrExpired
	}
	key, t, err = s.d.Auth.CreateToken(ctx, auth.TokenSpec{Name: name, Scopes: c.scopes, App: platform})
	if err != nil {
		return "", nil, "", err
	}
	c.used, c.name = true, t.Name
	return key, t, c.actor, nil
}
