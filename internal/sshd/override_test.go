package sshd

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func TestForeignListenAddressExplained(t *testing.T) {
	s, _, _ := setup(t)
	ctx := t.Context()
	if _, err := s.AddKey("alice", keyA); err != nil {
		t.Fatal(err)
	}
	main := "Include /etc/ssh/sshd_config.d/*.conf\nPasswordAuthentication no\nListenAddress 0.0.0.0\n"
	if err := os.WriteFile(s.paths.Config, []byte(main), 0o600); err != nil {
		t.Fatal(err)
	}
	late := filepath.Join(filepath.Dir(s.paths.DropIn), "00password.conf")
	if err := os.MkdirAll(filepath.Dir(late), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(late, []byte("PermitRootLogin yes\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	unchanged := func(step string) {
		t.Helper()
		if _, err := os.Stat(s.paths.DropIn); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: drop-in left behind: %v", step, err)
		}
		st, err := s.Status(ctx)
		if err != nil || st.Pending != nil || st.Settings.AddressFamily != FamilyAny || strings.Join(st.Settings.ListenAddresses, ",") != "0.0.0.0" {
			t.Fatalf("%s: status %+v %v", step, st, err)
		}
	}

	for _, step := range []struct {
		name string
		in   Settings
	}{
		{"IPv4 on every address", Settings{Port: 22, AddressFamily: FamilyIPv4, PermitRootLogin: "prohibit-password"}},
		{"every family and address", Settings{Port: 22, AddressFamily: FamilyAny, PermitRootLogin: "prohibit-password"}},
		{"IPv4 again after a refusal", Settings{Port: 22, AddressFamily: FamilyIPv4, PermitRootLogin: "prohibit-password"}},
	} {
		_, err := s.Update(ctx, step.in)
		if !errors.Is(err, ErrOverridden) {
			t.Fatalf("%s: %v", step.name, err)
		}
		msg := err.Error()
		if !strings.Contains(msg, s.paths.Config+":3: ListenAddress 0.0.0.0") {
			t.Fatalf("%s: foreign line not named: %s", step.name, msg)
		}
		if strings.Contains(msg, "00password.conf") || strings.Contains(msg, ":2: PasswordAuthentication") {
			t.Fatalf("%s: harmless lines named: %s", step.name, msg)
		}
		var se interface{ GetStatus() int }
		if !errors.As(apiErr(err), &se) || se.GetStatus() != http.StatusConflict {
			t.Fatalf("%s: api error %v", step.name, apiErr(err))
		}
		unchanged(step.name)
	}

	early := filepath.Join(filepath.Dir(s.paths.DropIn), "00-early.conf")
	if err := os.WriteFile(early, []byte("PermitRootLogin yes\nPort 2022\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hint := s.overriders()
	for _, want := range []string{early + ":1: PermitRootLogin yes", early + ":2: Port 2022", s.paths.Config + ":3: ListenAddress 0.0.0.0"} {
		if !strings.Contains(hint, want) {
			t.Fatalf("hint misses %q: %s", want, hint)
		}
	}
	if err := os.Remove(early); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(s.paths.Config, []byte("Include /etc/ssh/sshd_config.d/*.conf\nPasswordAuthentication no\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := s.Update(ctx, Settings{Port: 22, AddressFamily: FamilyIPv4, PermitRootLogin: "prohibit-password"})
	if err != nil || st.Settings.AddressFamily != FamilyIPv4 || st.Settings.PermitRootLogin != "prohibit-password" {
		t.Fatalf("after the foreign line is gone: %+v %v", st, err)
	}
	if _, err := s.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	if st, err := s.Status(ctx); err != nil || st.Pending != nil || st.Settings.AddressFamily != FamilyIPv4 || len(st.Settings.ListenAddresses) != 0 {
		t.Fatalf("confirmed %+v %v", st, err)
	}
}

func TestOverridersSkipMatchBlocksAndReadEquals(t *testing.T) {
	s, _, _ := setup(t)
	dir := filepath.Dir(s.paths.DropIn)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	early := filepath.Join(dir, "00-early.conf")
	body := "Port=2022\nChallengeResponseAuthentication yes\nMatch User git\n  PasswordAuthentication yes\n  PermitRootLogin yes\n"
	if err := os.WriteFile(early, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	hint := s.overriders()
	for _, want := range []string{early + ":1: Port=2022", early + ":2: ChallengeResponseAuthentication yes"} {
		if !strings.Contains(hint, want) {
			t.Fatalf("hint misses %q: %s", want, hint)
		}
	}
	if strings.Contains(hint, ":4:") || strings.Contains(hint, ":5:") {
		t.Fatalf("Match block lines named: %s", hint)
	}
}

func TestOverridersReadIncludeWithEquals(t *testing.T) {
	s, _, _ := setup(t)
	main := "PermitRootLogin yes\nInclude=/etc/ssh/sshd_config.d/*.conf\nPasswordAuthentication no\n"
	if err := os.WriteFile(s.paths.Config, []byte(main), 0o600); err != nil {
		t.Fatal(err)
	}
	if !includeRe.MatchString(main) {
		t.Fatal("Include= not recognized")
	}
	hint := s.overriders()
	if !strings.Contains(hint, s.paths.Config+":1: PermitRootLogin yes") || strings.Contains(hint, ":3:") {
		t.Fatalf("hint %s", hint)
	}
}

func TestIncludeForms(t *testing.T) {
	for _, line := range []string{
		"Include /etc/ssh/sshd_config.d/*.conf",
		"  include=/etc/ssh/sshd_config.d/*.conf",
		"Include = sshd_config.d/*.conf",
		"Include /etc/ssh/extra.conf /etc/ssh/sshd_config.d/*.conf",
		"Include\t\"/etc/ssh/sshd_config.d/*.conf\"",
	} {
		if !includeRe.MatchString("Port 22\n" + line + "\n") {
			t.Errorf("not recognized: %q", line)
		}
	}
	for _, text := range []string{"#Include /etc/ssh/sshd_config.d/*.conf\n", "Include\n/etc/ssh/sshd_config.d/*.conf\n", "IncludeX /etc/ssh/sshd_config.d/*.conf\n"} {
		if includeRe.MatchString(text) {
			t.Errorf("recognized: %q", text)
		}
	}
}

func TestWildcardToAddressesSequence(t *testing.T) {
	s, h, _ := setup(t)
	ctx := t.Context()
	settings := func(family string, addrs ...string) Settings {
		return Settings{Port: 22, PasswordAuth: true, PermitRootLogin: "yes", AddressFamily: family, ListenAddresses: append([]string{}, addrs...)}
	}
	state := func(step string, want Settings, pending bool) {
		t.Helper()
		st, err := s.Status(ctx)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if (st.Pending != nil) != pending {
			t.Fatalf("%s: pending %+v, want %v", step, st.Pending, pending)
		}
		socks, _ := h.sockets()
		if pending {
			prev := listen{Ports: []int{st.Pending.Previous}, Family: st.Pending.PreviousFamily, Addrs: st.Pending.PreviousAddresses}
			if err := merge(prev, listenOf(want)).check(socks); err != nil {
				t.Fatalf("%s: old and new must both listen: %v (sockets %+v)", step, err, socks)
			}
			return
		}
		if st.Settings.AddressFamily != want.AddressFamily || !slices.Equal(st.Settings.ListenAddresses, want.ListenAddresses) {
			t.Fatalf("%s: settings %+v, want %+v", step, st.Settings, want)
		}
		if err := listenOf(want).check(socks); err != nil {
			t.Fatalf("%s: sockets: %v (%+v)", step, err, socks)
		}
	}
	apply := func(step string, want Settings) {
		t.Helper()
		if _, err := s.Update(ctx, want); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		state(step+" pending", want, true)
		if _, err := s.Confirm(ctx); err != nil {
			t.Fatalf("%s confirm: %v", step, err)
		}
		state(step+" confirmed", want, false)
	}

	start := settings(FamilyAny)
	state("start", start, false)
	wild4 := settings(FamilyAny, "0.0.0.0")
	apply("explicit IPv4 wildcard", wild4)
	two := settings(FamilyIPv4, "10.8.0.1", "192.0.2.10")
	apply("wildcard to two addresses", two)
	apply("addresses back to the wildcard", wild4)
	apply("wildcard to every address", start)

	main := "Include /etc/ssh/sshd_config.d/*.conf\nPasswordAuthentication yes\nListenAddress 0.0.0.0\n"
	if err := os.WriteFile(s.paths.Config, []byte(main), 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(s.paths.DropIn)
	reloads := h.reloads()
	_, err := s.Update(ctx, two)
	if !errors.Is(err, ErrOverridden) || !strings.Contains(err.Error(), s.paths.Config+":3: ListenAddress 0.0.0.0") {
		t.Fatalf("a foreign ListenAddress must be named before anything changes: %v", err)
	}
	var se interface{ GetStatus() int }
	if !errors.As(apiErr(err), &se) || se.GetStatus() != http.StatusConflict {
		t.Fatalf("api error %v", apiErr(err))
	}
	if after, _ := os.ReadFile(s.paths.DropIn); string(after) != string(before) || h.reloads() != reloads {
		t.Fatal("a refused change touched sshd")
	}
	if st, _ := s.Status(ctx); st.Pending != nil {
		t.Fatal("a refused change left a pending one")
	}
	var fe *fielderr.Error
	if _, err := s.Update(ctx, settings(FamilyAny, "0.0.0.0", "10.8.0.1")); !errors.As(err, &fe) || fe.Field != "listen_addresses" ||
		!strings.Contains(fe.Msg, s.paths.Config+":3 (ListenAddress 0.0.0.0)") {
		t.Fatalf("a wildcard next to an address of its family must name the foreign line: %v", err)
	}
	if err := os.WriteFile(s.paths.Config, []byte("Include /etc/ssh/sshd_config.d/*.conf\nPasswordAuthentication yes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	apply("after the foreign line is gone", two)
}

func TestNotAppliedIsAConflict(t *testing.T) {
	var se interface{ GetStatus() int }
	err := errors.Join(fmt.Errorf("%w: check sshd listeners: %w", ErrNotApplied, errors.New("sshd does not listen on 192.0.2.10:22")), nil)
	if !errors.As(apiErr(err), &se) || se.GetStatus() != http.StatusConflict {
		t.Fatalf("api error %v", apiErr(err))
	}
}
