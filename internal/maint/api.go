package maint

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

const (
	tag        = "Disk"
	JobCleanup = "maint.cleanup"
)

type maintSettingsOut struct {
	Body MaintSettings
}

type maintSettingsIn struct {
	Body MaintSettings
}

type diskOverviewOut struct {
	Body struct {
		Filesystems []DiskFilesystem `json:"filesystems"`
		Parts       []DiskPart       `json:"parts" doc:"Largest first"`
	}
}

type diskDirsIn struct {
	Path string `query:"path" default:"/" maxLength:"4096"`
}

type diskDirsOut struct {
	Body DiskDirs
}

type containerLogsOut struct {
	Body struct {
		Items []containers.ContainerLogFile `json:"items" doc:"Largest first"`
	}
}

type cleanupPreviewOut struct {
	Body struct {
		Tasks []CleanupTask `json:"tasks"`
	}
}

type cleanupIn struct {
	Body struct {
		Tasks []string `json:"tasks" minItems:"1" maxItems:"16" enum:"web_logs,container_logs,journal,dangling,build_cache,stopped_containers,recordings,trash,apt_cache"`
	}
}

type rotateOut struct {
	Body struct {
		Rotated []string `json:"rotated"`
	}
}

type CleanupParams struct {
	Tasks []string `json:"tasks"`
}

func apiErr(err error) error {
	var fe *fielderr.Error
	switch {
	case errors.Is(err, ErrBusy):
		return api.Conflict("busy", err.Error())
	case errors.Is(err, edge.ErrNotDeployed):
		return api.Conflict("not_deployed", err.Error())
	case errors.As(err, &fe):
		return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Error())
	}
	return err
}

func Register(r *api.Registry, svc *Service, runner *jobs.Runner) {
	runner.Register(jobs.Kind{Name: JobCleanup, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p CleanupParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return svc.Cleanup(ctx, p.Tasks, run)
	}})

	api.Register(r, api.Op{
		ID: "getMaintSettings", Method: http.MethodGet, Path: "/maintenance/settings", Tag: tag, Scope: "disk:read", ReadOnly: true,
		Summary: "Log rotation settings", Description: "Web server log rotation, log limits for containers the panel creates and journald limits.",
	}, func(ctx context.Context, _ *struct{}) (*maintSettingsOut, error) {
		st, err := svc.Settings(ctx)
		if err != nil {
			return nil, err
		}
		return &maintSettingsOut{Body: st}, nil
	})

	api.Register(r, api.Op{
		ID: "updateMaintSettings", Method: http.MethodPut, Path: "/maintenance/settings", Tag: tag, Scope: "disk:write", Sudo: true, Destructive: true,
		Summary: "Save log rotation settings", Description: "Changed journald limits are written to " + JournalConfPath + " and journald is restarted. Container log limits apply to containers created or recreated afterwards.",
	}, func(ctx context.Context, in *maintSettingsIn) (*maintSettingsOut, error) {
		if err := svc.SaveSettings(ctx, in.Body); err != nil {
			return nil, apiErr(err)
		}
		return &maintSettingsOut{Body: in.Body}, nil
	})

	api.Register(r, api.Op{
		ID: "rotateWebLogs", Method: http.MethodPost, Path: "/maintenance/rotate", Tag: tag, Scope: "disk:write",
		Summary: "Rotate web server logs now",
	}, func(ctx context.Context, _ *struct{}) (*rotateOut, error) {
		names, err := svc.RotateNow(ctx)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &rotateOut{}
		out.Body.Rotated = names
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getDiskOverview", Method: http.MethodGet, Path: "/disk", Tag: tag, Scope: "disk:read", ReadOnly: true,
		Summary: "Filesystems and what takes the space", Description: "Sizes of container images, volumes, build cache, logs, journald, backups and panel data. Directory scans stop after 20 s; partial marks a lower bound.",
	}, func(ctx context.Context, _ *struct{}) (*diskOverviewOut, error) {
		fss, parts, err := svc.Overview(ctx)
		if err != nil {
			return nil, err
		}
		out := &diskOverviewOut{}
		out.Body.Filesystems, out.Body.Parts = fss, parts
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listDiskDirs", Method: http.MethodGet, Path: "/disk/dirs", Tag: tag, Scope: "disk:read", ReadOnly: true,
		Summary: "Sizes of the children of a directory", Description: "Stays on the filesystem of path; stops after 30 s with partial set.",
	}, func(ctx context.Context, in *diskDirsIn) (*diskDirsOut, error) {
		d, err := svc.Dirs(ctx, in.Path)
		if err != nil {
			var fe *fielderr.Error
			if errors.As(err, &fe) {
				return nil, api.Invalid("invalid", "query.path", fe.Msg, fe.Error())
			}
			return nil, err
		}
		return &diskDirsOut{Body: d}, nil
	})

	api.Register(r, api.Op{
		ID: "listContainerLogFiles", Method: http.MethodGet, Path: "/disk/container-logs", Tag: tag, Scope: "disk:read", ReadOnly: true,
		Summary: "Container log files with their limits", Description: "limited is false for file logs without max-size; recreate such containers to apply the current limits.",
	}, func(ctx context.Context, _ *struct{}) (*containerLogsOut, error) {
		out := &containerLogsOut{}
		items, err := svc.d.Containers.LogFiles(ctx)
		if err != nil {
			return nil, err
		}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "previewCleanup", Method: http.MethodGet, Path: "/cleanup", Tag: tag, Scope: "disk:read", ReadOnly: true,
		Summary: "What each cleanup task would remove",
		Description: "web_logs: rotated web server logs except the newest; container_logs: truncate file logs over 1 MiB of containers without limits; journal: vacuum journald to the journal size limit of the log rotation settings; " +
			"dangling, build_cache, stopped_containers: runtime prune; recordings: terminal recordings older than 30 days; trash: empty the file manager trash; apt_cache: apt-get clean.",
	}, func(ctx context.Context, _ *struct{}) (*cleanupPreviewOut, error) {
		out := &cleanupPreviewOut{}
		out.Body.Tasks = svc.Preview(ctx)
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "runCleanup", Method: http.MethodPost, Path: "/cleanup", Tag: tag, Scope: "disk:write", Sudo: true, Destructive: true,
		Summary: "Run cleanup tasks as a job",
	}, func(ctx context.Context, in *cleanupIn) (*api.Accepted, error) {
		keys, err := NormalizeTasks(in.Body.Tasks)
		if err != nil {
			return nil, apiErr(err)
		}
		j, err := runner.Submit(ctx, jobs.Spec{Kind: JobCleanup, Target: strings.Join(keys, ","), LockKey: "cleanup", Params: CleanupParams{Tasks: keys}, Actor: auth.ActorOf(ctx)})
		if err != nil {
			return nil, err
		}
		audit.SetTarget(ctx, strings.Join(keys, ","))
		audit.Detail(ctx, "job", j.ID)
		return api.NewAccepted(j.ID, string(j.Status)), nil
	})
}
