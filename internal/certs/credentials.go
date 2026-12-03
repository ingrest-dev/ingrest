package certs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-acme/lego/v5/challenge"
	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/hostname"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var (
	ErrCredentialNotFound = errors.New("DNS credential not found")
	ErrCredentialInUse    = errors.New("DNS credential is used by certificates")
)

type Credential struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Provider  string            `json:"provider"`
	Values    map[string]string `json:"values" doc:"Non-secret fields; secret fields are never returned"`
	SecretSet []string          `json:"secrets_set" doc:"Secret fields that have a stored value"`
	Zones     []string          `json:"zones" doc:"DNS zones this credential manages; certificates the panel creates for domains in them use the dns challenge"`
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`
}

type CredentialInput struct {
	Name     string
	Provider string
	Values   map[string]string
	Zones    []string
}

func (s *Service) openCredential(row db.DnsCredential) (map[string]string, error) {
	raw, err := s.box.Open(row.Secrets, "dns-credential:"+row.ID)
	if err != nil {
		return nil, err
	}
	values := map[string]string{}
	return values, json.Unmarshal(raw, &values)
}

func (s *Service) credentialOut(row db.DnsCredential) (Credential, error) {
	values, err := s.openCredential(row)
	if err != nil {
		return Credential{}, err
	}
	c := Credential{ID: row.ID, Name: row.Name, Provider: row.Provider, Values: map[string]string{}, SecretSet: []string{}, Zones: rowZones(row), CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
	p, _ := findProvider(row.Provider)
	for _, k := range slices.Sorted(maps.Keys(values)) {
		secret := p == nil || slices.ContainsFunc(p.Fields, func(f DNSField) bool { return f.Key == k && f.Secret })
		if secret {
			c.SecretSet = append(c.SecretSet, k)
		} else {
			c.Values[k] = values[k]
		}
	}
	return c, nil
}

func (s *Service) Credentials(ctx context.Context) ([]Credential, error) {
	rows, err := s.st.Q.ListDNSCredentials(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Credential, 0, len(rows))
	for _, r := range rows {
		c, err := s.credentialOut(r)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func (s *Service) credentialRow(ctx context.Context, id string) (db.DnsCredential, error) {
	row, err := s.st.Q.GetDNSCredential(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return row, ErrCredentialNotFound
	}
	return row, err
}

func (s *Service) Credential(ctx context.Context, id string) (*Credential, error) {
	row, err := s.credentialRow(ctx, id)
	if err != nil {
		return nil, err
	}
	c, err := s.credentialOut(row)
	return &c, err
}

func (s *Service) sealCredential(id string, values map[string]string) ([]byte, error) {
	raw, err := json.Marshal(values)
	if err != nil {
		return nil, err
	}
	return s.box.Seal(raw, "dns-credential:"+id)
}

func cleanCredential(in *CredentialInput) (*DNSProvider, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 64 {
		return nil, invalid("name", "must be 1-64 characters")
	}
	p, ok := findProvider(in.Provider)
	if !ok {
		return nil, invalid("provider", "unknown DNS provider %q", in.Provider)
	}
	for k, v := range in.Values {
		if v = strings.TrimSpace(v); v == "" {
			delete(in.Values, k)
		} else {
			in.Values[k] = v
		}
	}
	zones := make([]string, 0, len(in.Zones))
	for i, z := range in.Zones {
		z = strings.TrimSuffix(hostname.Normalize(z), ".")
		if z == "" {
			continue
		}
		if strings.HasPrefix(z, "*.") || !hostname.Valid(z) {
			return nil, invalid(fmt.Sprintf("zones[%d]", i), "a DNS zone such as example.com")
		}
		if !slices.Contains(zones, z) {
			zones = append(zones, z)
		}
	}
	if len(zones) > maxZones {
		return nil, invalid("zones", "at most %d zones", maxZones)
	}
	slices.Sort(zones)
	in.Zones = zones
	return p, nil
}

const maxZones = 50

func rowZones(row db.DnsCredential) []string {
	var z []string
	if err := json.Unmarshal([]byte(row.Zones), &z); err != nil || z == nil {
		return []string{}
	}
	return z
}

func zonesJSON(z []string) string {
	b, _ := json.Marshal(z)
	return string(b)
}

func (s *Service) CreateCredential(ctx context.Context, in CredentialInput) (*Credential, error) {
	p, err := cleanCredential(&in)
	if err != nil {
		return nil, err
	}
	if err := p.validate(in.Values); err != nil {
		return nil, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	sealed, err := s.sealCredential(id.String(), in.Values)
	if err != nil {
		return nil, err
	}
	now := store.Now()
	err = s.st.Q.InsertDNSCredential(ctx, db.InsertDNSCredentialParams{ID: id.String(), Name: in.Name, Provider: in.Provider, Secrets: sealed, Zones: zonesJSON(in.Zones), CreatedAt: now, UpdatedAt: now})
	if store.IsUniqueViolation(err) {
		return nil, invalid("name", "already used")
	}
	if err != nil {
		return nil, err
	}
	return s.Credential(ctx, id.String())
}

func (s *Service) UpdateCredential(ctx context.Context, id string, in CredentialInput) (*Credential, error) {
	row, err := s.credentialRow(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.Zones == nil {
		in.Zones = rowZones(row)
	}
	p, err := cleanCredential(&in)
	if err != nil {
		return nil, err
	}
	values := in.Values
	if in.Provider == row.Provider {
		old, err := s.openCredential(row)
		if err != nil {
			return nil, err
		}
		moved := slices.ContainsFunc(p.Fields, func(f DNSField) bool { return f.Endpoint && values[f.Key] != old[f.Key] })
		for _, f := range p.Fields {
			if _, set := values[f.Key]; set || !f.Secret || old[f.Key] == "" {
				continue
			}
			if moved {
				return nil, invalid("secrets."+f.Key, "enter the secret again: the server address changed")
			}
			values[f.Key] = old[f.Key]
		}
	}
	if err := p.validate(values); err != nil {
		return nil, err
	}
	sealed, err := s.sealCredential(id, values)
	if err != nil {
		return nil, err
	}
	_, err = s.st.Q.UpdateDNSCredential(ctx, db.UpdateDNSCredentialParams{Name: in.Name, Provider: in.Provider, Secrets: sealed, Zones: zonesJSON(in.Zones), UpdatedAt: store.Now(), ID: id})
	if store.IsUniqueViolation(err) {
		return nil, invalid("name", "already used")
	}
	if err != nil {
		return nil, err
	}
	return s.Credential(ctx, id)
}

func (s *Service) DeleteCredential(ctx context.Context, id string) error {
	if _, err := s.credentialRow(ctx, id); err != nil {
		return err
	}
	list, err := s.List(ctx)
	if err != nil {
		return err
	}
	var users []string
	for _, c := range list {
		if c.Spec.DNSCredential == id {
			users = append(users, c.Name)
		}
	}
	if len(users) > 0 {
		return fmt.Errorf("%w: %v", ErrCredentialInUse, users)
	}
	_, err = s.st.Q.DeleteDNSCredential(ctx, id)
	return err
}

func (s *Service) dnsProvider(ctx context.Context, id string) (challenge.Provider, error) {
	row, err := s.credentialRow(ctx, id)
	if err != nil {
		return nil, err
	}
	values, err := s.openCredential(row)
	if err != nil {
		return nil, err
	}
	p, ok := findProvider(row.Provider)
	if !ok {
		return nil, fmt.Errorf("unknown DNS provider %q", row.Provider)
	}
	return p.build(values)
}

func inZone(domain, zone string) bool {
	domain = strings.TrimPrefix(domain, "*.")
	return domain == zone || strings.HasSuffix(domain, "."+zone)
}

func (s *Service) AutoSpec(ctx context.Context, domains []string) CertSpec {
	spec := CertSpec{Domains: domains}
	if len(domains) == 0 {
		return spec
	}
	rows, err := s.st.Q.ListDNSCredentials(ctx)
	if err != nil {
		return spec
	}
	best, bestLen := "", 0
	for _, c := range rows {
		for _, z := range rowZones(c) {
			if len(z) <= bestLen {
				continue
			}
			if !slices.ContainsFunc(domains, func(d string) bool { return !inZone(hostname.Normalize(d), z) }) {
				best, bestLen = c.ID, len(z)
			}
		}
	}
	if best != "" {
		spec.Challenge, spec.DNSCredential = ChallengeDNS, best
	}
	return spec
}
