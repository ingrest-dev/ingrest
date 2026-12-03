package containers

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

type ctrUpdatesOut struct {
	Body UpdatesOverview
}

type ctrUpdateIn struct {
	ctrRuntimeIn
	ID   string `path:"id" minLength:"1" maxLength:"128" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_.-]*$" doc:"Container id or name"`
	Body *struct {
		Snapshot *bool  `json:"snapshot,omitempty" doc:"Snapshot the container's named volumes into the local safety repository first; default true"`
		Tag      string `json:"tag,omitempty" maxLength:"128" pattern:"^[A-Za-z0-9_][A-Za-z0-9_.-]*$" doc:"Move to this newer tag of the same family within the major version; empty: the tag the follow policy offers, or a new digest of the current tag"`
		Digest   bool   `json:"digest,omitempty" doc:"Only pull a new digest of the current tag, even when the follow policy offers a newer tag"`
	} `required:"false"`
}

type ctrPolicyIn struct {
	ctrRuntimeIn
	ID   string `path:"id" minLength:"1" maxLength:"128" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_.-]*$"`
	Body struct {
		When   string `json:"when" enum:"notify,window" doc:"notify: show the update; window: update automatically in the nightly window"`
		Follow string `json:"follow" enum:"digest,security,patch,minor" doc:"digest: a new digest of the same tag; security: also a newer tag of the same major when a scan of it shows fewer fixable vulnerabilities; patch, minor: also newer tags of the same family up to that level (1.2.3 to 1.2.4, or to 1.3.0), and security tags; a new major version is never taken"`
	}
}

type ctrPolicyOut struct {
	Body ContainerUpdateItem
}

func containerLock(runtime, name string) string { return "container:" + runtime + ":" + name }

func (s *Service) submitUpdate(ctx context.Context, runner *jobs.Runner, id, tag string, digest, snapshot bool) (string, *jobs.Job, error) {
	if digest && tag != "" {
		return "", nil, invalid("tag", "a tag and a digest-only update exclude each other")
	}
	name, err := s.CheckUpdate(ctx, id)
	if err != nil {
		return "", nil, err
	}
	h, ins, err := s.find(ctx, id)
	if err != nil {
		return "", nil, err
	}
	if tag == "" && !digest {
		if tag, err = s.offeredTag(ctx, ins.ID); err != nil {
			return "", nil, err
		}
	}
	if tag != "" {
		if _, err := s.tagRef(ctx, h.rt.Name(), ins, tag); err != nil {
			return "", nil, err
		}
	}
	j, err := runner.Submit(ctx, jobs.Spec{Kind: JobUpdate, Target: name, LockKey: s.lockFor(ctx, h.rt.Name(), name, StackRef{Runtime: h.rt.Name(), Project: stackOf(ins.Config.Labels[LabelProject]), Dir: ins.Config.Labels[LabelWorkdir]}), Params: UpdateParams{ID: ins.ID, Runtime: h.rt.Name(), Snapshot: snapshot, Tag: tag}, Actor: auth.ActorOf(ctx)})
	return name, j, err
}

func registerUpdates(r *api.Registry, svc *Service, runner *jobs.Runner) {
	tag := "Containers"
	runner.Register(jobs.Kind{Name: JobCheckUpdates, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		return svc.RunCheckUpdates(ctx, run)
	}})
	runner.Register(jobs.Kind{Name: JobUpdate, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p UpdateParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return nil, svc.RunUpdate(ctx, run, p)
	}})

	api.Register(r, api.Op{
		ID: "listContainerUpdates", Method: http.MethodGet, Path: "/containers/updates", Tag: tag, Scope: "containers:read", ReadOnly: true,
		Summary:     "Image update status",
		Description: "Compares the digest each container runs with the last registry check. Registries are checked once a day; containers with the window policy are updated automatically in the nightly window.",
	}, func(ctx context.Context, _ *struct{}) (*ctrUpdatesOut, error) {
		ov, err := svc.Updates(ctx)
		if err != nil {
			return nil, err
		}
		return &ctrUpdatesOut{Body: *ov}, nil
	})

	api.Register(r, api.Op{
		ID: "checkContainerUpdates", Method: http.MethodPost, Path: "/containers/updates/check", Tag: tag, Scope: "containers:write", Status: http.StatusAccepted, External: true,
		Summary: "Check registries for new image digests now", Description: "Runs as a job; only images pulled from a registry are checked.",
	}, func(ctx context.Context, _ *struct{}) (*api.Accepted, error) {
		return runner.Accept(ctx, jobs.Spec{Kind: JobCheckUpdates, Target: "images", LockKey: "containers:updates", Actor: auth.ActorOf(ctx)})
	})

	api.Register(r, api.Op{
		ID: "updateContainer", Method: http.MethodPost, Path: "/containers/{id}/update", Tag: tag, Scope: "containers:write", Sudo: true, Status: http.StatusAccepted, Destructive: true, External: true,
		Summary:     "Pull the image or a newer tag and recreate the container",
		Description: "Runs as a job. Named volumes are snapshotted first unless snapshot is false; the snapshot is taken while the container runs, so a database in it is only crash-consistent. Standalone containers are recreated with the same configuration and rolled back if the new one exits right away; services of panel-managed stacks are recreated with docker compose, after their bind volumes get the numeric user: of the service as owner.",
	}, func(ctx context.Context, in *ctrUpdateIn) (*api.Accepted, error) {
		tag, digest := "", false
		if in.Body != nil {
			tag, digest = in.Body.Tag, in.Body.Digest
		}
		name, j, err := svc.submitUpdate(in.scoped(ctx), runner, in.ID, tag, digest, in.Body == nil || in.Body.Snapshot == nil || *in.Body.Snapshot)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, name)
		audit.Detail(ctx, "job", j.ID)
		return api.NewAccepted(j.ID, string(j.Status)), nil
	})

	api.Register(r, api.Op{
		ID: "setContainerUpdatePolicy", Method: http.MethodPut, Path: "/containers/{id}/update-policy", Tag: tag, Scope: "containers:write", SudoIf: "when is window, or the stored policy is window",
		Summary: "Set the image update policy", Description: "The policy is stored by runtime and container name, so it survives recreation and follows a rename. Removing the container removes it.",
	}, func(ctx context.Context, in *ctrPolicyIn) (*ctrPolicyOut, error) {
		if !auth.Elevated(ctx) {
			if in.Body.When == "window" {
				return nil, api.Forbidden("sudo_required", "automatic updates need sudo")
			}
			stored, err := svc.StoredPolicy(in.scoped(ctx), in.ID)
			if err != nil {
				return nil, apiErr(err)
			}
			if stored == "window" {
				return nil, api.Forbidden("sudo_required", "changing automatic updates needs sudo")
			}
		}
		it, err := svc.SetPolicy(in.scoped(ctx), in.ID, in.Body.When, in.Body.Follow)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, it.Name)
		audit.Detail(ctx, "policy", it.When+"/"+it.Follow)
		if it.recheck {
			if _, err := runner.Submit(ctx, jobs.Spec{Kind: JobCheckUpdates, Target: "images", LockKey: "containers:updates", Actor: auth.ActorOf(ctx)}); err != nil {
				slog.Warn("schedule image update check", "err", err)
			}
		}
		return &ctrPolicyOut{Body: *it}, nil
	})
}
