package edge

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func reversed(v []string) []string {
	v = slices.Clone(v)
	slices.Reverse(v)
	return v
}

func TestDefaultCertificateIsKept(t *testing.T) {
	m := &Manager{paths: Paths{Certs: t.TempDir()}}
	crt, _, err := m.defaultCert()
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(crt)
	again, _, err := m.defaultCert()
	if err != nil || again != crt {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(crt); !bytes.Equal(before, after) {
		t.Fatal("a neutral default certificate was regenerated")
	}
}

func TestCompressionDefaultsFollowTheBuiltIn(t *testing.T) {
	m, _ := newTestManager(t, &fakeRuntime{})
	ctx := t.Context()
	got, err := m.Tuning(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Compression, DefaultCompression()) {
		t.Fatalf("fresh install %+v", got.Compression)
	}
	steps := []struct {
		name string
		set  EdgeCompression
		want EdgeCompression
	}{
		{"level", EdgeCompression{GzipLevel: 6}, EdgeCompression{GzipLevel: 6}},
		{"full form back", DefaultCompression().Over(EdgeCompression{}), EdgeCompression{}},
		{"types", EdgeCompression{Types: []string{"text/css", "application/json"}}, EdgeCompression{Types: []string{"text/css", "application/json"}}},
		{"default types reordered", EdgeCompression{ZstdLevel: 9, Types: reversed(defaultCompressTypes)}, EdgeCompression{ZstdLevel: 9}},
		{"cleared", EdgeCompression{}, EdgeCompression{}},
	}
	for _, s := range steps {
		tun, _ := m.Tuning(ctx)
		tun.Compression = s.set
		if _, err := m.SetTuning(ctx, tun, Meta{Actor: "t"}, false, false); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		var stored Settings
		if err := m.load(ctx, settingsKey, &stored); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(stored.Tuning.Compression, s.want) {
			t.Fatalf("%s: stored %+v, want %+v", s.name, stored.Tuning.Compression, s.want)
		}
		got, _ := m.Tuning(ctx)
		if want := s.want.Over(DefaultCompression()); !reflect.DeepEqual(got.Compression, want) {
			t.Fatalf("%s: effective %+v", s.name, got.Compression)
		}
	}
}

func TestSameTypes(t *testing.T) {
	for _, c := range []struct {
		a, b []string
		want bool
	}{
		{[]string{"a/b", "c/d"}, []string{"c/d", "a/b"}, true},
		{[]string{"a/b", "a/b"}, []string{"a/b", "c/d"}, false},
		{[]string{"a/b"}, []string{"a/b", "c/d"}, false},
		{nil, nil, true},
	} {
		if SameTypes(c.a, c.b) != c.want {
			t.Errorf("%v %v", c.a, c.b)
		}
	}
}

func TestCompressionValidate(t *testing.T) {
	for _, c := range []EdgeCompression{
		{GzipLevel: 10},
		{BrotliLevel: 12},
		{ZstdLevel: 23},
		{MinLength: -1},
		{Types: []string{"text/html"}},
		{Types: []string{"css"}},
		{Types: []string{"Text/CSS"}},
		{Types: []string{"text/css", "text/css"}},
		{Types: []string{"text/css;"}},
	} {
		if (EdgeTuning{Compression: c}).Compression.Validate() == nil {
			t.Errorf("%+v accepted", c)
		}
	}
	if err := DefaultCompression().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestDryRunsWriteNoKeys(t *testing.T) {
	m := newImageRig(t).m
	ctx := t.Context()
	dir := filepath.Join(m.paths.Certs, defaultCertDir)
	absent := func(step string) {
		t.Helper()
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s: %s exists (%v)", step, dir, err)
		}
	}
	if _, err := m.Deploy(ctx, io.Discard, "t"); err != nil {
		t.Fatal(err)
	}
	absent("deployed with the reject default server")
	tun, err := m.Tuning(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tun.DefaultServer = DefaultStub
	if _, err := m.SetTuning(ctx, tun, Meta{Actor: "t"}, true, false); err != nil {
		t.Fatal(err)
	}
	absent("dry run")
	if _, err := m.Conf(ctx); err != nil {
		t.Fatal(err)
	}
	absent("read of the main config")
	if _, err := m.SetTuning(ctx, tun, Meta{Actor: "t"}, false, false); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"cert.pem", "key.pem"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("applied: %v", err)
		}
	}
}
