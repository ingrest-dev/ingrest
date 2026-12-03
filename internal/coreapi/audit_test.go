package coreapi

import "testing"

func TestCSVCell(t *testing.T) {
	for in, want := range map[string]string{
		"=HYPERLINK(\"x\")": "'=HYPERLINK(\"x\")",
		"+1":                "'+1",
		"-2":                "'-2",
		"@a":                "'@a",
		"admin":             "admin",
		"":                  "",
	} {
		if got := cell(in); got != want {
			t.Fatalf("cell(%q) = %q", in, got)
		}
	}
}
