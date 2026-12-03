package engine

import "testing"

func TestRunsPinned(t *testing.T) {
	const d = "sha256:3f12aa"
	for _, c := range []struct {
		si   SystemImage
		want bool
	}{
		{SystemImage{Ref: "ghcr.io/ingrest-dev/edge@" + d, Digests: []string{"ghcr.io/ingrest-dev/edge@" + d}, Known: true}, true},
		{SystemImage{Ref: "quay.io/cilium/tetragon:v1.5.0@" + d, Digests: []string{"quay.io/cilium/tetragon@" + d}, Known: true}, true},
		{SystemImage{Ref: "ghcr.io/ingrest-dev/edge@" + d, Digests: []string{"ghcr.io/ingrest-dev/edge@sha256:bad"}, Known: true}, false},
		{SystemImage{Ref: "ghcr.io/ingrest-dev/edge@" + d, Known: true}, false},
		{SystemImage{Ref: "ghcr.io/ingrest-dev/edge@" + d}, true},
		{SystemImage{Ref: "localhost/ingrest/edge:abc", Known: true}, true},
		{SystemImage{Ref: "sha256:0123", Known: true}, true},
	} {
		if got := RunsPinned(c.si); got != c.want {
			t.Fatalf("%+v: %v", c.si, got)
		}
	}
}
