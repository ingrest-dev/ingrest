package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/notices"
)

func TestNoticesCoverTheBuild(t *testing.T) {
	t.Chdir("../..")
	mods, err := linkedModules()
	if err != nil {
		t.Fatal(err)
	}
	set, err := notices.Go()
	if err != nil {
		t.Fatal(err)
	}
	std, err := goToolchain()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{stdName + "@" + std.Version}
	var got []string
	for _, m := range mods {
		want = append(want, m.path+"@"+m.version)
	}
	for _, c := range set.Components {
		got = append(got, c.Name+"@"+c.Version)
		if err := notices.Check(c.SPDX); err != nil {
			t.Errorf("%s: %v", c.Name, err)
		}
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s is stale: run make notices", goFile)
	}
	for _, n := range []string{"github.com/aws/aws-sdk-go-v2", "google.golang.org/grpc", "gopkg.in/yaml.v2"} {
		i := slices.IndexFunc(set.Components, func(c notices.NoticeComponent) bool { return c.Name == n })
		if i < 0 || set.Components[i].Notice == "" {
			t.Errorf("%s: NOTICE file left out", n)
		}
	}
}

func TestWebNoticesFromTheBundle(t *testing.T) {
	dir := t.TempDir()
	nm := filepath.Join(dir, "node_modules")
	for name, files := range map[string]map[string]string{
		"a":                {"package.json": `{"name":"a","version":"1.0.0"}`, "NOTICE": "A notice", "aaa/package.json": `{"name":"a","version":"1.0.0"}`, "dist/cjs/package.json": `{"name":"a","version":"1.0.0"}`},
		"b/node_modules/a": {"package.json": `{"name":"a","version":"2.0.0"}`},
	} {
		for f, body := range files {
			p := filepath.Join(nm, name, f)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	file := filepath.Join(dir, "licenses.json")
	out := filepath.Join(dir, "web.json")
	write := func(body string) {
		if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`[{"name":"a","version":"1.0.0","identifier":"MIT","text":"MIT text"},{"name":"a","version":"2.0.0","identifier":"(MIT OR GPL-2.0-only)","text":"MIT text"},{"name":"@scalar/x","version":"1.0.0","identifier":"MIT"}]`)
	if err := writeWeb(file, nm, out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("the raw Vite file stays in dist, where the panel serves it")
	}
	raw, _ := os.ReadFile(out)
	set, err := notices.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Components) != 3 || len(set.Texts) != 3 || set.Texts[set.Components[1].Notice] != "A notice" || set.Components[2].Notice != "" || !strings.Contains(set.Texts[set.Components[0].License], "Scalar") {
		t.Fatalf("set %+v", set)
	}
	for body, want := range map[string]string{
		`[{"name":"c","version":"1.0.0","identifier":"GPL-2.0-only","text":"x"}]`: "not allowed",
		`[{"name":"c","version":"1.0.0","identifier":"MIT"}]`:                     "no license file",
		`[{"name":"c","version":"1.0.0","identifier":"MIT AND","text":"x"}]`:      "not an SPDX expression",
	} {
		write(body)
		if err := writeWeb(file, nm, out); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", body, err, want)
		}
	}
}

func TestEveryLicenseFileIsRecognized(t *testing.T) {
	dir := t.TempDir()
	mit, err := os.ReadFile(filepath.Join(os.Getenv("GOMODCACHE"), "github.com/!burnt!sushi/toml@v1.6.0/COPYING"))
	if err != nil {
		t.Skip(err)
	}
	put := func(p, body string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("LICENSE", string(mit))
	put("sub/x.go", "package sub")
	l := &linked{path: "example.com/m", version: "v1.0.0", dir: dir, pkgDirs: []string{filepath.Join(dir, "sub")}}
	if _, _, spdx, err := moduleNotices(l); err != nil || spdx != "MIT" {
		t.Fatalf("root MIT: %q %v", spdx, err)
	}
	put("sub/LICENSE", "You may use this file only on Tuesdays.")
	if _, _, _, err := moduleNotices(l); err == nil || !strings.Contains(err.Error(), "sub/LICENSE") {
		t.Fatalf("an unknown license next to a known one passes: %v", err)
	}
}
