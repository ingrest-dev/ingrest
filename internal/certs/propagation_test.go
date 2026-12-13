package certs

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-acme/lego/v5/challenge"
	"github.com/go-acme/lego/v5/challenge/dns01"
)

func TestNormalizeDNSServers(t *testing.T) {
	got, err := normalizeDNSServers([]string{"1.1.1.1", "8.8.8.8:5353", "2606:4700:4700::1111", "[2001:4860:4860::8888]:53"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"1.1.1.1", "8.8.8.8:5353", "2606:4700:4700::1111", "[2001:4860:4860::8888]:53"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("got %v", got)
	}
	for _, bad := range []string{"dns.google", "1.1.1", "1.1.1.1:0", "1.1.1.1:99999", ""} {
		if _, err := normalizeDNSServers([]string{bad}); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	if _, err := normalizeDNSServers(make([]string, maxDNSServers+1)); err == nil {
		t.Fatal("too many servers accepted")
	}
}

func TestDialAddress(t *testing.T) {
	for in, want := range map[string]string{
		"1.1.1.1":                   "1.1.1.1:53",
		"1.1.1.1:5353":              "1.1.1.1:5353",
		"2606:4700:4700::1111":      "[2606:4700:4700::1111]:53",
		"[2001:4860:4860::8888]:53": "[2001:4860:4860::8888]:53",
	} {
		if got := dialAddress(in); got != want {
			t.Fatalf("%s: %s", in, got)
		}
	}
}

func TestSettingsKeepDNSServersThroughEdits(t *testing.T) {
	s := newService(t)
	ctx := t.Context()
	in := certSettingsBody{Email: "a@example.com", DNSServers: []string{"1.1.1.1", "8.8.8.8"}, EAB: []eabItem{}}
	if err := s.applySettings(ctx, in); err != nil {
		t.Fatal(err)
	}
	view, err := s.settingsView(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(view.DNSServers, ",") != "1.1.1.1,8.8.8.8" {
		t.Fatalf("after save: %v", view.DNSServers)
	}
	view.Email = "b@example.com"
	if err := s.applySettings(ctx, view); err != nil {
		t.Fatal(err)
	}
	view, _ = s.settingsView(ctx)
	if view.Email != "b@example.com" || len(view.DNSServers) != 2 {
		t.Fatalf("after second edit: %+v", view)
	}
	view.DNSServers = []string{"nonsense"}
	if err := s.applySettings(ctx, view); err == nil {
		t.Fatal("bad server accepted")
	}
	view.DNSServers = nil
	if err := s.applySettings(ctx, view); err != nil {
		t.Fatal(err)
	}
	view, _ = s.settingsView(ctx)
	if view.DNSServers == nil || len(view.DNSServers) != 0 {
		t.Fatalf("cleared list must stay an empty array: %#v", view.DNSServers)
	}
}

func TestSettingsWithoutDNSServersViewAsEmpty(t *testing.T) {
	s := newService(t)
	view, err := s.settingsView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if view.DNSServers == nil {
		t.Fatal("null list breaks the UI")
	}
}

func TestPropagationStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	var out bytes.Buffer
	p := &propagation{ctx: ctx, out: &out, now: time.Now}
	calls := 0
	check := func(context.Context, string, string) (bool, error) {
		calls++
		cancel()
		return false, errors.New("NS a did not return the record")
	}
	stop, err := p.check(t.Context(), "x", "_acme-challenge.x.", "v", check)
	if !stop || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled during a check: stop %v err %v", stop, err)
	}
	stop, err = p.check(t.Context(), "x", "_acme-challenge.x.", "v", check)
	if !stop || !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("canceled before a check: stop %v err %v calls %d", stop, err, calls)
	}
}

func TestPropagationProgress(t *testing.T) {
	now := time.Unix(1000, 0)
	var out bytes.Buffer
	p := &propagation{ctx: t.Context(), out: &out, now: func() time.Time { return now }}
	result := errors.New("NS a did not return the record")
	found := false
	check := func(context.Context, string, string) (bool, error) { return found, result }
	poll := func() {
		t.Helper()
		stop, err := p.check(t.Context(), "x", "_acme-challenge.x.", "v", check)
		if stop != found {
			t.Fatalf("stop %v", stop)
		}
		if !found && !errors.Is(err, result) {
			t.Fatalf("the last error must reach lego: %v", err)
		}
	}
	lines := func() int { return strings.Count(out.String(), "\n") }
	poll()
	if lines() != 1 || !strings.Contains(out.String(), "NS a did not") {
		t.Fatalf("first poll: %q", out.String())
	}
	now = now.Add(5 * time.Second)
	poll()
	if lines() != 1 {
		t.Fatalf("repeated line: %q", out.String())
	}
	result = errors.New("NS b did not return the record")
	poll()
	if lines() != 2 {
		t.Fatalf("new reason not shown: %q", out.String())
	}
	now = now.Add(dnsProgressEvery)
	poll()
	if lines() != 3 {
		t.Fatalf("no heartbeat: %q", out.String())
	}
	found, result = true, nil
	poll()
	if !strings.Contains(out.String(), "_acme-challenge.x is visible") {
		t.Fatalf("no final line: %q", out.String())
	}
}

type recordingProvider struct {
	cleanupErr error
}

func (p *recordingProvider) Present(context.Context, string, string, string) error { return nil }

func (p *recordingProvider) CleanUp(ctx context.Context, _, _, _ string) error {
	p.cleanupErr = ctx.Err()
	if _, ok := ctx.Deadline(); !ok {
		p.cleanupErr = errors.New("no deadline")
	}
	return p.cleanupErr
}

type timedProvider struct{ recordingProvider }

func (*timedProvider) Timeout() (time.Duration, time.Duration) {
	return time.Hour, time.Minute
}

type orderedProvider struct{ recordingProvider }

func (*orderedProvider) Sequential() time.Duration { return 7 * time.Second }

func TestCleanUpSurvivesCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	rec := &recordingProvider{}
	if err := cleansUpAfterCancel(rec, 0).CleanUp(ctx, "x", "", "k"); err != nil {
		t.Fatal(err)
	}
}

func TestProviderTraitsSurviveWrapping(t *testing.T) {
	timed := cleansUpAfterCancel(&timedProvider{}, 0).(challenge.ProviderTimeout)
	if limit, every := timed.Timeout(); limit != time.Hour || every != time.Minute {
		t.Fatalf("own timeout lost: %v %v", limit, every)
	}
	plain := cleansUpAfterCancel(&recordingProvider{}, 0).(challenge.ProviderTimeout)
	if limit, every := plain.Timeout(); limit != dns01.DefaultPropagationTimeout || every != dns01.DefaultPollingInterval {
		t.Fatalf("defaults changed: %v %v", limit, every)
	}
	if _, ok := cleansUpAfterCancel(&recordingProvider{}, 0).(sequentialProvider); ok {
		t.Fatal("a parallel provider became sequential")
	}
	ordered, ok := cleansUpAfterCancel(&orderedProvider{}, 0).(sequentialProvider)
	if !ok || ordered.Sequential() != 7*time.Second {
		t.Fatal("sequential order lost")
	}
}

func TestPropagationLimit(t *testing.T) {
	for _, c := range []struct {
		name  string
		prov  challenge.Provider
		every time.Duration
	}{
		{"own timeout", &timedProvider{}, time.Minute},
		{"default timeout", &recordingProvider{}, dns01.DefaultPollingInterval},
		{"sequential", &orderedProvider{}, dns01.DefaultPollingInterval},
	} {
		wrapped := cleansUpAfterCancel(c.prov, 10*time.Second)
		if limit, every := wrapped.(challenge.ProviderTimeout).Timeout(); limit != 10*time.Second || every != c.every {
			t.Errorf("%s: %v %v, want 10s %v", c.name, limit, every, c.every)
		}
	}
	if _, ok := cleansUpAfterCancel(&orderedProvider{}, 10*time.Second).(sequentialProvider); !ok {
		t.Error("the limit dropped the sequential order")
	}
}

func TestRevokeErrNamesLimit(t *testing.T) {
	if err := revokeErr(context.DeadlineExceeded, 10*time.Second); !errors.Is(err, ErrCA) || !strings.Contains(err.Error(), "did not answer in 10s") {
		t.Fatalf("revoke timeout: %v", err)
	}
	s := &Service{}
	s.SetACMETimeout(0)
	if s.acmeWait != 0 {
		t.Fatalf("zero changed the wait to %s", s.acmeWait)
	}
}
