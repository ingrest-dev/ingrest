package certs

import (
	"strings"
	"testing"
)

func TestCredentialNameCountsLetters(t *testing.T) {
	s := newService(t)
	ctx := t.Context()
	name := strings.Repeat("ш", 64)
	in := func(n string) CredentialInput {
		return CredentialInput{Name: n, Provider: "cloudflare", Values: map[string]string{"CLOUDFLARE_DNS_API_TOKEN": "tok"}}
	}
	c, err := s.CreateCredential(ctx, in(name))
	if err != nil || c.Name != name {
		t.Fatalf("64 letters: %+v %v", c, err)
	}
	if c, err = s.UpdateCredential(ctx, c.ID, in(" "+name+" ")); err != nil || c.Name != name {
		t.Fatalf("saved again: %+v %v", c, err)
	}
	if _, err := s.UpdateCredential(ctx, c.ID, in(name+"ш")); err == nil {
		t.Fatal("65 letters accepted")
	}
	list, err := s.Credentials(ctx)
	if err != nil || len(list) != 1 || list[0].Name != name {
		t.Fatalf("after a refused rename: %+v %v", list, err)
	}
}
