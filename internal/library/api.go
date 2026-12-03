package library

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

type libraryAppsOut struct {
	Body struct {
		Items      []LibraryApp `json:"items"`
		Categories []string     `json:"categories"`
	}
}

type libraryCatalogsOut struct {
	Body struct {
		Items []LibraryCatalog `json:"items"`
	}
}

type libraryCatalogIn struct {
	Body LibraryCatalogInput
}

type libraryCatalogUpdateIn struct {
	ID   string `path:"id" format:"uuid"`
	Body LibraryCatalogInput
}

type libraryCatalogIDIn struct {
	ID string `path:"id" format:"uuid"`
}

type libraryCatalogOut struct {
	Body LibraryCatalog
}

type libraryLocalIn struct {
	Body struct {
		Manifest string `json:"manifest" minLength:"1" maxLength:"262144" doc:"app.yaml"`
		Replace  bool   `json:"replace,omitempty" doc:"Overwrite a local app with the same slug"`
	}
}

type libraryAppOut struct {
	Body LibraryApp
}

type librarySlugIn struct {
	Slug string `path:"slug" maxLength:"40"`
}

type libraryManifestOut struct {
	Body struct {
		Manifest string `json:"manifest"`
	}
}

type libraryInstallIn struct {
	Body LibraryInstallInput
}

type libraryPlanOut struct {
	Body LibraryPlan
}

type libraryInstallsOut struct {
	Body struct {
		Items []LibraryInstall `json:"items"`
	}
}

type libraryInstallIDIn struct {
	ID string `path:"id" format:"uuid"`
}

type libraryInstallOut struct {
	Body LibraryInstall
}

type libraryChangeIn struct {
	ID   string `path:"id" format:"uuid"`
	Mode string `query:"mode" enum:"upgrade,rollback" default:"upgrade"`
}

type libraryChangeOut struct {
	Body LibraryChange
}

type libraryRunChangeIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		Mode   string `json:"mode" enum:"upgrade,rollback"`
		Backup bool   `json:"backup,omitempty" doc:"Run the app backup set first"`
	}
}

type libraryConfigureIn struct {
	ID   string `path:"id" format:"uuid"`
	Body LibraryConfigure
}

type libraryUninstallIn struct {
	ID       string `path:"id" format:"uuid"`
	Volumes  bool   `query:"volumes" doc:"Also delete the app volumes and the stack directory with its data"`
	Database bool   `query:"database"`
	Backups  bool   `query:"backups"`
}

type libraryImportIn struct {
	Body LibraryImportInput
}

type libraryImportOut struct {
	Body LibraryImportResult
}

func auditConfigure(ctx context.Context, in LibraryConfigure) {
	if in.Domain != nil {
		audit.Detail(ctx, "domain", *in.Domain)
	}
	if in.Pooled != nil {
		audit.Detail(ctx, "pooled", *in.Pooled)
	}
	if len(in.Params) > 0 {
		audit.Detail(ctx, "params", slices.Sorted(maps.Keys(in.Params)))
	}
}

func apiErr(err error) error {
	var fe *fielderr.Error
	switch {
	case errors.Is(err, ErrNotFound):
		return api.NotFound()
	case errors.Is(err, ErrBusy):
		return api.Conflict("busy", err.Error())
	case errors.Is(err, ErrInUse):
		return api.Conflict("in_use", err.Error())
	case errors.Is(err, ErrChanged):
		return api.Conflict("changed", err.Error())
	case errors.As(err, &fe):
		return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Error())
	}
	return err
}

func Register(r *api.Registry, svc *Service, runner *jobs.Runner) {
	tag := "Library"
	handler := func(fn func(context.Context, *jobs.Run, jobParams) error) jobs.Handler {
		return func(ctx context.Context, run *jobs.Run) (any, error) {
			var p jobParams
			if err := run.Params(&p); err != nil {
				return nil, err
			}
			return nil, fn(ctx, run, p)
		}
	}
	runner.Register(jobs.Kind{Name: JobInstall, Canceled: svc.canceled, Handler: handler(func(ctx context.Context, run *jobs.Run, p jobParams) error {
		return svc.RunInstall(ctx, run, run.Actor(), p)
	})})
	runner.Register(jobs.Kind{Name: JobUpgrade, Canceled: svc.canceled, Handler: handler(func(ctx context.Context, run *jobs.Run, p jobParams) error {
		return svc.RunChange(ctx, run, run.Actor(), p)
	})})
	runner.Register(jobs.Kind{Name: JobUninstall, Canceled: svc.canceled, Handler: handler(func(ctx context.Context, run *jobs.Run, p jobParams) error {
		return svc.RunUninstall(ctx, run, run.Actor(), p)
	})})
	submit := func(ctx context.Context, kind, name string, p jobParams) (*api.Accepted, error) {
		j, err := runner.Submit(ctx, jobs.Spec{Kind: kind, Target: name, LockKey: "library:" + p.ID, Params: p, Actor: auth.ActorOf(ctx)})
		if err != nil {
			svc.restore(ctx, p, err.Error())
			return nil, err
		}
		svc.SetJob(ctx, p.ID, j.ID)
		audit.SetTarget(ctx, name)
		audit.Detail(ctx, "job", j.ID)
		return api.NewAccepted(j.ID, string(jobs.StatusQueued)), nil
	}

	api.Register(r, api.Op{
		ID: "listLibraryApps", Method: http.MethodGet, Path: "/library/apps", Tag: tag, Scope: "library:read", ReadOnly: true,
		Summary:     "List library apps",
		Description: "Apps of the built-in catalog, synced git catalogs and local apps, with their parameter schemas.",
	}, func(ctx context.Context, _ *struct{}) (*libraryAppsOut, error) {
		items, err := svc.Apps(ctx)
		if err != nil {
			return nil, err
		}
		out := &libraryAppsOut{}
		out.Body.Items, out.Body.Categories = items, Categories
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listLibraryCatalogs", Method: http.MethodGet, Path: "/library/catalogs", Tag: tag, Scope: "library:read", ReadOnly: true,
		Summary: "List app catalogs",
	}, func(ctx context.Context, _ *struct{}) (*libraryCatalogsOut, error) {
		items, err := svc.Catalogs(ctx)
		if err != nil {
			return nil, err
		}
		out := &libraryCatalogsOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "createLibraryCatalog", Method: http.MethodPost, Path: "/library/catalogs", Tag: tag, Scope: "library:write", Sudo: true, Status: http.StatusCreated,
		Summary:     "Add a git catalog",
		Description: "Adds a public git repository with index.json signed by minisign. Sync it to load the apps.",
	}, func(ctx context.Context, in *libraryCatalogIn) (*libraryCatalogOut, error) {
		c, err := svc.CreateCatalog(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, c.Name)
		return &libraryCatalogOut{Body: *c}, nil
	})

	api.Register(r, api.Op{
		ID: "updateLibraryCatalog", Method: http.MethodPut, Path: "/library/catalogs/{id}", Tag: tag, Scope: "library:write", Sudo: true, Idempotent: true,
		Summary: "Update a git catalog", Description: "Changing the URL, branch or key drops the synced apps until the next sync.",
	}, func(ctx context.Context, in *libraryCatalogUpdateIn) (*libraryCatalogOut, error) {
		c, err := svc.UpdateCatalog(ctx, in.ID, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, c.Name)
		return &libraryCatalogOut{Body: *c}, nil
	})

	api.Register(r, api.Op{
		ID: "syncLibraryCatalog", Method: http.MethodPost, Path: "/library/catalogs/{id}/sync", Tag: tag, Scope: "library:write", External: true,
		Summary:     "Sync a git catalog",
		Description: "Clones the repository, verifies the index signature and the sha256 of every app.yaml and replaces the catalog apps. A failure keeps the previous apps and is reported in error.",
	}, func(ctx context.Context, in *libraryCatalogIDIn) (*libraryCatalogOut, error) {
		c, err := svc.SyncCatalog(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, c.Name)
		audit.Detail(ctx, "error", c.Error)
		return &libraryCatalogOut{Body: *c}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteLibraryCatalog", Method: http.MethodDelete, Path: "/library/catalogs/{id}", Tag: tag, Scope: "library:write", Sudo: true, Destructive: true, Status: http.StatusNoContent,
		Summary: "Remove a git catalog", Description: "Installed apps keep running and keep their manifests.",
	}, func(ctx context.Context, in *libraryCatalogIDIn) (*struct{}, error) {
		name, err := svc.DeleteCatalog(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, name)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "saveLibraryLocalApp", Method: http.MethodPost, Path: "/library/local", Tag: tag, Scope: "library:write", Sudo: true, Destructive: true,
		Summary:     "Save a local app",
		Description: "Validates app.yaml and stores it in the local catalog. Local apps may use images without digests.",
	}, func(ctx context.Context, in *libraryLocalIn) (*libraryAppOut, error) {
		a, err := svc.SaveLocalApp(ctx, in.Body.Manifest, in.Body.Replace)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, a.Manifest.Slug)
		return &libraryAppOut{Body: *a}, nil
	})

	api.Register(r, api.Op{
		ID: "getLibraryLocalApp", Method: http.MethodGet, Path: "/library/local/{slug}", Tag: tag, Scope: "library:read", ReadOnly: true,
		Summary: "Read a local app.yaml",
	}, func(ctx context.Context, in *librarySlugIn) (*libraryManifestOut, error) {
		raw, err := svc.LocalManifest(ctx, in.Slug)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &libraryManifestOut{}
		out.Body.Manifest = raw
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "deleteLibraryLocalApp", Method: http.MethodDelete, Path: "/library/local/{slug}", Tag: tag, Scope: "library:write", Sudo: true, Destructive: true, Status: http.StatusNoContent,
		Summary: "Delete a local app",
	}, func(ctx context.Context, in *librarySlugIn) (*struct{}, error) {
		if err := svc.DeleteLocalApp(ctx, in.Slug); err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, in.Slug)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "importLibraryApp", Method: http.MethodPost, Path: "/library/import", Tag: tag, Scope: "library:write", ReadOnly: true,
		Summary:     "Convert compose or a Dokploy template to app.yaml",
		Description: "Publishes the web service on 127.0.0.1:${INGREST_PORT}, turns host paths into volumes and variables into parameters. Nothing is saved.",
	}, func(ctx context.Context, in *libraryImportIn) (*libraryImportOut, error) {
		res, err := svc.Import(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &libraryImportOut{Body: *res}, nil
	})

	api.Register(r, api.Op{
		ID: "planLibraryInstall", Method: http.MethodPost, Path: "/library/plan", Tag: tag, Scope: "library:write", ReadOnly: true,
		Summary:     "Preview an app install",
		Description: "Validates the parameters and returns the steps, the compose file and the generated .env with secrets masked.",
	}, func(ctx context.Context, in *libraryInstallIn) (*libraryPlanOut, error) {
		p, err := svc.Plan(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &libraryPlanOut{Body: *p}, nil
	})

	api.Register(r, api.Op{
		ID: "installLibraryApp", Method: http.MethodPost, Path: "/library/installs", Tag: tag, Scope: "library:write", Sudo: true, Status: http.StatusAccepted, Destructive: true, External: true,
		Summary:     "Install an app",
		Description: "Creates the database, the stack, the site, the Shield mode and the backup set as a job. A failure removes what was created.",
	}, func(ctx context.Context, in *libraryInstallIn) (*api.Accepted, error) {
		name, p, err := svc.Install(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "app", in.Body.Catalog+"/"+in.Body.Slug)
		return submit(ctx, JobInstall, name, p)
	})

	api.Register(r, api.Op{
		ID: "listLibraryInstalls", Method: http.MethodGet, Path: "/library/installs", Tag: tag, Scope: "library:read", ReadOnly: true,
		Summary: "List installed apps",
	}, func(ctx context.Context, _ *struct{}) (*libraryInstallsOut, error) {
		items, err := svc.Installs(ctx)
		if err != nil {
			return nil, err
		}
		out := &libraryInstallsOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getLibraryInstall", Method: http.MethodGet, Path: "/library/installs/{id}", Tag: tag, Scope: "library:read", ReadOnly: true,
		Summary: "Get an installed app",
	}, func(ctx context.Context, in *libraryInstallIDIn) (*libraryInstallOut, error) {
		v, err := svc.Installed(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &libraryInstallOut{Body: *v}, nil
	})

	api.Register(r, api.Op{
		ID: "planLibraryChange", Method: http.MethodGet, Path: "/library/installs/{id}/change", Tag: tag, Scope: "library:write", ReadOnly: true, Sudo: true,
		Summary:     "Preview an upgrade or rollback",
		Description: "Returns the stack diff between the running version and the catalog version (upgrade) or the previous version (rollback).",
	}, func(ctx context.Context, in *libraryChangeIn) (*libraryChangeOut, error) {
		c, err := svc.Change(ctx, in.ID, in.Mode, nil)
		if err != nil {
			return nil, apiErr(err)
		}
		return &libraryChangeOut{Body: *c}, nil
	})

	api.Register(r, api.Op{
		ID: "changeLibraryInstall", Method: http.MethodPost, Path: "/library/installs/{id}/change", Tag: tag, Scope: "library:write", Sudo: true, Status: http.StatusAccepted, Destructive: true, External: true,
		Summary:     "Upgrade or roll back an app",
		Description: "Runs the pre-upgrade hook and optionally the backup set, writes the new stack files and applies them. A failed apply restores the previous files.",
	}, func(ctx context.Context, in *libraryRunChangeIn) (*api.Accepted, error) {
		name, p, err := svc.PrepareChange(ctx, in.ID, in.Body.Mode, nil, in.Body.Backup)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "mode", in.Body.Mode)
		return submit(ctx, JobUpgrade, name, p)
	})

	api.Register(r, api.Op{
		ID: "planLibraryConfigure", Method: http.MethodPost, Path: "/library/installs/{id}/configure/plan", Tag: tag, Scope: "library:write", ReadOnly: true, Sudo: true,
		Summary: "Preview a parameter or domain change",
	}, func(ctx context.Context, in *libraryConfigureIn) (*libraryChangeOut, error) {
		c, err := svc.Change(ctx, in.ID, "configure", &in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &libraryChangeOut{Body: *c}, nil
	})

	api.Register(r, api.Op{
		ID: "configureLibraryInstall", Method: http.MethodPost, Path: "/library/installs/{id}/configure", Tag: tag, Scope: "library:write", Sudo: true, Status: http.StatusAccepted, Destructive: true, External: true,
		Summary:     "Change app parameters or domain",
		Description: "Re-renders .env, applies the stack and moves the site to the new domain; an empty domain removes the site.",
	}, func(ctx context.Context, in *libraryConfigureIn) (*api.Accepted, error) {
		name, p, err := svc.PrepareChange(ctx, in.ID, "configure", &in.Body, false)
		if err != nil {
			return nil, apiErr(err)
		}
		auditConfigure(ctx, in.Body)
		return submit(ctx, JobUpgrade, name, p)
	})

	api.Register(r, api.Op{
		ID: "uninstallLibraryApp", Method: http.MethodDelete, Path: "/library/installs/{id}", Tag: tag, Scope: "library:write", Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary:     "Uninstall an app",
		Description: "Removes the site and the compose project; volumes with the stack directory, the database and the backup set only when asked. A removal that fails keeps the app as failed with what is left; uninstall again to finish.",
	}, func(ctx context.Context, in *libraryUninstallIn) (*api.Accepted, error) {
		name, p, err := svc.PrepareUninstall(ctx, in.ID, LibraryUninstall{Volumes: in.Volumes, Database: in.Database, Backups: in.Backups})
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "volumes", in.Volumes)
		audit.Detail(ctx, "database", in.Database)
		audit.Detail(ctx, "backups", in.Backups)
		return submit(ctx, JobUninstall, name, p)
	})
}
