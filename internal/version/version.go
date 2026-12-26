package version

import (
	"strconv"
	"time"

	"github.com/ingrest-dev/ingrest/internal/upstream"
)

var Version = "dev"

var Built = ""

func BuiltAt() time.Time {
	n, err := strconv.ParseInt(Built, 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(n, 0).UTC()
}

var UpdateKey = ""

const UpdateURL = upstream.PanelChannels

var EdgeKey = ""

const EdgeURL = upstream.EdgeChannels

const RepoURL = upstream.PanelRepo
