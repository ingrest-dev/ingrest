package analytics

import (
	"context"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
)

type analyticsIn struct {
	ID    string `path:"id"`
	Range string `query:"range" enum:"24h,7d,30d,90d" default:"7d"`
}

type analyticsOut struct {
	Body *SiteAnalytics
}

type trafficIn struct{}

type trafficOut struct {
	Body struct {
		Items []SiteTraffic `json:"items"`
	}
}

func Register(r *api.Registry, svc *Service, siteName func(ctx context.Context, id string) (string, error)) {
	api.Register(r, api.Op{
		ID: "listSiteTraffic", Method: http.MethodGet, Path: "/sites/traffic", Tag: "Sites", Scope: "sites:read", ReadOnly: true, NoAudit: true,
		Summary:     "Requests, 5xx and p95 of every site over the last 24 hours",
		Description: "Hourly request and 5xx counts with the upstream p95 per site name, for the site list. Sites without traffic are absent.",
	}, func(ctx context.Context, _ *trafficIn) (*trafficOut, error) {
		items, err := svc.Traffic(ctx)
		if err != nil {
			return nil, err
		}
		out := &trafficOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getSiteAnalytics", Method: http.MethodGet, Path: "/sites/{id}/analytics", Tag: "Sites", Scope: "sites:read", ReadOnly: true,
		Summary:     "Traffic analytics of a site from the access log",
		Description: "Hourly rollups (daily for 30d and 90d): requests, statuses, traffic, Shield blocks, bots, cache hit ratio, upstream latency percentiles; daily unique visitors and top paths, referrers, countries, browsers, bots, TLS stacks and JA4 fingerprints. Health probes of the panel are excluded.",
	}, func(ctx context.Context, in *analyticsIn) (*analyticsOut, error) {
		name, err := siteName(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		res, err := svc.Query(ctx, name, in.Range)
		if err != nil {
			return nil, err
		}
		return &analyticsOut{Body: res}, nil
	})
}
