package migrate

import (
	"context"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

type keysIn struct {
	Body struct {
		Keys   string `json:"keys" minLength:"1" maxLength:"262144" doc:"Same keys text as for inspectPanelRestore"`
		Access string `json:"access,omitempty" maxLength:"1048576" doc:"Same storage access text as for inspectPanelRestore"`
	}
}

type inventoryOut struct {
	Body MigrateInventory
}

type importIn struct {
	Body MigrateImportInput
}

func apiErr(err error) error { return backups.APIError(err) }

func registerJobs(runner *jobs.Runner, svc *Service) {
	runner.Register(jobs.Kind{Name: JobImport, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p ImportParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		res, err := svc.Run(ctx, run, run.ID(), run.Actor(), p)
		if res == nil {
			return nil, err
		}
		return res, err
	}})
}

func Register(r *api.Registry, svc *Service, runner *jobs.Runner) {
	registerJobs(runner, svc)
	op := func(id, path string) api.Op {
		return api.Op{ID: id, Method: http.MethodPost, Path: path, Tag: "Backups", Scope: "backups:write", Sudo: true, SessionOnly: true, NoMCP: true, External: true, MaxBody: 4 << 20}
	}

	o := op("getMigrationInventory", "/backups/migrate/inventory")
	o.Summary = "What a prepared move brings here"
	o.Description = "Reads the stage prepared by stagePanelRestore with purpose import: sites with their certificates, what blocks each one and which sets in the keys hold its folder. Nothing changes."
	o.ReadOnly = true
	api.Register(r, o, func(ctx context.Context, in *keysIn) (*inventoryOut, error) {
		if err := backups.LocalOnly(ctx); err != nil {
			return nil, err
		}
		inv, err := svc.Inventory(ctx, in.Body.Keys, in.Body.Access)
		if err != nil {
			return nil, apiErr(err)
		}
		return &inventoryOut{Body: *inv}, nil
	})

	o = op("importMigration", "/backups/migrate/import")
	o.Summary = "Move sites here from the prepared stage (job)"
	o.Description = "Brings the chosen sites, their certificates and DNS credentials here, restores each site folder from the chosen snapshot first and keeps the Shield mode and WAF profile of each site. Objects that moved already are skipped; nothing is deleted when a step fails."
	o.Destructive, o.Status = true, http.StatusAccepted
	api.Register(r, o, func(ctx context.Context, in *importIn) (*api.Accepted, error) {
		if err := backups.LocalOnly(ctx); err != nil {
			return nil, err
		}
		id, err := svc.Import(ctx, in.Body, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "stage", in.Body.Stage)
		audit.Detail(ctx, "sites", len(in.Body.Sites))
		audit.Detail(ctx, "job", id)
		return api.NewAccepted(id, string(jobs.StatusQueued)), nil
	})
}
