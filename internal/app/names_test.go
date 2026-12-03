package app

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestNoOldEdgeName(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), "git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		t.Skip("git ls-files:", err)
	}
	self := filepath.Join("internal", "app", "names_test.go")
	word := []byte("openresty")
	for name := range bytes.SplitSeq(bytes.TrimRight(out, "\x00"), []byte{0}) {
		if string(name) == self {
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, string(name)))
		if err != nil {
			continue
		}
		if bytes.Contains(bytes.ToLower(data), word) {
			t.Errorf("%s mentions the old edge engine", name)
		}
	}
}
