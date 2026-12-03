package apps

import "github.com/ingrest-dev/ingrest/internal/components"

const (
	BuildkitImage    = "docker.io/moby/buildkit:v0.35.1@sha256:baf6138eb8c37644800c7c913fba051e840ebb9ba13eaf92d92ef9a1712d0b4c"
	RailpackFrontend = "ghcr.io/railwayapp/railpack-frontend:v0.45.0@sha256:3620d603951c274718afae19c23b6fb86cfa1b2a48b0b5e107b8c8e8d6a2ef01"
)

func CurrentBuildkit() string { return components.Image("buildkit", BuildkitImage) }

func CurrentRailpack() string { return components.Image("railpack", RailpackFrontend) }

func BuildkitVersion() string { return components.Tag(CurrentBuildkit()) }

func RailpackVersion() string { return components.Tag(CurrentRailpack()) }
