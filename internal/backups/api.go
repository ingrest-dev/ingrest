package backups

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

type backupIDIn struct {
	ID string `path:"id" format:"uuid"`
}

type backupProvidersOut struct {
	Body struct {
		Items []BackupStorageProvider `json:"items"`
	}
}

type backupStorageIn struct {
	Body BackupStorageInput
}

type backupStorageUpdateIn struct {
	ID   string `path:"id" format:"uuid"`
	Body BackupStorageInput
}

type backupStorageOut struct {
	Body BackupStorage
}

type backupSetIn struct {
	Body BackupSetInput
}

type backupSetUpdateIn struct {
	ID      string `path:"id" format:"uuid"`
	Body    BackupSetInput
	RawBody []byte
}

type backupSetOut struct {
	Body BackupSet
}

type backupOverviewOut struct {
	Body struct {
		Sets     []BackupSet        `json:"sets"`
		Storages []BackupStorage    `json:"storages"`
		Keys     KeysState          `json:"keys"`
		Access   StorageAccessState `json:"access"`
		Hold     *RestoreHold       `json:"restore_hold,omitempty" doc:"Set after a panel restore: scheduled backups wait until it is resumed; checks and test restores go on"`
		Failed   *RestoreFailure    `json:"restore_failed,omitempty" doc:"A panel restore that was put back because the restored panel did not run cleanly"`
		Timezone string             `json:"timezone"`
		Restic   string             `json:"restic" doc:"Pinned restic version"`
	}
}

type backupEnabledIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		Enabled bool `json:"enabled"`
	}
}

type backupRunIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		Kind          string `json:"kind,omitempty" enum:"backup,check,test" default:"backup"`
		NewRepository bool   `json:"new_repository,omitempty" doc:"Backup only: create a new empty repository where the previous one is missing although it held snapshots"`
	}
}

type backupRunOut struct {
	Body BackupRun
}

type backupRunsIn struct {
	ID    string `path:"id" format:"uuid"`
	Limit int    `query:"limit" minimum:"1" maximum:"200" default:"30"`
}

type backupRunsOut struct {
	Body struct {
		Items []BackupRun `json:"items"`
	}
}

type backupSnapshotsIn struct {
	ID      string    `path:"id" format:"uuid"`
	Storage string    `query:"storage" format:"uuid" required:"true"`
	At      time.Time `query:"at" doc:"Read the storage as it was at this time (protected S3 storages keep earlier versions)"`
}

type backupSnapshotsOut struct {
	Body struct {
		Items []BackupSnapshot `json:"items"`
	}
}

type backupContentsIn struct {
	ID       string    `path:"id" format:"uuid"`
	Snapshot string    `path:"snapshot" maxLength:"64"`
	Storage  string    `query:"storage" format:"uuid" required:"true"`
	At       time.Time `query:"at" doc:"Read the storage as it was at this time (protected S3 storages keep earlier versions)"`
}

type backupDownloadIn struct {
	ID       string    `path:"id" format:"uuid"`
	Snapshot string    `path:"snapshot" maxLength:"64"`
	Storage  string    `query:"storage" format:"uuid" required:"true"`
	Item     string    `query:"item" maxLength:"600" required:"true" doc:"Item key from the snapshot contents"`
	Path     string    `query:"path" maxLength:"4096" doc:"Folders and volumes: one path inside the item, relative to it (from listBackupSnapshotFiles)"`
	At       time.Time `query:"at" doc:"Read the storage as it was at this time (protected S3 storages keep earlier versions)"`
}

type backupFilesIn struct {
	ID       string    `path:"id" format:"uuid"`
	Snapshot string    `path:"snapshot" maxLength:"64"`
	Storage  string    `query:"storage" format:"uuid" required:"true"`
	Item     string    `query:"item" maxLength:"600" required:"true" doc:"Key of a folder or volume item"`
	Path     string    `query:"path" maxLength:"4096" doc:"Folder inside the item, relative to it; empty for its top"`
	At       time.Time `query:"at" doc:"Read the storage as it was at this time (protected S3 storages keep earlier versions)"`
}

type backupFilesOut struct {
	Body BackupFileList
}

type backupContentsOut struct {
	Body struct {
		Items    []BackupItem `json:"items"`
		Unsigned bool         `json:"unsigned,omitempty" doc:"Archive sets: the list is not signed by this server (an older backup, another server or a changed file); restoring from it needs accept_unsigned"`
	}
}

type backupRestoreIn struct {
	ID   string `path:"id" format:"uuid"`
	Body BackupRestoreInput
}

type backupRestorePlanOut struct {
	Body BackupRestorePlan
}

type backupTestIn struct {
	Body BackupStorageInput
}

type backupConnectIn struct {
	Body BackupStorageConnectInput
}

type backupConnectAnswerIn struct {
	Session string `path:"session" maxLength:"64"`
	Body    BackupStorageConnectAnswer
}

type backupConnectSessionIn struct {
	Session string `path:"session" maxLength:"64"`
}

type backupConnectOut struct {
	Body BackupStorageConnectStep
}

type backupTestStoredIn struct {
	ID   string `path:"id" format:"uuid"`
	Body BackupStorageInput
}

type backupTestOut struct {
	Body struct {
		OK         bool                     `json:"ok"`
		Error      string                   `json:"error,omitempty"`
		Protection *BackupStorageProtection `json:"protection,omitempty" doc:"Protected mode: the protection check of the tested settings"`
	}
}

func apiErr(err error) error {
	var fe *fielderr.Error
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrNotFound):
		return api.NotFound()
	case errors.As(err, &fe):
		return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Error())
	case errors.Is(err, ErrDeviceOffline):
		return api.Conflict("device_offline", err.Error())
	case errors.Is(err, ErrExportExpired):
		return api.Conflict("export_expired", err.Error())
	case errors.Is(err, ErrExportIncomplete):
		return api.Conflict("export_incomplete", err.Error())
	case errors.Is(err, ErrInUse), errors.Is(err, ErrBusy), errors.Is(err, ErrStorageBusy), errors.Is(err, ErrReconnect), errors.Is(err, ErrConnectSession):
		return api.Conflict("conflict", err.Error())
	}
	var se *StorageError
	switch {
	case errors.Is(err, ErrDamaged):
		slog.Warn("backup snapshot damaged", "err", err)
		return api.NewError(http.StatusBadGateway, "snapshot_damaged", textx.Clip(err.Error(), 1000))
	case errors.As(err, &se):
		slog.Warn("backup storage read failed", "err", err)
		return api.NewError(http.StatusBadGateway, "storage_unreachable", textx.Clip(se.Error(), 1000))
	}
	return err
}

func sudoFor(ctx context.Context, enabled bool) error {
	if enabled {
		return nil
	}
	if !auth.Elevated(ctx) {
		return api.Forbidden("sudo_required", "turning off a backup schedule needs sudo")
	}
	return nil
}

func testResult(p *BackupStorageProtection, err error) *backupTestOut {
	out := &backupTestOut{}
	out.Body.OK = err == nil
	out.Body.Protection = p
	if err != nil {
		out.Body.Error = err.Error()
	}
	return out
}

func Register(r *api.Registry, svc *Service, runner *jobs.Runner, timezone func() string) {
	tag := "Backups"
	for _, kind := range []string{JobBackup, JobCheck, JobTest, JobRestore} {
		runner.Register(jobs.Kind{Name: kind, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
			var p RunParams
			if err := run.Params(&p); err != nil {
				return nil, err
			}
			err := svc.Handle(ctx, run, p)
			if d := svc.restoreDetails(ctx, p); d != nil {
				return d, err
			}
			return nil, err
		}, Canceled: func(ctx context.Context, j *jobs.Job) {
			var p RunParams
			if err := json.Unmarshal(j.Params, &p); err == nil {
				svc.finish(ctx, p.Run, j.CreatedAt, result{status: "failed", err: "canceled before start", reason: ReasonCanceled})
			}
		}})
	}

	api.Register(r, api.Op{
		ID: "getBackups", Method: http.MethodGet, Path: "/backups", Tag: tag, Scope: "backups:read", ReadOnly: true,
		Summary: "Backup sets, storages and the recovery keys state",
	}, func(ctx context.Context, _ *struct{}) (*backupOverviewOut, error) {
		sets, err := svc.Sets(ctx)
		if err != nil {
			return nil, err
		}
		sts, err := svc.Storages(ctx)
		if err != nil {
			return nil, err
		}
		out := &backupOverviewOut{}
		out.Body.Sets, out.Body.Storages, out.Body.Keys = sets, sts, svc.KeysState(ctx)
		out.Body.Access = svc.StorageAccessState(ctx)
		out.Body.Hold, out.Body.Failed = svc.RestoreHold(ctx), svc.RestoreFailed(ctx)
		out.Body.Timezone, out.Body.Restic = timezone(), CurrentRestic().Version
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listBackupProviders", Method: http.MethodGet, Path: "/backups/providers", Tag: tag, Scope: "backups:read", ReadOnly: true,
		Summary:     "Storage providers",
		Description: "Every storage the panel can create: native kinds (local, s3 presets, sftp, rest) and rclone backends with their fields. Fields marked secret go into secret_options of the storage body.",
	}, func(context.Context, *struct{}) (*backupProvidersOut, error) {
		out := &backupProvidersOut{}
		out.Body.Items = StorageProviders()
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "createBackupStorage", Method: http.MethodPost, Path: "/backups/storages", Tag: tag, Scope: "backups:write", Sudo: true, Status: http.StatusCreated,
		Summary:     "Add a storage",
		Description: "local, s3 (any S3-compatible endpoint), sftp, rest (restic rest-server) or rclone (a provider from listBackupProviders with its options). Each backup set gets its own restic repository below the storage location. SFTP storages without a private key get a generated ed25519 key; add public_key to the server's authorized_keys.",
	}, func(ctx context.Context, in *backupStorageIn) (*backupStorageOut, error) {
		st, err := svc.CreateStorage(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, st.Name)
		return &backupStorageOut{Body: *st}, nil
	})

	api.Register(r, api.Op{
		ID: "testBackupStorage", Method: http.MethodPost, Path: "/backups/storages/test", Tag: tag, Scope: "backups:write", Idempotent: true, External: true,
		Summary: "Check that a storage is reachable before saving it",
	}, func(ctx context.Context, in *backupTestIn) (*backupTestOut, error) {
		p, err := svc.TestStorage(ctx, in.Body)
		var fe *fielderr.Error
		if errors.As(err, &fe) {
			return nil, apiErr(err)
		}
		return testResult(p, err), nil
	})

	api.Register(r, api.Op{
		ID: "startBackupStorageConnect", Method: http.MethodPost, Path: "/backups/storages/connect", Tag: tag, Scope: "backups:write", Sudo: true, NoMCP: true, External: true,
		Summary:     "Start connecting an OAuth or login storage to its account",
		Description: "Runs the rclone config wizard for the provider with the given settings. Answer each question with answerBackupStorageConnect; when done, pass the session as connect to createBackupStorage or updateBackupStorage. A session lives 15 minutes and is used once.",
	}, func(ctx context.Context, in *backupConnectIn) (*backupConnectOut, error) {
		step, err := svc.StartConnect(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &backupConnectOut{Body: *step}, nil
	})

	api.Register(r, api.Op{
		ID: "answerBackupStorageConnect", Method: http.MethodPost, Path: "/backups/storages/connect/{session}/answer", Tag: tag, Scope: "backups:write", Sudo: true, NoMCP: true, External: true,
		Summary: "Answer the question of a storage connection",
	}, func(ctx context.Context, in *backupConnectAnswerIn) (*backupConnectOut, error) {
		step, err := svc.AnswerConnect(ctx, in.Session, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &backupConnectOut{Body: *step}, nil
	})

	api.Register(r, api.Op{
		ID: "cancelBackupStorageConnect", Method: http.MethodDelete, Path: "/backups/storages/connect/{session}", Tag: tag, Scope: "backups:write", NoMCP: true, External: true,
		Summary:     "Cancel a storage connection",
		Description: "Stops the wizard and its sign-in page and frees them for the next connection. A session that is unknown, already used or not the caller's is left alone.",
	}, func(ctx context.Context, in *backupConnectSessionIn) (*struct{}, error) {
		svc.CancelConnect(ctx, in.Session)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "updateBackupStorage", Method: http.MethodPut, Path: "/backups/storages/{id}", Tag: tag, Scope: "backups:write", Sudo: true, Destructive: true,
		Summary: "Update a storage; omitted secrets keep their stored values", Description: "Secrets are kept only while the endpoint (and the REST user) stay the same; a new endpoint needs them entered again.",
	}, func(ctx context.Context, in *backupStorageUpdateIn) (*backupStorageOut, error) {
		st, err := svc.UpdateStorage(ctx, in.ID, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, st.Name)
		return &backupStorageOut{Body: *st}, nil
	})

	api.Register(r, api.Op{
		ID: "testStoredBackupStorage", Method: http.MethodPost, Path: "/backups/storages/{id}/test", Tag: tag, Scope: "backups:write", Idempotent: true, External: true, NoMCP: true,
		Summary: "Check edited settings of a storage with its stored secrets",
	}, func(ctx context.Context, in *backupTestStoredIn) (*backupTestOut, error) {
		p, err := svc.TestStoredStorage(ctx, in.ID, in.Body)
		var fe *fielderr.Error
		if errors.As(err, &fe) || errors.Is(err, ErrNotFound) {
			return nil, apiErr(err)
		}
		return testResult(p, err), nil
	})

	api.Register(r, api.Op{
		ID: "checkBackupStorage", Method: http.MethodPost, Path: "/backups/storages/{id}/check", Tag: tag, Scope: "backups:write", External: true,
		Summary: "Check the connection to a storage and record the result",
	}, func(ctx context.Context, in *backupIDIn) (*backupStorageOut, error) {
		st, err := svc.CheckStorage(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, st.Name)
		return &backupStorageOut{Body: *st}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteBackupStorage", Method: http.MethodDelete, Path: "/backups/storages/{id}", Tag: tag, Scope: "backups:write", Sudo: true, Destructive: true,
		Summary: "Remove a storage that no set uses; the data in it is kept",
	}, func(ctx context.Context, in *backupIDIn) (*struct{}, error) {
		name, err := svc.DeleteStorage(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, name)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "createBackupSet", Method: http.MethodPost, Path: "/backups/sets", Tag: tag, Scope: "backups:write", Sudo: true, Status: http.StatusCreated, Destructive: true,
		Summary:     "Create a backup set",
		Description: "Sources are PostgreSQL databases (pg_dump -Fc), container volumes (optionally pausing their containers), host paths and the panel itself. A random repository password is generated and sealed; export it with GET /backups/keys.",
	}, func(ctx context.Context, in *backupSetIn) (*backupSetOut, error) {
		set, err := svc.CreateSet(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, set.Name)
		return &backupSetOut{Body: *set}, nil
	})

	api.Register(r, api.Op{
		ID: "getBackupSet", Method: http.MethodGet, Path: "/backups/sets/{id}", Tag: tag, Scope: "backups:read", ReadOnly: true,
		Summary: "A backup set with its repositories and runs state",
	}, func(ctx context.Context, in *backupIDIn) (*backupSetOut, error) {
		set, err := svc.Set(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &backupSetOut{Body: *set}, nil
	})

	api.Register(r, api.Op{
		ID: "updateBackupSet", Method: http.MethodPut, Path: "/backups/sets/{id}", Tag: tag, Scope: "backups:write", Sudo: true, Destructive: true,
		Summary: "Update a backup set",
	}, func(ctx context.Context, in *backupSetUpdateIn) (*backupSetOut, error) {
		in.Body.keepOld = omittedKeep(in.RawBody)
		set, err := svc.UpdateSet(ctx, in.ID, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, set.Name)
		return &backupSetOut{Body: *set}, nil
	})

	api.Register(r, api.Op{
		ID: "setBackupSetEnabled", Method: http.MethodPut, Path: "/backups/sets/{id}/enabled", Tag: tag, Scope: "backups:write", Destructive: true, SudoIf: "the schedule is turned off",
		Summary: "Pause or resume the schedule of a set",
	}, func(ctx context.Context, in *backupEnabledIn) (*backupSetOut, error) {
		if err := sudoFor(ctx, in.Body.Enabled); err != nil {
			return nil, err
		}
		set, err := svc.SetEnabled(ctx, in.ID, in.Body.Enabled)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, set.Name)
		audit.Detail(ctx, "enabled", in.Body.Enabled)
		return &backupSetOut{Body: *set}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteBackupSet", Method: http.MethodDelete, Path: "/backups/sets/{id}", Tag: tag, Scope: "backups:write", Sudo: true, Destructive: true,
		Summary:     "Delete a backup set",
		Description: "Snapshots stay in the storages; without the exported repository password they cannot be opened.",
	}, func(ctx context.Context, in *backupIDIn) (*struct{}, error) {
		name, err := svc.DeleteSet(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, name)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "runBackupSet", Method: http.MethodPost, Path: "/backups/sets/{id}/run", Tag: tag, Scope: "backups:write", Status: http.StatusAccepted, Destructive: true, External: true,
		Summary: "Start a backup, a repository check or a test restore (job)",
	}, func(ctx context.Context, in *backupRunIn) (*backupRunOut, error) {
		kind := in.Body.Kind
		if kind == "" {
			kind = "backup"
		}
		run, name, err := svc.Start(ctx, in.ID, kind, "manual", auth.ActorOf(ctx), nil, kind == "backup" && in.Body.NewRepository)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, name)
		audit.Detail(ctx, "kind", kind)
		audit.Detail(ctx, "job", run.JobID)
		return &backupRunOut{Body: *run}, nil
	})

	api.Register(r, api.Op{
		ID: "listBackupRuns", Method: http.MethodGet, Path: "/backups/sets/{id}/runs", Tag: tag, Scope: "backups:read", ReadOnly: true,
		Summary: "Recent runs of a set",
	}, func(ctx context.Context, in *backupRunsIn) (*backupRunsOut, error) {
		items, err := svc.Runs(ctx, in.ID, in.Limit)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &backupRunsOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listBackupSnapshots", Method: http.MethodGet, Path: "/backups/sets/{id}/snapshots", Tag: tag, Scope: "backups:read", ReadOnly: true,
		Summary: "Snapshots of a set in one storage, newest first",
	}, func(ctx context.Context, in *backupSnapshotsIn) (*backupSnapshotsOut, error) {
		items, err := svc.Snapshots(ctx, in.ID, in.Storage, in.At)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &backupSnapshotsOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getBackupSnapshotContents", Method: http.MethodGet, Path: "/backups/sets/{id}/snapshots/{snapshot}", Tag: tag, Scope: "backups:read", ReadOnly: true,
		Summary: "Items stored in a snapshot, read from its manifest",
	}, func(ctx context.Context, in *backupContentsIn) (*backupContentsOut, error) {
		items, unsigned, err := svc.Contents(ctx, in.ID, in.Storage, in.Snapshot, in.At)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &backupContentsOut{}
		out.Body.Items, out.Body.Unsigned = items, unsigned
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listBackupSnapshotFiles", Method: http.MethodGet, Path: "/backups/sets/{id}/snapshots/{snapshot}/files", Tag: tag, Scope: "backups:read", Sudo: true, ReadOnly: true,
		Summary:     "Files in a folder of a snapshot",
		Description: "One level of a folder or volume item, folders first. Archive sets read the whole item file for each listing.",
	}, func(ctx context.Context, in *backupFilesIn) (*backupFilesOut, error) {
		list, err := svc.Files(ctx, in.ID, in.Storage, in.Snapshot, in.Item, in.Path, in.At)
		if err != nil {
			return nil, apiErr(err)
		}
		return &backupFilesOut{Body: *list}, nil
	})

	api.Register(r, api.Op{
		ID: "downloadBackupItem", Produces: []string{"application/octet-stream"}, Method: http.MethodGet, Path: "/backups/sets/{id}/snapshots/{snapshot}/download", Tag: tag, Scope: "backups:read", Sudo: true, ReadOnly: true, NoMCP: true,
		Summary:     "Download one item of a snapshot",
		Description: "A database dump or a single file is sent as it is; volumes, folders and the panel item come as tar.gz built on the fly. With path, only that file or folder of a folder or volume item (archive sets always send tar.gz). Always audited.",
	}, func(ctx context.Context, in *backupDownloadIn) (*huma.StreamResponse, error) {
		d, err := svc.PrepareDownload(ctx, in.ID, in.Storage, in.Snapshot, in.Item, in.Path, in.At)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Force(ctx)
		audit.SetTarget(ctx, in.ID)
		audit.Detail(ctx, "snapshot", in.Snapshot)
		audit.Detail(ctx, "item", in.Item)
		if in.Path != "" {
			audit.Detail(ctx, "path", in.Path)
		}
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			hc.SetHeader("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": d.Name}))
			hc.SetHeader("Cache-Control", "no-store")
			hc.SetHeader("Content-Type", "application/octet-stream")
			if d.File {
				hc.SetHeader("Content-Length", strconv.FormatInt(d.Size, 10))
			}
			bw := bufio.NewWriterSize(hc.BodyWriter(), 256<<10)
			if err := d.Write(ctx, bw); err != nil {
				slog.Warn("backup download", "set", in.ID, "snapshot", in.Snapshot, "item", in.Item, "err", err)
				panic(http.ErrAbortHandler)
			}
			_ = bw.Flush()
		}}, nil
	})

	api.Register(r, api.Op{
		ID: "restoreBackup", Method: http.MethodPost, Path: "/backups/sets/{id}/restore", Tag: tag, Scope: "backups:write", Sudo: true, Destructive: true, Status: http.StatusAccepted, External: true,
		Summary:     "Restore items of a snapshot (job)",
		Description: "original: databases are restored with pg_restore --clean after a safety dump (or into a new database when it is gone); volumes are restored with their containers stopped (a missing volume is created); paths are overwritten in place after a safety snapshot. directory: files are written below target, default <data>/backups/restores/<run>. planBackupRestore previews the same body; the job refuses to start when the preview has blockers.",
	}, func(ctx context.Context, in *backupRestoreIn) (*backupRunOut, error) {
		body := in.Body
		if err := svc.PrepareRestore(ctx, in.ID, &body); err != nil {
			return nil, apiErr(err)
		}
		run, name, err := svc.Start(ctx, in.ID, "restore", "manual", auth.ActorOf(ctx), &body, false)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, name)
		audit.Detail(ctx, "snapshot", body.Snapshot)
		audit.Detail(ctx, "items", body.Items)
		if len(body.Subpaths) > 0 {
			audit.Detail(ctx, "subpaths", body.Subpaths)
		}
		audit.Detail(ctx, "mode", body.Mode)
		if body.AcceptUnsigned {
			audit.Detail(ctx, "accept_unsigned", true)
		}
		audit.Detail(ctx, "job", run.JobID)
		return &backupRunOut{Body: *run}, nil
	})

	api.Register(r, api.Op{
		ID: "planBackupRestore", Method: http.MethodPost, Path: "/backups/sets/{id}/restore/plan", Tag: tag, Scope: "backups:write", Sudo: true, ReadOnly: true,
		Summary:     "Preview a restore",
		Description: "What restoreBackup with the same body would create or replace, the copies kept before a replace, and the blockers. Nothing is written; the restore job checks the same again when it starts.",
	}, func(ctx context.Context, in *backupRestoreIn) (*backupRestorePlanOut, error) {
		plan, err := svc.PlanRestore(ctx, in.ID, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &backupRestorePlanOut{Body: *plan}, nil
	})

	registerSafety(r, svc, runner, tag)
	registerCopies(r, svc, tag)
	registerPanelRestore(r, svc, runner, tag)
	registerForeign(r, svc, runner, tag)
	registerDevices(r, svc, tag)

	api.Register(r, api.Op{
		ID: "exportBackupKeys", Produces: []string{"text/plain"}, Method: http.MethodGet, Path: "/backups/keys", Tag: tag, Scope: "backups:write", Sudo: true, NoMCP: true,
		Summary:     "Download the repository passwords",
		Description: "A text file with RESTIC_REPOSITORY and RESTIC_PASSWORD for every set and storage. Keep it outside the server: without it the snapshots cannot be opened if the server is lost.",
	}, func(ctx context.Context, _ *struct{}) (*huma.StreamResponse, error) {
		iss, err := svc.issueExport(ctx, exportKeys)
		if err != nil {
			return nil, apiErr(err)
		}
		bg := context.WithoutCancel(ctx)
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			hc.SetHeader("Content-Disposition", `attachment; filename="ingrest-backup-keys.txt"`)
			hc.SetHeader("Content-Type", "text/plain; charset=utf-8")
			hc.SetHeader("Cache-Control", "no-store")
			hc.SetHeader("Content-Length", strconv.Itoa(len(iss.text)))
			if _, err := hc.BodyWriter().Write(iss.text); err != nil || !iss.complete {
				return
			}
			if err := svc.markExport(bg, iss); err != nil {
				slog.Error("mark backup keys exported", "err", err)
				return
			}
			svc.changed("exportBackupKeys", "")
		}}, nil
	})

	api.Register(r, api.Op{
		ID: "exportBackupStorageAccess", Produces: []string{"text/plain"}, Method: http.MethodGet, Path: "/backups/storage-access", Tag: tag, Scope: "backups:write", Sudo: true, NoMCP: true,
		Summary:     "Download the storage credentials",
		Description: "An rclone.conf with the credentials of every backup storage: S3 keys, SSH keys, rclone remotes and their crypt keys. With the keys file it restores backups on a new server: ingrest restore --rclone-config.",
	}, func(ctx context.Context, _ *struct{}) (*huma.StreamResponse, error) {
		iss, err := svc.issueExport(ctx, exportAccess)
		if err != nil {
			return nil, apiErr(err)
		}
		bg := context.WithoutCancel(ctx)
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			hc.SetHeader("Content-Disposition", `attachment; filename="ingrest-storage-access.conf"`)
			hc.SetHeader("Content-Type", "text/plain; charset=utf-8")
			hc.SetHeader("Cache-Control", "no-store")
			hc.SetHeader("Content-Length", strconv.Itoa(len(iss.text)))
			if _, err := hc.BodyWriter().Write(iss.text); err != nil || !iss.complete {
				return
			}
			if err := svc.markExport(bg, iss); err != nil {
				slog.Error("mark storage access exported", "err", err)
				return
			}
			svc.changed("exportBackupStorageAccess", "")
		}}, nil
	})

	api.Register(r, api.Op{
		ID: "resumeBackupSchedules", Method: http.MethodDelete, Path: "/backups/restore-hold", Tag: tag, Scope: "backups:write", Status: http.StatusNoContent, Destructive: true,
		Summary:     "Resume scheduled backups after a panel restore",
		Description: "A panel restored from a backup starts with its backup schedules paused (scheduled cron backup jobs and PITR base backups are skipped meanwhile; manual runs work), so it does not write snapshots of a half-restored server into the same repositories or prune the good ones. Restore the data first, then resume. Does nothing when no hold is set.",
	}, func(ctx context.Context, _ *struct{}) (*struct{}, error) {
		h, err := svc.ResumeSchedules(ctx)
		if err != nil {
			return nil, err
		}
		if h != nil {
			audit.SetTarget(ctx, h.Set)
			audit.Detail(ctx, "snapshot", h.Snapshot)
			svc.changed("resumeBackupSchedules", h.SetID)
		}
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "dismissFailedPanelRestore", Method: http.MethodDelete, Path: "/backups/restore-failed", Tag: tag, Scope: "backups:write", Status: http.StatusNoContent,
		Summary:     "Dismiss the notice of a failed panel restore",
		Description: "Removes the restore_failed notice from the backups overview. Does nothing when there is none.",
	}, func(ctx context.Context, _ *struct{}) (*struct{}, error) {
		f, err := svc.DismissRestoreFailed(ctx)
		if err != nil {
			return nil, err
		}
		if f != nil {
			audit.SetTarget(ctx, f.Set)
			audit.Detail(ctx, "snapshot", f.Snapshot)
			svc.changed("dismissFailedPanelRestore", f.SetID)
		}
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "getBackupExport", Method: http.MethodGet, Path: "/backups/exports/{kind}", Tag: tag, Scope: "backups:write", Sudo: true, ReadOnly: true, NoMCP: true,
		Summary:     "Show the keys file or the storage access file",
		Description: "The same text as the downloads, without marking it as saved: call the saved operation once it is copied or stored. Always audited.",
	}, func(ctx context.Context, in *backupExportIn) (*backupExportOut, error) {
		audit.Force(ctx)
		audit.SetTarget(ctx, in.Kind)
		out, err := svc.Export(ctx, in.Kind)
		if err != nil {
			return nil, apiErr(err)
		}
		return &backupExportOut{Body: *out}, nil
	})

	api.Register(r, api.Op{
		ID: "markBackupExportSaved", Method: http.MethodPut, Path: "/backups/exports/{kind}/saved", Tag: tag, Scope: "backups:write", Sudo: true, NoMCP: true, Status: http.StatusNoContent,
		Summary:     "Mark the keys file or the storage access file as saved",
		Description: "Records what the shown text holds: a set, key or storage that is not in it marks the export outdated again. 409 export_expired when the panel no longer knows that text (restarted, or more than an hour passed), 409 export_incomplete for a text with parts that could not be read.",
	}, func(ctx context.Context, in *backupExportSavedIn) (*struct{}, error) {
		if err := svc.MarkExportSaved(ctx, in.Kind, in.Body.Version); err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, in.Kind)
		svc.changed("markBackupExportSaved", in.Kind)
		return nil, nil
	})
}

type backupExportIn struct {
	Kind string `path:"kind" enum:"keys,storage-access"`
}

type backupExportOut struct {
	Body BackupExport
}

type backupExportSavedIn struct {
	Kind string `path:"kind" enum:"keys,storage-access"`
	Body struct {
		Version string `json:"version" maxLength:"64" doc:"version of the text that was saved"`
	}
}
