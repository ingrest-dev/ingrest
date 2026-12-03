package auth

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPasswordHash(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	ok, err := VerifyPassword(h, "correct horse battery")
	if err != nil || !ok {
		t.Fatalf("verify: %v %v", ok, err)
	}
	ok, _ = VerifyPassword(h, "wrong horse battery")
	if ok {
		t.Fatal("wrong password accepted")
	}
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("short password accepted")
	}
}

func TestPasswordLengthBounds(t *testing.T) {
	cases := []struct {
		pw string
		ok bool
	}{
		{strings.Repeat("a", MinPasswordLength-1), false},
		{strings.Repeat("a", MinPasswordLength), true},
		{strings.Repeat("a", MaxPasswordLength), true},
		{strings.Repeat("a", MaxPasswordLength+1), false},
		{strings.Repeat("\U0001F511", MaxPasswordLength), true},
		{strings.Repeat("\u043f", MinPasswordLength-1), false},
	}
	for _, c := range cases {
		if err := ValidatePassword(c.pw); (err == nil) != c.ok {
			t.Errorf("%d runes, %d bytes: %v", utf8.RuneCountInString(c.pw), len(c.pw), err)
		}
	}
}

func TestVerifyLongestPassword(t *testing.T) {
	pw := strings.Repeat("\U0001F511", MaxPasswordLength)
	h, err := HashPassword(pw)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := VerifyPassword(h, pw); err != nil || !ok {
		t.Fatalf("longest valid password refused: %v %v", ok, err)
	}
}
