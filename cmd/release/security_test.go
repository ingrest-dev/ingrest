package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/panel"
)

func TestSecurityVersionCarriesOver(t *testing.T) {
	var prev *panel.Release
	steps := []struct {
		ver  string
		sec  bool
		want string
	}{
		{"1.0.0", false, ""},
		{"1.1.0", true, "1.1.0"},
		{"1.2.0", false, "1.1.0"},
		{"1.3.0", false, "1.1.0"},
		{"1.4.0", true, "1.4.0"},
		{"1.5.0", false, "1.4.0"},
	}
	for _, s := range steps {
		got, err := securityVersion(s.ver, "stable", s.sec, prev)
		if err != nil || got != s.want {
			t.Fatalf("%s: got %q %v, want %q", s.ver, got, err, s.want)
		}
		prev = &panel.Release{Version: s.ver, Channel: "stable", Security: s.sec, SecurityVersion: got}
	}
	if _, err := securityVersion("1.6.0", "beta", false, prev); err == nil {
		t.Fatal("a manifest of another channel must stop the release")
	}
	newer := &panel.Release{Version: "2.0.0-beta.1", Channel: "beta", Security: true}
	if got, err := securityVersion("1.6.0", "beta", false, newer); err != nil || got != "" {
		t.Fatalf("a newer beta must not mark an older stable as a security release: %q %v", got, err)
	}
}

func TestReadPreviousManifest(t *testing.T) {
	if r, err := readPrevious(filepath.Join(t.TempDir(), "stable.json")); r != nil || err != nil {
		t.Fatalf("a channel without a manifest yet: %v %v", r, err)
	}
	path := filepath.Join(t.TempDir(), "stable.json")
	if err := os.WriteFile(path, []byte(`{"version":"1.1.0","channel":"stable","security":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if r, err := readPrevious(path); err != nil || r.Version != "1.1.0" || !r.Security {
		t.Fatalf("%+v %v", r, err)
	}
	if err := os.WriteFile(path, []byte("<html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readPrevious(path); err == nil {
		t.Fatal("a broken manifest must stop the release")
	}
}
