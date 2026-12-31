package firewall

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/server"
)

type fwEmpty struct{}

type fwTraceIn struct {
	Address  string `query:"address" required:"true" maxLength:"64"`
	Port     int    `query:"port" required:"true" minimum:"1" maximum:"65535"`
	Protocol string `query:"protocol" default:"tcp" enum:"tcp,udp"`
	Forward  bool   `query:"forward" doc:"Check a port published by a container instead of a host port"`
}

type fwTraceOut struct {
	Body Trace
}

type fwStateOut struct {
	Body State
}

type fwApplyIn struct {
	DryRun bool `query:"dry_run" doc:"Validate and return the ruleset diff without applying it"`
	Body   Config
}

type fwChangeOut struct {
	Body Change
}

type fwConfirmIn struct {
	DryRun bool   `query:"dry_run" doc:"Return the id and the diff of the pending change without confirming it"`
	Change string `query:"change" maxLength:"64" doc:"Id from dry_run: confirm only this change, refuse when another one is pending"`
}

type fwConfirmOut struct {
	Body struct {
		PendingChange
		State
	}
}

type fwSetIn struct {
	Set string `path:"set" enum:"allowlist,blocklist"`
}

type fwEntriesOut struct {
	Body struct {
		Items []Entry `json:"items"`
	}
}

type fwEntryIn struct {
	Set  string `path:"set" enum:"allowlist,blocklist"`
	Body struct {
		CIDR    string `json:"cidr" maxLength:"64" doc:"IP address or CIDR"`
		Comment string `json:"comment,omitempty" maxLength:"128"`
		TTL     int    `json:"ttl,omitempty" minimum:"0" maximum:"31536000" doc:"Seconds until the entry expires; 0 keeps it"`
	}
}

type fwEntryOut struct {
	Body Entry
}

type fwEntryPatchIn struct {
	Set  string `path:"set" enum:"allowlist,blocklist"`
	ID   string `path:"id" format:"uuid"`
	Body struct {
		Comment *string `json:"comment,omitempty" maxLength:"128"`
		TTL     *int    `json:"ttl,omitempty" minimum:"0" maximum:"31536000" doc:"Seconds from now until the entry expires; 0 makes it permanent; omit to keep the current expiry"`
	}
}

type fwEntryIDIn struct {
	Set string `path:"set" enum:"allowlist,blocklist"`
	ID  string `path:"id" format:"uuid"`
}

type fwExposureOut struct {
	Body struct {
		Items []Exposure `json:"items"`
	}
}

type fwCountersIn struct {
	Hours int `query:"hours" default:"24" minimum:"1" maximum:"168"`
}

type fwCountersOut struct {
	Body struct {
		Hours int       `json:"hours"`
		Items []Counter `json:"items"`
	}
}

type fwListsOut struct {
	Body struct {
		Items []ListStatus `json:"items"`
	}
}

func apiErr(err error) error {
	var fe *fielderr.Error
	var te *TestError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &fe):
		return api.Invalid("invalid_firewall", "body."+fe.Field, fe.Msg, err.Error())
	case errors.As(err, &te):
		e := api.NewError(http.StatusUnprocessableEntity, "nft_check_failed", te.Output)
		if te.Field != "" {
			e.Errors = []*huma.ErrorDetail{{Location: "body." + te.Field, Message: te.Output}}
		}
		return e
	case errors.Is(err, ErrNotFound):
		return api.NotFound()
	case errors.Is(err, ErrNoChange):
		return api.Conflict("no_pending_change", err.Error())
	case errors.Is(err, ErrOtherChange):
		return api.Conflict("other_change", err.Error())
	case errors.Is(err, ErrExpired):
		return api.Conflict("expired", err.Error())
	case errors.Is(err, errNoNFT):
		return api.Conflict("nft_missing", err.Error())
	}
	return err
}

func Register(r *api.Registry, s *Service) {
	tag := "Firewall"
	registerIntel(r, s, tag)
	api.Register(r, api.Op{
		ID: "getFirewall", Method: http.MethodGet, Path: "/firewall", Tag: tag, Scope: "firewall:read", ReadOnly: true,
		Summary: "Firewall configuration and status",
	}, func(ctx context.Context, _ *fwEmpty) (*fwStateOut, error) {
		st, err := s.State(ctx)
		if err != nil {
			return nil, err
		}
		return &fwStateOut{Body: *st}, nil
	})

	api.Register(r, api.Op{
		ID: "applyFirewall", Method: http.MethodPut, Path: "/firewall", Tag: tag, Scope: "firewall:write", Sudo: true, External: true,
		Summary: "Apply firewall configuration",
		Description: "Applies the rules immediately. Confirm the change with confirmFirewall within 60 seconds, otherwise the previous rules are restored. " +
			"A change that blocks your own address is applied too and listed in lockouts; run it with dry_run first to see them.",
	}, func(ctx context.Context, in *fwApplyIn) (*fwChangeOut, error) {
		cfg := in.Body
		if err := normalize(&cfg); err != nil {
			return nil, apiErr(err)
		}
		locks, err := s.Lockouts(ctx, cfg, s.caller(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		ch, err := s.Apply(ctx, cfg, in.DryRun)
		if err != nil {
			return nil, apiErr(err)
		}
		ch.Lockouts = locks
		return &fwChangeOut{Body: *ch}, nil
	})

	api.Register(r, api.Op{
		ID: "confirmFirewall", Method: http.MethodPost, Path: "/firewall/confirm", Tag: tag, Scope: "firewall:write", Sudo: true, Idempotent: true, Destructive: true,
		Summary:     "Confirm the pending firewall change",
		Description: "Makes the change of applyFirewall permanent. Apply it first: with nothing pending there is nothing to confirm.",
		PlanBind:    "change",
	}, func(ctx context.Context, in *fwConfirmIn) (*fwConfirmOut, error) {
		out := &fwConfirmOut{}
		if in.DryRun {
			ch, err := s.PendingChange(ctx)
			if err != nil {
				return nil, apiErr(err)
			}
			out.Body.PendingChange = *ch
		} else if err := s.Confirm(ctx, in.Change); err != nil {
			return nil, apiErr(err)
		}
		st, err := s.State(ctx)
		if err != nil {
			return nil, err
		}
		out.Body.State = *st
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "acceptFirewallData", Method: http.MethodPost, Path: "/firewall/accept-data", Tag: tag, Scope: "firewall:write", Sudo: true, Destructive: true,
		Summary:     "Use the new data of held firewall sources",
		Description: "Replaces the kept addresses of only rules with the current GeoIP and list data. The change must be confirmed within 60 seconds, otherwise the previous rules are restored.",
	}, func(ctx context.Context, _ *fwEmpty) (*fwChangeOut, error) {
		ch, err := s.AcceptData(ctx)
		if err != nil {
			return nil, apiErr(err)
		}
		return &fwChangeOut{Body: *ch}, nil
	})

	api.Register(r, api.Op{
		ID: "traceFirewall", Method: http.MethodGet, Path: "/firewall/trace", Tag: tag, Scope: "firewall:read", ReadOnly: true,
		Summary:     "Walk an address through the firewall",
		Description: "Shows each step in the order it really runs and which one decides for this address, port and protocol. Rules bound to an interface are skipped, because the arriving interface is not known here.",
	}, func(ctx context.Context, in *fwTraceIn) (*fwTraceOut, error) {
		t, err := s.Trace(ctx, in.Address, in.Port, in.Protocol, in.Forward)
		if err != nil {
			return nil, apiErr(err)
		}
		return &fwTraceOut{Body: *t}, nil
	})

	api.Register(r, api.Op{
		ID: "revertFirewall", Method: http.MethodPost, Path: "/firewall/revert", Tag: tag, Scope: "firewall:write", Sudo: true, Idempotent: true,
		Summary: "Revert the pending firewall change",
	}, func(ctx context.Context, _ *fwEmpty) (*fwStateOut, error) {
		if err := s.Revert(ctx); err != nil {
			return nil, apiErr(err)
		}
		st, err := s.State(ctx)
		if err != nil {
			return nil, err
		}
		return &fwStateOut{Body: *st}, nil
	})

	api.Register(r, api.Op{
		ID: "getFirewallExposure", Method: http.MethodGet, Path: "/firewall/exposure", Tag: tag, Scope: "firewall:read", ReadOnly: true,
		Summary:     "Listening ports and their reachability",
		Description: "Host sockets and container-published ports with the verdict an outside address would get under the active rules.",
	}, func(ctx context.Context, _ *fwEmpty) (*fwExposureOut, error) {
		list, err := s.Exposure(ctx)
		if err != nil {
			return nil, err
		}
		out := &fwExposureOut{}
		out.Body.Items = list
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listFirewallEntries", Method: http.MethodGet, Path: "/firewall/sets/{set}/entries", Tag: tag, Scope: "firewall:read", ReadOnly: true,
		Summary: "List allowlist or blocklist entries",
	}, func(ctx context.Context, in *fwSetIn) (*fwEntriesOut, error) {
		list, err := s.Entries(ctx, in.Set)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &fwEntriesOut{}
		out.Body.Items = list
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "addFirewallEntry", Method: http.MethodPost, Path: "/firewall/sets/{set}/entries", Tag: tag, Scope: "firewall:write", Sudo: true, Destructive: true,
		Status: http.StatusCreated, Summary: "Add an address to the allowlist or blocklist",
	}, func(ctx context.Context, in *fwEntryIn) (*fwEntryOut, error) {
		entry := EntryInput{CIDR: in.Body.CIDR, Comment: in.Body.Comment, TTL: time.Duration(in.Body.TTL) * time.Second}
		e, err := s.AddEntry(ctx, in.Set, entry, s.caller(ctx).IP)
		if err != nil {
			return nil, apiErr(err)
		}
		return &fwEntryOut{Body: *e}, nil
	})

	api.Register(r, api.Op{
		ID: "updateFirewallEntry", Method: http.MethodPatch, Path: "/firewall/sets/{set}/entries/{id}", Tag: tag, Scope: "firewall:write", Destructive: true,
		Sudo: true, Idempotent: true, Summary: "Change the comment or expiry of an allowlist or blocklist entry",
	}, func(ctx context.Context, in *fwEntryPatchIn) (*fwEntryOut, error) {
		upd := EntryUpdate{Comment: in.Body.Comment}
		if in.Body.TTL != nil {
			ttl := time.Duration(*in.Body.TTL) * time.Second
			upd.TTL = &ttl
		}
		e, err := s.UpdateEntry(ctx, in.Set, in.ID, upd, s.caller(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		return &fwEntryOut{Body: *e}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteFirewallEntry", Method: http.MethodDelete, Path: "/firewall/sets/{set}/entries/{id}", Tag: tag, Scope: "firewall:write", Destructive: true,
		Sudo: true, Idempotent: true, Summary: "Remove an allowlist or blocklist entry",
	}, func(ctx context.Context, in *fwEntryIDIn) (*fwEmpty, error) {
		return nil, apiErr(s.DeleteEntry(ctx, in.Set, in.ID, s.caller(ctx)))
	})
}

func registerIntel(r *api.Registry, s *Service, tag string) {
	api.Register(r, api.Op{
		ID: "getFirewallCounters", Method: http.MethodGet, Path: "/firewall/counters", Tag: tag, Scope: "firewall:read", ReadOnly: true,
		Summary:     "Packets matched per rule",
		Description: "Sums sampled nftables counters. Keys: rule:<id>, access:<service>, blocklist, geo, asn, list:<id>, ssh_rate and policy.",
	}, func(ctx context.Context, in *fwCountersIn) (*fwCountersOut, error) {
		items, err := s.Counters(ctx, in.Hours)
		if err != nil {
			return nil, err
		}
		out := &fwCountersOut{}
		out.Body.Hours, out.Body.Items = in.Hours, items
		return out, nil
	})
	api.Register(r, api.Op{
		ID: "listFirewallLists", Method: http.MethodGet, Path: "/firewall/lists", Tag: tag, Scope: "firewall:read", ReadOnly: true,
		Summary:     "Reputation list subscriptions",
		Description: "Lists come from the firewall configuration; their state shows the last download. They are refreshed every 6 hours.",
	}, func(ctx context.Context, _ *fwEmpty) (*fwListsOut, error) {
		items, err := s.Lists(ctx)
		if err != nil {
			return nil, err
		}
		out := &fwListsOut{}
		out.Body.Items = items
		return out, nil
	})
	api.Register(r, api.Op{
		ID: "updateFirewallLists", Method: http.MethodPost, Path: "/firewall/lists/update", Tag: tag, Scope: "firewall:write", External: true,
		Summary: "Download the reputation lists now",
	}, func(ctx context.Context, _ *fwEmpty) (*fwListsOut, error) {
		err := s.UpdateLists(context.WithoutCancel(ctx), true)
		if errors.Is(err, ErrListsBusy) {
			return nil, api.Conflict("busy", err.Error())
		}
		items, lerr := s.Lists(ctx)
		if lerr != nil {
			return nil, lerr
		}
		out := &fwListsOut{}
		out.Body.Items = items
		return out, nil
	})
}

func (s *Service) caller(ctx context.Context) Caller {
	if p := auth.PrincipalFrom(ctx); p != nil && p.Remote {
		return Caller{IP: httpx.AgentPeer(ctx).Unmap()}
	}
	ip := callerIP(ctx).Unmap()
	c := CallerFrom(ctx, ip, s.panelPort())
	c.public = server.OnPublic(ctx)
	if p := auth.PrincipalFrom(ctx); p != nil && !viaLocalSocket(p) && ip.IsLoopback() {
		c.Panel = ip
	}
	return c
}

func viaLocalSocket(p *auth.Principal) bool {
	return p.Source == auth.SourceCLI || p.Source == auth.SourceMCP && p.Actor == "local" && p.IP == netip.IPv6Loopback()
}

func callerIP(ctx context.Context) netip.Addr {
	if p := auth.PrincipalFrom(ctx); p != nil {
		return p.IP
	}
	return netip.Addr{}
}
