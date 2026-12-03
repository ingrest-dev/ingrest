package postgres

import (
	"context"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

type pgMajorCheckIn struct {
	ID    string `path:"id" format:"uuid"`
	Major int    `query:"major" minimum:"10" maximum:"99" required:"true"`
}

type pgMajorCheckOut struct {
	Body *PgMajorCheck
}

type pgMajorIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		Major int `json:"major" minimum:"10" maximum:"99"`
	}
}

type pgKeepOut struct {
	Body *PgInstance
}

func registerMajor(r *api.Registry, svc *Service, runner *jobs.Runner, tag string) {
	runner.Register(jobs.Kind{Name: JobMajorUpgrade, Protected: true, Handler: jobOf(svc.RunMajorUpgrade)})
	runner.Register(jobs.Kind{Name: JobMajorRollback, Protected: true, Handler: jobOf(svc.RunMajorRollback)})

	managed := func(ctx context.Context, id string) (string, error) {
		row, err := svc.row(ctx, id)
		if err != nil {
			return "", apiErr(err)
		}
		audit.SetTarget(ctx, row.Name)
		if row.Kind != KindManaged {
			return "", apiErr(ErrManaged)
		}
		return row.Name, nil
	}

	api.Register(r, api.Op{
		ID: "checkPgMajorUpgrade", Method: http.MethodGet, Path: "/postgres/{id}/major-upgrade", Tag: tag, Scope: "postgres:read", ReadOnly: true,
		Summary:     "Check whether a managed instance can move to a newer major version",
		Description: "Reports the data size, free space on the volume file system and installed extensions. `problems` lists what blocks the upgrade.",
	}, func(ctx context.Context, in *pgMajorCheckIn) (*pgMajorCheckOut, error) {
		if _, err := managed(ctx, in.ID); err != nil {
			return nil, err
		}
		c, err := svc.CheckMajor(ctx, in.ID, in.Major)
		if err != nil {
			return nil, apiErr(err)
		}
		return &pgMajorCheckOut{Body: c}, nil
	})

	api.Register(r, api.Op{
		ID: "upgradePgMajor", Method: http.MethodPost, Path: "/postgres/{id}/major-upgrade", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, Status: http.StatusAccepted, External: true,
		Summary:     "Upgrade a managed instance to a newer major version (job)",
		Description: "Stops the server and runs pg_upgrade in copy mode into a new data directory with the old binaries from the current image. The old data moves to the volume `ingrest-pg-<name>.pg<major>` and stays there until DELETE /postgres/{id}/major-upgrade/previous; POST /postgres/{id}/major-upgrade/rollback brings it back. Any failure before the new server accepts connections starts the old version again.",
	}, func(ctx context.Context, in *pgMajorIn) (*api.Accepted, error) {
		name, err := managed(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		row, err := svc.row(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		if _, err := svc.majorTarget(row, in.Body.Major); err != nil {
			return nil, apiErr(err)
		}
		if err := svc.writable(ctx, in.ID); err != nil {
			return nil, apiErr(err)
		}
		if err := svc.noReplicas(ctx, in.ID, "a major upgrade"); err != nil {
			return nil, apiErr(err)
		}
		j, err := runner.Submit(ctx, jobs.Spec{Kind: JobMajorUpgrade, Target: name, LockKey: "pg:" + in.ID, Params: MajorParams{ID: in.ID, Major: in.Body.Major}, Actor: auth.ActorOf(ctx)})
		if err != nil {
			return nil, err
		}
		audit.Detail(ctx, "major", in.Body.Major)
		audit.Detail(ctx, "job", j.ID)
		return api.NewAccepted(j.ID, string(j.Status)), nil
	})

	api.Register(r, api.Op{
		ID: "rollbackPgMajor", Method: http.MethodPost, Path: "/postgres/{id}/major-upgrade/rollback", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, Status: http.StatusAccepted, External: true,
		Summary:     "Return to the major version from before the upgrade (job)",
		Description: "Replaces the current data with the kept pre-upgrade data; changes made since the upgrade are lost.",
	}, func(ctx context.Context, in *pgIDIn) (*api.Accepted, error) {
		name, err := managed(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		return runner.Accept(ctx, jobs.Spec{Kind: JobMajorRollback, Target: name, LockKey: "pg:" + in.ID, Params: in.ID, Actor: auth.ActorOf(ctx)})
	})

	api.Register(r, api.Op{
		ID: "keepPgMajor", Method: http.MethodDelete, Path: "/postgres/{id}/major-upgrade/previous", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true,
		Summary:     "Keep the upgraded version and delete the pre-upgrade data",
		Description: "Removes the volume with the old major version data; a rollback is no longer possible.",
	}, func(ctx context.Context, in *pgIDIn) (*pgKeepOut, error) {
		if _, err := managed(ctx, in.ID); err != nil {
			return nil, err
		}
		if _, err := svc.KeepMajor(ctx, in.ID); err != nil {
			return nil, apiErr(err)
		}
		v, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &pgKeepOut{Body: v}, nil
	})
}
