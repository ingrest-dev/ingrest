package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func installVerifier(t *testing.T, pub string) string {
	t.Helper()
	raw, err := os.ReadFile("../../scripts/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	fn := regexp.MustCompile(`(?ms)^verify_sig\(\) \{\n.*?^\}\n`).Find(raw)
	if fn == nil {
		t.Fatal("install.sh has no verify_sig")
	}
	if !regexp.MustCompile(`(?m)^PUBKEY=RW[A-Za-z0-9+/]{54}$`).Match(raw) {
		t.Fatal("install.sh has no PUBKEY line")
	}
	key := strings.TrimSpace(strings.Split(strings.TrimSpace(pub), "\n")[1])
	return "set -eu\nPUBKEY=" + key + "\ntab=\"$(printf '\\t')\"\n" + string(fn) + "verify_sig \"$1\" checksums.txt \"${2:-}\"\n"
}

func TestInstallerChecksPackagedKey(t *testing.T) {
	raw, err := os.ReadFile("../../scripts/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := os.ReadFile("../../packaging/ingrest.pub")
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSpace(strings.Split(strings.TrimSpace(string(pub)), "\n")[1])
	if !strings.Contains(string(raw), "\nPUBKEY="+key+"\n") {
		t.Fatalf("install.sh key differs from packaging/ingrest.pub (%s)", key)
	}
}

func TestInstallerVerifiesChecksumsSignature(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl not installed")
	}
	keys, other := t.TempDir(), t.TempDir()
	for _, d := range []string{keys, other} {
		if err := keygen([]string{"-out", d}); err != nil {
			t.Fatal(err)
		}
	}
	sign := func(t *testing.T, key, ver string) string {
		dist := t.TempDir()
		if err := os.WriteFile(filepath.Join(dist, "ingrest_linux_amd64"), []byte("binary"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := manifest([]string{"-version", ver, "-dist", dist, "-key", filepath.Join(key, "ingrest.key")}); err != nil {
			t.Fatal(err)
		}
		return dist
	}
	pub, err := os.ReadFile(filepath.Join(keys, "ingrest.pub"))
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "verify.sh")
	if err := os.WriteFile(script, []byte(installVerifier(t, string(pub))), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(dir, pin string) error {
		out, err := exec.Command("sh", script, dir, pin).CombinedOutput()
		if err != nil && len(out) > 0 {
			t.Logf("%s", out)
		}
		return err
	}
	edit := func(t *testing.T, dir, file string, f func(string) string) {
		p := filepath.Join(dir, file)
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f(string(raw))), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if err := run(sign(t, keys, "9.9.9"), ""); err != nil {
		t.Fatalf("signed checksums rejected: %v", err)
	}
	if err := run(sign(t, keys, "9.9.9"), "9.9.9"); err != nil {
		t.Fatalf("pinned version rejected: %v", err)
	}
	cases := map[string]func(t *testing.T) (string, string){
		"tampered sums": func(t *testing.T) (string, string) {
			d := sign(t, keys, "9.9.9")
			edit(t, d, "checksums.txt", func(s string) string { return strings.Replace(s, "ingrest_linux_amd64", "ingrest_linux_arm64", 1) })
			return d, ""
		},
		"other key": func(t *testing.T) (string, string) { return sign(t, other, "9.9.9"), "" },
		"pinned version differs": func(t *testing.T) (string, string) {
			return sign(t, keys, "9.9.9"), "9.9.8"
		},
		"trusted comment edited": func(t *testing.T) (string, string) {
			d := sign(t, keys, "9.9.9")
			edit(t, d, "checksums.txt.minisig", func(s string) string { return strings.Replace(s, "version:9.9.9", "version:9.9.8", 1) })
			return d, "9.9.8"
		},
		"signature of another file": func(t *testing.T) (string, string) {
			d := sign(t, keys, "9.9.9")
			for _, ext := range []string{"", ".minisig"} {
				raw, err := os.ReadFile(filepath.Join(d, "stable.json"+ext))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(d, "checksums.txt"+ext), raw, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			return d, ""
		},
		"missing global signature": func(t *testing.T) (string, string) {
			d := sign(t, keys, "9.9.9")
			edit(t, d, "checksums.txt.minisig", func(s string) string {
				lines := strings.Split(s, "\n")
				return strings.Join(lines[:3], "\n") + "\n"
			})
			return d, ""
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			dir, pin := setup(t)
			if err := run(dir, pin); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}
