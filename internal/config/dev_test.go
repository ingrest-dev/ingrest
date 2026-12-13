package config

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

func devDurations() (keys []string, fields []int) {
	t := reflect.TypeFor[Dev]()
	for i := range t.NumField() {
		if t.Field(i).Type == reflect.TypeFor[time.Duration]() {
			name, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ",")
			keys, fields = append(keys, name), append(fields, i)
		}
	}
	return keys, fields
}

func TestDevTimersLoad(t *testing.T) {
	keys, fields := devDurations()
	var b strings.Builder
	b.WriteString("dev:\n  restore_fast_fail: true\n  vulns_db_keep: true\n")
	for i, k := range keys {
		b.WriteString("  " + k + ": " + (time.Duration(i+1) * time.Second).String() + "\n")
	}
	cfg := Default()
	if err := yaml.Unmarshal([]byte(b.String()), cfg); err != nil {
		t.Fatal(err)
	}
	v := reflect.ValueOf(cfg.Dev)
	for i, f := range fields {
		if got := time.Duration(v.Field(f).Int()); got != time.Duration(i+1)*time.Second {
			t.Errorf("%s = %s, want %s", keys[i], got, time.Duration(i+1)*time.Second)
		}
	}
	if !cfg.Dev.RestoreFastFail || !cfg.Dev.VulnsDBKeep {
		t.Error("restore_fast_fail or vulns_db_keep did not load")
	}
	if got, want := cfg.Dev.Timers(), append(slices.Clone(keys), "restore_fast_fail", "vulns_db_keep"); !slices.Equal(got, want) {
		t.Errorf("Timers() = %v, want %v", got, want)
	}
}

func TestDevTimersOnlySet(t *testing.T) {
	if got := (Dev{}).Timers(); len(got) != 0 {
		t.Errorf("empty dev block lists %v", got)
	}
	if got := (Dev{OutboundFlush: 5 * time.Second, InsecureSkip2FA: true, RateLimitExempt: []string{"10.0.0.1"}}).Timers(); !slices.Equal(got, []string{"outbound_flush"}) {
		t.Errorf("Timers() = %v, want only outbound_flush", got)
	}
	if got := (Dev{GitTimeout: -time.Second}).Timers(); len(got) != 0 {
		t.Errorf("a negative duration counts as set: %v", got)
	}
}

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
		{func(d *Dev) { d.RestoreFastFail, d.AlertsEval = true, time.Second }, []string{"insecure_skip_2fa", "firewall_confirm", "outbound_flush", "alerts_eval", "restore_fast_fail"}},
		{func(d *Dev) { d.InsecureSkip2FA, d.OutboundFlush = false, 0 }, []string{"firewall_confirm", "alerts_eval", "restore_fast_fail"}},
		{func(d *Dev) { *d = Dev{} }, nil},
	}
	for i, s := range steps {
		s.edit(&d)
		if got := d.Set(); !slices.Equal(got, s.want) {
			t.Fatalf("step %d: %v, want %v", i, got, s.want)
		}
	}
}
