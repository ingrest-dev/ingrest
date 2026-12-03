package hints

import (
	"context"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
)

type hintsIn struct {
	ID      string `path:"id"`
	Refresh bool   `query:"refresh" doc:"Scan the logs again instead of using the result of the last 10 minutes"`
}

type hintsOut struct {
	Body *SiteHints
}

type siteHintHiddenIn struct {
	ID   string `path:"id"`
	Key  string `path:"key" enum:"compression,ready_copies,asset_cache,http3,http1,proxy_cache,cache_low,shield_probes,images,slow_upstream"`
	Body struct {
		Hidden bool `json:"hidden"`
	}
}

type siteHintHiddenOut struct{}

func Register(r *api.Registry, svc *Service) {
	api.Register(r, api.Op{
		ID: "listSiteRecommendations", Method: http.MethodGet, Path: "/sites/{id}/recommendations", Tag: "Sites", Scope: "sites:read", ReadOnly: true, NoAudit: true,
		Summary:     "Recommendations for a site from its own traffic",
		Description: "Reads the access logs of the last 7 days for this site on request (no background work) and suggests changes: compression, ready compressed copies, long cache for hashed assets, HTTP/3, the HTTP/1.1 share, proxy cache, a Shield preset for probes, large images, a slow backend. The scan is cached for 10 minutes. Nothing is recommended below 500 requests.",
	}, func(ctx context.Context, in *hintsIn) (*hintsOut, error) {
		res, err := svc.Get(ctx, in.ID, in.Refresh)
		if err != nil {
			return nil, err
		}
		return &hintsOut{Body: res}, nil
	})

	api.Register(r, api.Op{
		ID: "setSiteRecommendationHidden", Method: http.MethodPut, Path: "/sites/{id}/recommendations/{key}/hidden", Tag: "Sites", Scope: "sites:write", Idempotent: true,
		Summary:     "Hide a recommendation of a site or show it again",
		Description: "A hidden recommendation stays hidden until it is shown again; it is listed under hidden while it still applies.",
	}, func(ctx context.Context, in *siteHintHiddenIn) (*siteHintHiddenOut, error) {
		return &siteHintHiddenOut{}, svc.SetHidden(ctx, in.ID, in.Key, in.Body.Hidden)
	})
}
