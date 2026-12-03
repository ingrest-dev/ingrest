package certs

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/hostname"
)

type Source string

const (
	SourceACME       Source = "acme"
	SourceUpload     Source = "upload"
	SourceSelfSigned Source = "selfsigned"
)

const (
	StatusPending = "pending"
	StatusValid   = "valid"
	StatusFailed  = "failed"
	StatusExpired = "expired"
)

const (
	ChallengeHTTP = "http"
	ChallengeDNS  = "dns"
)

const CustomCA = "custom"

var (
	ErrInvalid   = errors.New("invalid certificate")
	ErrNotFound  = errors.New("certificate not found")
	ErrNameTaken = errors.New("certificate name is already used")
	ErrInUse     = errors.New("certificate is used by sites")

	nameRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	containerRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

	KeyTypes = []string{"ec256", "ec384", "rsa2048", "rsa4096"}
	Signals  = []string{"", "HUP", "USR1", "USR2"}
)

type CA struct {
	Code         string `json:"code"`
	Name         string `json:"name"`
	DirectoryURL string `json:"directory_url"`
	NeedsEAB     bool   `json:"needs_eab"`
	Staging      bool   `json:"staging"`
}

var CAs = []CA{
	{Code: "letsencrypt", Name: "Let's Encrypt", DirectoryURL: "https://acme-v02.api.letsencrypt.org/directory"},
	{Code: "letsencrypt-staging", Name: "Let's Encrypt (staging)", DirectoryURL: "https://acme-staging-v02.api.letsencrypt.org/directory", Staging: true},
	{Code: "zerossl", Name: "ZeroSSL", DirectoryURL: "https://acme.zerossl.com/v2/DV90", NeedsEAB: true},
	{Code: "googletrust", Name: "Google Trust Services", DirectoryURL: "https://dv.acme-v02.api.pki.goog/directory", NeedsEAB: true},
	{Code: "googletrust-staging", Name: "Google Trust Services (staging)", DirectoryURL: "https://dv.acme-v02.test-api.pki.goog/directory", NeedsEAB: true, Staging: true},
}

func findCA(code string) (CA, bool) {
	i := slices.IndexFunc(CAs, func(c CA) bool { return c.Code == code })
	if i < 0 {
		return CA{}, false
	}
	return CAs[i], true
}

type Certificate struct {
	ID        string     `json:"id"`
	NodeID    string     `json:"node_id"`
	Name      string     `json:"name"`
	Source    Source     `json:"source" enum:"acme,upload,selfsigned"`
	Spec      CertSpec   `json:"spec"`
	Status    string     `json:"status" enum:"pending,valid,failed,expired,revoked"`
	Subjects  []string   `json:"subjects" doc:"Names in the issued certificate"`
	Issuer    string     `json:"issuer,omitempty"`
	Serial    string     `json:"serial,omitempty"`
	NotBefore *time.Time `json:"not_before,omitempty"`
	NotAfter  *time.Time `json:"not_after,omitempty"`
	RenewAt   *time.Time `json:"renew_at,omitempty" doc:"Planned renewal time (ACME Renewal Info when the CA supports it)"`
	LastError string     `json:"last_error,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

type CertSpec struct {
	Domains       []string `json:"domains,omitempty" maxItems:"100" doc:"Names to issue for; upload certificates take them from the PEM"`
	CA            string   `json:"ca,omitempty" doc:"ACME CA code from /certificates/settings, or custom"`
	DirectoryURL  string   `json:"directory_url,omitempty" maxLength:"512" doc:"ACME directory for the custom CA"`
	Challenge     string   `json:"challenge,omitempty" enum:"http,dns" doc:"Default http; wildcards need dns"`
	DNSCredential string   `json:"dns_credential,omitempty" doc:"DNS credential id for the dns challenge"`
	KeyType       string   `json:"key_type,omitempty" enum:"ec256,ec384,rsa2048,rsa4096" doc:"Default ec256"`
	ManualRenew   bool     `json:"manual_renew,omitempty" doc:"ACME only: no automatic renewal or reissue; Renew and reissue on revoke still work, expiry alerts stay on"`
	Deploy        *Deploy  `json:"deploy,omitempty"`
}

type Deploy struct {
	Export     bool     `json:"export,omitempty" doc:"Copy fullchain.pem and privkey.pem to <data>/certs-export/<name>/"`
	UID        int      `json:"uid,omitempty" minimum:"0" maximum:"2147483647" doc:"Owner of exported files"`
	GID        int      `json:"gid,omitempty" minimum:"0" maximum:"2147483647"`
	Containers []string `json:"containers,omitempty" maxItems:"20" doc:"Containers to restart or signal after each issuance"`
	Signal     string   `json:"signal,omitempty" enum:",HUP,USR1,USR2" doc:"Empty restarts the containers"`
}

func invalid(field, format string, args ...any) error {
	return fielderr.New(ErrInvalid, field, format, args...)
}

func validName(name string) error {
	if !nameRe.MatchString(name) {
		return invalid("name", "must be 1-40 lowercase letters, digits or dashes")
	}
	return nil
}

func normalize(src Source, sp *CertSpec) error {
	seen := map[string]bool{}
	for i, d := range sp.Domains {
		d = hostname.Normalize(d)
		sp.Domains[i] = d
		field := fmt.Sprintf("spec.domains[%d]", i)
		_, ipErr := netip.ParseAddr(d)
		switch {
		case src == SourceSelfSigned && ipErr == nil:
		case !hostname.Valid(d):
			return invalid(field, "invalid domain %q", d)
		}
		if seen[d] {
			return invalid(field, "duplicate domain %q", d)
		}
		seen[d] = true
	}
	if sp.KeyType == "" {
		sp.KeyType = "ec256"
	}
	if !slices.Contains(KeyTypes, sp.KeyType) {
		return invalid("spec.key_type", "must be one of %v", KeyTypes)
	}
	if err := validDeploy(sp.Deploy); err != nil {
		return err
	}
	switch src {
	case SourceACME:
		return normalizeACME(sp)
	case SourceSelfSigned:
		if len(sp.Domains) == 0 {
			return invalid("spec.domains", "at least one name is required")
		}
	case SourceUpload:
		sp.Domains = nil
	default:
		return invalid("source", "must be acme, upload or selfsigned")
	}
	sp.CA, sp.DirectoryURL, sp.Challenge, sp.DNSCredential = "", "", "", ""
	sp.ManualRenew = false
	return nil
}

func normalizeACME(sp *CertSpec) error {
	if len(sp.Domains) == 0 {
		return invalid("spec.domains", "at least one domain is required")
	}
	if sp.CA == "" {
		sp.CA = "letsencrypt"
	}
	if sp.CA == CustomCA {
		u, err := url.Parse(sp.DirectoryURL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return invalid("spec.directory_url", "must be an https URL")
		}
	} else {
		if _, ok := findCA(sp.CA); !ok {
			return invalid("spec.ca", "unknown CA %q", sp.CA)
		}
		sp.DirectoryURL = ""
	}
	if sp.Challenge == "" {
		sp.Challenge = ChallengeHTTP
	}
	switch sp.Challenge {
	case ChallengeHTTP:
		sp.DNSCredential = ""
		for i, d := range sp.Domains {
			if hostname.Wildcard(d) {
				return invalid(fmt.Sprintf("spec.domains[%d]", i), "wildcards need the dns challenge")
			}
		}
	case ChallengeDNS:
		if sp.DNSCredential == "" {
			return invalid("spec.dns_credential", "required for the dns challenge")
		}
	default:
		return invalid("spec.challenge", "must be http or dns")
	}
	return nil
}

func validDeploy(d *Deploy) error {
	if d == nil {
		return nil
	}
	if d.UID < 0 || d.GID < 0 {
		return invalid("spec.deploy.uid", "must not be negative")
	}
	if !slices.Contains(Signals, d.Signal) {
		return invalid("spec.deploy.signal", "must be empty, HUP, USR1 or USR2")
	}
	for i, c := range d.Containers {
		if !containerRe.MatchString(c) {
			return invalid(fmt.Sprintf("spec.deploy.containers[%d]", i), "invalid container name")
		}
	}
	return nil
}

func Covers(c Certificate, domain string) bool {
	names := c.Subjects
	if len(names) == 0 {
		names = c.Spec.Domains
	}
	for _, n := range names {
		if n == domain {
			return true
		}
		if rest, ok := strings.CutPrefix(n, "*."); ok {
			if label, parent, found := strings.Cut(domain, "."); found && label != "" && parent == rest {
				return true
			}
		}
	}
	return false
}
