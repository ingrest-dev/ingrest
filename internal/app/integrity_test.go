package app

import (
	"testing"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

func TestImageDrift(t *testing.T) {
	const pin = "ghcr.io/ingrest-dev/edge@sha256:aaa"
	const tetra = "quay.io/cilium/tetragon:v1.5.0@sha256:bbb"
	list := []engine.SystemImage{
		{Name: "ingrest-edge", Ref: pin, ImageID: "sha256:1", Digests: []string{pin}, Known: true},
		{Name: "ingrest-tetragon", Ref: tetra, ImageID: "sha256:2", Digests: []string{"quay.io/cilium/tetragon@sha256:bbb"}, Known: true},
		{Name: "ingrest-buildkit", Ref: "moby/buildkit:v0.25.0", ImageID: "sha256:3", Known: true},
	}
	keys := func(edgeWant string) []string {
		var out []string
		for _, it := range imageDrift(list, edgeWant) {
			out = append(out, it.Key+" "+it.Args[1]+" "+it.Args[2])
		}
		return out
	}
	if got := keys(pin); len(got) != 0 {
		t.Fatalf("pinned images drift: %v", got)
	}
	list[1].Digests = []string{"quay.io/cilium/tetragon@sha256:evil"}
	if got := keys(pin); len(got) != 1 || got[0] != "integrity.image.ingrest-tetragon sha256:bbb quay.io/cilium/tetragon@sha256:evil" {
		t.Fatalf("retagged image: %v", got)
	}
	list[1].Digests = []string{"quay.io/cilium/tetragon@sha256:bbb"}
	list[0].Ref, list[0].Digests = "evil/edge@sha256:ccc", []string{"evil/edge@sha256:ccc"}
	if got := keys(pin); len(got) != 1 || got[0] != "integrity.image.ingrest-edge "+pin+" evil/edge@sha256:ccc" {
		t.Fatalf("edge recreated from another image: %v", got)
	}
	if got := keys(""); len(got) != 0 {
		t.Fatalf("a locally built edge has no recorded pin: %v", got)
	}
	list[0].Ref, list[0].Digests, list[0].Known = pin, nil, true
	if got := keys(pin); len(got) != 1 || got[0] != "integrity.image.ingrest-edge sha256:aaa sha256:1" {
		t.Fatalf("pinned ref running an image without that digest: %v", got)
	}
}
