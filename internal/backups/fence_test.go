package backups

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == FenceCommand {
		fmt.Fprintln(os.Stderr, RunFenced(os.Args[2:]))
		os.Exit(1)
	}
	FenceExe = "/proc/self/exe"
	os.Exit(m.Run())
}

func runFence(t *testing.T, points []string, env []string, args ...string) (string, error) {
	t.Helper()
	full := append([]string{FenceCommand, strconv.Itoa(len(points))}, points...)
	cmd := exec.CommandContext(t.Context(), "/proc/self/exe", append(full, args...)...)
	cmd.Env = append(os.Environ(), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER,
		UidMappings: []syscall.SysProcIDMap{{HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{HostID: os.Getgid(), Size: 1}},
	}
	out, err := cmd.CombinedOutput()
	if strings.Contains(string(out), "operation not permitted") || err != nil && len(out) == 0 && cmd.Process == nil {
		t.Skipf("no user namespaces here: %v %s", err, out)
	}
	return string(out), err
}

func linkedTree(t *testing.T) (src, outside string) {
	t.Helper()
	root := t.TempDir()
	src, outside = filepath.Join(root, "src"), filepath.Join(root, "outside")
	writeTree(t, root, map[string]string{"src/a": "a", "src/d/f": "in", "outside/f": "out"})
	if err := os.Symlink(outside, filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	return src, outside
}

func TestFenceStopsLinksInTheMiddle(t *testing.T) {
	src, outside := linkedTree(t)
	through := filepath.Join(src, "link", "f")
	if out, err := runFence(t, nil, nil, "/bin/cat", through); err != nil || out != "out" {
		t.Fatalf("without a fence: %q %v", out, err)
	}
	if out, err := runFence(t, []string{src}, nil, "/bin/cat", through); err == nil || strings.Contains(out, "out") && !strings.Contains(out, "symbolic") {
		t.Fatalf("read through a link: %q %v", out, err)
	}
	for _, args := range [][2]string{{filepath.Join(src, "d", "f"), "in"}, {filepath.Join(outside, "f"), "out"}} {
		if out, err := runFence(t, []string{src}, nil, "/bin/cat", args[0]); err != nil || out != args[1] {
			t.Fatalf("%s: %q %v", args[0], out, err)
		}
	}
	if out, err := runFence(t, []string{src}, nil, "/bin/readlink", filepath.Join(src, "link")); err != nil || strings.TrimSpace(out) != outside {
		t.Fatalf("the link itself: %q %v", out, err)
	}
}

func TestFenceKeepsSnapshotsTheSame(t *testing.T) {
	bin := os.Getenv("INGREST_TEST_RESTIC")
	if bin == "" {
		t.Skip("set INGREST_TEST_RESTIC to a restic binary")
	}
	src, _ := linkedTree(t)
	dir := t.TempDir()
	env := []string{"RESTIC_PASSWORD=x", "RESTIC_REPOSITORY=" + filepath.Join(dir, "repo"), "RESTIC_CACHE_DIR=" + filepath.Join(dir, "cache")}
	if out, err := runFence(t, nil, env, bin, "init"); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	for _, points := range [][]string{nil, {src}} {
		if out, err := runFence(t, points, env, bin, "backup", "--json", "--host", "h", src); err != nil {
			t.Fatalf("%s %v", out, err)
		}
	}
	out, err := runFence(t, nil, env, bin, "snapshots", "--json", "--quiet")
	if err != nil {
		t.Fatalf("%s %v", out, err)
	}
	var snaps []struct {
		ID      string
		Paths   []string
		Parent  string
		Summary struct {
			FilesUnmodified int `json:"files_unmodified"`
			TotalFiles      int `json:"total_files_processed"`
		}
	}
	if err := json.Unmarshal([]byte(out), &snaps); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	if len(snaps) != 2 {
		t.Fatalf("snapshots: %+v", snaps)
	}
	var trees []string
	for _, s := range snaps {
		out, err := runFence(t, nil, env, bin, "cat", "tree", s.ID+":"+src, "--quiet")
		if err != nil {
			t.Fatalf("%s %v", out, err)
		}
		trees = append(trees, out)
	}
	if trees[0] != trees[1] || !strings.Contains(trees[0], `"linktarget"`) || !slices.Equal(snaps[1].Paths, []string{src}) || snaps[1].Parent == "" {
		t.Fatalf("snapshots differ: %+v\n%s\n%s", snaps, trees[0], trees[1])
	}
	if s := snaps[1].Summary; s.TotalFiles == 0 || s.FilesUnmodified != s.TotalFiles {
		t.Fatalf("files were read again: %+v", s)
	}
}

func TestFencePoints(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "home"))
	writeTree(t, root, map[string]string{
		"vol/_data/x": "", "app/data/x": "", "app/releases/1/x": "", "app/file": "", "repo/config": "", "home/.ssh/config": "", "home/www/x": "",
	})
	for link, to := range map[string]string{"app/current": "releases/1", "alias": "app"} {
		if err := os.Symlink(to, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	at := func(names ...string) []string {
		out := make([]string, len(names))
		for i, n := range names {
			out[i] = filepath.Join(root, n)
		}
		return out
	}
	for name, c := range map[string]struct{ sources, uses, want []string }{
		"folder":              {sources: at("vol/_data"), want: at("vol/_data")},
		"nested once":         {sources: at("app", "app/data"), want: at("app")},
		"through a link":      {sources: at("alias/data"), want: at("app/data")},
		"link inside another": {sources: at("app", "app/current/x"), want: at("app/data", "app/releases")},
		"ssh settings":        {sources: at("home"), want: at("home/www")},
		"file":                {sources: at("app/file")},
		"missing":             {sources: at("none")},
		"system":              {sources: []string{"/etc", "/usr/lib"}},
		"link to the storage": {sources: at("app"), uses: at("app/current/repo"), want: at("app/data", "app/releases")},
	} {
		if got := fencePoints(c.sources, c.uses); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	for _, p := range fencePoints([]string{"/"}, nil) {
		if p == "/" || slices.ContainsFunc(systemTrees, func(s string) bool { return holds(s, p) || holds(p, s) }) {
			t.Errorf("the whole server: %s", p)
		}
	}
}

func TestLooseMounts(t *testing.T) {
	raw := "1 0 8:1 / / rw shared:1 - ext4 /dev/a rw\n2 1 8:2 / /srv/a\\040b rw unbindable - ext4 /dev/b rw\n3 1 0:9 / /net rw,relatime shared:4 - autofs systemd-1 rw\n"
	if got := looseMounts(raw); !slices.Equal(got, []string{"/srv/a b", "/net"}) {
		t.Fatalf("%v", got)
	}
}

func TestBackupsGuardTheirSources(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	script := filepath.Join(dir, "fence")
	body := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + calls + "\nn=$2\nshift 2\nshift $n\nexec \"$@\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	old := FenceExe
	FenceExe = script
	t.Cleanup(func() { FenceExe = old })
	r := newPanelRestoreRig(t)
	raw, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 {
		t.Fatalf("guarded calls: %q", lines)
	}
	points, _, _ := strings.Cut(lines[0], " -r ")
	if !strings.HasPrefix(points, FenceCommand+" ") || !strings.Contains(points, " "+r.etc+" ") || !strings.Contains(points, " "+r.certs+" ") {
		t.Fatalf("guarded folders: %q", points)
	}
	if _, err := r.s.safetyBackup(t.Context(), &testLog{t: t}, safetyJob{reason: "test", paths: []string{r.certs}}); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(calls)
	lines = strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[1], FenceCommand+" 1 "+r.certs+" ") {
		t.Fatalf("safety snapshot: %q", lines)
	}
}
