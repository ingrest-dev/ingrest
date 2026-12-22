package backups

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

type panelRestoreKeys struct {
	Keys   string `json:"keys" minLength:"1" maxLength:"262144" doc:"Text of the recovery keys file (Backups → Recovery keys)"`
	Access string `json:"access,omitempty" maxLength:"1048576" doc:"Text of the storage access file, needed for S3, SFTP, REST and rclone storages"`
}

type panelRestoreInspectIn struct {
	Body panelRestoreKeys
}

type panelRestoreInspectOut struct {
	Body struct {
		Sources []PanelRestoreSource `json:"sources"`
	}
}

type panelRestoreApplyOut struct {
	SetCookie []http.Cookie `header:"Set-Cookie" doc:"Entry cookie of the restored panel when it has another key"`
	Body      api.AcceptedBody
}

type panelRestoreStageIn struct {
	Body struct {
		Keys     string `json:"keys" minLength:"1" maxLength:"262144" doc:"Same keys text as for inspectPanelRestore"`
		Access   string `json:"access,omitempty" maxLength:"1048576" doc:"Same storage access text as for inspectPanelRestore"`
		Source   string `json:"source" minLength:"1" maxLength:"64" doc:"id of a source from inspectPanelRestore"`
		Snapshot string `json:"snapshot" minLength:"1" maxLength:"64"`
		Purpose  string `json:"purpose,omitempty" enum:"replace,import" doc:"import prepares a move of sites here (Backups → Move sites); applyPanelRestore refuses it. Default replace"`
	}
}

type setPanelRestoreIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		Storage  string     `json:"storage" minLength:"1" maxLength:"64" doc:"Storage id holding the snapshot"`
		Snapshot string     `json:"snapshot" minLength:"8" maxLength:"64" doc:"Full snapshot id"`
		At       *time.Time `json:"at,omitempty" doc:"Read the storage as it was at this time, as for restoreBackup"`
	}
}

type panelRestoreReportOut struct {
	Body PanelRestoreReport
}

type panelRestoreApplyIn struct {
	Body struct {
		Stage           string `json:"stage" minLength:"1" maxLength:"64" doc:"stage of the report you checked (getPanelRestore)"`
		KeepAddress     *bool  `json:"keep_address,omitempty" default:"true" doc:"Keep this server's panel address, port, entry path, allow_ips and TLS instead of the ones in the backup"`
		ConfirmLockouts bool   `json:"confirm_lockouts,omitempty" doc:"Restore even though the report lists lockouts for the chosen address"`
	}
}

func keepAddress(v *bool) bool { return v == nil || *v }

func LocalOnly(ctx context.Context) error {
	if p := auth.PrincipalFrom(ctx); p != nil && p.Remote {
		return api.Conflict("local_only", "restore the panel of a node in that node's own panel")
	}
	return nil
}

func panelRestoreErr(err error) error {
	switch {
	case errors.Is(err, ErrNoStage):
		return api.NewError(http.StatusNotFound, "no_stage", err.Error())
	case errors.Is(err, ErrLockouts):
		return api.Conflict("lockouts", err.Error())
	case errors.Is(err, ErrSwapBusy):
		return api.Conflict("restore_running", err.Error())
	case errors.Is(err, ErrStageGone):
		return api.Conflict("stage_gone", err.Error())
	case errors.Is(err, ErrStageChanged):
		return api.Conflict("stage_changed", err.Error())
	case errors.Is(err, ErrRestoreQueued):
		return api.Conflict("restore_queued", err.Error())
	case errors.Is(err, ErrStageImport):
		return api.Conflict("stage_import", err.Error())
	case errors.Is(err, ErrStageReplace):
		return api.Conflict("stage_replace", err.Error())
	case errors.Is(err, ErrStageBusy):
		return api.Conflict("stage_busy", err.Error())
	case errors.Is(err, ErrUpdateRunning), errors.Is(err, ErrUpdateUnconfirmed):
		return api.Conflict("update_running", err.Error())
	}
	return apiErr(err)
}

func registerPanelRestoreJobs(runner *jobs.Runner, svc *Service) {
	runner.Register(jobs.Kind{Name: JobPanelRestoreStage, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p PanelRestoreStageParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return nil, svc.runStage(ctx, run, p)
	}})
	runner.Register(jobs.Kind{Name: JobPanelRestoreApply, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p PanelRestoreApplyParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return nil, svc.runApply(ctx, run, p)
	}})
}

func registerPanelRestore(r *api.Registry, svc *Service, runner *jobs.Runner, tag string) {
	registerPanelRestoreJobs(runner, svc)

	op := func(id, method, path string) api.Op {
		return api.Op{ID: id, Method: method, Path: path, Tag: tag, Scope: "backups:write", Sudo: true, SessionOnly: true, NoMCP: true}
	}

	o := op("inspectPanelRestore", http.MethodPost, "/backups/panel-restore/inspect")
	o.Summary = "Find panel backups from the recovery keys"
	o.Description = "Opens every repository in the keys text (with the storage access text for remote storages) and lists its Ingrest snapshots. Credentials live in a temporary folder for the call only. A source that cannot be opened carries a problem."
	o.External, o.Idempotent, o.MaxBody = true, true, 4<<20
	api.Register(r, o, func(ctx context.Context, in *panelRestoreInspectIn) (*panelRestoreInspectOut, error) {
		if err := LocalOnly(ctx); err != nil {
			return nil, err
		}
		srcs, err := svc.InspectPanelRestore(ctx, in.Body.Keys, in.Body.Access)
		if err != nil {
			return nil, panelRestoreErr(err)
		}
		out := &panelRestoreInspectOut{}
		out.Body.Sources = srcs
		return out, nil
	})

	o = op("stagePanelRestore", http.MethodPost, "/backups/panel-restore/stage")
	o.Summary = "Prepare a panel restore from a snapshot (job)"
	o.Description = "Restores the panel files of the snapshot into a stage folder and checks them; nothing on the server changes. A new stage replaces the old one. Read the report with getPanelRestore."
	o.External, o.Status, o.MaxBody = true, http.StatusAccepted, 4<<20
	api.Register(r, o, func(ctx context.Context, in *panelRestoreStageIn) (*api.Accepted, error) {
		if err := LocalOnly(ctx); err != nil {
			return nil, err
		}
		b := in.Body
		purpose := b.Purpose
		if purpose == "replace" {
			purpose = ""
		}
		id, err := svc.StagePanelRestore(ctx, b.Keys, b.Access, b.Source, b.Snapshot, purpose, auth.ActorOf(ctx))
		if err != nil {
			return nil, panelRestoreErr(err)
		}
		audit.Detail(ctx, "snapshot", b.Snapshot)
		if purpose != "" {
			audit.Detail(ctx, "purpose", purpose)
		}
		audit.Detail(ctx, "job", id)
		return api.NewAccepted(id, string(jobs.StatusQueued)), nil
	})

	o = op("stageSetPanelRestore", http.MethodPost, "/backups/sets/{id}/panel-restore")
	o.Summary = "Prepare a rollback of this panel from its own set (job)"
	o.Description = "Same stage as stagePanelRestore, read with this panel's own set credentials: no recovery keys. restic sets only; read the report with getPanelRestore."
	o.Status = http.StatusAccepted
	api.Register(r, o, func(ctx context.Context, in *setPanelRestoreIn) (*api.Accepted, error) {
		if err := LocalOnly(ctx); err != nil {
			return nil, err
		}
		id, err := svc.StageOwnPanelRestore(ctx, in.ID, in.Body.Storage, in.Body.Snapshot, in.Body.At, auth.ActorOf(ctx))
		if err != nil {
			return nil, panelRestoreErr(err)
		}
		audit.Detail(ctx, "snapshot", in.Body.Snapshot)
		audit.Detail(ctx, "job", id)
		return api.NewAccepted(id, string(jobs.StatusQueued)), nil
	})

	o = op("getPanelRestore", http.MethodGet, "/backups/panel-restore")
	o.Summary = "Report of the prepared panel restore"
	o.Description = "What the restore brings back and what it replaces; lockouts lists what would block your own address. 404 no_stage when nothing is prepared."
	o.ReadOnly = true
	api.Register(r, o, func(ctx context.Context, _ *struct{}) (*panelRestoreReportOut, error) {
		if err := LocalOnly(ctx); err != nil {
			return nil, err
		}
		rep, err := svc.PanelRestoreReport(ctx)
		if err != nil {
			return nil, panelRestoreErr(err)
		}
		return &panelRestoreReportOut{Body: *rep}, nil
	})

	o = op("dropPanelRestore", http.MethodDelete, "/backups/panel-restore")
	o.Summary = "Drop the prepared panel restore"
	o.Status = http.StatusNoContent
	api.Register(r, o, func(ctx context.Context, _ *struct{}) (*struct{}, error) {
		if err := LocalOnly(ctx); err != nil {
			return nil, err
		}
		return nil, panelRestoreErr(svc.DropPanelRestore(ctx))
	})

	o = op("applyPanelRestore", http.MethodPost, "/backups/panel-restore/apply")
	o.Summary = "Replace this panel with the prepared restore (job)"
	o.Description = "Stops the panel, puts the restored files in place and starts the restored panel; when it does not run cleanly within 10 minutes the previous panel comes back. Sign in afterwards with an account from the backup. 409 lockouts until confirm_lockouts is set."
	o.Destructive, o.Status = true, http.StatusAccepted
	api.Register(r, o, func(ctx context.Context, in *panelRestoreApplyIn) (*panelRestoreApplyOut, error) {
		if err := LocalOnly(ctx); err != nil {
			return nil, err
		}
		keep := keepAddress(in.Body.KeepAddress)
		started, err := svc.ApplyPanelRestore(ctx, in.Body.Stage, keep, in.Body.ConfirmLockouts, auth.ActorOf(ctx))
		if err != nil {
			return nil, panelRestoreErr(err)
		}
		audit.Force(ctx)
		audit.Detail(ctx, "keep_address", keep)
		audit.Detail(ctx, "job", started.Job)
		out := &panelRestoreApplyOut{Body: api.NewAccepted(started.Job, string(jobs.StatusQueued)).Body}
		if started.Entry != nil {
			out.SetCookie = []http.Cookie{*started.Entry}
		}
		return out, nil
	})
}

func APIError(err error) error { return panelRestoreErr(err) }
