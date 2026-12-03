package app

import (
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/apps"
	"github.com/ingrest-dev/ingrest/internal/certs"
	"github.com/ingrest-dev/ingrest/internal/library"
	"github.com/ingrest-dev/ingrest/internal/sites"
)

func TestCovers(t *testing.T) {
	c := certs.Certificate{Spec: certs.CertSpec{Domains: []string{"a.example.com", "*.preview.example.com"}}}
	for d, want := range map[string]bool{
		"a.example.com":              true,
		"x.preview.example.com":      true,
		"preview.example.com":        false,
		"y.x.preview.example.com":    false,
		"b.example.com":              false,
		"xpreview.example.com":       false,
		".preview.example.com":       false,
		"a.example.com.evil.example": false,
	} {
		if got := certs.Covers(c, d); got != want {
			t.Fatalf("%s: %v", d, got)
		}
	}
	c.Subjects = []string{"z.example.com"}
	if certs.Covers(c, "a.example.com") || !certs.Covers(c, "z.example.com") {
		t.Fatal("issued subjects win over the requested domains")
	}
}

func TestAppCertSequence(t *testing.T) {
	a, _ := newTestApp(t)
	ctx := t.Context()
	site := func(cert string) *sites.Site {
		s := proxySite("x")
		if cert != "" {
			s.Spec.TLS = &sites.TLS{Certificate: cert}
		}
		return &s
	}
	count := func() int {
		t.Helper()
		l, err := a.Certs.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(l)
	}

	if id, _, err := a.appCert(ctx, nil, apps.SiteRef{App: "shop", Domain: "a.example.com"}); err != nil || id != "" || count() != 0 {
		t.Fatalf("tls off: %q %v", id, err)
	}
	own, created, err := a.appCert(ctx, nil, apps.SiteRef{App: "shop", Domain: "a.example.com", TLS: true})
	if err != nil || !created || own == "" {
		t.Fatalf("first issue: %q %v %v", own, created, err)
	}
	if id, created, err := a.appCert(ctx, site(own), apps.SiteRef{App: "shop", Domain: "a.example.com", TLS: true}); err != nil || id != own || created || count() != 1 {
		t.Fatalf("redeploy: %q %v %v", id, created, err)
	}
	if id, created, err := a.appCert(ctx, site(own), apps.SiteRef{App: "shop", Domain: "b.example.com", TLS: true}); err != nil || id != own || created || count() != 1 {
		t.Fatalf("domain change: %q %v %v", id, created, err)
	}
	c, err := a.Certs.Get(ctx, own)
	if err != nil || len(c.Spec.Domains) != 1 || c.Spec.Domains[0] != "b.example.com" {
		t.Fatalf("own certificate not moved to the new domain: %+v %v", c, err)
	}

	wild, _, err := a.Certs.Create(ctx, certs.Input{Name: "wild", Source: certs.SourceSelfSigned, Spec: certs.CertSpec{Domains: []string{"*.preview.example.com"}}}, "t")
	if err != nil {
		t.Fatal(err)
	}
	pr := apps.SiteRef{App: "shop-pr-1", Domain: "shop-pr-1.preview.example.com", TLS: true, Certificate: wild.ID}
	if id, created, err := a.appCert(ctx, nil, pr); err != nil || id != wild.ID || created {
		t.Fatalf("explicit wildcard: %q %v %v", id, created, err)
	}
	pr.Domain = "shop.example.com"
	if _, _, err := a.appCert(ctx, nil, pr); err == nil || !strings.Contains(err.Error(), "does not cover") {
		t.Fatalf("explicit certificate that does not cover the domain: %v", err)
	}

	before := count()
	id, created, err := a.appCert(ctx, nil, apps.SiteRef{App: "blog", Domain: "x.preview.example.com", TLS: true})
	if err != nil || id == wild.ID || !created || count() != before+1 {
		t.Fatalf("a self-signed certificate must not be picked for a public domain: %q %v %v", id, created, err)
	}
	if id2, created, err := a.appCert(ctx, nil, apps.SiteRef{App: "blog2", Domain: "b.example.com", TLS: true}); err != nil || id2 != own || created {
		t.Fatalf("an ACME certificate that covers the domain is reused: %q %v %v", id2, created, err)
	}
}

func TestAutomaticCertificatesFollowDNSZones(t *testing.T) {
	a, _ := newTestApp(t)
	ctx := t.Context()
	cred, err := a.Certs.CreateCredential(ctx, certs.CredentialInput{Name: "cf", Provider: "cloudflare", Values: map[string]string{"CLOUDFLARE_DNS_API_TOKEN": "tok"}, Zones: []string{"example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	challenge := func(id string) certs.CertSpec {
		t.Helper()
		c, err := a.Certs.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return c.Spec
	}
	appID, created, err := a.appCert(ctx, nil, apps.SiteRef{App: "shop", Domain: "shop.example.com", TLS: true})
	if err != nil || !created {
		t.Fatalf("app cert: %v %v", created, err)
	}
	if sp := challenge(appID); sp.Challenge != certs.ChallengeDNS || sp.DNSCredential != cred.ID {
		t.Fatalf("app cert in the zone: %+v", sp)
	}
	other, _, err := a.appCert(ctx, nil, apps.SiteRef{App: "blog", Domain: "blog.example.org", TLS: true})
	if err != nil {
		t.Fatal(err)
	}
	if sp := challenge(other); sp.Challenge != certs.ChallengeHTTP {
		t.Fatalf("app cert outside the zone: %+v", sp)
	}
	siteID, err := a.librarySite(ctx, library.SiteRef{Name: "kuma", Domain: "status.example.com", Address: "127.0.0.1:3001", TLS: true, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := a.Sites.Get(ctx, siteID)
	if err != nil || s.Spec.TLS == nil {
		t.Fatalf("library site: %+v %v", s, err)
	}
	if sp := challenge(s.Spec.TLS.Certificate); sp.Challenge != certs.ChallengeDNS || sp.DNSCredential != cred.ID {
		t.Fatalf("library cert in the zone: %+v", sp)
	}
}
