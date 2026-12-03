package rclone

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestCatalogLoads(t *testing.T) {
	for _, name := range []string{"webdav", "smb", "ftp", "swift", "azureblob", "google cloud storage", "mega", "koofr", "seafile", "storj", "mailru", "opendrive", "crypt"} {
		b, ok := BackendOf(name)
		if !ok || len(b.Options) == 0 {
			t.Fatalf("backend %s missing", name)
		}
	}
	b, _ := BackendOf("koofr")
	if o, ok := b.Option("password", "koofr"); !ok || !o.Password {
		t.Fatalf("koofr password %+v %v", o, ok)
	}
	if _, ok := b.Option("endpoint", "koofr"); ok {
		t.Fatal("endpoint belongs to provider other only")
	}
	if _, ok := b.Option("endpoint", "other"); !ok {
		t.Fatal("endpoint for provider other")
	}
}

func TestRemoteEnvAndConf(t *testing.T) {
	r := Remote{Name: RemoteName("01a1d549-c3ab-7e2b-a511-e66144ddc10f"), Type: "webdav", Options: map[string]string{"url": "https://dav.example.com", "user": "u"}}
	if r.Name != "ig01a1d549c3ab7e2ba511e66144ddc10f" {
		t.Fatalf("name %s", r.Name)
	}
	env := r.Env()
	want := []string{"RCLONE_CONFIG_IG01A1D549C3AB7E2BA511E66144DDC10F_TYPE=webdav", "RCLONE_CONFIG_IG01A1D549C3AB7E2BA511E66144DDC10F_URL=https://dav.example.com", "RCLONE_CONFIG_IG01A1D549C3AB7E2BA511E66144DDC10F_USER=u"}
	if !slices.Equal(env, want) {
		t.Fatalf("env %v", env)
	}
	if c := r.Conf(); c != "[ig01a1d549c3ab7e2ba511e66144ddc10f]\ntype = webdav\nurl = https://dav.example.com\nuser = u\n" {
		t.Fatalf("conf %q", c)
	}
}

func TestObscureMatchesRclone(t *testing.T) {
	bin := os.Getenv("INGREST_TEST_RCLONE")
	if bin == "" {
		t.Skip("INGREST_TEST_RCLONE not set")
	}
	for _, plain := range []string{"", "secret", "pässwörd with spaces and = signs", strings.Repeat("x", 300)} {
		a, b := Obscure(plain), Obscure(plain)
		if a == b && plain != "" {
			t.Fatal("obscure reuses the iv")
		}
		out, err := exec.CommandContext(t.Context(), bin, "reveal", "--", a).Output()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSuffix(string(out), "\n"); got != plain {
			t.Fatalf("reveal %q, want %q", got, plain)
		}
	}
}
