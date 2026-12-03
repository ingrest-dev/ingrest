package cli

import (
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/maint"
)

func TestRotateUnitKeepsSavedLimits(t *testing.T) {
	w := &webEdge{socket: "/run/docker.sock", logs: maint.WebLogSettings{MaxSizeMB: 10, Keep: 365, KeepMB: 30}}
	w.paths.Logs = "/opt/ingrest/edge/logs"
	unit := rotateUnit("/opt/ingrest/edge/bin/ingrest", w)
	if !strings.Contains(unit, "--max-mb 10 --keep 365 --keep-mb 30\n") {
		t.Fatal(unit)
	}
}
