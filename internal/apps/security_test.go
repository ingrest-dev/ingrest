package apps

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
)

func gitRepo(t *testing.T, setup func(dir string)) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		c := exec.CommandContext(t.Context(), "git", args...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@a", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@a")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	setup(dir)
	run("add", ".")
	run("commit", "-q", "-m", "m")
	return dir
}

func TestCheckoutRejectsEscapingLinks(t *testing.T) {
	ok := gitRepo(t, func(dir string) {
		_ = os.MkdirAll(filepath.Join(dir, "web"), 0o755)
		_ = os.WriteFile(filepath.Join(dir, "web", "a.txt"), []byte("a"), 0o644)
		_ = os.Symlink("web/a.txt", filepath.Join(dir, "inner"))
		_ = os.Symlink("/web", filepath.Join(dir, "abs"))
	})
	if _, err := Checkout(t.Context(), filepath.Join(t.TempDir(), "w"), AppSource{URL: "file://" + ok, Auth: "none"}, "main", &Credentials{}, nil); err != nil {
		t.Fatalf("links inside the repository: %v", err)
	}
	bad := gitRepo(t, func(dir string) {
		_ = os.WriteFile(filepath.Join(dir, "requirements.txt"), []byte("flask\n"), 0o644)
		_ = os.Symlink(strings.Repeat("../", 20)+"etc/hostname", filepath.Join(dir, ".python-version"))
	})
	_, err := Checkout(t.Context(), filepath.Join(t.TempDir(), "w"), AppSource{URL: "file://" + bad, Auth: "none"}, "main", &Credentials{}, nil)
	if err == nil || !strings.Contains(err.Error(), "outside the repository") {
		t.Fatalf("escaping link accepted: %v", err)
	}
}

func TestCheckLinksOutput(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink("/srv/sites/other/.env", filepath.Join(dir, "env")); err != nil {
		t.Fatal(err)
	}
	if err := checkLinks(dir); err == nil {
		t.Fatal("absolute link out of the build output accepted")
	}
}

func TestCheckLinksFollowsChains(t *testing.T) {
	link := func(t *testing.T, dir, target, name string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name  string
		links [][2]string
		ok    bool
	}{
		{"chain through a parent", [][2]string{{"../..", "a/b/up"}, {"a/b/up/..", "c"}}, false},
		{"chain to a sibling", [][2]string{{"../..", "b/c/s"}, {"b/c/s/../../secret", "x"}}, false},
		{"second hop escapes", [][2]string{{"../..", "a/b/up"}, {"a/b/up", "first"}, {"first/..", "second"}}, false},
		{"loop", [][2]string{{"two", "one"}, {"one", "two"}}, false},
		{"absolute outside", [][2]string{{"/etc/hostname", "x"}}, false},
		{"up to the root", [][2]string{{"../..", "a/b/up"}}, true},
		{"chain inside", [][2]string{{"../..", "a/b/up"}, {"a/b/up/a", "c"}}, true},
		{"dangling inside", [][2]string{{"missing/file", "x"}}, true},
		{"dangling escape", [][2]string{{"missing/../../x", "y"}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			base := t.TempDir()
			root := filepath.Join(base, "w", "src")
			if err := os.MkdirAll(root, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, "secret"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, l := range c.links {
				link(t, root, l[0], l[1])
			}
			if err := checkLinks(root); (err == nil) != c.ok {
				t.Fatalf("ok=%v, got %v", c.ok, err)
			}
		})
	}
}

func TestCheckoutRejectsLinkChain(t *testing.T) {
	bad := gitRepo(t, func(dir string) {
		_ = os.MkdirAll(filepath.Join(dir, "a", "b"), 0o755)
		_ = os.Symlink("../..", filepath.Join(dir, "a", "b", "up"))
		_ = os.Symlink("a/b/up/..", filepath.Join(dir, "c"))
	})
	_, err := Checkout(t.Context(), filepath.Join(t.TempDir(), "w"), AppSource{URL: "file://" + bad, Auth: "none"}, "main", &Credentials{}, nil)
	if err == nil || !strings.Contains(err.Error(), "outside the repository") {
		t.Fatalf("link chain accepted: %v", err)
	}
}

func TestSubmoduleAuth(t *testing.T) {
	tok := &githttp.BasicAuth{Username: "git", Password: "secret"}
	key := &gitssh.PublicKeys{User: "git"}
	cases := []struct {
		url, host string
		am        transport.AuthMethod
		want      string
	}{
		{"../lib.git", "github.com", tok, "same"},
		{"https://github.com/acme/lib.git", "github.com", tok, "same"},
		{"https://evil.example/x.git", "github.com", tok, "none"},
		{"git@evil.example:x.git", "github.com", key, "error"},
		{"git@github.com:acme/lib.git", "github.com", key, "same"},
		{"https://github.com/acme/lib.git", "github.com", key, "none"},
		{"file:///home/git/other.git", "github.com", tok, "error"},
		{"/home/git/other.git", "github.com", tok, "error"},
	}
	for _, c := range cases {
		var got string
		res, err := submoduleAuth(c.url, c.host, c.am)
		switch {
		case err != nil:
			got = "error"
		case res == nil:
			got = "none"
		default:
			got = "same"
		}
		if got != c.want {
			t.Errorf("%s: got %s, want %s", c.url, got, c.want)
		}
	}
}

func TestStoredTokenOnlyForSavedURL(t *testing.T) {
	s := newTestService(t)
	tok := "ghp_secret"
	a, err := s.Create(t.Context(), AppInput{Name: "victim", Token: &tok, Spec: AppSpec{Source: AppSource{URL: "https://github.com/acme/private", Auth: "token"}, Build: AppBuild{Builder: "railpack"}, Run: AppRun{Port: 3000}}})
	if err != nil {
		t.Fatal(err)
	}
	same, err := s.sourceCred(t.Context(), SourceCheck{AppID: a.ID, Source: AppSource{URL: "https://github.com/acme/private"}})
	if err != nil || same.Token != tok {
		t.Fatalf("saved URL: %v %q", err, same.Token)
	}
	other, err := s.sourceCred(t.Context(), SourceCheck{AppID: a.ID, Source: AppSource{URL: "https://evil.example/repo.git"}})
	if err != nil || other.Token != "" {
		t.Fatalf("other URL got the stored token: %v %q", err, other.Token)
	}
}

func TestDeployKeyNotShared(t *testing.T) {
	s := newTestService(t)
	key, _, err := s.CreateKey(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	in := AppInput{Name: "one", KeyID: key, Spec: validSpec()}
	if _, err := s.Create(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	in.Name = "two"
	if _, err := s.Create(t.Context(), in); err == nil {
		t.Fatal("a deploy key of another app was accepted")
	}
	if _, err := s.sourceCred(t.Context(), SourceCheck{KeyID: key, Source: validSpec().Source}); err == nil {
		t.Fatal("a source check used another app's key")
	}
}

func TestPreviewSpecDropsReleaseAndDatabaseNetwork(t *testing.T) {
	sp := validSpec()
	sp.Run.Release = "php artisan migrate --force"
	sp.Run.Network = "ingrest-pg-main"
	sp.Preview = &AppPreview{Enabled: true, Domain: "preview.example.com"}
	got := previewSpec(sp, PreviewInfo{Number: 1, Ref: "feature"})
	if got.Run.Release != "" || got.Run.Network != "" {
		t.Fatalf("preview kept %q %q", got.Run.Release, got.Run.Network)
	}
	sp.Preview.Database = true
	if got := previewSpec(sp, PreviewInfo{Number: 1, Ref: "feature"}); got.Run.Network != "ingrest-pg-main" || got.Run.Release != "" {
		t.Fatalf("database opt-in %+v", got.Run)
	}
	sp.Preview.Database = false
	sp.Run.Network = "cache"
	if got := previewSpec(sp, PreviewInfo{Number: 1, Ref: "feature"}); got.Run.Network != "cache" {
		t.Fatalf("other network dropped: %q", got.Run.Network)
	}
}

func TestCheckoutSubmodulePinnedBehindTip(t *testing.T) {
	parent := t.TempDir()
	lib := filepath.Join(parent, "lib.git")
	dir := filepath.Join(parent, "app.git")
	git := func(cwd string, args ...string) string {
		t.Helper()
		c := exec.CommandContext(t.Context(), "git", args...)
		c.Dir = cwd
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@a", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@a", "GIT_ALLOW_PROTOCOL=file")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for _, d := range []string{lib, dir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		git(d, "init", "-q", "-b", "main")
	}
	write := func(p, v string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(lib, "v.txt"), "old")
	git(lib, "add", ".")
	git(lib, "commit", "-q", "-m", "old")
	pinned := git(lib, "rev-parse", "HEAD")
	git(dir, "-c", "protocol.file.allow=always", "submodule", "add", "-q", "../lib.git", "vendor/lib")
	write(filepath.Join(lib, "v.txt"), "new")
	git(lib, "commit", "-qam", "new")
	git(filepath.Join(dir, "vendor", "lib"), "checkout", "-q", pinned)
	git(dir, "add", ".")
	git(dir, "commit", "-q", "-m", "m")
	out := filepath.Join(t.TempDir(), "w")
	if _, err := Checkout(t.Context(), out, AppSource{URL: "file://" + dir, Auth: "none", Submodules: true}, "main", &Credentials{}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(out, "vendor", "lib", "v.txt"))
	if err != nil || string(got) != "old" {
		t.Fatalf("submodule content %q %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(out, "vendor", "lib", ".git")); !os.IsNotExist(err) {
		t.Fatalf("submodule .git left: %v", err)
	}
}

func TestSubmoduleResetStaysInTheCheckout(t *testing.T) {
	base := t.TempDir()
	victim := filepath.Join(base, "victim")
	if err := os.MkdirAll(filepath.Join(victim, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(victim, "sub", "keep.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	kept := func(step string) {
		t.Helper()
		if b, err := os.ReadFile(filepath.Join(victim, "sub", "keep.txt")); err != nil || string(b) != "keep" {
			t.Fatalf("%s: a path outside the checkout was touched: %v", step, err)
		}
	}
	repo := gitRepo(t, func(dir string) {
		_ = os.Symlink("../victim", filepath.Join(dir, "out"))
		_ = os.WriteFile(filepath.Join(dir, ".gitmodules"), []byte("[submodule \"x\"]\n\tpath = out/sub\n\turl = ./missing\n"), 0o644)
	})
	_, err := Checkout(t.Context(), filepath.Join(base, "w"), AppSource{URL: "file://" + repo, Auth: "none", Submodules: true}, "main", &Credentials{}, nil)
	if err == nil {
		t.Fatal("a checkout with an escaping link and submodules passed")
	}
	kept("checkout through a repo symlink")

	inner := t.TempDir()
	r, err := git.PlainInit(filepath.Join(inner, "w"), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(inner, "w", "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(inner, "w", "link")); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{{"x", "../../victim/sub"}, {"../../../victim", "lib"}, {"x", "/etc"}, {"x", "link/sub"}} {
		if err := resetSubmodule(r, filepath.Join(inner, "w"), c[0], c[1]); err == nil {
			t.Errorf("reset of name %q path %q passed", c[0], c[1])
		}
		kept("reset " + c[0] + " " + c[1])
	}
	if err := resetSubmodule(r, filepath.Join(inner, "w"), "lib", "lib"); err != nil {
		t.Fatalf("reset inside the checkout: %v", err)
	}
	if st, err := os.Stat(filepath.Join(inner, "w", "lib")); err != nil || !st.IsDir() {
		t.Fatalf("reset did not recreate the submodule dir: %v", err)
	}
}
