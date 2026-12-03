package secrets

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSealOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "master.key")
	if err := GenerateKey(path); err != nil {
		t.Fatal(err)
	}
	box, err := LoadKey(path)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := box.Seal([]byte("token"), "dns:1")
	if err != nil {
		t.Fatal(err)
	}
	pt, err := box.Open(ct, "dns:1")
	if err != nil || !bytes.Equal(pt, []byte("token")) {
		t.Fatalf("open: %q %v", pt, err)
	}
	if _, err := box.Open(ct, "dns:2"); err == nil {
		t.Fatal("expected context mismatch error")
	}
	ct[len(ct)-1] ^= 1
	if _, err := box.Open(ct, "dns:1"); err == nil {
		t.Fatal("expected tamper error")
	}
	if err := GenerateKey(path); err == nil {
		t.Fatal("expected refusal to overwrite key")
	}
}

func TestLoadKeyRejectsOpenPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "master.key")
	if err := os.WriteFile(path, make([]byte, KeySize), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadKey(path); err == nil {
		t.Fatal("expected permission error")
	}
}

func TestOpenEmptyPlaintext(t *testing.T) {
	box, err := New(make([]byte, KeySize))
	if err != nil {
		t.Fatal(err)
	}
	ct, err := box.Seal(nil, "ctx")
	if err != nil {
		t.Fatal(err)
	}
	pt, err := box.Open(ct, "ctx")
	if err != nil || len(pt) != 0 {
		t.Fatalf("open: %q %v", pt, err)
	}
}

func TestOpenTruncatedCiphertext(t *testing.T) {
	box, err := New(make([]byte, KeySize))
	if err != nil {
		t.Fatal(err)
	}
	ct, err := box.Seal(nil, "ctx")
	if err != nil {
		t.Fatal(err)
	}
	for n := range len(ct) {
		if _, err := box.Open(ct[:n:n], "ctx"); !errors.Is(err, ErrDecrypt) {
			t.Fatalf("%d bytes: %v", n, err)
		}
	}
}

func TestSealedLists(t *testing.T) {
	b, err := New(make([]byte, KeySize))
	if err != nil {
		t.Fatal(err)
	}
	type kv struct{ K, V string }
	if raw, err := SealList[kv](b, nil, "env:a"); raw != nil || err != nil {
		t.Fatalf("empty list sealed to %v %v", raw, err)
	}
	if out, err := OpenList[kv](b, nil, "env:a"); out != nil || err != nil {
		t.Fatalf("empty value opened to %v %v", out, err)
	}
	in := []kv{{"A", "1"}, {"B", "секрет"}}
	raw, err := SealList(b, in, "env:a")
	if err != nil {
		t.Fatal(err)
	}
	out, err := OpenList[kv](b, raw, "env:a")
	if err != nil || len(out) != 2 || out[1] != in[1] {
		t.Fatalf("round trip %v %v", out, err)
	}
	if _, err := OpenList[kv](b, raw, "env:b"); err == nil {
		t.Fatal("a list sealed for one record opened for another")
	}
}
