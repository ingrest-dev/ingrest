package registries

import (
	"errors"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestRegistryNameCountsLetters(t *testing.T) {
	box, err := secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(storetest.Open(t), box)
	ctx := t.Context()
	name := strings.Repeat("ш", 64)
	r, err := s.Create(ctx, Spec{Name: name, Host: "ghcr.io"})
	if err != nil || r.Name != name {
		t.Fatalf("64 letters: %+v %v", r, err)
	}
	if r, err = s.Update(ctx, r.ID, Spec{Name: " " + name + " ", Host: "ghcr.io"}); err != nil || r.Name != name {
		t.Fatalf("saved again: %+v %v", r, err)
	}
	if _, err := s.Update(ctx, r.ID, Spec{Name: name + "ш", Host: "ghcr.io"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("65 letters: %v", err)
	}
	list, err := s.List(ctx)
	if err != nil || len(list) != 1 || list[0].Name != name {
		t.Fatalf("after a refused rename: %+v %v", list, err)
	}
}

func TestStoredPasswordStaysWithItsHost(t *testing.T) {
	box, err := secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(storetest.Open(t), box)
	ctx := t.Context()
	pw := func(v string) *string { return &v }
	r, err := s.Create(ctx, Spec{Name: "gh", Host: "ghcr.io", Username: "bot", Password: pw("token-1")})
	if err != nil {
		t.Fatal(err)
	}
	check := func(step, host, password string) {
		t.Helper()
		got, err := s.Get(ctx, r.ID)
		if err != nil || got.Host != host {
			t.Fatalf("%s: host %+v %v, want %s", step, got, err, host)
		}
		if reg, p, err := s.Credential(ctx, r.ID); err != nil || p != password || reg.Host != host {
			t.Fatalf("%s: credential %+v %q %v, want %s %q", step, reg, p, err, host, password)
		}
	}
	if _, err := s.Update(ctx, r.ID, Spec{Name: "gh", Host: "evil.example", Username: "bot"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a new host kept the stored password: %v", err)
	}
	check("refused move", "ghcr.io", "token-1")
	if _, err := s.Update(ctx, r.ID, Spec{Name: "github", Host: "GHCR.io", Username: "bot2"}); err != nil {
		t.Fatalf("rename on the same host: %v", err)
	}
	check("renamed", "ghcr.io", "token-1")
	if _, err := s.Update(ctx, r.ID, Spec{Name: "github", Host: "registry.example", Username: "bot", Password: pw("token-2")}); err != nil {
		t.Fatalf("move with a new password: %v", err)
	}
	check("moved with its own password", "registry.example", "token-2")
}
