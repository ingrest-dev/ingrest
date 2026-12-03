package certs

import (
	"context"
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-acme/lego/v5/acme"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/go-acme/lego/v5/challenge/http01"
	"github.com/go-acme/lego/v5/lego"
	"github.com/go-acme/lego/v5/registration"
	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/await"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/lazyre"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/version"
)

const settingsKey = "certs.settings"

var (
	emailRe = lazyre.New(`^[^@\s]{1,64}@[^@\s]{1,255}$`)
	tokenRe = lazyre.New(`^[A-Za-z0-9_-]{1,256}$`)
)

type Settings struct {
	Email      string   `json:"email"`
	CARoots    string   `json:"ca_roots"`
	DNSServers []string `json:"dns_servers"`
	EAB        []EAB    `json:"eab"`
}

type EAB struct {
	CA           string `json:"ca"`
	DirectoryURL string `json:"directory_url,omitempty"`
	KID          string `json:"kid"`
	HMAC         []byte `json:"hmac"`
}

func (s *Service) Settings(ctx context.Context) (Settings, error) {
	out := Settings{EAB: []EAB{}}
	_, err := store.LoadJSON(ctx, s.st.Q, settingsKey, &out)
	return out, err
}

func (s *Service) SaveSettings(ctx context.Context, in Settings) error {
	in.Email = strings.TrimSpace(in.Email)
	if in.Email != "" && !emailRe().MatchString(in.Email) {
		return invalid("email", "invalid email address")
	}
	if strings.TrimSpace(in.CARoots) != "" {
		if !x509.NewCertPool().AppendCertsFromPEM([]byte(in.CARoots)) {
			return invalid("ca_roots", "no PEM certificates found")
		}
	}
	servers, err := normalizeDNSServers(in.DNSServers)
	if err != nil {
		return err
	}
	in.DNSServers = servers
	for i, e := range in.EAB {
		field := fmt.Sprintf("eab[%d]", i)
		if _, ok := findCA(e.CA); !ok && e.CA != CustomCA {
			return invalid(field+".ca", "unknown CA %q", e.CA)
		}
		if e.CA != CustomCA {
			in.EAB[i].DirectoryURL = ""
		}
		if e.KID == "" || len(e.KID) > 256 || len(e.HMAC) == 0 {
			return invalid(field, "kid and hmac are required")
		}
	}
	return store.SaveJSON(ctx, s.st.Q, settingsKey, in)
}

func (s *Service) sealHMAC(h string) ([]byte, error) {
	return s.box.Seal([]byte(h), "certs:eab")
}

func (s *Service) openHMAC(b []byte) (string, error) {
	h, err := s.box.Open(b, "certs:eab")
	return string(h), err
}

func directoryURL(sp CertSpec) string {
	if sp.CA == CustomCA {
		return sp.DirectoryURL
	}
	ca, _ := findCA(sp.CA)
	return ca.DirectoryURL
}

func (st Settings) eabFor(sp CertSpec) *EAB {
	for i, e := range st.EAB {
		if e.CA == sp.CA && (e.CA != CustomCA || e.DirectoryURL == sp.DirectoryURL) {
			return &st.EAB[i]
		}
	}
	return nil
}

func (st Settings) httpClient() *http.Client {
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if strings.TrimSpace(st.CARoots) != "" {
		pool.AppendCertsFromPEM([]byte(st.CARoots))
	}
	tr := httpx.DefaultTransport()
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return &http.Client{Timeout: 2 * time.Minute, Transport: tr}
}

type acmeUser struct {
	email string
	reg   *acme.ExtendedAccount
	key   crypto.Signer
}

func (u *acmeUser) GetEmail() string                       { return u.email }
func (u *acmeUser) GetRegistration() *acme.ExtendedAccount { return u.reg }
func (u *acmeUser) GetPrivateKey() crypto.Signer           { return u.key }

func newClient(ctx context.Context, user *acmeUser, dir string, hc *http.Client) (*lego.Client, error) {
	cfg := lego.NewConfig(user)
	cfg.CADirURL = dir
	cfg.HTTPClient = hc
	cfg.UserAgent = "ingrest/" + version.Version
	cfg.Certificate.Timeout = 90 * time.Second
	return await.Do(ctx, func() (*lego.Client, error) { return lego.NewClient(cfg) })
}

func (s *Service) account(ctx context.Context, sp CertSpec, st Settings, hc *http.Client) (*acmeUser, error) {
	dir := directoryURL(sp)
	release, err := s.lockAccount(ctx, dir, st.Email)
	if err != nil {
		return nil, err
	}
	defer release()
	row, err := s.st.Q.GetACMEAccount(ctx, db.GetACMEAccountParams{DirectoryUrl: dir, Email: st.Email})
	if err == nil {
		pemKey, err := s.box.Open(row.PrivateKey, "acme-account:"+row.ID)
		if err != nil {
			return nil, err
		}
		key, err := certcrypto.ParsePEMPrivateKey(pemKey)
		if err != nil {
			return nil, err
		}
		u := &acmeUser{email: st.Email, key: key, reg: &acme.ExtendedAccount{}}
		return u, json.Unmarshal([]byte(row.Registration), u.reg)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	key, err := certcrypto.GeneratePrivateKey(certcrypto.EC256)
	if err != nil {
		return nil, err
	}
	u := &acmeUser{email: st.Email, key: key}
	client, err := newClient(ctx, u, dir, hc)
	if err != nil {
		return nil, err
	}
	switch eab := st.eabFor(sp); {
	case eab != nil:
		hmac, err := s.openHMAC(eab.HMAC)
		if err != nil {
			return nil, err
		}
		u.reg, err = client.Registration.RegisterWithExternalAccountBinding(ctx, registration.RegisterEABOptions{TermsOfServiceAgreed: true, Kid: eab.KID, HmacEncoded: hmac})
		if err != nil {
			return nil, fmt.Errorf("register account: %w", err)
		}
	case sp.CA == "zerossl":
		if st.Email == "" {
			return nil, errors.New("ZeroSSL needs an account email or EAB credentials in certificate settings")
		}
		if u.reg, err = registration.RegisterWithZeroSSL(ctx, client.Registration, st.Email); err != nil {
			return nil, fmt.Errorf("register account: %w", err)
		}
	default:
		if ca, ok := findCA(sp.CA); ok && ca.NeedsEAB {
			return nil, fmt.Errorf("%s needs EAB credentials in certificate settings", ca.Name)
		}
		if u.reg, err = client.Registration.Register(ctx, registration.RegisterOptions{TermsOfServiceAgreed: true}); err != nil {
			return nil, fmt.Errorf("register account: %w", err)
		}
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	sealed, err := s.box.Seal(encodeKey(key), "acme-account:"+id.String())
	if err != nil {
		return nil, err
	}
	reg, err := json.Marshal(u.reg)
	if err != nil {
		return nil, err
	}
	err = s.st.Q.InsertACMEAccount(ctx, db.InsertACMEAccountParams{
		ID: id.String(), DirectoryUrl: dir, Email: st.Email, PrivateKey: sealed, Registration: string(reg), CreatedAt: store.Now(),
	})
	return u, err
}

func (s *Service) lockAccount(ctx context.Context, dir, email string) (func(), error) {
	key := dir + "\x00" + email
	s.accountsMu.Lock()
	if s.accounts == nil {
		s.accounts = map[string]chan struct{}{}
	}
	ch, ok := s.accounts[key]
	if !ok {
		ch = make(chan struct{}, 1)
		s.accounts[key] = ch
	}
	s.accountsMu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type webroot struct {
	root string
}

func (w webroot) path(token string) (string, error) {
	if !tokenRe().MatchString(token) {
		return "", errors.New("invalid challenge token")
	}
	return filepath.Join(w.root, filepath.FromSlash(http01.ChallengePath(token))), nil
}

func (w webroot) Present(_ context.Context, _, token, keyAuth string) error {
	p, err := w.path(token)
	if err != nil {
		return err
	}
	if err := fsutil.MkdirUnder(w.root, filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(p, []byte(keyAuth), 0o644)
}

func (w webroot) CleanUp(_ context.Context, _, token, _ string) error {
	p, err := w.path(token)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
