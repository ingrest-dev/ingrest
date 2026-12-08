package apps

import "github.com/ingrest-dev/ingrest/internal/components"

const (
	BuildkitImage    = "docker.io/moby/buildkit:v0.35.1@sha256:baf6138eb8c37644800c7c913fba051e840ebb9ba13eaf92d92ef9a1712d0b4c"
	RailpackFrontend = "ghcr.io/railwayapp/railpack-frontend:v0.46.0@sha256:b2641e852dd1240afe6758370deccf2c79676f19394fbacdc1a4500a61613f7a"
)

func CurrentBuildkit() string { return components.Image("buildkit", BuildkitImage) }

func CurrentRailpack() string { return components.Image("railpack", RailpackFrontend) }

func BuildkitVersion() string { return components.Tag(CurrentBuildkit()) }

func RailpackVersion() string { return components.Tag(CurrentRailpack()) }
