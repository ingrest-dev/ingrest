package auth

import (
	"strings"
	"testing"
)

func TestTokenNameCountsLetters(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	name := strings.Repeat("ш", 64)
	_, tok, err := s.CreateToken(ctx, TokenSpec{Name: name, Scopes: []string{"sites:read"}})
	if err != nil || tok.Name != name {
		t.Fatalf("64 letters: %+v %v", tok, err)
	}
	if tok, err = s.UpdateToken(ctx, tok.ID, TokenSpec{Name: " " + name + " ", Scopes: []string{"sites:read"}}); err != nil || tok.Name != name {
		t.Fatalf("saved again: %+v %v", tok, err)
	}
	if _, err := s.UpdateToken(ctx, tok.ID, TokenSpec{Name: name + "ш", Scopes: []string{"sites:read"}}); err == nil {
		t.Fatal("65 letters accepted")
	}
	if _, _, err := s.CreateToken(ctx, TokenSpec{Name: name + "ш", Scopes: []string{"sites:read"}}); err == nil {
		t.Fatal("65 letters accepted on create")
	}
	list, err := s.ListTokens(ctx)
	if err != nil || len(list) != 1 || list[0].Name != name {
		t.Fatalf("after a refused rename: %+v %v", list, err)
	}
}
