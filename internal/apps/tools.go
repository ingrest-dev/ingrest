package apps

import (
	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/upstream"
)

const (
	BuildkitImage    = upstream.Buildkit
	RailpackFrontend = upstream.Railpack
)

func CurrentBuildkit() string { return components.Image("buildkit", BuildkitImage) }

func CurrentRailpack() string { return components.Image("railpack", RailpackFrontend) }

func BuildkitVersion() string { return components.Tag(CurrentBuildkit()) }

func RailpackVersion() string { return components.Tag(CurrentRailpack()) }
