package egress

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/resolver"
)

const (
	tag        = "Outbound"
	scopeRead  = "egress:read"
	scopeWrite = "egress:write"
	scopeDNS   = "dns:read"
)

func apiErr(err error) error {
	var fe *fielderr.Error
	switch {
	case errors.As(err, &fe):
		return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Msg)
	case errors.Is(err, ErrNotFound):
		return api.NewError(http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrDisabled):
		return api.Conflict("disabled", err.Error())
	}
	return err
}

type emptyIn struct{}

type emptyOut struct{}

type statusOut struct {
	Body *OutboundStatus
}

type planDNSIn struct {
	Body OutboundDNSApply
}

type planConnIn struct {
	Body OutboundConnApply
}

type planOut struct {
	Body *OutboundPlan
}

type listIn struct {
	Range    string `query:"range" enum:"1h,24h,7d,30d" default:"24h"`
	Workload string `query:"workload" maxLength:"200"`
	Query    string `query:"q" maxLength:"200"`
	Limit    int    `query:"limit" minimum:"1" maximum:"1000" default:"500"`
}

type destsOut struct {
	Body struct {
		Items []OutboundDestination `json:"items"`
	}
}

type namesOut struct {
	Body struct {
		Items []OutboundName `json:"items"`
	}
}

type rawOut struct {
	Body struct {
		Items []resolver.RawQuery `json:"items"`
		Reset bool                `json:"reset" doc:"The log was cleared or moved past after: items are a full list, drop the rows kept from earlier calls."`
	}
}

type rawIn struct {
	Workload string    `query:"workload" maxLength:"200"`
	Query    string    `query:"q" maxLength:"200"`
	Limit    int       `query:"limit" minimum:"1" maximum:"2000" default:"500"`
	After    time.Time `query:"after" doc:"Only queries newer than this time, for polling: pass the at of the newest row already shown."`
}

type summaryIn struct {
	Range string `query:"range" enum:"1h,24h,7d,30d" default:"24h"`
}

type summaryOut struct {
	Body *OutboundSummary
}

type dnsSettingsIn struct {
	Body OutboundDNSSettings
}

type dnsSettingsOut struct {
	Body OutboundDNSSettings
}

type connSettingsIn struct {
	Body OutboundConnSettings
}

type connSettingsOut struct {
	Body OutboundConnSettings
}

type rulesOut struct {
	Body struct {
		Items []OutboundRule `json:"items"`
	}
}

type ruleIn struct {
	Body OutboundRuleInput
}

type ruleIDIn struct {
	ID   string `path:"id"`
	Body OutboundRuleInput
}

type ruleDelIn struct {
	ID string `path:"id"`
}

type ruleOut struct {
	Body *OutboundRule
}

type dryRunOut struct {
	Body *OutboundDryRun
}

type policiesOut struct {
	Body struct {
		Items []OutboundPolicy `json:"items"`
	}
}

type policyIn struct {
	Workload string `query:"workload" required:"true" maxLength:"200"`
	Body     OutboundPolicyInput
}

type policyDelIn struct {
	Workload string `query:"workload" required:"true" maxLength:"200"`
}

type policyOut struct {
	Body *OutboundPolicy
}

type baselineIn struct {
	Workload string `query:"workload" required:"true" maxLength:"200"`
}

type baselineOut struct {
	Body *OutboundBaseline
}

func Register(r *api.Registry, s *Service) {
	api.Register(r, api.Op{
		ID: "getOutbound", Method: http.MethodGet, Path: "/outbound", Tag: tag, Scope: scopeRead, ReadOnly: true, NoAudit: true,
		Summary:     "State of the DNS resolver and connection tracking on this node",
		Description: "Both features are off by default. While one is off, nothing of it runs on the host.",
	}, func(ctx context.Context, _ *emptyIn) (*statusOut, error) {
		st, err := s.Status(ctx)
		if err != nil {
			return nil, err
		}
		return &statusOut{Body: st}, nil
	})

	api.Register(r, api.Op{
		ID: "planOutboundDNS", Method: http.MethodPost, Path: "/outbound/dns/plan", Tag: tag, Scope: scopeRead, ReadOnly: true, NoAudit: true,
		Summary:     "Show what turning the resolver on or off changes",
		Description: "Lists host changes, conflicts, reasons it cannot be applied and the containers that need a restart. Changes nothing.",
	}, func(ctx context.Context, in *planDNSIn) (*planOut, error) {
		p, err := s.PlanDNS(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &planOut{Body: p}, nil
	})

	api.Register(r, api.Op{
		ID: "applyOutboundDNS", Method: http.MethodPost, Path: "/outbound/dns/apply", Tag: tag, Scope: scopeWrite, Sudo: true, Destructive: true, Status: http.StatusAccepted, External: true,
		Summary:     "Turn the resolver on or off",
		Description: "Starts a job. Turning it on points Docker at the resolver; with restart Docker restarts, otherwise containers pick it up on their next restart. Turning it off restores the old settings and keeps a plain pass-through until no running container uses the resolver.",
	}, func(ctx context.Context, in *planDNSIn) (*api.Accepted, error) {
		id, err := s.SubmitDNS(ctx, in.Body, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		return api.NewAccepted(id, "queued"), nil
	})

	api.Register(r, api.Op{
		ID: "restartOutboundPending", Method: http.MethodPost, Path: "/outbound/dns/restart-pending", Tag: tag, Scope: scopeWrite, Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary:     "Restart containers that wait for a DNS change",
		Description: "Starts a job that restarts the listed pending containers one by one.",
	}, func(ctx context.Context, _ *emptyIn) (*api.Accepted, error) {
		id, err := s.SubmitRestart(ctx, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		return api.NewAccepted(id, "queued"), nil
	})

	api.Register(r, api.Op{
		ID: "planOutboundConnections", Method: http.MethodPost, Path: "/outbound/connections/plan", Tag: tag, Scope: scopeRead, ReadOnly: true, NoAudit: true,
		Summary:     "Show what turning connection tracking on or off changes",
		Description: "Changes nothing.",
	}, func(ctx context.Context, in *planConnIn) (*planOut, error) {
		p, err := s.PlanConn(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &planOut{Body: p}, nil
	})

	api.Register(r, api.Op{
		ID: "applyOutboundConnections", Method: http.MethodPost, Path: "/outbound/connections/apply", Tag: tag, Scope: scopeWrite, Sudo: true, Status: http.StatusAccepted,
		Summary:     "Turn connection tracking on or off",
		Description: "Starts a job. Outbound TCP connections come from the runtime security agent, which must be on; the job adds the nftables table that allowlists use.",
	}, func(ctx context.Context, in *planConnIn) (*api.Accepted, error) {
		id, err := s.SubmitConn(ctx, in.Body, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		return api.NewAccepted(id, "queued"), nil
	})

	api.Register(r, api.Op{
		ID: "getOutboundSummary", Method: http.MethodGet, Path: "/outbound/summary", Tag: tag, Scope: scopeRead, ReadOnly: true, NoAudit: true,
		Summary:     "Totals per workload and per hour",
		Description: "Connections, bytes and DNS counters.",
	}, func(ctx context.Context, in *summaryIn) (*summaryOut, error) {
		res, err := s.Summary(ctx, in.Range)
		if err != nil {
			return nil, err
		}
		return &summaryOut{Body: res}, nil
	})

	api.Register(r, api.Op{
		ID: "listOutboundDestinations", Method: http.MethodGet, Path: "/outbound/destinations", Tag: tag, Scope: scopeRead, ReadOnly: true, NoAudit: true,
		Summary:     "Where workloads connect to",
		Description: "One row per workload, address, port and protocol, newest first. Counters cover the whole retention period; range only selects rows seen in it. Host is the DNS name of the address when known.",
	}, func(ctx context.Context, in *listIn) (*destsOut, error) {
		items, err := s.Destinations(ctx, Filter{Range: in.Range, Workload: in.Workload, Query: in.Query, Limit: in.Limit})
		if err != nil {
			return nil, err
		}
		out := &destsOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listOutboundNames", Method: http.MethodGet, Path: "/outbound/names", Tag: tag, Scope: scopeDNS, ReadOnly: true, NoAudit: true,
		Summary:     "Names workloads resolve",
		Description: "Aggregated per workload and name, newest first. Counters cover the whole retention period; range only selects names seen in it. DNS history is sensitive, so it has its own scope.",
	}, func(ctx context.Context, in *listIn) (*namesOut, error) {
		items, err := s.Names(ctx, Filter{Range: in.Range, Workload: in.Workload, Query: in.Query, Limit: in.Limit})
		if err != nil {
			return nil, err
		}
		out := &namesOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listOutboundQueries", Method: http.MethodGet, Path: "/outbound/queries", Tag: tag, Scope: scopeDNS, ReadOnly: true, NoAudit: true,
		Summary:     "Last raw DNS queries, newest first",
		Description: "Kept only in the memory of the resolver and only when raw logging is on. They survive a panel restart, not a resolver restart.",
	}, func(ctx context.Context, in *rawIn) (*rawOut, error) {
		items, reset, err := s.RawQueries(ctx, Filter{Workload: in.Workload, Query: in.Query, Limit: in.Limit, After: in.After})
		if err != nil {
			return nil, err
		}
		out := &rawOut{}
		out.Body.Items, out.Body.Reset = items, reset
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "updateOutboundDNSSettings", Method: http.MethodPut, Path: "/outbound/dns/settings", Tag: tag, Scope: scopeWrite, Sudo: true, Destructive: true, External: true,
		Summary:     "Upstreams, cache and retention of the resolver",
		Description: "Upstreams see every name, so changing them needs sudo. An upstream that leads back to the resolver is refused.",
	}, func(ctx context.Context, in *dnsSettingsIn) (*dnsSettingsOut, error) {
		res, err := s.SaveDNS(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &dnsSettingsOut{Body: res}, nil
	})

	api.Register(r, api.Op{
		ID: "updateOutboundConnectionSettings", Method: http.MethodPut, Path: "/outbound/connections/settings", Tag: tag, Scope: scopeWrite, Destructive: true,
		Summary:     "Retention and learning period of connection tracking",
		Description: "New destinations raise no alerts during the learning period of a workload.",
	}, func(ctx context.Context, in *connSettingsIn) (*connSettingsOut, error) {
		res, err := s.SaveConn(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &connSettingsOut{Body: res}, nil
	})

	api.Register(r, api.Op{
		ID: "clearOutboundData", Method: http.MethodDelete, Path: "/outbound/data", Tag: tag, Scope: scopeWrite, Sudo: true, Destructive: true, Status: http.StatusNoContent,
		Summary:     "Delete collected names and connections",
		Description: "Rules and allowlists stay.",
	}, func(ctx context.Context, _ *emptyIn) (*emptyOut, error) {
		return nil, s.ClearData(ctx)
	})

	api.Register(r, api.Op{
		ID: "listOutboundRules", Method: http.MethodGet, Path: "/outbound/rules", Tag: tag, Scope: scopeRead, ReadOnly: true, NoAudit: true,
		Summary:     "DNS blocks and overrides",
		Description: "A rule for a workload wins over a global one.",
	}, func(ctx context.Context, _ *emptyIn) (*rulesOut, error) {
		items, err := s.Rules(ctx)
		if err != nil {
			return nil, err
		}
		out := &rulesOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "dryRunOutboundRule", Method: http.MethodPost, Path: "/outbound/rules/dry-run", Tag: tag, Scope: scopeRead, ReadOnly: true, NoAudit: true,
		Summary:     "Show which recent names a rule would affect",
		Description: "Changes nothing.",
	}, func(ctx context.Context, in *ruleIn) (*dryRunOut, error) {
		res, err := s.DryRunRule(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &dryRunOut{Body: res}, nil
	})

	api.Register(r, api.Op{
		ID: "createOutboundRule", Method: http.MethodPost, Path: "/outbound/rules", Tag: tag, Scope: scopeWrite, Sudo: true, Destructive: true,
		Summary:     "Add a DNS block or override",
		Description: "Needs sudo, because an override redirects traffic.",
	}, func(ctx context.Context, in *ruleIn) (*ruleOut, error) {
		res, err := s.CreateRule(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &ruleOut{Body: res}, nil
	})

	api.Register(r, api.Op{
		ID: "updateOutboundRule", Method: http.MethodPut, Path: "/outbound/rules/{id}", Tag: tag, Scope: scopeWrite, Sudo: true, Destructive: true,
		Summary:     "Change a DNS block or override",
		Description: "Needs sudo, because an override redirects traffic.",
	}, func(ctx context.Context, in *ruleIDIn) (*ruleOut, error) {
		res, err := s.UpdateRule(ctx, in.ID, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &ruleOut{Body: res}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteOutboundRule", Method: http.MethodDelete, Path: "/outbound/rules/{id}", Tag: tag, Scope: scopeWrite, Sudo: true, Status: http.StatusNoContent, Destructive: true,
		Summary:     "Delete a DNS block or override",
		Description: "Takes effect at once.",
	}, func(ctx context.Context, in *ruleDelIn) (*emptyOut, error) {
		return nil, apiErr(s.DeleteRule(ctx, in.ID))
	})

	api.Register(r, api.Op{
		ID: "listOutboundPolicies", Method: http.MethodGet, Path: "/outbound/policies", Tag: tag, Scope: scopeRead, ReadOnly: true, NoAudit: true,
		Summary:     "Egress allowlists",
		Description: "Modes: report shows what would be blocked, enforce drops other destinations.",
	}, func(ctx context.Context, _ *emptyIn) (*policiesOut, error) {
		items, err := s.Policies(ctx)
		if err != nil {
			return nil, err
		}
		out := &policiesOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getOutboundBaseline", Method: http.MethodGet, Path: "/outbound/baseline", Tag: tag, Scope: scopeRead, ReadOnly: true, NoAudit: true,
		Summary:     "Learned destinations of a workload",
		Description: "Names and direct addresses seen so far, used to start an allowlist.",
	}, func(ctx context.Context, in *baselineIn) (*baselineOut, error) {
		res, err := s.Baseline(ctx, in.Workload)
		if err != nil {
			return nil, err
		}
		return &baselineOut{Body: res}, nil
	})

	api.Register(r, api.Op{
		ID: "saveOutboundPolicy", Method: http.MethodPut, Path: "/outbound/policies", Tag: tag, Scope: scopeWrite, Sudo: true, Destructive: true,
		Summary:     "Set the egress allowlist of a workload",
		Description: "Rootful containers and stacks only, not host networking. Enforce needs the resolver and connection tracking on, and the container must already use the resolver. The check works on addresses, so names on a shared address are allowed together.",
	}, func(ctx context.Context, in *policyIn) (*policyOut, error) {
		res, err := s.SavePolicy(ctx, in.Workload, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &policyOut{Body: res}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteOutboundPolicy", Method: http.MethodDelete, Path: "/outbound/policies", Tag: tag, Scope: scopeWrite, Sudo: true, Status: http.StatusNoContent, Destructive: true,
		Summary:     "Remove the egress allowlist of a workload",
		Description: "The workload may connect anywhere again.",
	}, func(ctx context.Context, in *policyDelIn) (*emptyOut, error) {
		return nil, apiErr(s.DeletePolicy(ctx, in.Workload))
	})
}
