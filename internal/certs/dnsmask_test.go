package certs

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-acme/lego/v5/challenge"
)

type leakyProvider struct {
	token string
}

func (p leakyProvider) Present(context.Context, string, string, string) error {
	return fmt.Errorf("request failed: GET https://dns.example/update?token=%s: %w", url.QueryEscape(p.token), context.DeadlineExceeded)
}

func (p leakyProvider) CleanUp(context.Context, string, string, string) error {
	return fmt.Errorf("api key %s rejected", p.token)
}

func (p leakyProvider) Timeout() (time.Duration, time.Duration) { return time.Minute, time.Second }

type leakySequential struct{ leakyProvider }

func (leakySequential) Sequential() time.Duration { return 3 * time.Second }

func TestDNSProviderErrorsHideSecrets(t *testing.T) {
	const token, user = "tok/en+Secret=42", "account-name"
	for _, seq := range []bool{false, true} {
		p := DNSProvider{Code: "leaky", Fields: []DNSField{plain("LEAKY_USER"), secret("LEAKY_TOKEN")}, create: func() (challenge.Provider, error) {
			if seq {
				return leakySequential{leakyProvider{token: token}}, nil
			}
			return leakyProvider{token: token}, nil
		}}
		prov, err := p.build(map[string]string{"LEAKY_USER": user, "LEAKY_TOKEN": token})
		if err != nil {
			t.Fatal(err)
		}
		wrapped := cleansUpAfterCancel(prov, 0)
		for name, err := range map[string]error{
			"present": wrapped.Present(context.Background(), "a.test", "", "k"),
			"cleanup": wrapped.CleanUp(context.Background(), "a.test", "", "k"),
		} {
			msg := err.Error()
			if strings.Contains(msg, token) || strings.Contains(msg, url.QueryEscape(token)) || !strings.Contains(msg, "••••") {
				t.Errorf("seq=%v %s error keeps the secret: %s", seq, name, msg)
			}
		}
		if err := wrapped.Present(context.Background(), "a.test", "", "k"); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("seq=%v masked error lost its cause: %v", seq, err)
		}
		if to, ok := wrapped.(challenge.ProviderTimeout); !ok {
			t.Errorf("seq=%v timeout dropped", seq)
		} else if a, _ := to.Timeout(); a != time.Minute {
			t.Errorf("seq=%v timeout %v, want the provider's", seq, a)
		}
		if _, ok := wrapped.(sequentialProvider); ok != seq {
			t.Errorf("seq=%v sequential=%v", seq, ok)
		}
	}
}

func TestDNSProviderBuildErrorHidesSecrets(t *testing.T) {
	p := DNSProvider{Code: "leaky", Fields: []DNSField{secret("LEAKY_TOKEN")}, create: func() (challenge.Provider, error) {
		return nil, errors.New("bad token s3cr3t-value")
	}}
	_, err := p.build(map[string]string{"LEAKY_TOKEN": "s3cr3t-value"})
	if err == nil || strings.Contains(err.Error(), "s3cr3t-value") {
		t.Fatalf("build error keeps the secret: %v", err)
	}
}
