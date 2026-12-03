package engine

import "testing"

func TestDigestRefMatchesDockerHubShortNames(t *testing.T) {
	const d = "sha256:baf6138eb8c37644800c7c913fba051e840ebb9ba13eaf92d92ef9a1712d0b4c"
	for _, c := range []struct {
		ref     string
		digests []string
		ok      bool
	}{
		{"docker.io/moby/buildkit:v0.35.1@" + d, []string{"moby/buildkit@" + d}, true},
		{"docker.io/library/postgres:18.7-alpine3.24@" + d, []string{"postgres@" + d}, true},
		{"ghcr.io/aquasecurity/trivy:0.76.2@" + d, []string{"ghcr.io/aquasecurity/trivy@" + d}, true},
		{"docker.io/moby/buildkit:v0.35.1@" + d, []string{"moby/buildkit@sha256:aa"}, false},
		{"docker.io/moby/buildkit:v0.35.1@" + d, []string{"evil/buildkit@" + d}, false},
		{"docker.io/moby/buildkit:v0.35.1", []string{"moby/buildkit@" + d}, true},
	} {
		if _, err := DigestRef(c.ref, c.digests); (err == nil) != c.ok {
			t.Errorf("DigestRef(%s, %v) = %v", c.ref, c.digests, err)
		}
	}
}
