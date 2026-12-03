package edge

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

type EdgeCacheZone struct {
	Name     string `json:"name" maxLength:"31" doc:"Lowercase letters, digits and dashes"`
	MaxSize  string `json:"max_size,omitempty" maxLength:"8" example:"1g" doc:"Disk limit; default 1g"`
	Keys     int    `json:"keys,omitempty" minimum:"0" maximum:"1024" doc:"Memory for cache keys in MiB (about 8000 keys per MiB); default 10"`
	Inactive string `json:"inactive,omitempty" maxLength:"8" example:"1d" doc:"Entries not requested for this long are removed; default 1d"`
}

var (
	zoneNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)
	zoneSizeRe = regexp.MustCompile(`^[1-9][0-9]{0,5}[kmg]$`)
	zoneTimeRe = regexp.MustCompile(`^[1-9][0-9]{0,4}[smhd]$`)
)

func CacheZoneName(name string) string { return "ingrest_zone_" + name }

func (p Paths) CacheZoneDir(name string) string { return filepath.Join(p.Cache, "zones", name) }

func (z EdgeCacheZone) Defaults() EdgeCacheZone {
	z.MaxSize = cmp.Or(z.MaxSize, "1g")
	z.Inactive = cmp.Or(z.Inactive, "1d")
	if z.Keys == 0 {
		z.Keys = 10
	}
	return z
}

func validCacheZones(zones []EdgeCacheZone) error {
	seen := map[string]bool{}
	for i, z := range zones {
		switch {
		case !zoneNameRe.MatchString(z.Name):
			return fmt.Errorf("%w: cache zone %d: the name must be 1-31 lowercase letters, digits or dashes", ErrInvalid, i+1)
		case seen[z.Name]:
			return fmt.Errorf("%w: cache zone %s is listed twice", ErrInvalid, z.Name)
		case z.MaxSize != "" && !zoneSizeRe.MatchString(z.MaxSize):
			return fmt.Errorf("%w: cache zone %s: max size must look like 512m or 2g", ErrInvalid, z.Name)
		case z.Inactive != "" && !zoneTimeRe.MatchString(z.Inactive):
			return fmt.Errorf("%w: cache zone %s: inactive must look like 30m, 12h or 7d", ErrInvalid, z.Name)
		case z.Keys < 0 || z.Keys > 1024:
			return fmt.Errorf("%w: cache zone %s: keys must be 1-1024 MiB", ErrInvalid, z.Name)
		}
		seen[z.Name] = true
	}
	return nil
}

func (m *Manager) cacheZoneLines(s Settings) []string {
	out := make([]string, 0, len(s.CacheZones))
	for _, z := range s.CacheZones {
		z = z.Defaults()
		out = append(out, fmt.Sprintf("proxy_cache_path %s levels=1:2 keys_zone=%s:%dm max_size=%s inactive=%s use_temp_path=off;", m.paths.CacheZoneDir(z.Name), CacheZoneName(z.Name), z.Keys, z.MaxSize, z.Inactive))
	}
	return out
}

func (m *Manager) CacheZones(ctx context.Context) ([]EdgeCacheZone, error) {
	s, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	if s.CacheZones == nil {
		return []EdgeCacheZone{}, nil
	}
	return s.CacheZones, nil
}

func (m *Manager) SetCacheZones(ctx context.Context, zones []EdgeCacheZone, meta Meta, dryRun bool) (string, error) {
	if zones == nil {
		zones = []EdgeCacheZone{}
	}
	return m.change(ctx, func(s *Settings) { s.CacheZones = zones }, meta, dryRun)
}

type cacheZonesOut struct {
	Body struct {
		Items []EdgeCacheZone `json:"items"`
	}
}

type cacheZonesIn struct {
	DryRun bool `query:"dry_run" doc:"Return the configuration diff without applying it"`
	Body   struct {
		Items []EdgeCacheZone `json:"items" maxItems:"50"`
	}
}

func RegisterCacheZones(r *api.Registry, m *Manager) {
	tag := "Web server"
	api.Register(r, api.Op{
		ID: "listWebServerCacheZones", Method: http.MethodGet, Path: "/webserver/cache-zones", Tag: tag, Scope: "webserver:read", ReadOnly: true,
		Summary: "Shared proxy cache zones that sites can use",
	}, func(ctx context.Context, _ *empty) (*cacheZonesOut, error) {
		zones, err := m.CacheZones(ctx)
		if err != nil {
			return nil, err
		}
		out := &cacheZonesOut{}
		out.Body.Items = zones
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "updateWebServerCacheZones", Method: http.MethodPut, Path: "/webserver/cache-zones", Tag: tag, Scope: "webserver:write", Idempotent: true,
		Summary:     "Replace the shared proxy cache zones",
		Description: "Applies the configuration right away when the web server is running. A zone used by a site cannot be removed.",
	}, func(ctx context.Context, in *cacheZonesIn) (*edgeChangeOut, error) {
		before, err := m.CacheZones(ctx)
		if err != nil {
			return nil, err
		}
		diff, err := m.SetCacheZones(ctx, in.Body.Items, Meta{Actor: auth.ActorOf(ctx), Message: "cache zones"}, in.DryRun)
		if err != nil {
			return nil, apiErr(err)
		}
		if !in.DryRun {
			audit.SetTarget(ctx, ContainerName)
			audit.Detail(ctx, "diff", audit.Diff(before, in.Body.Items))
		}
		return &edgeChangeOut{Body: edgeChangeBody{DryRun: in.DryRun, Diff: diff}}, nil
	})
}
