package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/components/catalog"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/tools"
)

func fakeResolver(platforms map[string][]string) resolver {
	return resolver{
		index: func(_ context.Context, image string) (*containers.ImageIndex, error) {
			p, ok := platforms[image]
			if !ok {
				return nil, errors.New("not found")
			}
			return &containers.ImageIndex{Digest: "sha256:" + strings.Repeat("c", 64), Platforms: p}, nil
		},
		sums: func(_ context.Context, s tools.Spec) (map[string]string, error) {
			if s.Version == "9.9.9" {
				return nil, errors.New("restic: asset is not listed")
			}
			return map[string]string{"amd64": strings.Repeat("d", 64), "arm64": strings.Repeat("e", 64)}, nil
		},
	}
}

func TestBuildComponents(t *testing.T) {
	both := []string{"linux/amd64", "linux/arm64"}
	r := fakeResolver(map[string][]string{
		"ghcr.io/aquasecurity/trivy:0.77.0":            both,
		"docker.io/library/postgres:18.8-alpine3.25":   both,
		"ghcr.io/aquasecurity/trivy:0.77.1":            {"linux/amd64"},
		"docker.io/library/postgres:19.1-alpine3.25":   both,
		"ghcr.io/railwayapp/railpack-frontend:v0.44.0": both,
	})
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	good := "entries:\n  - name: trivy\n    image: ghcr.io/aquasecurity/trivy:0.77.0\n    security: true\n  - name: postgres-18\n    image: docker.io/library/postgres:18.8-alpine3.25\n    min_panel: 0.1.2\n  - name: railpack\n    image: ghcr.io/railwayapp/railpack-frontend:v0.44.0\n  - name: restic\n    tool: 0.19.2\n"
	m, err := buildComponents(t.Context(), r, catalog.Known(), []byte(good), 7, now)
	if err != nil {
		t.Fatal(err)
	}
	if m.Kind != components.ManifestKind || m.Serial != 7 || len(m.Entries) != 4 {
		t.Fatalf("manifest %+v", m)
	}
	if e := m.Entries[0]; e.Version != "0.77.0" || !e.Security || e.Ref != "ghcr.io/aquasecurity/trivy:0.77.0@sha256:"+strings.Repeat("c", 64) {
		t.Fatalf("trivy %+v", e)
	}
	if e := m.Entries[1]; e.MinPanel != "0.1.2" {
		t.Fatalf("postgres-18 %+v", e)
	}
	if e := m.Entries[2]; e.Version != "0.44.0" {
		t.Fatalf("railpack %+v", e)
	}
	if e := m.Entries[3]; e.Tool == nil || e.Version != "0.19.2" || e.Tool.SHA256["arm64"] == "" {
		t.Fatalf("restic %+v", e)
	}
	for name, in := range map[string]string{
		"single arch":   "entries:\n  - name: trivy\n    image: ghcr.io/aquasecurity/trivy:0.77.1\n",
		"digest given":  "entries:\n  - name: trivy\n    image: ghcr.io/aquasecurity/trivy:0.77.0@sha256:" + strings.Repeat("a", 64) + "\n",
		"major change":  "entries:\n  - name: postgres-18\n    image: docker.io/library/postgres:19.1-alpine3.25\n",
		"other repo":    "entries:\n  - name: buildkit\n    image: ghcr.io/aquasecurity/trivy:0.77.0\n",
		"unknown":       "entries:\n  - name: nginx\n    image: ghcr.io/aquasecurity/trivy:0.77.0\n",
		"both kinds":    "entries:\n  - name: restic\n    tool: 0.19.2\n    image: ghcr.io/aquasecurity/trivy:0.77.0\n",
		"unknown tool":  "entries:\n  - name: trivy\n    tool: 0.77.0\n",
		"missing sums":  "entries:\n  - name: restic\n    tool: 9.9.9\n",
		"unknown field": "entries:\n  - name: trivy\n    image: ghcr.io/aquasecurity/trivy:0.77.0\n    secure: true\n",
		"twice":         "entries:\n  - name: restic\n    tool: 0.19.2\n  - name: restic\n    tool: 0.19.2\n",
		"empty":         "entries: []\n",
		"bad min_panel": "entries:\n  - name: trivy\n    image: ghcr.io/aquasecurity/trivy:0.77.0\n    min_panel: \"0.3\"\n",
		"dev min_panel": "entries:\n  - name: trivy\n    image: ghcr.io/aquasecurity/trivy:0.77.0\n    min_panel: 0.1.2-dev.3.gabc\n",
	} {
		_, err := buildComponents(t.Context(), r, catalog.Known(), []byte(in), 7, now)
		switch {
		case err == nil:
			t.Errorf("%s: accepted", name)
		case strings.HasSuffix(name, "min_panel") && !strings.Contains(err.Error(), "min_panel"):
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestShippedComponentListParses(t *testing.T) {
	r := resolver{
		index: func(_ context.Context, image string) (*containers.ImageIndex, error) {
			return &containers.ImageIndex{Digest: "sha256:" + strings.Repeat("c", 64), Platforms: []string{"linux/amd64", "linux/arm64"}}, nil
		},
		sums: func(context.Context, tools.Spec) (map[string]string, error) {
			return map[string]string{"amd64": strings.Repeat("d", 64), "arm64": strings.Repeat("e", 64)}, nil
		},
	}
	raw, err := os.ReadFile("../../packaging/components.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m, err := buildComponents(t.Context(), r, catalog.Known(), raw, 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Entries) != len(catalog.Known()) {
		t.Fatalf("packaging/components.yaml lists %d of %d components", len(m.Entries), len(catalog.Known()))
	}
}
