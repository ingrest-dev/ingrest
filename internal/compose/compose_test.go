package compose

import (
	"encoding/base64"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestNumericUser(t *testing.T) {
	for _, tc := range []struct {
		in       string
		uid, gid int
		ok       bool
	}{
		{"1000", 1000, 1000, true},
		{"1000:2000", 1000, 2000, true},
		{"1000:0", 1000, 0, true},
		{"0", 0, 0, false},
		{"0:1000", 0, 0, false},
		{"node", 0, 0, false},
		{"1000:www", 0, 0, false},
		{"", 0, 0, false},
		{"-1", 0, 0, false},
	} {
		uid, gid, ok := NumericUser(tc.in)
		if uid != tc.uid || gid != tc.gid || ok != tc.ok {
			t.Fatalf("%q: %d %d %v", tc.in, uid, gid, ok)
		}
	}
}

func TestMapOwner(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.WriteFile(sub, []byte("app:100000:65536\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	u := &user.User{Username: "app", Uid: "1001", Gid: "1002"}
	uid, gid, err := MapOwner(1000, 1000, u, sub, sub)
	if err != nil || uid != 100999 || gid != 100999 {
		t.Fatal(uid, gid, err)
	}
	uid, gid, err = MapOwner(1000, 0, u, sub, sub)
	if err != nil || uid != 100999 || gid != 1002 {
		t.Fatal(uid, gid, err)
	}
	if _, _, err := MapOwner(70000, 1, u, sub, sub); err == nil {
		t.Fatal("uid outside the range accepted")
	}
}

func fakePlugin(t *testing.T, path, version string) {
	t.Helper()
	script := "#!/bin/sh\nif [ \"$1\" = version ]; then echo probe >> " + path + ".calls; echo " + version + "; exit 0; fi\necho \"args $*\"\necho \"stdin $(cat)\"\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func probes(t *testing.T, path string) int {
	t.Helper()
	b, _ := os.ReadFile(path + ".calls")
	return strings.Count(string(b), "probe")
}

func TestToolFindsTheSystemPlugin(t *testing.T) {
	dir := t.TempDir()
	ce, distro := filepath.Join(dir, "libexec"), filepath.Join(dir, "lib")
	tool := &Tool{Paths: []string{ce, distro}}
	step := func(name, wantPath, wantVersion string) {
		t.Helper()
		path, v, err := tool.Find(t.Context())
		if wantPath == "" {
			if !errors.Is(err, ErrMissing) || path != "" || tool.Version(t.Context()) != "" {
				t.Fatalf("%s: %q %q %v", name, path, v, err)
			}
			return
		}
		if err != nil || path != wantPath || v != wantVersion || tool.Version(t.Context()) != wantVersion {
			t.Fatalf("%s: %q %q %v", name, path, v, err)
		}
	}
	step("nothing installed", "", "")
	fakePlugin(t, distro, "2.18.1")
	step("distro plugin too old", "", "")
	if _, _, err := tool.Find(t.Context()); err == nil || !strings.Contains(err.Error(), "2.18.1") {
		t.Fatalf("old version not named: %v", err)
	}
	fakePlugin(t, distro, "v2.32.4+ds1")
	step("distro plugin upgraded", distro, "2.32.4")
	if err := os.WriteFile(ce, []byte("#!/bin/sh\necho 5.8.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	step("docker-ce file not executable", distro, "2.32.4")
	fakePlugin(t, ce, "5.8.0")
	step("docker-ce plugin wins", ce, "5.8.0")
	before := probes(t, ce)
	step("cached", ce, "5.8.0")
	if probes(t, ce) != before {
		t.Fatal("unchanged plugin probed again")
	}
	fakePlugin(t, ce, "5.10.12")
	step("docker-ce upgraded", ce, "5.10.12")
	if err := os.Remove(ce); err != nil {
		t.Fatal(err)
	}
	step("docker-ce removed", distro, "2.32.4")
	fakePlugin(t, distro, "garbage")
	step("broken output", "", "")
	before = probes(t, distro)
	step("broken plugin cached", "", "")
	if probes(t, distro) != before {
		t.Fatal("broken plugin probed again within the retry window")
	}
	tool.known[distro] = probe{mod: tool.known[distro].mod, size: tool.known[distro].size, err: errors.New("old"), at: time.Now().Add(-probeRetry)}
	step("broken plugin retried", "", "")
	if probes(t, distro) == before {
		t.Fatal("broken plugin not probed after the retry window")
	}
	fakePlugin(t, distro, "2.23.1")
	step("distro plugin fixed", distro, "2.23.1")
}

func TestAtLeast(t *testing.T) {
	for v, want := range map[string]bool{"2.23.1": true, "2.23.0": false, "2.19.0": false, "2.100.0": true, "5.0.0": true, "1.29.2": false, "": false, "x": false} {
		if got := atLeast(v, MinVersion); got != want {
			t.Errorf("%q: %v", v, got)
		}
	}
}

func TestRootlessRunsGetOnlyTheLoginsTheyPull(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "docker-compose")
	script := `#!/bin/sh
if [ "$1" = version ]; then echo 2.40.0; exit 0; fi
for a in "$@"; do last2="$last1"; last1="$a"; done
if [ "$last2" = --format ] && [ "$last1" = json ]; then cat "` + filepath.Join(dir, "config.json") + `"; exit 0; fi
echo "cmd $last1"
cat "$DOCKER_CONFIG/config.json"
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctxDir := filepath.Join(dir, "app")
	if err := os.MkdirAll(ctxDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ctxDir, "Dockerfile"), []byte("FROM --platform=$BUILDPLATFORM registry.example.test/base:1 AS build\nRUN true\nfrom build\nFROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := `time="x" level=warning msg="the attribute version is obsolete"
{
  "name": "p",
  "services": {
    "web": {"image": "ghcr.io/acme/web:1.0"},
    "app": {"build": {"context": "` + ctxDir + `", "dockerfile": "Dockerfile"}}
  }
}
`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := &Tool{Paths: []string{bin}}
	auths := []RegistryAuth{
		{Host: "ghcr.io", Username: "gh", Password: "ghpass"},
		{Host: "docker.io", Username: "hub", Password: "hubpass"},
		{Host: "registry.example.test", Username: "other", Password: "otherpass"},
	}
	own := &syscall.Credential{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid()), NoSetGroups: true}
	run := func(cred *syscall.Credential, args ...string) string {
		t.Helper()
		var out lineSink
		inv := Invocation{Project: "p", Dir: dir, File: "compose.yml", Socket: "/nonexistent", Auths: auths, Args: args, Out: &out, Cred: cred}
		if err := tool.Run(t.Context(), inv); err != nil {
			t.Fatal(err)
		}
		return strings.Join(out, "\n")
	}
	enc := func(user, pass string) string { return base64.StdEncoding.EncodeToString([]byte(user + ":" + pass)) }
	got := run(own, "up", "-d")
	if !strings.Contains(got, enc("gh", "ghpass")) || !strings.Contains(got, enc("other", "otherpass")) {
		t.Fatalf("a rootless up lost a login it pulls or builds with:\n%s", got)
	}
	if strings.Contains(got, enc("hub", "hubpass")) {
		t.Fatalf("a rootless up got a login no image uses:\n%s", got)
	}
	for _, cmd := range []string{"down", "ps", "logs"} {
		got := run(own, cmd)
		for _, a := range auths {
			if strings.Contains(got, enc(a.Username, a.Password)) {
				t.Fatalf("rootless %s got the %s login:\n%s", cmd, a.Host, got)
			}
		}
	}
	got = run(nil, "up", "-d")
	if !strings.Contains(got, enc("hub", "hubpass")) {
		t.Fatalf("root runs lost their logins:\n%s", got)
	}
}

func TestBaseImagesSkipStagesAndArgs(t *testing.T) {
	got := baseImages("# syntax=docker/dockerfile:1\nARG V=1\nFROM node:22 AS deps\nFROM deps AS build\nFROM ${BASE}\nFROM --platform=linux/amd64 ghcr.io/acme/run:$V\nfrom Registry.Example.Test/x:1 as Final\nFROM final\nFROM scratch\n")
	if !slices.Equal(got, []string{"node:22", "Registry.Example.Test/x:1"}) {
		t.Fatalf("%v", got)
	}
}
