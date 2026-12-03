package version

import (
	"strconv"
	"time"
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

const UpdateURL = "https://github.com/ingrest-dev/ingrest/releases/download/channels"

var EdgeKey = ""

const EdgeURL = "https://github.com/ingrest-dev/edge/releases/download/channels"

const RepoURL = "https://github.com/ingrest-dev/ingrest"
