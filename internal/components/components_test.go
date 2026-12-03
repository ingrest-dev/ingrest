package components

import "testing"

type fake struct {
	images map[string]string
	tools  map[string]Tool
}

func (f fake) Image(n string) (string, bool) { r, ok := f.images[n]; return r, ok }
func (f fake) Tool(n string) (Tool, bool)    { t, ok := f.tools[n]; return t, ok }

func TestResolverNeverGoesBelowTheFloor(t *testing.T) {
	const floor = "docker.io/library/postgres:18.7-alpine3.24@sha256:aa"
	tool := Tool{Version: "0.19.1", SHA256: map[string]string{"amd64": "x"}}
	t.Cleanup(func() { Use(nil) })
	steps := []struct {
		name  string
		r     Resolver
		image string
		tool  string
	}{
		{"no resolver", nil, floor, "0.19.1"},
		{"nothing applied", fake{}, floor, "0.19.1"},
		{"newer applied", fake{images: map[string]string{"postgres-18": "docker.io/library/postgres:18.8-alpine3.24@sha256:bb"}, tools: map[string]Tool{"restic": {Version: "0.19.2", SHA256: map[string]string{"amd64": "y"}}}}, "docker.io/library/postgres:18.8-alpine3.24@sha256:bb", "0.19.2"},
		{"older applied after a DB rollback", fake{images: map[string]string{"postgres-18": "docker.io/library/postgres:18.6-alpine3.24@sha256:cc"}, tools: map[string]Tool{"restic": {Version: "0.18.0", SHA256: map[string]string{"amd64": "z"}}}}, floor, "0.19.1"},
		{"tool without sums", fake{tools: map[string]Tool{"restic": {Version: "0.20.0"}}}, floor, "0.19.1"},
		{"rebuild of the same version", fake{images: map[string]string{"postgres-18": "docker.io/library/postgres:18.7-alpine3.24@sha256:dd"}}, "docker.io/library/postgres:18.7-alpine3.24@sha256:dd", "0.19.1"},
		{"unparsable applied", fake{images: map[string]string{"postgres-18": "docker.io/library/postgres:latest"}}, floor, "0.19.1"},
		{"resolver removed", nil, floor, "0.19.1"},
	}
	for _, s := range steps {
		Use(s.r)
		if got := Image("postgres-18", floor); got != s.image {
			t.Errorf("%s: image %s", s.name, got)
		}
		if got := ToolPin("restic", tool); got.Version != s.tool || len(got.SHA256) != 1 {
			t.Errorf("%s: tool %+v", s.name, got)
		}
	}
	if tool.SHA256["amd64"] != "x" {
		t.Fatal("floor sums changed")
	}
}

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"18.8", "18.7", true},
		{"18.7", "18.7", false},
		{"1.26.2", "1.26.1", true},
		{"0.35", "0.35.0", false},
		{"v1.8.1", "1.8.0", true},
		{"1.10.0", "1.9.9", true},
		{"", "1.0", false},
		{"1.0", "", false},
		{"x", "1.0", false},
	} {
		if Newer(c.a, c.b) != c.want {
			t.Errorf("Newer(%q, %q) != %v", c.a, c.b, c.want)
		}
	}
	const pool = "ghcr.io/cloudnative-pg/pgbouncer:1.26.1-202611121015-trixie@sha256:aa"
	for _, c := range []struct {
		running, want string
		out           bool
	}{
		{pool, pool, false},
		{"ghcr.io/cloudnative-pg/pgbouncer:1.26.1-202611121015-trixie@sha256:bb", pool, true},
		{"ghcr.io/cloudnative-pg/pgbouncer:1.26.1-202611121015-trixie", pool, true},
		{pool, "ghcr.io/cloudnative-pg/pgbouncer:1.26.1-202611121015-trixie", false},
		{"ghcr.io/cloudnative-pg/pgbouncer:1.26.0-202610010000-trixie@sha256:cc", pool, true},
		{"ghcr.io/cloudnative-pg/pgbouncer:1.26.1-202612010000-trixie@sha256:dd", pool, false},
		{"", pool, true},
		{"edoburu/pgbouncer:latest", pool, true},
	} {
		if Outdated(c.running, c.want) != c.out {
			t.Errorf("Outdated(%q) != %v", c.running, c.out)
		}
	}
	if Version("ghcr.io/cloudnative-pg/pgbouncer:1.26.1-202611121015-trixie@sha256:6c") != "1.26.1" || Version("quay.io/cilium/tetragon:v1.8.0@sha256:5e") != "1.8.0" {
		t.Fatal("version")
	}
}

func TestImageTakesANewerBuild(t *testing.T) {
	const floor = "ghcr.io/cloudnative-pg/pgbouncer:1.26.1-202611121015-trixie@sha256:aa"
	const rebuilt = "ghcr.io/cloudnative-pg/pgbouncer:1.26.1-202612010000-trixie@sha256:bb"
	t.Cleanup(func() { Use(nil) })
	Use(fake{images: map[string]string{"pgbouncer": rebuilt}})
	if Image("pgbouncer", floor) != rebuilt {
		t.Fatal("newer build ignored")
	}
	Use(fake{images: map[string]string{"pgbouncer": floor}})
	if Image("pgbouncer", rebuilt) != rebuilt {
		t.Fatal("older build taken")
	}
}
