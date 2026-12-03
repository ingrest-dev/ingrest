package certs

import (
	"errors"
	"fmt"
	"testing"

	"github.com/go-acme/lego/v5/acme"
	"github.com/go-acme/lego/v5/certcrypto"
)

func TestReplacesRejected(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{&acme.ProblemDetails{Type: acme.MalformedErrorType, Detail: "parsing ARI CertID failed"}, true},
		{fmt.Errorf("obtain: %w", &acme.ProblemDetails{Type: acme.AlreadyReplacedErrorType}), true},
		{&acme.ProblemDetails{Type: acme.MalformedErrorType, Detail: "bad CSR"}, false},
		{&acme.ProblemDetails{Type: acme.AccountDoesNotExistErrorType}, false},
		{errors.New("replace"), false},
		{nil, false},
	}
	for i, c := range cases {
		if got := replacesRejected(c.err); got != c.want {
			t.Errorf("case %d: got %v, want %v", i, got, c.want)
		}
	}
}

func TestChainCert(t *testing.T) {
	chain, _, err := selfSigned([]string{"a.test", "10.0.0.1"}, "ec384")
	if err != nil {
		t.Fatal(err)
	}
	certs, err := certcrypto.ParsePEMBundle(chain)
	if err != nil {
		t.Fatal(err)
	}
	c := chainCert(certs[0], true)
	if c.Key != "ECDSA P-384" || !c.SelfSigned || !c.InFile || len(c.SHA256) != 64 {
		t.Fatalf("unexpected %+v", c)
	}
	if len(c.Names) != 2 || c.Names[0] != "a.test" || c.Names[1] != "10.0.0.1" {
		t.Fatalf("names %v", c.Names)
	}
}
