package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/minisign"
)

func TestChecksumsCoverEveryAsset(t *testing.T) {
	dist := t.TempDir()
	for _, n := range []string{"ingrest_linux_amd64", "ingrest_0.1.0_amd64.deb", "ingrest-0.1.0.x86_64.rpm", noticesFile, installFile, "stable.json", "notes.md"} {
		if err := os.WriteFile(filepath.Join(dist, n), []byte(n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sums, err := distSums(dist)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(sums, "\n")
	for _, n := range []string{"ingrest_linux_amd64", ".deb", ".rpm", noticesFile, installFile} {
		if !strings.Contains(got, n) {
			t.Errorf("checksums lack %s:\n%s", n, got)
		}
	}
	if strings.Contains(got, "stable.json") || strings.Contains(got, "notes.md") {
		t.Errorf("checksums list a non-asset:\n%s", got)
	}
}

func TestManifestSignsTheChecksums(t *testing.T) {
	dist, keys := t.TempDir(), t.TempDir()
	if err := keygen([]string{"-out", keys}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"ingrest_linux_amd64", installFile} {
		if err := os.WriteFile(filepath.Join(dist, n), []byte(n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, channel := range []string{"stable", "beta"} {
		if err := manifest([]string{"-version", "9.9.9", "-channel", channel, "-dist", dist, "-key", filepath.Join(keys, "ingrest.key")}); err != nil {
			t.Fatal(err)
		}
		pubRaw, err := os.ReadFile(filepath.Join(keys, "ingrest.pub"))
		if err != nil {
			t.Fatal(err)
		}
		pub, err := minisign.ParsePublicKey(string(pubRaw))
		if err != nil {
			t.Fatal(err)
		}
		sums, err := os.ReadFile(filepath.Join(dist, "checksums.txt"))
		if err != nil {
			t.Fatal(err)
		}
		sig, err := os.ReadFile(filepath.Join(dist, "checksums.txt.minisig"))
		if err != nil {
			t.Fatal(err)
		}
		trusted, err := pub.VerifyTrusted(sums, string(sig))
		if err != nil || !strings.Contains(trusted, "file:checksums.txt\tversion:9.9.9") {
			t.Fatalf("%s: checksums signature %q: %v", channel, trusted, err)
		}
		if strings.Contains(string(sums), "minisig") {
			t.Fatalf("%s: checksums list a signature:\n%s", channel, sums)
		}
	}
}
