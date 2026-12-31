package postgres

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/updlog"
)

type pgIDIn struct {
	ID string `path:"id" format:"uuid"`
}

type pgRoleIn struct {
	ID   string `path:"id" format:"uuid"`
	Role string `path:"role" maxLength:"63"`
}

type pgInstanceOut struct {
	Body PgInstance
}

type pgListOut struct {
	Body struct {
		Items        []PgInstance `json:"items"`
		Majors       []int        `json:"majors"`
		DefaultMajor int          `json:"default_major"`
		Versions     []string     `json:"versions" doc:"Pinned server versions, one per major"`
		Extensions   []string     `json:"extensions" doc:"Extensions offered when creating a database"`
		Runtimes     []string     `json:"runtimes" doc:"Container runtimes available for managed instances"`
	}
}

type pgCreateIn struct {
	Body PgCreateInput
}

type pgCreateOut struct {
	Body struct {
		Instance PgInstance `json:"instance"`
		JobID    string     `json:"job_id"`
	}
}

type pgConnectIn struct {
	Body PgConnectInput
}

type pgUpdateIn struct {
	ID   string `path:"id" format:"uuid"`
	Body PgConnectInput
}

type pgDeleteIn struct {
	ID     string `path:"id" format:"uuid"`
	Volume bool   `query:"volume" doc:"Managed: also remove the data volume"`
}

type pgActionIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		Action string `json:"action" enum:"start,stop,restart"`
	}
}

type pgConnectionIn struct {
	ID       string `path:"id" format:"uuid"`
	Database string `query:"database" maxLength:"63"`
	Role     string `query:"role" maxLength:"63"`
}

type pgConnectionOut struct {
	Body struct {
		Endpoints []PgEndpoint `json:"endpoints"`
	}
}

type pgPasswordOut struct {
	Body struct {
		Password  string     `json:"password"`
		RotatedAt *time.Time `json:"rotated_at,omitempty"`
	}
}

type pgRotateOut struct {
	Body struct {
		Password  string         `json:"password"`
		RotatedAt *time.Time     `json:"rotated_at,omitempty"`
		Updates   []PgLinkUpdate `json:"updates" doc:"Linked apps restarted with the new password, each as a job"`
	}
}

type pgHbaOut struct {
	Body *PgHba
}

type pgHbaIn struct {
	ID   string `path:"id" format:"uuid"`
	Body PgHbaInput
}

type pgLinksOut struct {
	Body struct {
		Items []PgLink `json:"items"`
	}
}

type pgDatabasesOut struct {
	Body struct {
		Items []PgDatabase `json:"items"`
	}
}

type pgCreateDBIn struct {
	ID   string `path:"id" format:"uuid"`
	Body PgDatabaseInput
}

type pgCredsOut struct {
	Body PgCredentials
}

type pgDropIn struct {
	ID       string `path:"id" format:"uuid"`
	Database string `path:"database" maxLength:"63"`
	Dump     bool   `query:"dump" doc:"Take a final custom-format dump first; kept for 30 days"`
}

type pgCloneIn struct {
	ID       string `path:"id" format:"uuid"`
	Database string `path:"database" maxLength:"63"`
	Body     struct {
		Name string `json:"name" minLength:"1" maxLength:"63"`
	}
}

type pgExtensionsIn struct {
	ID       string `path:"id" format:"uuid"`
	Database string `query:"database" maxLength:"63"`
}

type pgExtensionsOut struct {
	Body struct {
		Items []PgExtension `json:"items"`
	}
}

type pgSetExtensionIn struct {
	ID       string `path:"id" format:"uuid"`
	Database string `path:"database" maxLength:"63"`
	Name     string `path:"name" maxLength:"63"`
	Body     struct {
		Enabled bool `json:"enabled"`
	}
}

type pgRolesOut struct {
	Body struct {
		Items []PgRole `json:"items"`
	}
}

type pgCreateRoleIn struct {
	ID   string `path:"id" format:"uuid"`
	Body PgRoleInput
}

type pgUpdateRoleIn struct {
	ID   string `path:"id" format:"uuid"`
	Role string `path:"role" maxLength:"63"`
	Body PgRoleUpdate
}

type pgActivityOut struct {
	Body struct {
		Items []PgActivity `json:"items"`
	}
}

type pgSignalIn struct {
	ID     string `path:"id" format:"uuid"`
	PID    int    `path:"pid"`
	Signal string `path:"signal" enum:"cancel,terminate"`
}

type pgSignalOut struct {
	Body struct {
		OK bool `json:"ok" doc:"false when the backend was already gone"`
	}
}

type pgSettingsOut struct {
	Body SettingsResult
}

type pgApplyIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		Values map[string]string `json:"values" doc:"Setting name to value; DEFAULT resets it"`
	}
}

type pgApplyOut struct {
	Body ApplyResult
}

type pgConfigOut struct {
	Body PgConfig
}

type pgConfigIn struct {
	DryRun bool   `query:"dry_run" doc:"Check the file and list the changes without writing it"`
	ID     string `path:"id" format:"uuid"`
	Body   PgConfigInput
}

type pgConfigResultOut struct {
	Body PgConfigResult
}

type pgDumpsOut struct {
	Body struct {
		Items []PgDump `json:"items"`
	}
}

type pgDumpIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		Database string `json:"database" minLength:"1" maxLength:"63"`
		Format   string `json:"format,omitempty" enum:"custom,plain," doc:"Default custom"`
	}
}

type pgDumpOut struct {
	Body struct {
		Dump  PgDump `json:"dump"`
		JobID string `json:"job_id"`
	}
}

type pgDumpIDIn struct {
	ID string `path:"dump" format:"uuid"`
}

type pgRestoreIn struct {
	ID   string `path:"id" format:"uuid"`
	Body RestoreInput
}

func apiErr(err error) error {
	var fe *fielderr.Error
	var ce *ConnError
	var se *SQLError
	var ee *ExecError
	var st *StartError
	var md *MissingDBError
	var pe *pgconn.PgError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrNotFound):
		return api.NotFound()
	case errors.As(err, &md):
		return api.NewError(http.StatusNotFound, "not_found", md.Error())
	case errors.As(err, &fe):
		return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Error())
	case errors.Is(err, ErrStandby):
		return api.Conflict("standby", err.Error()+": change it on the primary")
	case errors.Is(err, ErrFenced):
		return api.Conflict("fenced", err.Error()+"; unfence it first if that server is gone for good")
	case errors.Is(err, ErrPoolerOff):
		return api.Conflict("pooler_off", err.Error())
	case errors.Is(err, ErrConfStale):
		return api.Conflict("stale", err.Error())
	case errors.Is(err, ErrManaged), errors.Is(err, ErrExternal), errors.Is(err, ErrBusy), errors.Is(err, ErrJobActive), errors.Is(err, ErrNoRuntime), errors.Is(err, ErrHasReplicas), errors.Is(err, ErrEndpoint), errors.Is(err, ErrStopped):
		return api.Conflict("conflict", err.Error())
	case errors.As(err, &st):
		return api.Conflict("start_failed", st.Error())
	case errors.As(err, &ce):
		if why := ce.state(); why != nil {
			if ce.Lost {
				return api.Conflict("conflict", why.Error()+"; "+ce.Error())
			}
			return api.Conflict("conflict", why.Error())
		}
		return api.NewError(http.StatusBadGateway, "unreachable", ce.Error())
	case errors.As(err, &ee):
		return api.Conflict("sql_failed", ee.Error())
	case errors.As(err, &se):
		return api.BadRequest("sql", se.Error())
	case errors.As(err, &pe) && pe.Code == "22021":
		return api.BadRequest("invalid_text", "PostgreSQL refused a byte in the text: "+pe.Message)
	}
	return err
}

func jobOf[P any](fn func(context.Context, Logger, P) error) jobs.Handler {
	return func(ctx context.Context, run *jobs.Run) (any, error) {
		var p P
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return nil, fn(ctx, run, p)
	}
}

func Register(r *api.Registry, svc *Service, runner *jobs.Runner) {
	tag := "PostgreSQL"
	registerPitr(r, svc, runner, tag)
	registerReplication(r, svc, runner, tag)
	registerMajor(r, svc, runner, tag)
	registerQuery(r, svc, tag)
	registerPooler(r, svc, runner, tag)
	runner.Register(jobs.Kind{Name: JobCreate, Handler: jobOf(svc.RunCreate), Canceled: svc.canceledCreate})
	runner.Register(jobs.Kind{Name: JobRecover, Handler: jobOf(svc.RunRecover)})
	runner.Register(jobs.Kind{Name: JobAction, Handler: jobOf(svc.RunAction)})
	runner.Register(jobs.Kind{Name: JobUpgrade, Protected: true, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var id string
		if err := run.Params(&id); err != nil {
			return nil, err
		}
		before := svc.imageOf(ctx, id)
		tried, _ := CurrentImage(before.major)
		err := svc.RunUpgrade(ctx, run, id)
		svc.recordUpgrade(ctx, run, updlog.KindPostgres, before, svc.imageOf(ctx, id), tried, err)
		return nil, err
	}})
	runner.Register(jobs.Kind{Name: JobDelete, Handler: jobOf(svc.RunDelete)})
	runner.Register(jobs.Kind{Name: JobDump, Handler: jobOf(svc.RunDump), Canceled: svc.canceledDump})
	runner.Register(jobs.Kind{Name: JobDrop, Handler: jobOf(svc.RunDrop), Canceled: svc.canceledDrop})
	runner.Register(jobs.Kind{Name: JobRestore, Handler: jobOf(svc.RunRestore), Canceled: svc.canceledRestore})

	get := func(ctx context.Context, id string) (*PgInstance, error) {
		inst, err := svc.row(ctx, id)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, inst.Name)
		return &PgInstance{ID: inst.ID, Name: inst.Name, Kind: inst.Kind}, nil
	}

	api.Register(r, api.Op{
		ID: "listPgInstances", Method: http.MethodGet, Path: "/postgres", Tag: tag, Scope: "postgres:read", ReadOnly: true,
		Summary: "PostgreSQL instances with size, connections and cache hit",
	}, func(ctx context.Context, _ *struct{}) (*pgListOut, error) {
		items, err := svc.List(ctx)
		if err != nil {
			return nil, err
		}
		out := &pgListOut{}
		out.Body.Items, out.Body.Majors, out.Body.DefaultMajor = items, Majors(), DefaultMajor()
		out.Body.Extensions, out.Body.Runtimes = Extensions, svc.RuntimeKinds(ctx)
		for _, m := range out.Body.Majors {
			image, _ := CurrentImage(m)
			out.Body.Versions = append(out.Body.Versions, ImageVersion(image))
		}
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "createPgInstance", Method: http.MethodPost, Path: "/postgres", Tag: tag, Scope: "postgres:write", Sudo: true, Status: http.StatusAccepted, External: true,
		Summary:     "Create a managed PostgreSQL container",
		Description: "Runs ingrest-pg-<name> from the pinned postgres image with a data volume, a bridge network of the same name for apps and the port published on 127.0.0.1. The superuser password is generated and sealed.",
	}, func(ctx context.Context, in *pgCreateIn) (*pgCreateOut, error) {
		inst, err := svc.PrepareManaged(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		j, err := runner.Submit(ctx, jobs.Spec{Kind: JobCreate, Target: inst.Name, LockKey: "pg:" + inst.ID, Params: inst.ID, Actor: auth.ActorOf(ctx)})
		if err != nil {
			_, _ = svc.Forget(context.WithoutCancel(ctx), inst.ID)
			return nil, err
		}
		audit.SetTarget(ctx, inst.Name)
		audit.Detail(ctx, "job", j.ID)
		out := &pgCreateOut{}
		out.Body.Instance, out.Body.JobID = *inst, j.ID
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "connectPgServer", Method: http.MethodPost, Path: "/postgres/connect", Tag: tag, Scope: "postgres:write", Sudo: true, Status: http.StatusCreated, External: true,
		Summary: "Connect an existing PostgreSQL server", Description: "The connection is checked before saving; the password is sealed.",
	}, func(ctx context.Context, in *pgConnectIn) (*pgInstanceOut, error) {
		inst, err := svc.Connect(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, inst.Name)
		return &pgInstanceOut{Body: *inst}, nil
	})

	api.Register(r, api.Op{
		ID: "getPgInstance", Method: http.MethodGet, Path: "/postgres/{id}", Tag: tag, Scope: "postgres:read", ReadOnly: true,
		Summary: "PostgreSQL instance",
	}, func(ctx context.Context, in *pgIDIn) (*pgInstanceOut, error) {
		inst, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &pgInstanceOut{Body: *inst}, nil
	})

	api.Register(r, api.Op{
		ID: "updatePgServer", Method: http.MethodPut, Path: "/postgres/{id}", Tag: tag, Scope: "postgres:write", Sudo: true, External: true,
		Summary: "Update an external server connection", Description: "Omit password to keep the stored one.",
	}, func(ctx context.Context, in *pgUpdateIn) (*pgInstanceOut, error) {
		inst, err := svc.Update(ctx, in.ID, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, inst.Name)
		return &pgInstanceOut{Body: *inst}, nil
	})

	api.Register(r, api.Op{
		ID: "deletePgInstance", Method: http.MethodDelete, Path: "/postgres/{id}", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary:     "Delete or disconnect an instance",
		Description: "Managed: removes the container and network as a job; the data volume is removed only with volume=true. External: forgets the connection. Panel dumps of the instance are removed.",
	}, func(ctx context.Context, in *pgDeleteIn) (*api.Accepted, error) {
		inst, err := get(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		audit.Detail(ctx, "volume", in.Volume)
		return runner.Accept(ctx, jobs.Spec{Kind: JobDelete, Target: inst.Name, LockKey: "pg:" + inst.ID, Params: DeleteParams{ID: inst.ID, Volume: in.Volume}, Actor: auth.ActorOf(ctx)})
	})

	api.Register(r, api.Op{
		ID: "pgInstanceAction", Method: http.MethodPost, Path: "/postgres/{id}/action", Tag: tag, Scope: "postgres:write", Destructive: true,
		Summary:     "Start, stop or restart a managed instance",
		Description: "Runs as a job and waits for it. If the server does not start, the configuration it last ran with is restored and the call answers 409 start_failed with the reason. 409 also when another job holds the instance.",
	}, func(ctx context.Context, in *pgActionIn) (*pgInstanceOut, error) {
		inst, err := get(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		audit.SetTarget(ctx, inst.Name)
		audit.Detail(ctx, "action", in.Body.Action)
		if inst.Kind != KindManaged {
			return nil, apiErr(ErrManaged)
		}
		if svc.busy(ctx, inst.ID, inst.Name) {
			return nil, apiErr(ErrJobActive)
		}
		if in.Body.Action != "stop" {
			if err := svc.startable(ctx, inst.ID); err != nil {
				return nil, apiErr(err)
			}
		}
		j, err := runner.Submit(ctx, jobs.Spec{Kind: JobAction, Target: inst.Name, LockKey: "pg:" + inst.ID, Params: ActionParams{ID: inst.ID, Action: in.Body.Action}, Actor: auth.ActorOf(ctx)})
		if err != nil {
			return nil, err
		}
		audit.Detail(ctx, "job", j.ID)
		if err := svc.waitJob(ctx, j.ID); err != nil {
			return nil, apiErr(err)
		}
		inst, err = svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &pgInstanceOut{Body: *inst}, nil
	})

	api.Register(r, api.Op{
		ID: "restorePgAccess", Method: http.MethodPost, Path: "/postgres/{id}/restore-access", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true,
		Summary:     "Reset the admin password to the stored one",
		Description: "For a managed instance whose admin password was changed outside the panel: sets it back to the password the panel stores, through the local socket inside the container.",
	}, func(ctx context.Context, in *pgIDIn) (*pgInstanceOut, error) {
		name, err := svc.RestoreAccess(ctx, in.ID)
		audit.SetTarget(ctx, name)
		if err != nil {
			return nil, apiErr(err)
		}
		inst, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &pgInstanceOut{Body: *inst}, nil
	})

	api.Register(r, api.Op{
		ID: "upgradePgInstance", Method: http.MethodPost, Path: "/postgres/{id}/upgrade", Tag: tag, Scope: "postgres:write", Sudo: true, Status: http.StatusAccepted, External: true,
		Summary:     "Upgrade a managed instance to the pinned minor version",
		Description: "Recreates the container from the newer image of the same major on the same volume (a short downtime). When the image is current but the container was created with older settings (`recreate`), it is recreated on the same image. Major versions go through POST /postgres/{id}/major-upgrade.",
	}, func(ctx context.Context, in *pgIDIn) (*api.Accepted, error) {
		inst, err := get(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		if inst.Kind != KindManaged {
			return nil, apiErr(ErrManaged)
		}
		id, err := svc.SubmitUpgrade(ctx, inst.ID, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "job", id)
		return api.NewAccepted(id, string(jobs.StatusQueued)), nil
	})

	api.Register(r, api.Op{
		ID: "getPgConnection", Method: http.MethodGet, Path: "/postgres/{id}/connection", Tag: tag, Scope: "postgres:read", ReadOnly: true,
		Summary: "Connection endpoints", Description: "URLs from containers on the instance network, from the host and through an SSH tunnel, without the password.",
	}, func(ctx context.Context, in *pgConnectionIn) (*pgConnectionOut, error) {
		eps, err := svc.Endpoints(ctx, in.ID, in.Database, in.Role)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &pgConnectionOut{}
		out.Body.Endpoints = eps
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getPgPassword", Method: http.MethodGet, Path: "/postgres/{id}/roles/{role}/password", Tag: tag, Scope: "postgres:write", ReadOnly: true, Sudo: true,
		Summary: "Stored password of a role", Description: "Available for the instance user and roles created or rotated by the panel.",
	}, func(ctx context.Context, in *pgRoleIn) (*pgPasswordOut, error) {
		if _, err := get(ctx, in.ID); err != nil {
			return nil, err
		}
		audit.Force(ctx)
		audit.Detail(ctx, "role", in.Role)
		pw, at, err := svc.Credentials(ctx, in.ID, in.Role)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &pgPasswordOut{}
		out.Body.Password, out.Body.RotatedAt = pw, at
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listPgDatabases", Method: http.MethodGet, Path: "/postgres/{id}/databases", Tag: tag, Scope: "postgres:read", ReadOnly: true,
		Summary: "Databases with size, connections, extensions and the last dump",
	}, func(ctx context.Context, in *pgIDIn) (*pgDatabasesOut, error) {
		items, err := svc.Databases(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &pgDatabasesOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "createPgDatabase", Method: http.MethodPost, Path: "/postgres/{id}/databases", Tag: tag, Scope: "postgres:write", Sudo: true, Status: http.StatusCreated,
		Summary:     "Create a database",
		Description: "Without owner a LOGIN role named like the database is created with a generated password (returned once, also stored sealed). CONNECT is revoked from PUBLIC.",
	}, func(ctx context.Context, in *pgCreateDBIn) (*pgCredsOut, error) {
		if _, err := get(ctx, in.ID); err != nil {
			return nil, err
		}
		creds, err := svc.CreateDatabase(ctx, in.ID, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "database", creds.Database)
		audit.Detail(ctx, "role", creds.Role)
		return &pgCredsOut{Body: *creds}, nil
	})

	api.Register(r, api.Op{
		ID: "dropPgDatabase", Method: http.MethodDelete, Path: "/postgres/{id}/databases/{database}", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary: "Drop a database (job)", Description: "Connections are terminated. With dump=true a final dump is taken first and the database is kept if it fails.",
	}, func(ctx context.Context, in *pgDropIn) (*api.Accepted, error) {
		inst, err := get(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		p, err := svc.PrepareDrop(ctx, in.ID, in.Database, in.Dump, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		j, err := runner.Submit(ctx, jobs.Spec{Kind: JobDrop, Target: inst.Name + "/" + in.Database, LockKey: "pg:" + in.ID, Params: p, Actor: auth.ActorOf(ctx)})
		if err != nil {
			if p.DumpID != "" {
				svc.FailDump(ctx, p.DumpID)
			}
			return nil, err
		}
		if p.DumpID != "" {
			svc.SetDumpJob(ctx, p.DumpID, j.ID)
		}
		audit.Detail(ctx, "database", in.Database)
		audit.Detail(ctx, "job", j.ID)
		return api.NewAccepted(j.ID, string(j.Status)), nil
	})

	api.Register(r, api.Op{
		ID: "clonePgDatabase", Method: http.MethodPost, Path: "/postgres/{id}/databases/{database}/clone", Tag: tag, Scope: "postgres:write", Sudo: true, Status: http.StatusCreated,
		Summary: "Clone a database", Description: "CREATE DATABASE … TEMPLATE; the source must have no other connections.",
	}, func(ctx context.Context, in *pgCloneIn) (*struct{}, error) {
		if _, err := get(ctx, in.ID); err != nil {
			return nil, err
		}
		if err := svc.CloneDatabase(ctx, in.ID, in.Database, in.Body.Name); err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "database", in.Database)
		audit.Detail(ctx, "clone", in.Body.Name)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "listPgExtensions", Method: http.MethodGet, Path: "/postgres/{id}/extensions", Tag: tag, Scope: "postgres:read", ReadOnly: true,
		Summary: "Available and installed extensions of a database",
	}, func(ctx context.Context, in *pgExtensionsIn) (*pgExtensionsOut, error) {
		items, err := svc.Extensions(ctx, in.ID, in.Database)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &pgExtensionsOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "setPgExtension", Method: http.MethodPut, Path: "/postgres/{id}/databases/{database}/extensions/{name}", Tag: tag, Scope: "postgres:write", Destructive: true, SudoIf: "the extension is outside the common list",
		Summary: "Install or remove an extension", Description: "Extensions outside the common list (for example dblink, postgres_fdw or file_fdw) need sudo: they run with the superuser rights of the panel connection.",
	}, func(ctx context.Context, in *pgSetExtensionIn) (*struct{}, error) {
		if _, err := get(ctx, in.ID); err != nil {
			return nil, err
		}
		if !slices.Contains(Extensions, in.Name) {
			if !auth.Elevated(ctx) {
				return nil, api.Forbidden("sudo_required", "extensions outside the common list need sudo")
			}
		}
		if err := svc.SetExtension(ctx, in.ID, in.Database, in.Name, in.Body.Enabled); err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "database", in.Database)
		audit.Detail(ctx, "extension", in.Name)
		audit.Detail(ctx, "enabled", in.Body.Enabled)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "listPgRoles", Method: http.MethodGet, Path: "/postgres/{id}/roles", Tag: tag, Scope: "postgres:read", ReadOnly: true,
		Summary: "Roles with attributes, owned databases and password rotation",
	}, func(ctx context.Context, in *pgIDIn) (*pgRolesOut, error) {
		items, err := svc.Roles(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &pgRolesOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "createPgRole", Method: http.MethodPost, Path: "/postgres/{id}/roles", Tag: tag, Scope: "postgres:write", Sudo: true, Status: http.StatusCreated, Destructive: true,
		Summary: "Create a role", Description: "LOGIN roles get a generated password, returned once and stored sealed. read_only grants SELECT in the listed databases.",
	}, func(ctx context.Context, in *pgCreateRoleIn) (*pgCredsOut, error) {
		if _, err := get(ctx, in.ID); err != nil {
			return nil, err
		}
		creds, err := svc.CreateRole(ctx, in.ID, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "role", in.Body.Name)
		return &pgCredsOut{Body: *creds}, nil
	})

	api.Register(r, api.Op{
		ID: "updatePgRole", Method: http.MethodPut, Path: "/postgres/{id}/roles/{role}", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true,
		Summary: "Change role attributes",
	}, func(ctx context.Context, in *pgUpdateRoleIn) (*struct{}, error) {
		if _, err := get(ctx, in.ID); err != nil {
			return nil, err
		}
		if err := svc.UpdateRole(ctx, in.ID, in.Role, in.Body); err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "role", in.Role)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "rotatePgPassword", Method: http.MethodPost, Path: "/postgres/{id}/roles/{role}/rotate", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true,
		Summary: "Generate a new role password",
		Description: "The new password is returned once and stored sealed. Git deploy apps and library apps linked to the role get it at once: " +
			"each is restarted as a job. Other clients using the old password must be updated by hand.",
	}, func(ctx context.Context, in *pgRoleIn) (*pgRotateOut, error) {
		if _, err := get(ctx, in.ID); err != nil {
			return nil, err
		}
		pw, updates, err := svc.RotateLinked(ctx, in.ID, in.Role, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "role", in.Role)
		for _, u := range updates {
			audit.Detail(ctx, u.Kind+":"+u.Name, u.JobID+u.Error)
		}
		out := &pgRotateOut{}
		now := time.Now().UTC()
		out.Body.Password, out.Body.RotatedAt, out.Body.Updates = pw, &now, updates
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getPgHba", Method: http.MethodGet, Path: "/postgres/{id}/hba", Tag: tag, Scope: "postgres:read", ReadOnly: true,
		Summary: "Client authentication rules (pg_hba.conf) of a managed instance",
	}, func(ctx context.Context, in *pgIDIn) (*pgHbaOut, error) {
		h, err := svc.Hba(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &pgHbaOut{Body: h}, nil
	})

	api.Register(r, api.Op{
		ID: "updatePgHba", Method: http.MethodPut, Path: "/postgres/{id}/hba", Tag: tag, Scope: "postgres:write", Sudo: true, Idempotent: true, Destructive: true,
		Summary:     "Apply a pg_hba.conf preset",
		Description: "Rewrites pg_hba.conf and reloads the server. Rules PostgreSQL rejects, or a configuration that locks the panel out, are rolled back.",
	}, func(ctx context.Context, in *pgHbaIn) (*pgHbaOut, error) {
		h, err := svc.SetHba(ctx, in.ID, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "preset", in.Body.Preset)
		return &pgHbaOut{Body: h}, nil
	})

	api.Register(r, api.Op{
		ID: "getPgConfig", Method: http.MethodGet, Path: "/postgres/{id}/config", Tag: tag, Scope: "postgres:write", ReadOnly: true, Sudo: true,
		Summary:     "Read postgresql.conf of a managed instance",
		Description: "Returns postgresql.conf with the base hash an update needs, postgresql.auto.conf and the settings postgresql.conf cannot change. Needs sudo because the file may hold connection passwords. The instance must be running.",
	}, func(ctx context.Context, in *pgIDIn) (*pgConfigOut, error) {
		if _, err := get(ctx, in.ID); err != nil {
			return nil, err
		}
		audit.Force(ctx)
		c, err := svc.Config(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &pgConfigOut{Body: *c}, nil
	})

	api.Register(r, api.Op{
		ID: "updatePgConfig", Method: http.MethodPut, Path: "/postgres/{id}/config", Tag: tag, Scope: "postgres:write", Sudo: true, Idempotent: true, Destructive: true,
		Summary:     "Replace postgresql.conf of a managed instance",
		Description: "Call getPgConfig first and send the whole file with its base hash; a file changed since then answers 409 stale. The new file is checked by the server binary before it is written, and with dry_run=true nothing else happens: errors and changes come back in the response. Otherwise the file is written and the configuration reloaded; changes in restart take effect after pgInstanceAction restart or start, which bring back the configuration the server last ran with if it does not start. To change one setting prefer applyPgSettings. Changing a setting with source auto in overrides moves it out of postgresql.auto.conf so this file takes effect; settings with source pitr or command stay as they are and editing them here has no effect. Paths, the port and include directives are managed by the panel and rejected.",
	}, func(ctx context.Context, in *pgConfigIn) (*pgConfigResultOut, error) {
		res, err := svc.SetConfig(ctx, in.ID, in.Body, in.DryRun)
		if err != nil {
			return nil, apiErr(err)
		}
		if res.Applied {
			names := make([]string, 0, len(res.Changes))
			for _, c := range res.Changes {
				names = append(names, c.Name)
			}
			audit.Detail(ctx, "settings", names)
		}
		return &pgConfigResultOut{Body: *res}, nil
	})

	api.Register(r, api.Op{
		ID: "listPgLinks", Method: http.MethodGet, Path: "/postgres/{id}/links", Tag: tag, Scope: "postgres:read", ReadOnly: true,
		Summary: "Apps and backup sets using the instance's databases",
	}, func(ctx context.Context, in *pgIDIn) (*pgLinksOut, error) {
		if _, err := get(ctx, in.ID); err != nil {
			return nil, err
		}
		items, err := svc.Links(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		out := &pgLinksOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "dropPgRole", Method: http.MethodDelete, Path: "/postgres/{id}/roles/{role}", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true,
		Summary: "Drop a role", Description: "Fails while the role owns databases.",
	}, func(ctx context.Context, in *pgRoleIn) (*struct{}, error) {
		if _, err := get(ctx, in.ID); err != nil {
			return nil, err
		}
		if err := svc.DropRole(ctx, in.ID, in.Role); err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "role", in.Role)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "listPgActivity", Method: http.MethodGet, Path: "/postgres/{id}/activity", Tag: tag, Scope: "postgres:read", ReadOnly: true,
		Summary: "Active and idle-in-transaction client sessions", Description: "Query texts are not returned: they may hold confidential data.",
	}, func(ctx context.Context, in *pgIDIn) (*pgActivityOut, error) {
		items, err := svc.Activity(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &pgActivityOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "signalPgBackend", Method: http.MethodPost, Path: "/postgres/{id}/activity/{pid}/{signal}", Tag: tag, Scope: "postgres:write", Destructive: true,
		Summary: "Cancel a query or terminate a session", Description: "pg_cancel_backend or pg_terminate_backend.",
	}, func(ctx context.Context, in *pgSignalIn) (*pgSignalOut, error) {
		if _, err := get(ctx, in.ID); err != nil {
			return nil, err
		}
		ok, err := svc.Signal(ctx, in.ID, in.PID, in.Signal == "terminate")
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "pid", strconv.Itoa(in.PID))
		audit.Detail(ctx, "signal", in.Signal)
		out := &pgSignalOut{}
		out.Body.OK = ok
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getPgSettings", Method: http.MethodGet, Path: "/postgres/{id}/settings", Tag: tag, Scope: "postgres:read", ReadOnly: true,
		Summary: "Key settings with recommendations", Description: "Recommendations follow pgtune for a web workload on SSD, sized by host RAM for managed instances.",
	}, func(ctx context.Context, in *pgIDIn) (*pgSettingsOut, error) {
		res, err := svc.Settings(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &pgSettingsOut{Body: *res}, nil
	})

	api.Register(r, api.Op{
		ID: "applyPgSettings", Method: http.MethodPut, Path: "/postgres/{id}/settings", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true,
		Summary: "Change settings", Description: "ALTER SYSTEM writes postgresql.auto.conf and the configuration is reloaded; restart lists settings that need a restart.",
	}, func(ctx context.Context, in *pgApplyIn) (*pgApplyOut, error) {
		if _, err := get(ctx, in.ID); err != nil {
			return nil, err
		}
		if len(in.Body.Values) == 0 || len(in.Body.Values) > 64 {
			return nil, apiErr(invalid("values", "1-64 settings"))
		}
		res, err := svc.ApplySettings(ctx, in.ID, in.Body.Values)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "settings", mapKeys(in.Body.Values))
		return &pgApplyOut{Body: *res}, nil
	})

	api.Register(r, api.Op{
		ID: "listPgDumps", Method: http.MethodGet, Path: "/postgres/{id}/dumps", Tag: tag, Scope: "postgres:read", ReadOnly: true,
		Summary: "Dumps taken by the panel",
	}, func(ctx context.Context, in *pgIDIn) (*pgDumpsOut, error) {
		items, err := svc.Dumps(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &pgDumpsOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "dumpPgDatabase", Method: http.MethodPost, Path: "/postgres/{id}/dumps", Tag: tag, Scope: "postgres:write", Status: http.StatusAccepted, External: true,
		Summary: "Dump a database (job)", Description: "pg_dump runs with the client of the server's major version, in the instance container or a temporary one.",
	}, func(ctx context.Context, in *pgDumpIn) (*pgDumpOut, error) {
		inst, err := get(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		d, err := svc.NewDump(ctx, in.ID, in.Body.Database, in.Body.Format, dumpManual, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		j, err := runner.Submit(ctx, jobs.Spec{Kind: JobDump, Target: inst.Name + "/" + d.Database, LockKey: "pg:" + in.ID, Params: DumpParams{DumpID: d.ID}, Actor: auth.ActorOf(ctx)})
		if err != nil {
			svc.FailDump(ctx, d.ID)
			return nil, err
		}
		svc.SetDumpJob(ctx, d.ID, j.ID)
		d.JobID = j.ID
		audit.Detail(ctx, "database", d.Database)
		audit.Detail(ctx, "job", j.ID)
		out := &pgDumpOut{}
		out.Body.Dump, out.Body.JobID = *d, j.ID
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "downloadPgDump", Produces: []string{"application/octet-stream"}, Method: http.MethodGet, Path: "/postgres/dumps/{dump}/download", Tag: tag, Scope: "postgres:write", ReadOnly: true, Sudo: true, NoMCP: true,
		Summary: "Download a dump file",
	}, func(ctx context.Context, in *pgDumpIDIn) (*huma.StreamResponse, error) {
		f, d, err := svc.OpenDump(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, d.File)
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			defer f.Close()
			hc.SetHeader("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": d.File}))
			hc.SetHeader("Content-Type", "application/octet-stream")
			if st, err := f.Stat(); err == nil {
				hc.SetHeader("Content-Length", strconv.FormatInt(st.Size(), 10))
			}
			_, _ = io.Copy(hc.BodyWriter(), f)
		}}, nil
	})

	api.Register(r, api.Op{
		ID: "deletePgDump", Method: http.MethodDelete, Path: "/postgres/dumps/{dump}", Tag: tag, Scope: "postgres:write", Destructive: true,
		Summary: "Delete a dump",
	}, func(ctx context.Context, in *pgDumpIDIn) (*struct{}, error) {
		d, err := svc.DeleteDump(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, d.File)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "restorePgDatabase", Method: http.MethodPost, Path: "/postgres/{id}/restore", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, Status: http.StatusAccepted, External: true,
		Summary:     "Restore a dump (job)",
		Description: "The dump is restored with the rights of the database owner, not of the administrator, and all objects belong to that owner. Custom and tar dumps go through pg_restore, .sql and .sql.gz statement by statement up to the first error; psql commands such as \\i are refused. The panel creates the extensions itself. Event triggers, subscriptions and grants that need more rights are left out and listed in the job log. A database of a superuser gets a new owner role without login. clean takes a safety dump of the target first. A path needs files:read as well.",
	}, func(ctx context.Context, in *pgRestoreIn) (*api.Accepted, error) {
		if p := auth.PrincipalFrom(ctx); in.Body.Path != "" && p != nil && !p.Allows("files:read") {
			return nil, api.Forbidden("scope", "restoring from a file path also needs the files:read scope")
		}
		inst, err := get(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		p, label, err := svc.PrepareRestore(ctx, in.ID, in.Body, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		j, err := runner.Submit(ctx, jobs.Spec{Kind: JobRestore, Target: inst.Name + "/" + p.Database, LockKey: "pg:" + in.ID, Params: p, Actor: auth.ActorOf(ctx)})
		if err != nil {
			if p.SafetyID != "" {
				svc.FailDump(ctx, p.SafetyID)
			}
			return nil, err
		}
		if p.SafetyID != "" {
			svc.SetDumpJob(ctx, p.SafetyID, j.ID)
		}
		audit.Detail(ctx, "database", p.Database)
		audit.Detail(ctx, "source", label)
		audit.Detail(ctx, "mode", p.Mode)
		audit.Detail(ctx, "job", j.ID)
		return api.NewAccepted(j.ID, string(j.Status)), nil
	})
}
