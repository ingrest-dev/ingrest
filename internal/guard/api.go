package guard

import (
	"context"
	"errors"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

const (
	tag        = "Runtime"
	scopeRead  = "runtime:read"
	scopeWrite = "runtime:write"
)

type emptyIn struct{}

type statusOut struct {
	Body *RuntimeStatus
}

type applyIn struct {
	Body RuntimeAgentApply
}

type planOut struct {
	Body *RuntimePlan
}

func apiErr(err error) error {
	var be *BlockedError
	var fe *fielderr.Error
	switch {
	case errors.As(err, &be):
		return api.Conflict(be.Code, err.Error())
	case errors.As(err, &fe):
		return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Msg)
	case errors.Is(err, ErrNotFound):
		return api.NewError(http.StatusNotFound, "not_found", err.Error())
	}
	return err
}

type listIn struct {
	Range    string `query:"range" enum:"1h,24h,7d,30d,all" default:"7d"`
	Rule     string `query:"rule" maxLength:"64" doc:"A built-in rule or the id of a custom rule"`
	Severity string `query:"severity" enum:",info,warning,critical"`
	Query    string `query:"q" maxLength:"200" doc:"Matches workload, binary or target"`
	Limit    int    `query:"limit" minimum:"1" maximum:"1000" default:"500"`
}

type runtimeFindingsOut struct {
	Body struct {
		Items []RuntimeFinding `json:"items"`
	}
}

type idIn struct {
	ID string `path:"id" format:"uuid"`
}

type findingOut struct {
	Body *RuntimeFinding
}

type settingsIn struct {
	Body RuntimeSettings
}

type settingsOut struct {
	Body RuntimeSettings
}

type emptyOut struct{}

func Register(r *api.Registry, s *Service) {
	api.Register(r, api.Op{
		ID: "getRuntime", Method: http.MethodGet, Path: "/runtime", Tag: tag, Scope: scopeRead, ReadOnly: true, NoAudit: true,
		Summary:     "State of runtime security on this node",
		Description: "Runtime security runs the Tetragon eBPF agent in a container. It is off by default; while it is off, nothing of it runs on the host.",
	}, func(ctx context.Context, _ *emptyIn) (*statusOut, error) {
		st, err := s.Status(ctx)
		if err != nil {
			return nil, err
		}
		return &statusOut{Body: st}, nil
	})

	api.Register(r, api.Op{
		ID: "planRuntimeAgent", Method: http.MethodPost, Path: "/runtime/agent/plan", Tag: tag, Scope: scopeRead, ReadOnly: true, NoAudit: true,
		Summary:     "Show what turning runtime security on or off changes",
		Description: "Lists host changes, notes and reasons it cannot be applied. Changes nothing.",
	}, func(ctx context.Context, in *applyIn) (*planOut, error) {
		p, err := s.Plan(ctx, in.Body)
		if err != nil {
			return nil, err
		}
		return &planOut{Body: p}, nil
	})

	api.Register(r, api.Op{
		ID: "applyRuntimeAgent", Method: http.MethodPost, Path: "/runtime/agent/apply", Tag: tag, Scope: scopeWrite, Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary:     "Turn runtime security on or off",
		Description: "Starts a job. Turning it on pulls the pinned Tetragon image and runs it as a privileged container with the host PID namespace; turning it off removes the container and its files.",
	}, func(ctx context.Context, in *applyIn) (*api.Accepted, error) {
		id, err := s.Submit(ctx, in.Body, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		return api.NewAccepted(id, "queued"), nil
	})

	api.Register(r, api.Op{
		ID: "listRuntimeFindings", Method: http.MethodGet, Path: "/runtime/findings", Tag: tag, Scope: scopeRead, ReadOnly: true, NoAudit: true,
		Summary:     "List runtime findings",
		Description: "Suspicious process starts and file writes seen by the agent, one row per rule, workload, binary and target, newest first.",
	}, func(ctx context.Context, in *listIn) (*runtimeFindingsOut, error) {
		items, err := s.List(ctx, ListParams{Range: in.Range, Rule: in.Rule, Severity: in.Severity, Query: in.Query, Limit: in.Limit})
		if err != nil {
			return nil, err
		}
		out := &runtimeFindingsOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getRuntimeFinding", Method: http.MethodGet, Path: "/runtime/findings/{id}", Tag: tag, Scope: scopeRead, ReadOnly: true, NoAudit: true,
		Summary: "Get a runtime finding",
	}, func(ctx context.Context, in *idIn) (*findingOut, error) {
		f, err := s.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &findingOut{Body: f}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteRuntimeFinding", Method: http.MethodDelete, Path: "/runtime/findings/{id}", Tag: tag, Scope: scopeWrite,
		Summary:     "Delete a runtime finding",
		Description: "Removes the row; the next matching event creates it again. An ignore in updateRuntimeSettings stops recording it.",
	}, func(ctx context.Context, in *idIn) (*emptyOut, error) {
		if err := s.Delete(ctx, in.ID); err != nil {
			return nil, apiErr(err)
		}
		return &emptyOut{}, nil
	})

	api.Register(r, api.Op{
		ID: "clearRuntimeFindings", Method: http.MethodDelete, Path: "/runtime/findings", Tag: tag, Scope: scopeWrite, Destructive: true, Idempotent: true,
		Summary: "Delete every runtime finding of this node",
	}, func(ctx context.Context, _ *emptyIn) (*emptyOut, error) {
		if err := s.Clear(ctx); err != nil {
			return nil, err
		}
		return &emptyOut{}, nil
	})

	api.Register(r, api.Op{
		ID: "getRuntimeSettings", Method: http.MethodGet, Path: "/runtime/settings", Tag: tag, Scope: scopeRead, ReadOnly: true, NoAudit: true,
		Summary: "Rules, ignores and retention of runtime security",
	}, func(ctx context.Context, _ *emptyIn) (*settingsOut, error) {
		set, err := s.Settings(ctx)
		if err != nil {
			return nil, err
		}
		return &settingsOut{Body: set}, nil
	})

	api.Register(r, api.Op{
		ID: "updateRuntimeSettings", Method: http.MethodPut, Path: "/runtime/settings", Tag: tag, Scope: scopeWrite, Sudo: true, Destructive: true, Idempotent: true,
		Summary:     "Save rules, ignores and retention",
		Description: "Replaces the whole settings object. Turning a rule off or adding an ignore stops recording matching events; existing findings stay.",
	}, func(ctx context.Context, in *settingsIn) (*settingsOut, error) {
		set, err := s.SaveSettings(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &settingsOut{Body: set}, nil
	})
}
