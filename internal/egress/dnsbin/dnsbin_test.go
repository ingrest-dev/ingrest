package dnsbin

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func gz(t *testing.T, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	if _, err := zw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestInstallSequence(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	elfBody, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	other := map[string]string{"amd64": "arm64", "arm64": "amd64"}[runtime.GOARCH]
	dir := filepath.Join(t.TempDir(), "dns", "bin")
	path := filepath.Join(dir, Name)
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	steps := []struct {
		name    string
		gz      []byte
		arch    string
		want    string
		fails   bool
		rewrite bool
	}{
		{"no embedded binary keeps the panel binary", nil, runtime.GOARCH, "", false, false},
		{"first install", gz(t, elfBody), runtime.GOARCH, path, false, true},
		{"same content is not rewritten", gz(t, elfBody), runtime.GOARCH, path, false, false},
		{"another architecture is refused", gz(t, elfBody), other, "", true, false},
		{"not an ELF file is refused", gz(t, []byte("#!/bin/sh\n")), runtime.GOARCH, "", true, false},
		{"broken gzip is refused", []byte("not gzip"), runtime.GOARCH, "", true, false},
		{"changed content is rewritten", gz(t, append(bytes.Clone(elfBody), 0)), runtime.GOARCH, path, false, true},
	}
	for _, s := range steps {
		if _, err := os.Stat(path); err == nil {
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
		}
		before, _ := os.ReadFile(path)
		got, err := install(dir, s.gz, s.arch)
		if (err != nil) != s.fails || got != s.want {
			t.Fatalf("%s: %q %v", s.name, got, err)
		}
		fi, statErr := os.Stat(path)
		if s.want != "" && (statErr != nil || fi.Mode().Perm() != 0o755) {
			t.Fatalf("%s: installed file %v %v", s.name, fi, statErr)
		}
		if statErr == nil && fi.ModTime().Equal(old) == s.rewrite {
			t.Fatalf("%s: rewritten %v, want %v", s.name, !fi.ModTime().Equal(old), s.rewrite)
		}
		if s.fails {
			if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
				t.Fatalf("%s: a refused binary changed the installed one", s.name)
			}
		}
	}
}
