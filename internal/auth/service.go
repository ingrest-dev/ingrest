package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/netmatch"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
)

var (
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrInvalidChallenge   = errors.New("login challenge expired or invalid")
	ErrInvalidCode        = errors.New("invalid code")
	ErrAlreadySetUp       = errors.New("administrator already exists")
	ErrInvalidSetupToken  = errors.New("invalid or expired setup token")
	ErrPasskeysDisabled   = errors.New("passkeys need the panel domain with a certificate, and the panel opened at it")
	ErrPasskeyOrigin      = errors.New("passkeys work only where they were set up")
	ErrTOTPEnabled        = errors.New("two-factor authentication is on: confirm with a code or a passkey")
	ErrPasskeyRequired    = errors.New("a passkey is registered: confirm with it, the password alone is not enough")
	ErrTOTPOff            = errors.New("two-factor authentication is off")
	ErrNotFound           = errors.New("not found")
	ErrInvalidName        = errors.New("name must not be empty")
)

type LockedError struct {
	RetryAfter time.Duration
	Busy       bool
}

func (e *LockedError) Error() string {
	if e.Busy {
		return fmt.Sprintf("another attempt is in progress, retry in %s", e.RetryAfter.Round(time.Second))
	}
	return fmt.Sprintf("too many failed attempts, retry in %s", e.RetryAfter.Round(time.Second))
}

type Service struct {
	cfg      *config.Config
	st       *store.Store
	box      *secrets.Box
	origins  func(context.Context) []string
	waMu     sync.Mutex
	waKey    string
	wa       *webauthn.WebAuthn
	limiter  *Limiter
	account  *Limiter
	mu       sync.Mutex
	pending  map[string]*challenge
	touchGap time.Duration
	sources  atomic.Pointer[netmatch.Resolver]
	reported sync.Map
	timeouts atomic.Pointer[Timeouts]
}

func NewService(cfg *config.Config, st *store.Store, box *secrets.Box) (*Service, error) {
	s := &Service{
		cfg:      cfg,
		st:       st,
		box:      box,
		limiter:  NewLimiter(),
		account:  newLimiter(accountFreeFailures, accountMaxLock),
		pending:  map[string]*challenge{},
		touchGap: time.Minute,
	}
	s.limiter.exempt = func(a netip.Addr) bool { return cfg.Dev.RateExempt(a) }
	return s, nil
}

func (s *Service) RateExempt(ip netip.Addr) bool { return s.cfg.Dev.RateExempt(ip) }

func (s *Service) rateExempt(ip string) bool {
	a, err := netip.ParseAddr(ip)
	return err == nil && s.cfg.Dev.RateExempt(a)
}

func (s *Service) SetPasskeyOrigins(f func(context.Context) []string) { s.origins = f }

func (s *Service) webAuthn(ctx context.Context) *webauthn.WebAuthn {
	origins := s.cfg.Origins
	if len(origins) == 0 && s.origins != nil {
		origins = s.origins(ctx)
	}
	if len(origins) == 0 {
		return nil
	}
	u, err := url.Parse(origins[0])
	if err != nil || u.Hostname() == "" {
		return nil
	}
	key := strings.Join(origins, " ")
	s.waMu.Lock()
	defer s.waMu.Unlock()
	if key == s.waKey {
		return s.wa
	}
	wa, err := webauthn.New(&webauthn.Config{RPID: u.Hostname(), RPDisplayName: "Ingrest", RPOrigins: origins})
	if err != nil {
		slog.Warn("webauthn", "err", err)
		wa = nil
	}
	s.waKey, s.wa = key, wa
	return wa
}

func (s *Service) PasskeyDomain(ctx context.Context) string {
	if wa := s.webAuthn(ctx); wa != nil {
		return wa.Config.RPID
	}
	return ""
}

func (s *Service) PasskeyOrigins(ctx context.Context) []string {
	if wa := s.webAuthn(ctx); wa != nil {
		return slices.Clone(wa.Config.RPOrigins)
	}
	return nil
}

type OriginError struct{ Want []string }

func (e *OriginError) Error() string {
	return "passkeys work only at " + strings.Join(e.Want, ", ") + "; open the panel there"
}

func (e *OriginError) Unwrap() error { return ErrPasskeyOrigin }

func checkOrigin(wa *webauthn.WebAuthn, origin string) error {
	if protocol.IsOriginInHaystack(origin, wa.Config.RPOrigins) {
		return nil
	}
	return &OriginError{Want: wa.Config.RPOrigins}
}

func (s *Service) Limiter() *Limiter { return s.limiter }

func (s *Service) Insecure2FA() bool { return s.cfg.Dev.InsecureSkip2FA }

func hashToken(raw string) []byte {
	sum := sha256.Sum256([]byte(raw))
	return sum[:]
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func nullTimePtr(t *time.Time) sql.NullTime {
	if t == nil {
		return sql.NullTime{}
	}
	return sql.NullTime{Time: *t, Valid: true}
}

func nullString(s string) sql.NullString {
	return sql.NullString{String: s, Valid: s != ""}
}
