package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/minisign"
)

func signedManifest(dist, keys, ver, channel string) error {
	if err := manifest([]string{"-version", ver, "-channel", channel, "-dist", dist}); err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(keys, "ingrest.key"))
	if err != nil {
		return err
	}
	sk, err := minisign.ParseSecretKey(string(raw))
	if err != nil {
		return err
	}
	for _, file := range []string{channel + ".json", sumsFile} {
		data, err := os.ReadFile(filepath.Join(dist, file))
		if err != nil {
			return err
		}
		sig := sk.Sign(data, fmt.Sprintf("timestamp:1\tfile:%s\tversion:%s", file, ver))
		if err := os.WriteFile(filepath.Join(dist, file+".minisig"), []byte(sig), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func TestReleaseScriptSigns(t *testing.T) {
	for _, tool := range []string{"minisign", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not installed")
		}
	}
	keys := t.TempDir()
	if err := keygen([]string{"-out", keys}); err != nil {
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
	install, err := os.ReadFile("../../scripts/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	write := func(t *testing.T, dist, name, body string) {
		if err := os.WriteFile(filepath.Join(dist, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	build := func(t *testing.T, installer string) string {
		dist := t.TempDir()
		write(t, dist, "ingrest_linux_amd64", "amd64")
		write(t, dist, "ingrest_linux_arm64", "arm64")
		write(t, dist, installFile, installer)
		for _, channel := range []string{"stable", "beta"} {
			if err := manifest([]string{"-version", "9.9.9", "-channel", channel, "-dist", dist}); err != nil {
				t.Fatal(err)
			}
		}
		return dist
	}
	run := func(t *testing.T, dist, ver string, args ...string) error {
		cmd := exec.CommandContext(t.Context(), "sh", append([]string{"../../scripts/release.sh"}, args...)...)
		cmd.Env = append(os.Environ(), "DIST="+dist, "VERSION="+ver, "RELEASE_DRY=1", "RELEASE_KEY="+filepath.Join(keys, "ingrest.key"), "RELEASE_PUB="+filepath.Join(keys, "ingrest.pub"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Logf("%s", out)
		}
		return err
	}
	trusted := func(t *testing.T, dist, file string) string {
		data, err := os.ReadFile(filepath.Join(dist, file))
		if err != nil {
			t.Fatal(err)
		}
		sig, err := os.ReadFile(filepath.Join(dist, file+".minisig"))
		if err != nil {
			t.Fatal(err)
		}
		got, err := pub.VerifyTrusted(data, string(sig))
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		return got
	}

	t.Run("release", func(t *testing.T) {
		dist := build(t, string(install))
		for _, step := range []string{"sign", "publish"} {
			if err := run(t, dist, "9.9.9", step); err != nil {
				t.Fatalf("%s: %v", step, err)
			}
		}
		for _, file := range []string{sumsFile, "stable.json", "beta.json"} {
			if got := trusted(t, dist, file); !strings.Contains(got, "\tfile:"+file+"\tversion:9.9.9") {
				t.Fatalf("%s: trusted comment %q", file, got)
			}
		}
	})
	t.Run("components", func(t *testing.T) {
		dist := t.TempDir()
		write(t, dist, components.File, `{"kind":"components","serial":42,"entries":[{"name":"trivy"}]}`)
		write(t, dist, components.BetaFile, `{"kind":"components","serial":42,"entries":[{"name":"trivy"}]}`)
		for _, step := range []string{"sign", "publish"} {
			if err := run(t, dist, "9.9.9", "components", step); err != nil {
				t.Fatalf("%s: %v", step, err)
			}
		}
		if got := trusted(t, dist, components.File); !strings.Contains(got, "\tfile:"+components.File+"\tserial:42") {
			t.Fatalf("trusted comment %q", got)
		}
	})
	for name, tc := range map[string]struct {
		ver  string
		edit func(t *testing.T) string
	}{
		"other installer": {"9.9.9", func(t *testing.T) string { return build(t, "echo other") }},
		"other version":   {"9.9.8", func(t *testing.T) string { return build(t, string(install)) }},
		"binary changed after the build": {"9.9.9", func(t *testing.T) string {
			dist := build(t, string(install))
			write(t, dist, "ingrest_linux_amd64", "other")
			return dist
		}},
		"manifest names another sum": {"9.9.9", func(t *testing.T) string {
			dist := build(t, string(install))
			raw, err := os.ReadFile(filepath.Join(dist, "stable.json"))
			if err != nil {
				t.Fatal(err)
			}
			write(t, dist, "stable.json", strings.Replace(string(raw), `"sha256": "`, `"sha256": "00`, 1))
			return dist
		}},
	} {
		t.Run(name, func(t *testing.T) {
			dist := tc.edit(t)
			if err := run(t, dist, tc.ver, "sign"); err == nil {
				t.Fatal("signed")
			}
			if sigs, _ := filepath.Glob(filepath.Join(dist, "*.minisig")); len(sigs) != 0 {
				t.Fatalf("left signatures %v", sigs)
			}
		})
	}
}
