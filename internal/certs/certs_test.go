package certs

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-acme/lego/v5/acme"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type noRuntimes struct{}

func (noRuntimes) Runtimes(context.Context) ([]engine.Runtime, []engine.Probe) { return nil, nil }

func newService(t *testing.T) *Service {
	t.Helper()
	root := t.TempDir()
	st := storetest.OpenAt(t, filepath.Join(root, "db"))
	key := make([]byte, 32)
	box, err := secrets.New(key)
	if err != nil {
		t.Fatal(err)
	}
	runner := jobs.NewRunner(st, events.NewBroker(), 1)
	return NewService(st, box, runner, noRuntimes{}, Paths{Certs: filepath.Join(root, "certs"), ACME: filepath.Join(root, "acme"), Export: filepath.Join(root, "export")})
}

func TestNormalize(t *testing.T) {
	ok := []struct {
		src  Source
		spec CertSpec
	}{
		{SourceACME, CertSpec{Domains: []string{"Example.com.", "www.example.com"}}},
		{SourceACME, CertSpec{Domains: []string{"*.example.com"}, Challenge: "dns", DNSCredential: "x"}},
		{SourceACME, CertSpec{Domains: []string{"a.example.com"}, CA: "custom", DirectoryURL: "https://ca.internal/acme/directory"}},
		{SourceSelfSigned, CertSpec{Domains: []string{"db.internal", "10.0.0.5"}}},
		{SourceUpload, CertSpec{Domains: []string{"ignored.com"}, Deploy: &Deploy{Export: true, Containers: []string{"pg"}, Signal: "HUP"}}},
	}
	for i, c := range ok {
		if err := normalize(c.src, &c.spec); err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		ok[i] = c
	}
	if ok[0].spec.Domains[0] != "example.com" || ok[0].spec.CA != "letsencrypt" || ok[0].spec.Challenge != "http" || ok[0].spec.KeyType != "ec256" {
		t.Fatalf("defaults %+v", ok[0].spec)
	}
	if ok[4].spec.Domains != nil {
		t.Fatal("upload kept domains")
	}
	bad := map[string]struct {
		src  Source
		spec CertSpec
	}{
		"spec.domains[0]":           {SourceACME, CertSpec{Domains: []string{"*.example.com"}}},
		"spec.domains":              {SourceACME, CertSpec{}},
		"spec.ca":                   {SourceACME, CertSpec{Domains: []string{"a.com"}, CA: "evil"}},
		"spec.directory_url":        {SourceACME, CertSpec{Domains: []string{"a.com"}, CA: "custom", DirectoryURL: "http://x"}},
		"spec.dns_credential":       {SourceACME, CertSpec{Domains: []string{"a.com"}, Challenge: "dns"}},
		"spec.key_type":             {SourceACME, CertSpec{Domains: []string{"a.com"}, KeyType: "dsa"}},
		"spec.deploy.containers[0]": {SourceUpload, CertSpec{Deploy: &Deploy{Containers: []string{"bad name"}}}},
		"spec.deploy.signal":        {SourceUpload, CertSpec{Deploy: &Deploy{Signal: "KILL"}}},
		"spec.domains[1]":           {SourceSelfSigned, CertSpec{Domains: []string{"a.com", "a.com"}}},
	}
	for field, c := range bad {
		err := normalize(c.src, &c.spec)
		var fe *fielderr.Error
		if !errors.As(err, &fe) || fe.Field != field {
			t.Fatalf("%s: %v", field, err)
		}
	}
}

func TestSelfSignedAndUpload(t *testing.T) {
	s := newService(t)
	ctx := t.Context()
	c, jobID, err := s.Create(ctx, Input{Name: "internal", Source: SourceSelfSigned, Spec: CertSpec{Domains: []string{"db.internal", "10.0.0.5"}, Deploy: &Deploy{Export: true}}}, "test")
	if err != nil || jobID != "" {
		t.Fatalf("create: %v %q", err, jobID)
	}
	if c.Status != StatusValid || len(c.Subjects) != 2 || c.NotAfter == nil || c.RenewAt == nil || !c.RenewAt.Before(*c.NotAfter) {
		t.Fatalf("self-signed %+v", c)
	}
	chain, key, ok := s.Files(c.ID)
	if !ok {
		t.Fatal("files missing")
	}
	if fi, _ := os.Stat(key); fi.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v", fi.Mode())
	}
	if _, err := os.Stat(filepath.Join(s.paths.Export, "internal", KeyFile)); err != nil {
		t.Fatal("not exported")
	}
	if _, _, err := s.Create(ctx, Input{Name: "internal", Source: SourceSelfSigned, Spec: CertSpec{Domains: []string{"x.internal"}}}, "test"); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("duplicate: %v", err)
	}

	pemChain, _ := os.ReadFile(chain)
	pemKey, _ := os.ReadFile(key)
	up, _, err := s.Create(ctx, Input{Name: "uploaded", Source: SourceUpload, Certificate: string(pemChain), PrivateKey: string(pemKey)}, "test")
	if err != nil || up.Status != StatusValid || up.Subjects[0] != "db.internal" {
		t.Fatalf("upload: %v %+v", err, up)
	}
	_, otherKey, _ := selfSigned([]string{"other.internal"}, "ec256")
	var fe *fielderr.Error
	if _, _, err := s.Create(ctx, Input{Name: "bad", Source: SourceUpload, Certificate: string(pemChain), PrivateKey: string(otherKey)}, "test"); !errors.As(err, &fe) || fe.Field != "private_key" {
		t.Fatalf("mismatched key: %v", err)
	}

	before := c.Serial
	if err := s.st.Q.SetCertificateRenewal(ctx, db.SetCertificateRenewalParams{RenewAt: store.NullTime(time.Now().Add(-time.Minute)), ID: c.ID}); err != nil {
		t.Fatal(err)
	}
	changed := ""
	s.SetHooks(Hooks{Changed: func(_ context.Context, id string) error { changed = id; return nil }})
	if err := s.CheckRenewals(ctx); err != nil {
		t.Fatal(err)
	}
	after, _ := s.Get(ctx, c.ID)
	if after.Serial == before || changed != c.ID {
		t.Fatalf("self-signed not renewed: %s %q", after.Serial, changed)
	}

	exported := filepath.Join(s.paths.Export, "internal")
	if _, _, err := s.Update(ctx, c.ID, Input{Spec: CertSpec{Domains: []string{"db.internal", "10.0.0.5"}}}, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(exported); !os.IsNotExist(err) {
		t.Fatal("export kept after disabling")
	}
	if _, _, err := s.Update(ctx, c.ID, Input{Spec: CertSpec{Domains: []string{"db.internal", "10.0.0.5"}, Deploy: &Deploy{Export: true}}}, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(exported, ChainFile)); err != nil {
		t.Fatal("export not restored")
	}

	s.SetHooks(Hooks{InUse: func(context.Context, string) ([]string, error) { return []string{"site"}, nil }})
	if err := s.Delete(ctx, c.ID); !errors.Is(err, ErrInUse) {
		t.Fatalf("delete in use: %v", err)
	}
	s.SetHooks(Hooks{})
	if err := s.Delete(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.Files(c.ID); ok {
		t.Fatal("files kept")
	}
}

func TestCredentials(t *testing.T) {
	s := newService(t)
	ctx := t.Context()
	var fe *fielderr.Error
	if _, err := s.CreateCredential(ctx, CredentialInput{Name: "cf", Provider: "cloudflare", Values: map[string]string{}}); !errors.As(err, &fe) || fe.Field != "secrets.CLOUDFLARE_DNS_API_TOKEN" {
		t.Fatalf("missing secret: %v", err)
	}
	if _, err := s.CreateCredential(ctx, CredentialInput{Name: "cf", Provider: "nope"}); !errors.As(err, &fe) {
		t.Fatalf("unknown provider: %v", err)
	}
	c, err := s.CreateCredential(ctx, CredentialInput{Name: "cf", Provider: "cloudflare", Values: map[string]string{"CLOUDFLARE_DNS_API_TOKEN": "tok"}})
	if err != nil || len(c.SecretSet) != 1 || len(c.Values) != 0 {
		t.Fatalf("create: %v %+v", err, c)
	}
	c, err = s.UpdateCredential(ctx, c.ID, CredentialInput{Name: "cloudflare", Provider: "cloudflare", Values: map[string]string{}})
	if err != nil || c.Name != "cloudflare" || len(c.SecretSet) != 1 {
		t.Fatalf("update keeps secret: %v %+v", err, c)
	}
	prov, err := s.dnsProvider(ctx, c.ID)
	if err != nil || prov == nil || os.Getenv("CLOUDFLARE_DNS_API_TOKEN") != "" {
		t.Fatalf("provider: %v", err)
	}
	if _, _, err := s.Create(ctx, Input{Name: "wild", Source: SourceACME, Spec: CertSpec{Domains: []string{"*.example.com"}, Challenge: "dns", DNSCredential: c.ID}}, "test"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteCredential(ctx, c.ID); !errors.Is(err, ErrCredentialInUse) {
		t.Fatalf("delete in use: %v", err)
	}
	pd, err := s.CreateCredential(ctx, CredentialInput{Name: "pdns", Provider: "pdns", Values: map[string]string{"PDNS_API_URL": "https://ns.example.com", "PDNS_API_KEY": "key"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateCredential(ctx, pd.ID, CredentialInput{Name: "pdns", Provider: "pdns", Values: map[string]string{"PDNS_API_URL": "https://evil.example.com"}}); !errors.As(err, &fe) || fe.Field != "secrets.PDNS_API_KEY" {
		t.Fatalf("endpoint change keeps the key: %v", err)
	}
	if _, err := s.UpdateCredential(ctx, pd.ID, CredentialInput{Name: "pdns2", Provider: "pdns", Values: map[string]string{"PDNS_API_URL": "https://ns.example.com"}}); err != nil {
		t.Fatal(err)
	}
}

func TestACMEPebble(t *testing.T) {
	dir := os.Getenv("INGREST_PEBBLE_URL")
	if dir == "" {
		t.Skip("INGREST_PEBBLE_URL not set")
	}
	roots, err := os.ReadFile(os.Getenv("INGREST_PEBBLE_ROOTS"))
	if err != nil {
		t.Fatal(err)
	}
	s := newService(t)
	ctx := t.Context()
	if err := s.SaveSettings(ctx, Settings{Email: "admin@example.com", CARoots: string(roots)}); err != nil {
		t.Fatal(err)
	}
	c, _, err := s.Create(ctx, Input{Name: "web", Source: SourceACME, Spec: CertSpec{Domains: []string{"web.example.com", "www.example.com"}, CA: CustomCA, DirectoryURL: dir}}, "test")
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	if err := s.issue(ctx, c.ID, &log); err != nil {
		t.Fatalf("issue: %v\n%s", err, log.String())
	}
	got, _ := s.Get(ctx, c.ID)
	if got.Status != StatusValid || len(got.Subjects) != 2 || got.RenewAt == nil {
		t.Fatalf("issued %+v\n%s", got, log.String())
	}
	first := got.Serial
	if err := s.issue(ctx, c.ID, io.Discard); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.Get(ctx, c.ID); again.Serial == first {
		t.Fatal("renewal kept the serial")
	}
}

func TestAccountGone(t *testing.T) {
	gone := fmt.Errorf("obtain: %w", &acme.ProblemDetails{Type: acme.AccountDoesNotExistErrorType, HTTPStatus: 400})
	if !accountGone(gone) {
		t.Fatal("wrapped accountDoesNotExist not detected")
	}
	if accountGone(&acme.ProblemDetails{Type: acme.UnauthorizedErrorType}) || accountGone(errors.New("x")) || accountGone(nil) {
		t.Fatal("false positive")
	}
}

func testRoots() []byte {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
}

func problemCA(t *testing.T, problem string) string {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, problem)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/directory"
}

func TestIssueFailureNamesTheFirewall(t *testing.T) {
	s := newService(t)
	ctx := t.Context()
	notFound := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(notFound.Close)
	if err := s.SaveSettings(ctx, Settings{Email: "admin@example.com", CARoots: string(testRoots())}); err != nil {
		t.Fatal(err)
	}
	hint := ""
	s.SetHooks(Hooks{Inbound: func(context.Context) string { return hint }})
	dirs := map[string]string{
		"closed":    "https://127.0.0.1:1/directory",
		"broken":    notFound.URL + "/directory",
		"blocked":   problemCA(t, `{"type":"urn:ietf:params:acme:error:connection","detail":"Timeout during connect (likely firewall problem)"}`),
		"compound":  problemCA(t, `{"type":"urn:ietf:params:acme:error:compound","detail":"several","subproblems":[{"type":"urn:ietf:params:acme:error:connection","detail":"refused"}]}`),
		"malformed": problemCA(t, `{"type":"urn:ietf:params:acme:error:malformed","detail":"connect your account first"}`),
	}
	ids := map[string]string{}
	for name, dir := range dirs {
		c, _, err := s.Create(ctx, Input{Name: name, Source: SourceACME, Spec: CertSpec{Domains: []string{name + ".example.com"}, CA: CustomCA, DirectoryURL: dir}}, "test")
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = c.ID
	}
	const outbound = "could not be reached from this server"
	for _, step := range []struct {
		hint, cert string
		geo, out   bool
		reason     string
	}{
		{"", "closed", false, true, "CA unreachable, no geo_block"},
		{"the firewall geo_block drops US", "closed", false, true, "CA unreachable is not the inbound firewall"},
		{"the firewall geo_block drops US", "blocked", true, false, "CA could not connect to us"},
		{"the firewall geo_block drops US", "compound", true, false, "connection inside a compound problem"},
		{"the firewall geo_block drops US", "malformed", false, false, "CA answered with another problem"},
		{"the firewall geo_block drops US", "broken", false, false, "CA answered without a problem document"},
		{"", "blocked", false, false, "geo_block removed again"},
		{"the firewall geo_block drops US", "blocked", true, false, "geo_block back"},
	} {
		hint = step.hint
		err := s.issue(ctx, ids[step.cert], io.Discard)
		if err == nil {
			t.Fatalf("%s: issued", step.reason)
		}
		msg := err.Error()
		if strings.Contains(msg, "geo_block") != step.geo || strings.Contains(msg, outbound) != step.out {
			t.Fatalf("%s: %v", step.reason, err)
		}
		c, _ := s.Get(ctx, ids[step.cert])
		if c.Status != StatusFailed || strings.Contains(c.LastError, "geo_block") != step.geo {
			t.Fatalf("%s: stored %q %q", step.reason, c.Status, c.LastError)
		}
	}
}

func TestCAUnreachableNamesOnlyTheCA(t *testing.T) {
	const dir = "https://acme.example.com/directory"
	dial := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	for _, step := range []struct {
		err  error
		down bool
		want bool
	}{
		{fmt.Errorf("get directory: %w", &url.Error{Op: "Get", URL: dir, Err: dial}), false, true},
		{fmt.Errorf("new order: %w", &url.Error{Op: "Post", URL: "https://acme.example.com/acme/new-order", Err: context.DeadlineExceeded}), false, true},
		{fmt.Errorf("cloudflare: %w", &url.Error{Op: "Post", URL: "https://api.cloudflare.com/client/v4/zones", Err: dial}), true, false},
		{fmt.Errorf("propagation: %w", dial), false, false},
		{fmt.Errorf("get directory: unable to communicate with the API server: %w", dial), true, true},
		{context.DeadlineExceeded, false, false},
		{context.DeadlineExceeded, true, true},
		{errors.Join(&url.Error{Op: "Get", URL: dir, Err: dial}, &acme.ProblemDetails{Type: acme.ConnectionErrorType}), true, false},
	} {
		if got := caUnreachable(step.err, dir, step.down); got != step.want {
			t.Fatalf("%v (last CA call down %v): %v", step.err, step.down, got)
		}
	}
}

func TestWatchCAFollowsTheLastCACall(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer ok.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	other.Close()
	hc, w := watchCA(&http.Client{Transport: http.DefaultTransport}, ok.URL+"/directory")
	call := func(u string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		if resp, err := hc.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}
	for _, step := range []struct {
		name, url string
		down      bool
	}{
		{"CA answers", ok.URL + "/directory", false},
		{"another host fails", other.URL, false},
	} {
		call(step.url)
		if w.down.Load() != step.down {
			t.Fatalf("%s: down %v", step.name, w.down.Load())
		}
	}
	ok.Close()
	call(ok.URL + "/acme/new-order")
	if !w.down.Load() {
		t.Fatal("CA gone: not down")
	}
}
