package upstream

const (
	DockerHubRegistry = "registry-1.docker.io"

	EdgeRepo = "ghcr.io/ingrest-dev/edge"

	Buildkit   = "docker.io/moby/buildkit:v0.35.2@sha256:806a47f64ca083ba5729962932a9a5221cce2caf09948e20e671161835091f0c"
	Railpack   = "ghcr.io/railwayapp/railpack-frontend:v0.46.2@sha256:89ecf01c32063c9b554e775e6dd47e35bc27f8645edb00350d6ed1caf0585a0a"
	Node       = "node:26.15.1-alpine"
	Trivy      = "ghcr.io/aquasecurity/trivy:0.77.0@sha256:6c905f47039ccead7e05e9c452b9a880e02d5a410d7eb6b70fa71fd9f7f54a36"
	Tetragon   = "quay.io/cilium/tetragon:v1.8.0@sha256:5ed9088a1582131d71b06c98e0d549a37a71ae63ab13aabefc7a47553c822a9d"
	Pgbouncer  = "ghcr.io/cloudnative-pg/pgbouncer:1.26.2-202612211230-trixie@sha256:8de393efefa500815547af9008474a8af5ae7b1d50ef2197a027443c345d7b28"
	Postgres18 = "docker.io/library/postgres:18.7-alpine3.25@sha256:8b91ad9fee480dd9c050dd82285299bd6922db2a7cf19afb00fdb936ec561ce5"
	Postgres19 = "docker.io/library/postgres:19.0-alpine3.25@sha256:6b82e2d3451fb17269ec8993e3aaad8e02f8d729c8c207a0a3cb83a3e938b6b8"
)

var TrivyDB = []string{"ghcr.io/aquasecurity/trivy-db:2", "mirror.gcr.io/aquasec/trivy-db:2"}
