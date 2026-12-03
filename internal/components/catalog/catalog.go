package catalog

import (
	"strconv"

	"github.com/ingrest-dev/ingrest/internal/apps"
	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/guard"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/vulns"
)

func Known() []components.Known {
	out := []components.Known{
		{Name: "pgbouncer", Floor: postgres.PoolerImage, Instance: true},
		{Name: guard.Component, Floor: guard.Image},
		{Name: "buildkit", Floor: apps.BuildkitImage},
		{Name: "railpack", Floor: apps.RailpackFrontend},
		{Name: "trivy", Floor: vulns.TrivyImage},
		{Name: backups.Restic.Name, Floor: backups.Restic.Version, Tool: true},
		{Name: backups.Rclone.Name, Floor: backups.Rclone.Version, Tool: true},
		{Name: postgres.WalG.Name, Floor: postgres.WalG.Version, Tool: true},
	}
	for _, m := range postgres.Majors() {
		out = append(out, components.Known{Name: "postgres-" + strconv.Itoa(m), Floor: postgres.Images[m], Major: m, Instance: true})
	}
	return out
}
