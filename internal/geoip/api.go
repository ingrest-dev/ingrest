package geoip

import (
	"context"
	"errors"
	"net/http"
	"net/netip"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

type geoEmpty struct{}

type geoStatusOut struct {
	Body GeoIPStatus
}

type geoSettingsIn struct {
	Body struct {
		Provider   string  `json:"provider" enum:"iplocation,maxmind,custom,off" doc:"iplocation downloads the public-domain sapics/ip-location-db files without an account; maxmind needs a GeoLite2 account; custom uses files you install; off stops updates"`
		AccountID  string  `json:"account_id,omitempty" maxLength:"12" doc:"MaxMind account id"`
		LicenseKey *string `json:"license_key,omitempty" maxLength:"128" doc:"MaxMind license key; omit to keep the stored one"`
		AutoUpdate bool    `json:"auto_update" doc:"Download fresh databases weekly"`
	}
}

type geoInstallIn struct {
	Name string `path:"name" enum:"country,asn"`
	Body struct {
		Path string `json:"path" maxLength:"4096" doc:"Absolute path of an .mmdb file on this server; a file in upload_dir is removed afterwards"`
	}
}

type geoLookupIn struct {
	IP string `query:"ip" required:"true" maxLength:"64"`
}

type geoLookupOut struct {
	Body struct {
		IP      string `json:"ip"`
		Country string `json:"country,omitempty"`
		ASN     uint32 `json:"asn,omitempty"`
		Org     string `json:"org,omitempty"`
	}
}

func apiErr(err error) error {
	var fe *fielderr.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &fe):
		return api.Invalid("invalid_geoip_settings", "body."+fe.Field, fe.Msg, err.Error())
	case errors.Is(err, ErrDisabled):
		return api.Conflict("disabled", err.Error())
	case errors.Is(err, ErrNotOwn):
		return api.Conflict("not_custom", err.Error())
	}
	return err
}

func Register(r *api.Registry, s *Service) {
	tag := "GeoIP"
	api.Register(r, api.Op{
		ID: "getGeoIP", Method: http.MethodGet, Path: "/geoip", Tag: tag, Scope: "geoip:read", ReadOnly: true,
		Summary: "GeoIP provider, update settings and installed databases",
	}, func(ctx context.Context, _ *geoEmpty) (*geoStatusOut, error) {
		st, err := s.Status(ctx)
		if err != nil {
			return nil, err
		}
		return &geoStatusOut{Body: *st}, nil
	})

	api.Register(r, api.Op{
		ID: "updateGeoIPSettings", Method: http.MethodPut, Path: "/geoip", Tag: tag, Scope: "geoip:write", Idempotent: true,
		Summary: "Change the GeoIP provider and update schedule",
	}, func(ctx context.Context, in *geoSettingsIn) (*geoStatusOut, error) {
		b := in.Body
		if err := s.SaveSettings(ctx, SettingsInput{Provider: b.Provider, AccountID: b.AccountID, LicenseKey: b.LicenseKey, AutoUpdate: b.AutoUpdate}); err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, b.Provider)
		st, err := s.Status(ctx)
		if err != nil {
			return nil, err
		}
		return &geoStatusOut{Body: *st}, nil
	})

	api.Register(r, api.Op{
		ID: "updateGeoIPDatabases", Method: http.MethodPost, Path: "/geoip/update", Tag: tag, Scope: "geoip:write", Status: http.StatusAccepted, External: true,
		Summary: "Download fresh GeoIP databases now", Description: "Runs as a job; the web server picks the new files up without a reload.",
	}, func(ctx context.Context, _ *geoEmpty) (*api.Accepted, error) {
		id, err := s.Submit(ctx, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "job", id)
		return api.NewAccepted(id, "queued"), nil
	})

	api.Register(r, api.Op{
		ID: "installGeoIPDatabase", Method: http.MethodPost, Path: "/geoip/databases/{name}", Tag: tag, Scope: "geoip:write", Sudo: true, Status: http.StatusAccepted,
		Summary: "Install your own GeoIP database from a file on the server", Description: "Runs as a job. The file must be an MMDB with country.iso_code (country) or autonomous_system_number (asn); it is checked before it replaces the current one. The source must be custom first (updateGeoIPSettings with provider custom).",
	}, func(ctx context.Context, in *geoInstallIn) (*api.Accepted, error) {
		id, err := s.Install(ctx, in.Name, in.Body.Path, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, in.Name)
		audit.Detail(ctx, "job", id)
		return api.NewAccepted(id, "queued"), nil
	})

	api.Register(r, api.Op{
		ID: "lookupGeoIP", Method: http.MethodGet, Path: "/geoip/lookup", Tag: tag, Scope: "geoip:read", ReadOnly: true,
		Summary: "Country and autonomous system of an address",
	}, func(ctx context.Context, in *geoLookupIn) (*geoLookupOut, error) {
		ip, err := netip.ParseAddr(in.IP)
		if err != nil {
			return nil, api.BadRequest("invalid_ip", "not an IP address")
		}
		info := s.Lookup(ip)
		out := &geoLookupOut{}
		out.Body.IP, out.Body.Country, out.Body.ASN, out.Body.Org = ip.String(), info.Country, info.ASN, info.Org
		return out, nil
	})
}
