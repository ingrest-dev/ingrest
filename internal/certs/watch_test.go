package certs

import (
	"os"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/drift"
)

func TestCheckFilesRecreatesSelfSigned(t *testing.T) {
	s := newService(t)
	b := drift.New()
	s.SetDrift(b)
	ctx := t.Context()
	c, _, err := s.Create(ctx, Input{Name: "internal", Source: SourceSelfSigned, Spec: CertSpec{Domains: []string{"db.internal"}}}, "test")
	if err != nil {
		t.Fatal(err)
	}
	s.checkFiles(ctx)
	if len(b.List()) != 0 {
		t.Fatalf("drift with files present: %+v", b.List())
	}
	chain, key, _ := s.Files(c.ID)
	if err := os.Remove(chain); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(key)
	s.checkFiles(ctx)
	if _, _, ok := s.Files(c.ID); !ok {
		t.Fatal("self-signed certificate not recreated")
	}
	if l := b.List(); len(l) != 1 || l[0].Code != "cert_missing" {
		t.Fatalf("drift %+v", l)
	}
}
