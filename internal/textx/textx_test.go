package textx

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCutsKeepWholeRunes(t *testing.T) {
	for _, s := range []string{"", "abc", "привет, мир", "a😀b😀c", " \tпробел  "} {
		for n := -1; n <= len(s)+1; n++ {
			c, cl, tl := Cut(s, n), Clip(s, n), Tail(s, n)
			if !utf8.ValidString(c) || !utf8.ValidString(cl) || !utf8.ValidString(tl) {
				t.Fatalf("%q at %d: invalid UTF-8 %q %q %q", s, n, c, cl, tl)
			}
			if len(c) > max(n, 0) && len(s) > n || !strings.HasPrefix(s, c) {
				t.Fatalf("Cut(%q, %d) = %q", s, n, c)
			}
			if len(tl) > max(n, 0) && len(s) > n || !strings.HasSuffix(s, tl) {
				t.Fatalf("Tail(%q, %d) = %q", s, n, tl)
			}
			trimmed := strings.TrimSpace(s)
			if len(trimmed) <= n && cl != trimmed || len(trimmed) > n && (!strings.HasSuffix(cl, "…") || !strings.HasPrefix(trimmed, strings.TrimSuffix(cl, "…"))) {
				t.Fatalf("Clip(%q, %d) = %q", s, n, cl)
			}
		}
	}
}

func TestTailWriterKeepsTheEnd(t *testing.T) {
	w := &TailWriter{Max: 8}
	_, _ = w.Write([]byte("abc"))
	if w.Cut() || w.String() != "abc" {
		t.Fatalf("short: %q %v", w.String(), w.Cut())
	}
	_, _ = w.Write([]byte("defgh"))
	if w.Cut() || w.String() != "abcdefgh" {
		t.Fatalf("full: %q %v", w.String(), w.Cut())
	}
	_, _ = w.Write([]byte("ijмир"))
	if !w.Cut() || !strings.HasSuffix(w.String(), "ijмир") || !utf8.ValidString(w.String()) || len(w.String()) > 8 {
		t.Fatalf("over: %q %v", w.String(), w.Cut())
	}
	_, _ = w.Write([]byte("\xd0"))
	if !utf8.ValidString(w.String()) {
		t.Fatalf("a split rune leaked: %q", w.String())
	}
}

func TestSHA256Hex(t *testing.T) {
	if got := SHA256Hex([]byte("abc")); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatal(got)
	}
	if got := SHA256Hex(nil); got != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatal(got)
	}
}

func TestHide(t *testing.T) {
	got := Hide("u=a b&k=a+b&p=a%20b, raw a b, empty ok", "a b", "")
	if strings.Contains(got, "a b") || strings.Contains(got, "a+b") || strings.Contains(got, "a%20b") || !strings.Contains(got, "empty ok") {
		t.Fatalf("Hide = %q", got)
	}
}

func TestHideLongestFirst(t *testing.T) {
	for _, order := range [][]string{{"abc123", "abc123xyz"}, {"abc123xyz", "abc123"}} {
		if got := Hide("key=abc123xyz short=abc123", order...); strings.Contains(got, "xyz") || strings.Contains(got, "abc") {
			t.Errorf("Hide(%v) = %q", order, got)
		}
	}
}
