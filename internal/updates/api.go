package updates

import (
	"context"
	"net/http"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/updlog"
	"github.com/ingrest-dev/ingrest/internal/updpolicy"
)

const Tag = "Updates"

const tag = Tag

var groupKinds = map[string][]string{
	GroupPanel:  {updlog.KindPanel},
	GroupDeps:   {updlog.KindEdge, updlog.KindPostgres, updlog.KindPooler, updlog.KindComponent},
	GroupSystem: {updlog.KindDocker, updlog.KindOS},
}

type overviewOut struct {
	Body *UpdatesSummary
}

type policyOut struct {
	Body *PolicyView
}

type policyIn struct {
	Body updpolicy.UpdatePolicy
}

type historyIn struct {
	Group    string    `query:"group" enum:"panel,deps,system," doc:"Only this group: panel; deps is the web server, PostgreSQL and the pooler; system is Docker Engine and OS packages"`
	Before   time.Time `query:"before" doc:"Entries older than this time, for the next page"`
	BeforeID string    `query:"before_id" doc:"With before: also entries at that time whose id sorts below this one"`
	Limit    int       `query:"limit" minimum:"1" maximum:"200" default:"50"`
}

type historyOut struct {
	Body struct {
		Items []updlog.UpdateEntry `json:"items"`
		More  bool                 `json:"more" doc:"Older entries exist: pass the time and id of the last item as before and before_id"`
	}
}

func Register(r *api.Registry, svc *Service, runner *jobs.Runner) {
	runner.Register(jobs.Kind{Name: JobCheck, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		return nil, svc.Check(ctx, run)
	}})

	api.Register(r, api.Op{
		ID: "getUpdates", Method: http.MethodGet, Path: "/updates", Tag: tag, Scope: "updates:read", ReadOnly: true,
		Summary:     "Everything the panel updates",
		Description: "The panel, its containers (web server, PostgreSQL, pooler), the components pinned by the panel release, Docker Engine and OS packages: versions, available updates, running jobs and updates stuck after a failed attempt. Install them with applyPanelUpdate, updateWebServerImage, updateComponent (name from this list), installRuntime and runOSAutoUpdates.",
	}, func(ctx context.Context, _ *struct{}) (*overviewOut, error) {
		o, err := svc.Overview(ctx)
		if err != nil {
			return nil, err
		}
		return &overviewOut{Body: o}, nil
	})

	api.Register(r, api.Op{
		ID: "checkUpdates", Method: http.MethodPost, Path: "/updates/check", Tag: tag, Scope: "updates:write", Status: http.StatusAccepted, External: true,
		Summary:     "Check every source now (job)",
		Description: "Checks the panel release channel, the web server image manifest, Docker Engine and OS packages one after another.",
	}, func(ctx context.Context, _ *struct{}) (*api.Accepted, error) {
		actor := auth.ActorOf(ctx)
		return runner.Accept(ctx, jobs.Spec{Kind: JobCheck, Target: "updates", LockKey: JobCheck, Actor: actor})
	})

	runner.Register(jobs.Kind{Name: JobPolicy, Protected: true, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var in updpolicy.UpdatePolicy
		if err := run.Params(&in); err != nil {
			return nil, err
		}
		return nil, svc.SavePolicy(ctx, run, in)
	}})

	api.Register(r, api.Op{
		ID: "getUpdatePolicy", Method: http.MethodGet, Path: "/updates/policy", Tag: tag, Scope: "updates:read", ReadOnly: true,
		Summary:     "Update policy and maintenance window",
		Description: "What each kind installs on its own and when, the daily one-hour window and the last run inside it. Without a saved policy it is derived from the panel and OS update settings.",
	}, func(ctx context.Context, _ *struct{}) (*policyOut, error) {
		v, err := svc.PolicyView(ctx)
		if err != nil {
			return nil, err
		}
		return &policyOut{Body: v}, nil
	})

	api.Register(r, api.Op{
		ID: "updateUpdatePolicy", Method: http.MethodPut, Path: "/updates/policy", Tag: tag, Scope: "updates:write", Sudo: true, Destructive: true, External: true, Status: http.StatusAccepted,
		Summary:     "Save the update policy (job)",
		Description: "Stores the policy and writes the panel and unattended-upgrades settings that follow from it. Installs inside the window run in order: user containers, web server, Docker Engine, OS packages, panel.",
	}, func(ctx context.Context, in *policyIn) (*api.Accepted, error) {
		if err := updpolicy.Validate(in.Body); err != nil {
			return nil, api.NewError(http.StatusUnprocessableEntity, "invalid", err.Error())
		}
		actor := auth.ActorOf(ctx)
		return runner.Accept(ctx, jobs.Spec{Kind: JobPolicy, Target: "policy", LockKey: "osupdates.auto", Actor: actor, Params: in.Body})
	})

	api.Register(r, api.Op{
		ID: "listUpdateHistory", Method: http.MethodGet, Path: "/updates/history", Tag: tag, Scope: "updates:read", ReadOnly: true,
		Summary:     "Installed, failed and rolled back updates",
		Description: "Newest first; the panel keeps the last 1000 entries.",
	}, func(ctx context.Context, in *historyIn) (*historyOut, error) {
		limit := in.Limit
		if limit == 0 {
			limit = 50
		}
		list, err := svc.d.History.List(ctx, groupKinds[in.Group], in.Before, in.BeforeID, limit+1)
		if err != nil {
			return nil, err
		}
		out := &historyOut{}
		out.Body.More = len(list) > limit
		out.Body.Items = list[:min(len(list), limit)]
		return out, nil
	})
}
