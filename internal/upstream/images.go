package upstream

const (
	DockerHubRegistry = "registry-1.docker.io"

	EdgeRepo = "ghcr.io/ingrest-dev/edge"

	Buildkit   = "docker.io/moby/buildkit:v0.35.2@sha256:806a47f64ca083ba5729962932a9a5221cce2caf09948e20e671161835091f0c"
	Railpack   = "ghcr.io/railwayapp/railpack-frontend:v0.46.1@sha256:b496b103f716c43992c61bb525411f505942136811c336b30329421a038a59ef"
	Node       = "node:26.14.0-alpine"
	Trivy      = "ghcr.io/aquasecurity/trivy:0.77.0@sha256:6c905f47039ccead7e05e9c452b9a880e02d5a410d7eb6b70fa71fd9f7f54a36"
	Tetragon   = "quay.io/cilium/tetragon:v1.8.0@sha256:5ed9088a1582131d71b06c98e0d549a37a71ae63ab13aabefc7a47553c822a9d"
	Pgbouncer  = "ghcr.io/cloudnative-pg/pgbouncer:1.26.2-202612161030-trixie@sha256:8f0205cc5aa3d5ee98a28183f41459a4d47cf83c7fa1a9b93ee19734d5c3e18d"
	Postgres18 = "docker.io/library/postgres:18.7-alpine3.25@sha256:5a7b763f3942d5a6fb42d1d966db8b86de69dfb6ebe7a95670231bc110622a9d"
	Postgres19 = "docker.io/library/postgres:19.0-alpine3.25@sha256:c11abae8b93955fd349fc6aa13cb13b950b8dd7a9317ed11d48f87446a2e641b"
)

var TrivyDB = []string{"ghcr.io/aquasecurity/trivy-db:2", "mirror.gcr.io/aquasec/trivy-db:2"}
