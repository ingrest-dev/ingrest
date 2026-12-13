package certs

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/go-acme/lego/v5/challenge"
	"github.com/go-acme/lego/v5/challenge/dns01"

	"github.com/ingrest-dev/ingrest/internal/hostname"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	JobDNSTest    = "certificates.dns_test"
	StatusRevoked = "revoked"

	revokeWait      = 30 * time.Second
	dnsTestTimeout  = 3 * time.Minute
	dnsTestInterval = 5 * time.Second
)

var RevokeReasons = map[string]uint{
	"unspecified":            0,
	"affiliation_changed":    3,
	"superseded":             4,
	"cessation_of_operation": 5,
}

var ErrNotRevocable = errors.New("only issued ACME certificates can be revoked")

func (s *Service) Revoke(ctx context.Context, id, reason string, reissue bool, actor string) (string, error) {
	if reason == "" {
		reason = "unspecified"
	}
	code, ok := RevokeReasons[reason]
	if !ok {
		return "", invalid("reason", "unknown revocation reason %q", reason)
	}
	c, err := s.Get(ctx, id)
	if err != nil {
		return "", err
	}
	if c.Source != SourceACME || c.Status == StatusRevoked {
		return "", ErrNotRevocable
	}
	chain, _, err := readPair(s.dir(id))
	if err != nil {
		return "", ErrNotRevocable
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		return "", err
	}
	hc := settings.httpClient()
	limit := cmp.Or(s.acmeWait, revokeWait)
	ca, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	user, err := s.account(ca, c.Spec, settings, hc)
	if err != nil {
		return "", revokeErr(err, limit)
	}
	client, err := newClient(ca, user, directoryURL(c.Spec), hc)
	if err != nil {
		return "", revokeErr(err, limit)
	}
	if err := client.Certificate.RevokeWithReason(ca, chain, &code); err != nil {
		return "", revokeErr(err, limit)
	}
	if err := s.st.Q.SetCertificateStatus(ctx, db.SetCertificateStatusParams{Status: StatusRevoked, UpdatedAt: store.Now(), ID: id}); err != nil {
		return "", err
	}
	if err := s.st.Q.SetCertificateRenewal(ctx, db.SetCertificateRenewalParams{ID: id}); err != nil {
		return "", err
	}
	if !reissue {
		return "", nil
	}
	return s.Submit(ctx, id, actor)
}

var ErrCA = errors.New("revoke")

func revokeErr(err error, limit time.Duration) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: the CA did not answer in %s", ErrCA, limit)
	}
	return fmt.Errorf("%w: %w", ErrCA, err)
}

type CertChainItem struct {
	Subject    string    `json:"subject"`
	Issuer     string    `json:"issuer"`
	Serial     string    `json:"serial"`
	NotBefore  time.Time `json:"not_before"`
	NotAfter   time.Time `json:"not_after"`
	Names      []string  `json:"names"`
	Key        string    `json:"key" doc:"Public key algorithm and size"`
	Signature  string    `json:"signature"`
	SHA256     string    `json:"sha256" doc:"Certificate fingerprint"`
	CA         bool      `json:"ca"`
	InFile     bool      `json:"in_file" doc:"false for a root added from the trust store"`
	PEM        string    `json:"pem"`
	OCSP       []string  `json:"ocsp,omitempty"`
	CRL        []string  `json:"crl,omitempty"`
	IssuerURLs []string  `json:"issuer_urls,omitempty"`
	SelfSigned bool      `json:"self_signed"`
}

type CertChain struct {
	Items   []CertChainItem `json:"items"`
	Trusted bool            `json:"trusted" doc:"The chain verifies against the system roots and the extra CA roots"`
	Error   string          `json:"error,omitempty"`
}

func keyLabel(c *x509.Certificate) string {
	switch k := c.PublicKey.(type) {
	case *ecdsa.PublicKey:
		return "ECDSA " + k.Curve.Params().Name
	case *rsa.PublicKey:
		return fmt.Sprintf("RSA %d", k.N.BitLen())
	case ed25519.PublicKey:
		return "Ed25519"
	}
	return c.PublicKeyAlgorithm.String()
}

func chainCert(c *x509.Certificate, inFile bool) CertChainItem {
	sum := sha256.Sum256(c.Raw)
	names := append([]string{}, c.DNSNames...)
	for _, ip := range c.IPAddresses {
		names = append(names, ip.String())
	}
	return CertChainItem{
		Subject:    c.Subject.String(),
		Issuer:     c.Issuer.String(),
		Serial:     hex.EncodeToString(c.SerialNumber.Bytes()),
		NotBefore:  c.NotBefore.UTC(),
		NotAfter:   c.NotAfter.UTC(),
		Names:      names,
		Key:        keyLabel(c),
		Signature:  c.SignatureAlgorithm.String(),
		SHA256:     hex.EncodeToString(sum[:]),
		CA:         c.IsCA,
		InFile:     inFile,
		PEM:        string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})),
		OCSP:       c.OCSPServer,
		CRL:        c.CRLDistributionPoints,
		IssuerURLs: c.IssuingCertificateURL,
		SelfSigned: bytes.Equal(c.RawIssuer, c.RawSubject) && c.CheckSignature(c.SignatureAlgorithm, c.RawTBSCertificate, c.Signature) == nil,
	}
}

func (s *Service) Chain(ctx context.Context, id string) (*CertChain, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, err
	}
	raw, _, err := readPair(s.dir(id))
	if errors.Is(err, os.ErrNotExist) {
		return &CertChain{Items: []CertChainItem{}, Error: "no certificate has been issued yet"}, nil
	}
	if err != nil {
		return nil, err
	}
	certs, err := certcrypto.ParsePEMBundle(raw)
	if err != nil {
		return nil, err
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		return nil, err
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		roots = x509.NewCertPool()
	}
	if strings.TrimSpace(settings.CARoots) != "" {
		roots.AppendCertsFromPEM([]byte(settings.CARoots))
	}
	inter := x509.NewCertPool()
	for _, c := range certs[1:] {
		inter.AddCert(c)
	}
	out := &CertChain{Items: []CertChainItem{}}
	path := certs
	verified, err := certs[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, CurrentTime: s.now(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	if err == nil && len(verified) > 0 {
		out.Trusted = true
		path = verified[0]
	} else if err != nil {
		out.Error = err.Error()
	}
	for _, c := range path {
		out.Items = append(out.Items, chainCert(c, slices.ContainsFunc(certs, func(f *x509.Certificate) bool { return f.Equal(c) })))
	}
	return out, nil
}

type dnsTestParams struct {
	ID     string `json:"id"`
	Domain string `json:"domain"`
}

func (s *Service) SubmitDNSTest(ctx context.Context, id, domain, actor string) (string, error) {
	domain = strings.TrimPrefix(hostname.Normalize(domain), "*.")
	if !hostname.Valid(domain) {
		return "", invalid("domain", "invalid domain %q", domain)
	}
	if _, err := s.credentialRow(ctx, id); err != nil {
		return "", err
	}
	j, err := s.runner.Submit(ctx, jobs.Spec{Kind: JobDNSTest, Target: id, LockKey: "dns-credential:" + id, Params: dnsTestParams{ID: id, Domain: domain}, Actor: actor})
	if err != nil {
		return "", err
	}
	return j.ID, nil
}

type DNSTestResult struct {
	Zone string `json:"zone" doc:"DNS zone of the tested domain; add it to zones so certificates for its domains pick this credential"`
}

func (s *Service) dnsTest(ctx context.Context, p dnsTestParams, out io.Writer) (err error) {
	prov, err := s.dnsProvider(ctx, p.ID)
	if err != nil {
		return err
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		return err
	}
	useDNSServers(settings.DNSServers)
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return err
	}
	keyAuth := "ingrest-test." + hex.EncodeToString(buf)
	info := dns01.GetChallengeInfo(ctx, p.Domain, keyAuth)
	fqdn := dns01.UnFqdn(info.EffectiveFQDN)
	fmt.Fprintf(out, "Creating TXT %s = %s\n", fqdn, info.Value)
	if info.EffectiveFQDN != info.FQDN {
		fmt.Fprintf(out, "%s is a CNAME to %s\n", dns01.UnFqdn(info.FQDN), fqdn)
	}
	if err := prov.Present(ctx, p.Domain, "", keyAuth); err != nil {
		return fmt.Errorf("create the record: %w", err)
	}
	defer func() {
		fmt.Fprintln(out, "Removing the test record")
		if cerr := prov.CleanUp(context.WithoutCancel(ctx), p.Domain, "", keyAuth); cerr != nil {
			err = errors.Join(err, fmt.Errorf("remove the record: %w", cerr))
		}
	}()
	fmt.Fprintln(out, "The provider accepted the record")
	return waitTXT(ctx, prov, info, lookupResolver(settings.DNSServers), out)
}

func providerTimeout(prov challenge.Provider) time.Duration {
	if t, ok := prov.(challenge.ProviderTimeout); ok {
		if d, _ := t.Timeout(); d > 0 {
			return min(d, dnsTestTimeout)
		}
	}
	return dnsTestTimeout
}

func waitTXT(ctx context.Context, prov challenge.Provider, info dns01.ChallengeInfo, resolver *net.Resolver, out io.Writer) error {
	zone, err := dns01.DefaultClient().FindZoneByFqdn(ctx, info.EffectiveFQDN)
	if err != nil {
		return fmt.Errorf("find the DNS zone of %s: %w", dns01.UnFqdn(info.EffectiveFQDN), err)
	}
	nss, err := resolver.LookupNS(ctx, zone)
	if err != nil || len(nss) == 0 {
		return fmt.Errorf("find the nameservers of %s: %w", dns01.UnFqdn(zone), err)
	}
	servers := make([]string, 0, len(nss))
	for _, ns := range nss {
		servers = append(servers, strings.TrimSuffix(ns.Host, "."))
	}
	fmt.Fprintf(out, "Zone %s, authoritative nameservers: %s\n", dns01.UnFqdn(zone), strings.Join(servers, ", "))
	fqdn := strings.TrimSuffix(info.EffectiveFQDN, ".")
	deadline := time.Now().Add(providerTimeout(prov))
	pending := slices.Clone(servers)
	for {
		pending = slices.DeleteFunc(pending, func(ns string) bool {
			if hasTXT(ctx, ns, fqdn, info.Value) {
				fmt.Fprintf(out, "%s answers with the record\n", ns)
				return true
			}
			return false
		})
		if len(pending) == 0 {
			fmt.Fprintln(out, "The credential works: the record is visible on every authoritative nameserver")
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the record did not appear on %s", strings.Join(pending, ", "))
		}
		fmt.Fprintf(out, "Waiting for %s\n", strings.Join(pending, ", "))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(dnsTestInterval):
		}
	}
}

func hasTXT(ctx context.Context, ns, fqdn, value string) bool {
	r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, net.JoinHostPort(ns, "53"))
	}}
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	txts, err := r.LookupTXT(qctx, fqdn)
	return err == nil && slices.Contains(txts, value)
}
