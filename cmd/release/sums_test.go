package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
