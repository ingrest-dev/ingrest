package containers

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

type ctrSettingsOut struct {
	Body ContainerSettings
}

type ctrSettingsIn struct {
	Body ContainerSettings
}

type ctrEventsIn struct {
	Since time.Time `query:"since" doc:"Default 24 hours before until"`
	Until time.Time `query:"until" doc:"Default now"`
	Type  string    `query:"type" enum:"container,image,network,volume," doc:"Only this object type"`
}

type ctrEventsOut struct {
	Body struct {
		Items     []ContainerEvent `json:"items"`
		Truncated bool             `json:"truncated" doc:"More events happened in the range than the 2000 returned"`
		Warnings  []string         `json:"warnings" doc:"Runtimes whose events could not be read"`
	}
}

func widensPrune(cur, next PrunePolicy) bool {
	if !next.Auto {
		return false
	}
	if !cur.Auto || next.MinAgeHours < cur.MinAgeHours {
		return true
	}
	return slices.ContainsFunc(next.Categories, func(k string) bool { return !slices.Contains(cur.Categories, k) })
}

func registerSettings(r *api.Registry, svc *Service) {
	api.Register(r, api.Op{
		ID: "getContainerSettings", Method: http.MethodGet, Path: "/containers/settings", Tag: "Containers", Scope: "containers:read", ReadOnly: true,
		Summary:     "Defaults for new containers and the prune policy",
		Description: "`defaults` prefill the create form in the UI; the API and MCP create calls take every field explicitly. `prune.min_age_hours` guards every prune, manual ones included unless they pass their own `min_age_hours`.",
	}, func(ctx context.Context, _ *ctrEmpty) (*ctrSettingsOut, error) {
		st, err := svc.Settings(ctx)
		if err != nil {
			return nil, err
		}
		return &ctrSettingsOut{Body: st}, nil
	})

	api.Register(r, api.Op{
		ID: "updateContainerSettings", Method: http.MethodPut, Path: "/containers/settings", Tag: "Containers", Scope: "containers:write", SudoIf: "the change turns on the daily prune, adds a category to it or lowers its age guard",
		Summary: "Change the container defaults and the prune policy",
	}, func(ctx context.Context, in *ctrSettingsIn) (*ctrSettingsOut, error) {
		cur, err := svc.Settings(ctx)
		if err != nil {
			return nil, err
		}
		if widensPrune(cur.Prune, in.Body.Prune) {
			if !auth.Elevated(ctx) {
				return nil, api.Forbidden("sudo_required", "widening the daily prune needs sudo")
			}
		}
		st, err := svc.SaveSettings(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &ctrSettingsOut{Body: st}, nil
	})

	api.Register(r, api.Op{
		ID: "listContainerEvents", Method: http.MethodGet, Path: "/containers/events", Tag: "Containers", Scope: "containers:read", ReadOnly: true,
		Summary:     "Runtime events of containers, images, networks and volumes",
		Description: "Reads the event history of every runtime, newest first, for up to 7 days. Docker keeps only the last events in memory and loses them on restart. Live events arrive on the realtime topic `containers`.",
	}, func(ctx context.Context, in *ctrEventsIn) (*ctrEventsOut, error) {
		items, truncated, warns, err := svc.History(ctx, EventsQuery{Since: in.Since, Until: in.Until, Type: in.Type})
		if err != nil {
			return nil, apiErr(err)
		}
		out := &ctrEventsOut{}
		out.Body.Items, out.Body.Truncated, out.Body.Warnings = items, truncated, warns
		return out, nil
	})
}
