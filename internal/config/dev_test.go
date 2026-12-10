package config

import (
	"slices"
	"testing"
	"time"
)

func TestDevSet(t *testing.T) {
	var d Dev
	if got := d.Set(); len(got) != 0 {
		t.Fatalf("empty dev: %v", got)
	}
	steps := []struct {
		edit func(*Dev)
		want []string
	}{
		{func(d *Dev) { d.OutboundFlush = 5 * time.Second }, []string{"outbound_flush"}},
		{func(d *Dev) { d.RateLimitExempt = []string{"10.0.0.2"} }, []string{"rate_limit_exempt", "outbound_flush"}},
		{func(d *Dev) { d.InsecureSkip2FA = true }, []string{"insecure_skip_2fa", "rate_limit_exempt", "outbound_flush"}},
		{func(d *Dev) { d.FirewallConfirm = time.Second }, []string{"insecure_skip_2fa", "rate_limit_exempt", "firewall_confirm", "outbound_flush"}},
		{func(d *Dev) { d.RateLimitExempt = []string{} }, []string{"insecure_skip_2fa", "firewall_confirm", "outbound_flush"}},
		{func(d *Dev) { *d = Dev{} }, nil},
	}
	for i, s := range steps {
		s.edit(&d)
		if got := d.Set(); !slices.Equal(got, s.want) {
			t.Fatalf("step %d: %v, want %v", i, got, s.want)
		}
	}
}
