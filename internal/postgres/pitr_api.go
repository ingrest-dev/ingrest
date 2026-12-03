package postgres

import (
	"context"
	"errors"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

type pgPitrOut struct {
	Body PgPitr
}

type pgPitrSetIn struct {
	ID   string `path:"id" format:"uuid"`
	Body PgPitrInput
}

type pgPitrSetOut struct {
	Body struct {
		Pitr  PgPitr `json:"pitr"`
		JobID string `json:"job_id,omitempty" doc:"Job that turns archiving on or off and takes the first base backup"`
	}
}

type pgPitrRestoreIn struct {
	ID   string `path:"id" format:"uuid"`
	Body PgPitrRestoreInput
}

type pgPitrRestoreOut struct {
	Body struct {
		JobID    string `json:"job_id"`
		Instance string `json:"instance" doc:"Id of the restored instance"`
	}
}

func pitrErr(err error) error {
	if errors.Is(err, ErrPitrOff) {
		return api.Conflict("pitr_off", err.Error())
	}
	return apiErr(err)
}

func registerPitr(r *api.Registry, svc *Service, runner *jobs.Runner, tag string) {
	svc.runner = runner
	runner.Register(jobs.Kind{Name: JobPitrApply, Handler: jobOf(svc.RunPitrApply)})
	runner.Register(jobs.Kind{Name: JobPitrBackup, Handler: jobOf(svc.RunPitrBackup), Canceled: svc.canceledPitrBackup})
	runner.Register(jobs.Kind{Name: JobPitrPull, Handler: jobOf(svc.RunPitrPull)})
	runner.Register(jobs.Kind{Name: JobPitrRestore, Handler: jobOf(svc.RunPitrRestore), Canceled: svc.canceledPitrRestore})

	name := func(ctx context.Context, id string) (string, error) {
		inst, err := svc.row(ctx, id)
		if err != nil {
			return "", apiErr(err)
		}
		audit.SetTarget(ctx, inst.Name)
		return inst.Name, nil
	}

	api.Register(r, api.Op{
		ID: "getPgPitr", Method: http.MethodGet, Path: "/postgres/{id}/pitr", Tag: tag, Scope: "postgres:read", ReadOnly: true,
		Summary:     "Point-in-time recovery state",
		Description: "WAL-G settings, base backups in the storage, WAL archiving counters and the window a restore can target.",
	}, func(ctx context.Context, in *pgIDIn) (*pgPitrOut, error) {
		p, err := svc.Pitr(ctx, in.ID)
		if err != nil {
			return nil, pitrErr(err)
		}
		return &pgPitrOut{Body: *p}, nil
	})

	api.Register(r, api.Op{
		ID: "setPgPitr", Method: http.MethodPut, Path: "/postgres/{id}/pitr", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, External: true,
		Summary:     "Configure point-in-time recovery",
		Description: "Turning it on or changing the storage runs a job: the container gets the WAL exchange mount (recreated if needed), archive_mode is set with a restart, and the first base backup is taken. WAL goes through the panel to the backup storage, encrypted with a per-instance key that is included in the exported backup keys.",
	}, func(ctx context.Context, in *pgPitrSetIn) (*pgPitrSetOut, error) {
		n, err := name(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		apply, err := svc.SetPitr(ctx, in.ID, in.Body)
		if err != nil {
			return nil, pitrErr(err)
		}
		audit.Detail(ctx, "enabled", in.Body.Enabled)
		audit.Detail(ctx, "storage", in.Body.Storage)
		out := &pgPitrSetOut{}
		if apply {
			j, err := runner.Submit(ctx, jobs.Spec{Kind: JobPitrApply, Target: n, LockKey: "pg:" + in.ID, Params: in.ID, Actor: auth.ActorOf(ctx)})
			if err != nil {
				return nil, err
			}
			out.Body.JobID = j.ID
			audit.Detail(ctx, "job", j.ID)
		}
		p, err := svc.Pitr(ctx, in.ID)
		if err != nil {
			return nil, pitrErr(err)
		}
		out.Body.Pitr = *p
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "deletePgPitrPrevious", Method: http.MethodDelete, Path: "/postgres/{id}/pitr/previous", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true,
		Summary:     "Delete the data kept by the last in-place restore",
		Description: "Removes the volume with the data replaced by the last in-place point-in-time restore.",
	}, func(ctx context.Context, in *pgIDIn) (*pgPitrOut, error) {
		if _, err := name(ctx, in.ID); err != nil {
			return nil, err
		}
		if err := svc.DeletePitrPrevious(ctx, in.ID); err != nil {
			return nil, pitrErr(err)
		}
		p, err := svc.Pitr(ctx, in.ID)
		if err != nil {
			return nil, pitrErr(err)
		}
		return &pgPitrOut{Body: *p}, nil
	})

	api.Register(r, api.Op{
		ID: "backupPgPitr", Method: http.MethodPost, Path: "/postgres/{id}/pitr/backup", Tag: tag, Scope: "postgres:write", Status: http.StatusAccepted, Destructive: true, External: true,
		Summary: "Take a base backup now (job)",
	}, func(ctx context.Context, in *pgIDIn) (*api.Accepted, error) {
		n, err := name(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		if _, err := svc.pitrRow(ctx, in.ID); err != nil {
			return nil, pitrErr(err)
		}
		return runner.Accept(ctx, jobs.Spec{Kind: JobPitrBackup, Target: n, LockKey: "pg:" + in.ID, Params: PitrBackupParams{ID: in.ID}, Actor: auth.ActorOf(ctx)})
	})

	api.Register(r, api.Op{
		ID: "pullPgPitr", Method: http.MethodPost, Path: "/postgres/{id}/pitr/pull", Tag: tag, Scope: "postgres:write", Status: http.StatusAccepted, External: true,
		Summary:     "Download WAL-G files from an rclone storage (job)",
		Description: "rclone storages keep WAL-G files in a folder on this server and upload them every 5 minutes. After a move to a new server the folder is empty: this job downloads it so restores and new archiving continue the same chain.",
	}, func(ctx context.Context, in *pgIDIn) (*api.Accepted, error) {
		n, err := name(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		if _, err := svc.pitrRow(ctx, in.ID); err != nil {
			return nil, pitrErr(err)
		}
		return runner.Accept(ctx, jobs.Spec{Kind: JobPitrPull, Target: n, LockKey: "pg:" + in.ID, Params: in.ID, Actor: auth.ActorOf(ctx)})
	})

	api.Register(r, api.Op{
		ID: "restorePgPitr", Method: http.MethodPost, Path: "/postgres/{id}/pitr/restore", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, Status: http.StatusAccepted, External: true,
		Summary:     "Restore to a point in time (job)",
		Description: "Fetches the newest base backup that finished before the target and replays archived WAL up to it. mode new creates a managed instance with the same superuser; mode inplace stops this instance, moves its data to the volume ingrest-pg-<name>.prev.<unix time> (replacing an older one) and puts it back if the restore fails.",
	}, func(ctx context.Context, in *pgPitrRestoreIn) (*pgPitrRestoreOut, error) {
		if _, err := name(ctx, in.ID); err != nil {
			return nil, err
		}
		p, target, err := svc.PreparePitrRestore(ctx, in.ID, in.Body)
		if err != nil {
			return nil, pitrErr(err)
		}
		j, err := runner.Submit(ctx, jobs.Spec{Kind: JobPitrRestore, Target: target, LockKey: "pg:" + p.Target, Params: p, Actor: auth.ActorOf(ctx)})
		if err != nil {
			if p.Target != p.Source {
				_, _ = svc.Forget(context.WithoutCancel(ctx), p.Target)
			}
			return nil, err
		}
		audit.Detail(ctx, "mode", p.Mode)
		if p.Time != nil {
			audit.Detail(ctx, "time", p.Time)
		}
		audit.Detail(ctx, "job", j.ID)
		out := &pgPitrRestoreOut{}
		out.Body.JobID, out.Body.Instance = j.ID, p.Target
		return out, nil
	})
}
