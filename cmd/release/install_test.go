package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func installScript(t *testing.T, pub string, funcs ...string) string {
	t.Helper()
	raw, err := os.ReadFile("../../scripts/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^PUBKEY=RW[A-Za-z0-9+/]{54}$`).Match(raw) {
		t.Fatal("install.sh has no PUBKEY line")
	}
	tab := regexp.MustCompile(`(?m)^tab=.*\n`).Find(raw)
	if tab == nil {
		t.Fatal("install.sh has no tab line")
	}
	key := strings.TrimSpace(strings.Split(strings.TrimSpace(pub), "\n")[1])
	out := "set -eu\nREPO=ingrest-dev/ingrest\nPUBKEY=" + key + "\n" + string(tab) + "die() { echo \"install: $*\" >&2; exit 1; }\n"
	for _, name := range funcs {
		fn := regexp.MustCompile(`(?ms)^` + name + `\(\) \{\n.*?^\}\n`).Find(raw)
		if fn == nil {
			t.Fatalf("install.sh has no %s", name)
		}
		out += string(fn)
	}
	return out
}

func installVerifier(t *testing.T, pub string) string {
	return installScript(t, pub, "verify_sig") + "verify_sig \"$1\" checksums.txt \"${2:-}\" || exit 1\n"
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
		out, err := exec.CommandContext(t.Context(), "sh", script, dir, pin).CombinedOutput()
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

func TestInstallerFetchesSignedRelease(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl not installed")
	}
	keys, other := t.TempDir(), t.TempDir()
	for _, d := range []string{keys, other} {
		if err := keygen([]string{"-out", d}); err != nil {
			t.Fatal(err)
		}
	}
	pub, err := os.ReadFile(filepath.Join(keys, "ingrest.pub"))
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "fetch.sh")
	body := installScript(t, string(pub), "verify_sig", "signed_version", "need_openssl", "fetch_release") +
		"curl() { src=\"$SRV/${4#https://github.com/$REPO/releases/}\"; [ -f \"$src\" ] || return 22; cp \"$src\" \"$3\"; }\n" +
		"fetch_release \"$1\" ingrest_linux_amd64 \"$2\"\n"
	if err := os.WriteFile(script, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	copyFile := func(t *testing.T, from, to string) {
		raw, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	publish := func(t *testing.T, srv, key, ver, binary string, stable bool) {
		dist := t.TempDir()
		if err := os.WriteFile(filepath.Join(dist, "ingrest_linux_amd64"), []byte(binary), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := manifest([]string{"-version", ver, "-dist", dist, "-key", filepath.Join(key, "ingrest.key")}); err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{"ingrest_linux_amd64", "checksums.txt", "checksums.txt.minisig"} {
			copyFile(t, filepath.Join(dist, f), filepath.Join(srv, "download", "v"+ver, f))
			copyFile(t, filepath.Join(dist, f), filepath.Join(srv, "latest", "download", f))
		}
		if stable {
			for _, f := range []string{"stable.json", "stable.json.minisig"} {
				copyFile(t, filepath.Join(dist, f), filepath.Join(srv, "download", "channels", f))
			}
		}
	}
	fetch := func(t *testing.T, srv, want string, env ...string) (string, error) {
		dir := t.TempDir()
		cmd := exec.CommandContext(t.Context(), "sh", script, dir, want)
		cmd.Env = append(os.Environ(), append(env, "SRV="+srv)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Logf("%s", out)
			return "", err
		}
		got, err := os.ReadFile(filepath.Join(dir, "ingrest_linux_amd64"))
		return string(got), err
	}
	release := func(t *testing.T) string {
		srv := t.TempDir()
		publish(t, srv, keys, "9.9.8", "old", false)
		publish(t, srv, keys, "9.9.9", "new", true)
		return srv
	}

	for _, want := range []string{"latest", "9.9.9", "v9.9.9"} {
		if got, err := fetch(t, release(t), want); err != nil || got != "new" {
			t.Fatalf("%s: %q %v", want, got, err)
		}
	}
	if got, err := fetch(t, release(t), "9.9.8"); err != nil || got != "old" {
		t.Fatalf("pinned older release: %q %v", got, err)
	}
	if got, err := fetch(t, release(t), "latest", "INGREST_UNSIGNED=1"); err != nil || got != "new" {
		t.Fatalf("unsigned latest: %q %v", got, err)
	}

	cases := map[string]func(t *testing.T) (string, string){
		"older release served as the stable one": func(t *testing.T) (string, string) {
			srv := release(t)
			for _, f := range []string{"ingrest_linux_amd64", "checksums.txt", "checksums.txt.minisig"} {
				copyFile(t, filepath.Join(srv, "download", "v9.9.8", f), filepath.Join(srv, "download", "v9.9.9", f))
			}
			return srv, "latest"
		},
		"stable manifest of another key": func(t *testing.T) (string, string) {
			srv := release(t)
			alt := t.TempDir()
			publish(t, alt, other, "9.9.9", "new", true)
			for _, f := range []string{"stable.json", "stable.json.minisig"} {
				copyFile(t, filepath.Join(alt, "download", "channels", f), filepath.Join(srv, "download", "channels", f))
			}
			return srv, "latest"
		},
		"checksums signature as the stable manifest": func(t *testing.T) (string, string) {
			srv := release(t)
			ch := filepath.Join(srv, "download", "channels")
			copyFile(t, filepath.Join(srv, "download", "v9.9.9", "checksums.txt"), filepath.Join(ch, "stable.json"))
			copyFile(t, filepath.Join(srv, "download", "v9.9.9", "checksums.txt.minisig"), filepath.Join(ch, "stable.json.minisig"))
			return srv, "latest"
		},
		"no stable manifest": func(t *testing.T) (string, string) {
			srv := release(t)
			if err := os.RemoveAll(filepath.Join(srv, "download", "channels")); err != nil {
				t.Fatal(err)
			}
			return srv, "latest"
		},
		"no checksums signature": func(t *testing.T) (string, string) {
			srv := release(t)
			if err := os.Remove(filepath.Join(srv, "download", "v9.9.9", "checksums.txt.minisig")); err != nil {
				t.Fatal(err)
			}
			return srv, "9.9.9"
		},
		"binary swapped": func(t *testing.T) (string, string) {
			srv := release(t)
			copyFile(t, filepath.Join(srv, "download", "v9.9.8", "ingrest_linux_amd64"), filepath.Join(srv, "download", "v9.9.9", "ingrest_linux_amd64"))
			return srv, "9.9.9"
		},
		"path in the version": func(t *testing.T) (string, string) { return release(t), "9.9.9/../v9.9.8" },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			srv, want := setup(t)
			if got, err := fetch(t, srv, want); err == nil {
				t.Fatalf("accepted, got %q", got)
			}
		})
	}
}

func TestInstallerWaitsForAptLock(t *testing.T) {
	bin := t.TempDir()
	fake := "#!/bin/sh\necho \"$*\" >>\"$LOG\"\ncase \"$*\" in *\" update\") ;; *) exit 0 ;; esac\n" +
		"n=$(grep -c ' update$' \"$LOG\")\n" +
		"[ \"$n\" -le \"$BUSY\" ] || exit 0\n" +
		"echo \"E: Could not get lock $LOCK. It is held by process 7 (apt-get)\" >&2\nexit 100\n"
	if err := os.WriteFile(filepath.Join(bin, "apt-get"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "apt.sh")
	body := installScript(t, "untrusted comment\nRWfake", "apt_get", "apt_update", "apt_install") +
		"apt_updated=\nsleep() { echo \"$1\" >>\"$LOG.sleep\"; }\n" +
		"apt_install openssl || exit 3\napt_install apparmor || exit 4\n"
	if err := os.WriteFile(script, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	lines := func(path string) []string {
		raw, _ := os.ReadFile(path)
		return strings.Fields(strings.ReplaceAll(string(raw), " ", "_"))
	}
	for _, tc := range []struct {
		name, lock     string
		busy, exit     int
		calls, sleeps  int
		installs       int
		waiting, error bool
	}{
		{"free", "/var/lib/apt/lists/lock", 0, 0, 3, 0, 2, false, false},
		{"lists lock busy, then free", "/var/lib/apt/lists/lock", 3, 0, 6, 3, 2, true, false},
		{"lists lock never free", "/var/lib/apt/lists/lock", 1000, 3, 60, 59, 0, true, true},
		{"another error", "/etc/apt/sources.list", 1000, 3, 1, 0, 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "apt.log")
			cmd := exec.CommandContext(t.Context(), "sh", script)
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "LOG="+log, "LOCK="+tc.lock, "BUSY="+strconv.Itoa(tc.busy))
			out, err := cmd.CombinedOutput()
			if code := cmd.ProcessState.ExitCode(); code != tc.exit {
				t.Fatalf("exit %d, want %d (%v): %s", code, tc.exit, err, out)
			}
			calls := lines(log)
			installs := 0
			for _, c := range calls {
				if strings.Contains(c, "_install_") {
					installs++
				}
			}
			if len(calls) != tc.calls || installs != tc.installs {
				t.Fatalf("apt-get calls %d (installs %d), want %d (%d): %v", len(calls), installs, tc.calls, tc.installs, calls)
			}
			if got := len(lines(log + ".sleep")); got != tc.sleeps {
				t.Fatalf("slept %d times, want %d", got, tc.sleeps)
			}
			if got := strings.Count(string(out), "waiting for another apt run"); got != map[bool]int{true: 1}[tc.waiting] {
				t.Fatalf("waiting notice %d times: %s", got, out)
			}
			if got := strings.Contains(string(out), "Could not get lock"); got != tc.error {
				t.Fatalf("apt error shown %v, want %v: %s", got, tc.error, out)
			}
		})
	}
}
