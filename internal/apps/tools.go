package apps

import "github.com/ingrest-dev/ingrest/internal/components"

const (
	BuildkitImage    = "docker.io/moby/buildkit:v0.35.2@sha256:806a47f64ca083ba5729962932a9a5221cce2caf09948e20e671161835091f0c"
	RailpackFrontend = "ghcr.io/railwayapp/railpack-frontend:v0.46.1@sha256:b496b103f716c43992c61bb525411f505942136811c336b30329421a038a59ef"
)

func CurrentBuildkit() string { return components.Image("buildkit", BuildkitImage) }

func CurrentRailpack() string { return components.Image("railpack", RailpackFrontend) }

func BuildkitVersion() string { return components.Tag(CurrentBuildkit()) }

func RailpackVersion() string { return components.Tag(CurrentRailpack()) }
