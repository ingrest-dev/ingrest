package certs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestImportCertificate(t *testing.T) {
	ctx := t.Context()
	s := newService(t)
	cred := uuid.Must(uuid.NewV7()).String()
	if _, err := s.ImportCredential(ctx, CredentialImport{ID: cred, Name: "dns", Provider: "cloudflare", Values: map[string]string{"CLOUDFLARE_DNS_API_TOKEN": "tok"}, Zones: []string{"example.com"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ImportCredential(ctx, CredentialImport{ID: cred, Name: "dns2", Provider: "cloudflare", Values: map[string]string{"CLOUDFLARE_DNS_API_TOKEN": "tok"}}); !errors.Is(err, ErrIDTaken) {
		t.Fatalf("taken credential id: %v", err)
	}
	row, err := s.credentialRow(ctx, cred)
	if err != nil {
		t.Fatal(err)
	}
	if values, err := s.openCredential(row); err != nil || values["CLOUDFLARE_DNS_API_TOKEN"] != "tok" {
		t.Fatalf("credential secrets %v %v", values, err)
	}

	chain, key, err := selfSigned([]string{"shop.example.com"}, "ec256")
	if err != nil {
		t.Fatal(err)
	}
	var watched []string
	s.SetHooks(Hooks{Changed: func(_ context.Context, id string) error { watched = append(watched, id); return nil }})
	id := uuid.Must(uuid.NewV7()).String()
	spec := CertSpec{Domains: []string{"shop.example.com"}, Challenge: ChallengeDNS, DNSCredential: cred, Deploy: &Deploy{Export: true, Containers: []string{"app"}}}
	c, err := s.Import(ctx, CertImport{ID: id, Name: "shop", Source: SourceACME, Spec: spec, Chain: chain, Key: key})
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != id || c.Status != StatusValid || c.NotAfter == nil || c.RenewAt == nil || c.Spec.Deploy != nil || c.Spec.DNSCredential != cred || len(watched) != 1 {
		t.Fatalf("imported %+v watched %v", c, watched)
	}
	if got, gotKey, ok := s.Files(id); !ok {
		t.Fatal("files missing")
	} else if b, _ := os.ReadFile(gotKey); string(b) != string(key) {
		t.Fatalf("key differs: %s", got)
	}
	if _, err := os.Stat(filepath.Join(s.paths.Export, "shop")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("export kept: %v", err)
	}

	again := CertImport{ID: id, Name: "shop2", Source: SourceUpload, Chain: chain, Key: key}
	if _, err := s.Import(ctx, again); !errors.Is(err, ErrIDTaken) {
		t.Fatalf("taken id: %v", err)
	}
	other := uuid.Must(uuid.NewV7()).String()
	if _, err := s.Import(ctx, CertImport{ID: other, Name: "shop", Source: SourceUpload, Chain: chain, Key: key}); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("taken name: %v", err)
	}
	if _, err := os.Stat(s.dir(other)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("files left after a refused import: %v", err)
	}
	_, otherKey, _ := selfSigned([]string{"x.example.com"}, "ec256")
	if _, err := s.Import(ctx, CertImport{ID: other, Name: "mismatch", Source: SourceUpload, Chain: chain, Key: otherKey}); err == nil {
		t.Fatal("a key of another certificate passed")
	}
	if _, err := s.Import(ctx, CertImport{ID: other, Name: "nocred", Source: SourceACME, Spec: CertSpec{Domains: []string{"shop.example.com"}, Challenge: ChallengeDNS, DNSCredential: uuid.Must(uuid.NewV7()).String()}, Chain: chain, Key: key}); err == nil {
		t.Fatal("unknown DNS credential passed")
	}
	if err := os.MkdirAll(s.dir(other), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Import(ctx, CertImport{ID: other, Name: "leftover", Source: SourceUpload, Chain: chain, Key: key}); !errors.Is(err, ErrIDTaken) {
		t.Fatalf("leftover folder: %v", err)
	}
	list, err := s.List(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("certificates %+v %v", list, err)
	}
}

func TestImportRefusesOddIDs(t *testing.T) {
	ctx := t.Context()
	s := newService(t)
	chain, key, err := selfSigned([]string{"shop.example.com"}, "ec256")
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Dir(s.paths.Certs)
	before, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.Must(uuid.NewV7()).String()
	for _, odd := range []string{"../outside/evil", "a/b", "{" + id + "}", "urn:uuid:" + id, strings.ReplaceAll(id, "-", ""), strings.ToUpper(id), "x; y", ""} {
		if _, err := s.Import(ctx, CertImport{ID: odd, Name: "shop", Source: SourceUpload, Chain: chain, Key: key}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("certificate id %q: %v", odd, err)
		}
		if _, err := s.ImportCredential(ctx, CredentialImport{ID: odd, Name: "dns", Provider: "cloudflare", Values: map[string]string{"CLOUDFLARE_DNS_API_TOKEN": "tok"}}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("credential id %q: %v", odd, err)
		}
		after, err := os.ReadDir(parent)
		if err != nil || len(after) != len(before) {
			t.Fatalf("id %q left files next to the certificates: %v %v", odd, after, err)
		}
		if entries, _ := os.ReadDir(s.paths.Certs); len(entries) != 0 {
			t.Fatalf("id %q left files: %v", odd, entries)
		}
	}
	if list, err := s.List(ctx); err != nil || len(list) != 0 {
		t.Fatalf("certificates %+v %v", list, err)
	}
	if _, err := s.Import(ctx, CertImport{ID: id, Name: "shop", Source: SourceUpload, Chain: chain, Key: key}); err != nil {
		t.Fatal(err)
	}
}
