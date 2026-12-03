package certs

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func TestAutoSpecFollowsZones(t *testing.T) {
	s := newService(t)
	ctx := t.Context()
	cred := func(name string, zones ...string) *Credential {
		t.Helper()
		c, err := s.CreateCredential(ctx, CredentialInput{Name: name, Provider: "cloudflare", Values: map[string]string{"CLOUDFLARE_DNS_API_TOKEN": "tok"}, Zones: zones})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	update := func(c *Credential, zones ...string) {
		t.Helper()
		if _, err := s.UpdateCredential(ctx, c.ID, CredentialInput{Name: c.Name, Provider: "cloudflare", Values: map[string]string{}, Zones: append([]string{}, zones...)}); err != nil {
			t.Fatal(err)
		}
	}
	want := func(step string, domains []string, credID string) {
		t.Helper()
		sp := s.AutoSpec(ctx, domains)
		if credID == "" {
			if sp.Challenge != "" || sp.DNSCredential != "" {
				t.Fatalf("%s: %v got %+v", step, domains, sp)
			}
			return
		}
		if sp.Challenge != ChallengeDNS || sp.DNSCredential != credID {
			t.Fatalf("%s: %v got %+v, want %s", step, domains, sp, credID)
		}
		if _, _, err := s.Create(ctx, Input{Name: "c-" + sp.DNSCredential[len(sp.DNSCredential)-6:] + "-" + step[:1], Source: SourceACME, Spec: sp}, "test"); err != nil {
			t.Fatalf("%s: the spec does not create: %v", step, err)
		}
	}
	app := []string{"x.app.ingrest.com"}
	root := []string{"www.ingrest.com"}

	broad := cred("broad")
	want("no zones", app, "")
	update(broad, "INGREST.com.", " ", "ingrest.com")
	if c, _ := s.Credential(ctx, broad.ID); !slices.Equal(c.Zones, []string{"ingrest.com"}) {
		t.Fatalf("zones not normalized: %v", c.Zones)
	}
	want("zone added", app, broad.ID)
	narrow := cred("narrow", "app.ingrest.com")
	want("longer zone wins", app, narrow.ID)
	if _, err := s.UpdateCredential(ctx, narrow.ID, CredentialInput{Name: "narrow", Provider: "cloudflare", Values: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	want("update without zones keeps them", app, narrow.ID)
	want("other domain keeps the broad zone", root, broad.ID)
	want("the apex itself", []string{"ingrest.com"}, broad.ID)
	want("lookalike stays out", []string{"notingrest.com"}, "")
	want("mixed zones fall back", []string{"x.app.ingrest.com", "example.org"}, "")
	update(narrow)
	want("narrow zone removed", app, broad.ID)
	update(broad)
	want("all zones removed", app, "")
	var fe *fielderr.Error
	if _, err := s.UpdateCredential(ctx, broad.ID, CredentialInput{Name: "broad", Provider: "cloudflare", Values: map[string]string{}, Zones: []string{"*.ingrest.com"}}); !errors.As(err, &fe) || fe.Field != "zones[0]" {
		t.Fatalf("wildcard zone: %v", err)
	}
}

func TestIssueOpensTheFirewallOnlyForHTTP(t *testing.T) {
	s := newService(t)
	ctx := t.Context()
	dir := problemCA(t, `{"type":"urn:ietf:params:acme:error:connection","detail":"Timeout during connect"}`)
	if err := s.SaveSettings(ctx, Settings{Email: "admin@example.com", CARoots: string(testRoots())}); err != nil {
		t.Fatal(err)
	}
	opens, closes, opened := 0, 0, true
	var openErr error
	s.SetHooks(Hooks{
		Inbound: func(context.Context) string { return "the firewall geo_block drops US" },
		OpenInbound: func(context.Context) (func(), bool, error) {
			opens++
			return func() { closes++ }, opened && openErr == nil, openErr
		},
	})
	httpCert, _, err := s.Create(ctx, Input{Name: "web", Source: SourceACME, Spec: CertSpec{Domains: []string{"web.example.com"}, CA: CustomCA, DirectoryURL: dir}}, "test")
	if err != nil {
		t.Fatal(err)
	}
	cred, err := s.CreateCredential(ctx, CredentialInput{Name: "cf", Provider: "cloudflare", Values: map[string]string{"CLOUDFLARE_DNS_API_TOKEN": "tok"}})
	if err != nil {
		t.Fatal(err)
	}
	dnsCert, _, err := s.Create(ctx, Input{Name: "dns", Source: SourceACME, Spec: CertSpec{Domains: []string{"dns.example.com"}, CA: CustomCA, DirectoryURL: dir, Challenge: ChallengeDNS, DNSCredential: cred.ID}}, "test")
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name        string
		id          string
		opened      bool
		openErr     error
		opens, hint bool
	}{
		{"http with a window", httpCert.ID, true, nil, true, false},
		{"dns", dnsCert.ID, true, nil, false, false},
		{"http without a window", httpCert.ID, false, nil, true, true},
		{"http with a failed window", httpCert.ID, true, errors.New("nft busy"), true, true},
		{"http with a window again", httpCert.ID, true, nil, true, false},
	} {
		opens, closes, opened, openErr = 0, 0, step.opened, step.openErr
		err := s.issue(ctx, step.id, io.Discard)
		if err == nil {
			t.Fatalf("%s: issued", step.name)
		}
		if (opens == 1) != step.opens || opens > 1 || closes != opens {
			t.Fatalf("%s: opens %d closes %d", step.name, opens, closes)
		}
		if got := strings.Contains(err.Error(), "geo_block"); got != step.hint {
			t.Fatalf("%s: geo hint %v: %v", step.name, got, err)
		}
		if got := strings.Contains(err.Error(), "could not be opened for validation (nft busy)"); got != (step.openErr != nil) {
			t.Fatalf("%s: window error %v: %v", step.name, got, err)
		}
	}
}
