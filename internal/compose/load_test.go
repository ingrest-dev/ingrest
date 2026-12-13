package compose

import (
	"bytes"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

const profiled = `services:
  db:
    image: postgres:18.1
  builder:
    image: oven/bun:1.4.4
    profiles: ["static"]
  web:
    image: oven/bun:1.4.4
    profiles: ["ssr"]
    environment:
      MODE: ${MODE}
`

func TestLoadProfiles(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		profiles []string
		want     []string
	}{
		{nil, []string{"db"}},
		{[]string{"static"}, []string{"builder", "db"}},
		{[]string{"ssr"}, []string{"db", "web"}},
		{[]string{"static", "ssr"}, []string{"builder", "db", "web"}},
		{[]string{"*"}, []string{"builder", "db", "web"}},
	} {
		p, err := Load(t.Context(), Source{Name: "x", Dir: dir, File: "compose.yml", Content: profiled, Env: map[string]string{"MODE": "ssr"}, Profiles: tc.profiles})
		if err != nil {
			t.Fatal(tc.profiles, err)
		}
		if got := slices.Sorted(func(yield func(string) bool) {
			for n := range p.Services {
				if !yield(n) {
					return
				}
			}
		}); !slices.Equal(got, tc.want) {
			t.Fatalf("%v: %v", tc.profiles, got)
		}
		if w, ok := p.Services["web"]; ok && *w.Environment["MODE"] != "ssr" {
			t.Fatalf("interpolation %v", w.Environment)
		}
	}
	if _, err := Load(t.Context(), Source{Name: "x", Dir: dir, File: "compose.yml", Content: " "}); err == nil {
		t.Fatal("empty accepted")
	}
}

func TestRunStdin(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "docker-compose")
	fakePlugin(t, bin, "5.8.0")
	tool := &Tool{Paths: []string{bin}}
	proj := t.TempDir()
	var out bytes.Buffer
	err := tool.Run(t.Context(), Invocation{Project: "p", Dir: proj, File: "compose.yml", Stdin: []byte("services: {}"), Socket: "/run/x.sock", Args: []string{"up", "--detach"}, Out: &out})
	if err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "--file - up --detach") || !strings.Contains(got, "stdin services: {}") || !strings.Contains(got, "--project-directory "+proj) {
		t.Fatal(got)
	}
	out.Reset()
	if err := tool.Run(t.Context(), Invocation{Project: "p", Dir: proj, File: "compose.yml", Socket: "/run/x.sock", Args: []string{"ps"}, Out: &out}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "--file "+filepath.Join(proj, "compose.yml")+" ps") {
		t.Fatal(out.String())
	}
}

func TestRunPassesEveryFile(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "docker-compose")
	fakePlugin(t, bin, "5.8.0")
	tool := &Tool{Paths: []string{bin}}
	proj := t.TempDir()
	var out bytes.Buffer
	inv := Invocation{Project: "p", Dir: proj, File: "docker-compose.yml", More: []string{"override.yml"}, EnvFiles: []string{"apps/api/.env", ".env"}, Profiles: []string{"debug"}, Socket: "/run/x.sock", Args: []string{"up"}, Out: &out}
	if err := tool.Run(t.Context(), inv); err != nil {
		t.Fatal(err)
	}
	want := "--file " + filepath.Join(proj, "docker-compose.yml") + " --file " + filepath.Join(proj, "override.yml") +
		" --env-file " + filepath.Join(proj, "apps/api/.env") + " --env-file " + filepath.Join(proj, ".env") + " --profile debug up"
	if !strings.Contains(out.String(), want) {
		t.Fatalf("%s\nwant %s", out.String(), want)
	}
}

func TestLoadNamesTheBrokenFile(t *testing.T) {
	dir := t.TempDir()
	src := Source{Name: "p", Dir: dir, File: "compose.yml", Content: "services:\n  web:\n    image: nginx\n", More: []File{{Name: "override.yml", Content: "services:\n  web:\n    image: [\n"}}}
	_, err := Load(t.Context(), src)
	fe, ok := errors.AsType[*fielderr.Error](err)
	if !ok || fe.Field != "compose:override.yml" || strings.Contains(fe.Msg, dir) {
		t.Fatalf("%#v", err)
	}
	src.More[0].Content = "services:\n  web:\n    environment: {A: \"1\"}\n"
	p, err := Load(t.Context(), src)
	if err != nil || p.Services["web"].Environment["A"] == nil || p.Services["web"].Image != "nginx" {
		t.Fatalf("merge: %+v %v", p, err)
	}
}

func TestEnvErrorsHideValues(t *testing.T) {
	for _, env := range []string{
		"A=1\nTOKEN=\"s3cr3t-value\n",
		"A=1\nTOKEN s3cr3t-value=x\n",
		"A=1\nTO$KEN=s3cr3t-value\n",
	} {
		_, err := ParseEnv(env)
		if err == nil {
			t.Fatalf("%q parsed", env)
		}
		if strings.Contains(err.Error(), "s3cr3t") || !strings.Contains(err.Error(), "line ") {
			t.Fatalf("%q: %v", env, err)
		}
	}
}
