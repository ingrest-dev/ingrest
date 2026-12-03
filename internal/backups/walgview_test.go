package backups

import (
	"slices"
	"strings"
	"testing"
)

func TestViewKeyStaysOutOfArgs(t *testing.T) {
	args, auth := serveViewArgs("remote:bucket/pitr", "key-1", "secret-2")
	if slices.ContainsFunc(args, func(a string) bool { return strings.Contains(a, "secret-2") || strings.Contains(a, "key-1") }) {
		t.Fatalf("credentials in the command line: %q", args)
	}
	if auth != `RCLONE_AUTH_KEY="key-1,secret-2"` {
		t.Fatalf("auth env %q", auth)
	}
}
