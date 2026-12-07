package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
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
	raw, err := os.ReadFile("../../scripts/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	if calls := regexp.MustCompile(`(?m)^[^#\n]*\bapt_get [a-z"].*$`).FindAll(raw, -1); len(calls) != 1 || !strings.Contains(string(calls[0]), `apt_get "$@" 2>`) {
		t.Fatalf("apt-get runs outside apt_run miss the lock wait: %q", calls)
	}
	bin := t.TempDir()
	fake := "#!/bin/sh\necho \"$*\" >>\"$LOG\"\nn=$(wc -l <\"$LOG\")\n" +
		"if [ \"$n\" -ge \"$FROM\" ] && [ \"$n\" -lt $((FROM + BUSY)) ]; then\n" +
		"  [ \"$LC_ALL\" = C ] || MSG=\"Не удалось получить доступ к файлу блокировки ${MSG##* lock }\"\n" +
		"  echo \"E: $MSG\" >&2; exit 100\nfi\n" +
		"echo \"W: apt warning\" >&2\n"
	if err := os.WriteFile(filepath.Join(bin, "apt-get"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "apt.sh")
	body := installScript(t, "untrusted comment\nRWfake", "apt_get", "apt_run", "apt_update", "apt_install") +
		"apt_updated=\ntmp=$(mktemp -d)\nsleep() { echo \"$1\" >>\"$LOG.sleep\"; }\n" +
		"apt_install openssl || exit 3\napt_install apparmor || exit 4\napt_run full-upgrade || exit 5\n"
	if err := os.WriteFile(script, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	read := func(path string) []string {
		raw, _ := os.ReadFile(path)
		return strings.Split(strings.TrimSpace(string(raw)), "\n")
	}
	const held = "Could not get lock %s. It is held by process 7 (apt-get)"
	lists, archives := fmt.Sprintf(held, "/var/lib/apt/lists/lock"), fmt.Sprintf(held, "/srv/apt/cache/archives/lock")
	for _, tc := range []struct {
		name, msg      string
		from, busy     int
		exit           int
		calls          []string
		sleeps         int
		waiting, error bool
	}{
		{"free", lists, 1, 0, 0, []string{"update", "install openssl", "install apparmor", "full-upgrade"}, 0, false, false},
		{"lists lock busy, then free", lists, 1, 3, 0, []string{"update", "update", "update", "update", "install openssl", "install apparmor", "full-upgrade"}, 3, true, false},
		{"archives lock busy on install", archives, 2, 2, 0, []string{"update", "install openssl", "install openssl", "install openssl", "install apparmor", "full-upgrade"}, 2, true, false},
		{"archives lock busy on upgrade", archives, 4, 1, 0, []string{"update", "install openssl", "install apparmor", "full-upgrade", "full-upgrade"}, 1, true, false},
		{"lock never free", lists, 1, 1000, 3, slices.Repeat([]string{"update"}, 60), 59, true, true},
		{"dpkg lock, apt waited already", fmt.Sprintf(held, "/var/lib/dpkg/lock-frontend"), 2, 1000, 3, []string{"update", "install openssl"}, 0, false, true},
		{"lock file unreadable", "Could not open lock file /var/lib/apt/lists/lock - open (30: Read-only file system)", 1, 1000, 3, []string{"update"}, 0, false, true},
		{"install fails", "Unable to locate package openssl", 2, 1, 3, []string{"update", "install openssl"}, 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "apt.log")
			cmd := exec.CommandContext(t.Context(), "sh", script)
			cmd.Env = append(os.Environ(), "LANG=ru_RU.UTF-8", "LC_ALL=ru_RU.UTF-8", "PATH="+bin+":"+os.Getenv("PATH"), "LOG="+log, "MSG="+tc.msg,
				"FROM="+strconv.Itoa(tc.from), "BUSY="+strconv.Itoa(tc.busy))
			out, err := cmd.CombinedOutput()
			if code := cmd.ProcessState.ExitCode(); code != tc.exit {
				t.Fatalf("exit %d, want %d (%v): %s", code, tc.exit, err, out)
			}
			var calls []string
			for _, c := range read(log) {
				calls = append(calls, strings.TrimPrefix(c, "-q -y -o Dpkg::Use-Pty=0 -o DPkg::Lock::Timeout=300 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold "))
			}
			if !slices.Equal(calls, tc.calls) {
				t.Fatalf("apt-get calls %q, want %q", calls, tc.calls)
			}
			if sleeps := slices.DeleteFunc(read(log+".sleep"), func(s string) bool { return s == "" }); len(sleeps) != tc.sleeps {
				t.Fatalf("slept %d times, want %d", len(sleeps), tc.sleeps)
			}
			if got := strings.Count(string(out), "waiting for another apt run"); got != map[bool]int{true: 1}[tc.waiting] {
				t.Fatalf("waiting notice %d times: %s", got, out)
			}
			if got := strings.Contains(string(out), tc.msg); got != tc.error {
				t.Fatalf("apt error shown %v, want %v: %s", got, tc.error, out)
			}
			if tc.exit == 0 && strings.Count(string(out), "W: apt warning") != len(tc.calls)-tc.sleeps {
				t.Fatalf("apt warnings of successful runs dropped: %s", out)
			}
		})
	}
}
