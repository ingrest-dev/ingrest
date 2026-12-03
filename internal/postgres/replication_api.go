package postgres

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

type pgReplicationOut struct {
	Body PgReplication
}

type pgReplicaAddIn struct {
	ID   string `path:"id" format:"uuid"`
	Body PgReplicaInput
}

type pgReplicaAddOut struct {
	Body PgReplicaGrant
}

type pgReplicaIn struct {
	ID      string `path:"id" format:"uuid"`
	Replica string `path:"replica" format:"uuid" doc:"Replica id from getPgReplication replicas"`
}

type pgStandbyIn struct {
	Body PgStandbyInput
}

type pgStandbyOut struct {
	Body PgStandbyPrepared
}

type pgStandbySeedIn struct {
	ID   string `path:"id" format:"uuid"`
	Body PgStandbySeedInput
}

type pgFenceIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		Reason string `json:"reason,omitempty" maxLength:"200" doc:"Shown on the fenced instance"`
	}
}

type pgFenceOut struct {
	Body PgFence
}

type pgPromoteIn struct {
	ID   string `path:"id" format:"uuid"`
	Body PgPromoteInput
}

type pgStandbyLoginIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		Password string `json:"password" minLength:"1" maxLength:"256"`
	}
}

type pgReplEndpointIn struct {
	ID   string `path:"id" format:"uuid"`
	Body PgReplEndpointInput
}

func replErr(err error) error {
	if errors.Is(err, ErrEndpoint) {
		return api.Conflict("endpoint", err.Error())
	}
	return apiErr(err)
}

func registerReplication(r *api.Registry, svc *Service, runner *jobs.Runner, tag string) {
	runner.Register(jobs.Kind{Name: JobReplEndpoint, Handler: jobOf(svc.RunEndpoint)})

	runner.Register(jobs.Kind{Name: JobStandbyPromote, Handler: jobOf(svc.RunPromote)})

	runner.Register(jobs.Kind{Name: JobStandbySeed, Handler: jobOf(svc.RunStandbySeed)})

	submit := func(ctx context.Context, id string) (*api.Accepted, error) {
		inst, err := svc.row(ctx, id)
		if err != nil {
			return nil, apiErr(err)
		}
		return runner.Accept(ctx, jobs.Spec{Kind: JobReplEndpoint, Target: inst.Name, LockKey: "pg:" + id, Params: id, Actor: auth.ActorOf(ctx)})
	}
	name := func(ctx context.Context, id string) error {
		inst, err := svc.row(ctx, id)
		if err != nil {
			return apiErr(err)
		}
		audit.SetTarget(ctx, inst.Name)
		return nil
	}

	api.Register(r, api.Op{
		ID: "getPgReplication", Method: http.MethodGet, Path: "/postgres/{id}/replication", Tag: tag, Scope: "postgres:read", ReadOnly: true,
		Summary:     "Replication endpoint of an instance",
		Description: "The endpoint replicas on other servers connect to: advertised address, published port, kept WAL, and what blocks turning it on.",
	}, func(ctx context.Context, in *pgIDIn) (*pgReplicationOut, error) {
		out, err := svc.Replication(ctx, in.ID)
		if err != nil {
			return nil, replErr(err)
		}
		return &pgReplicationOut{Body: *out}, nil
	})

	api.Register(r, api.Op{
		ID: "setPgReplEndpoint", Method: http.MethodPut, Path: "/postgres/{id}/replication/endpoint", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary:     "Turn on or change the replication endpoint (job)",
		Description: "Publishes a second port of the instance on every IPv4 address with TLS 1.3 and a certificate for the advertised address, signed by a CA of this instance. The firewall drops the port for every address that is not a replica of this instance. Turning it on recreates the container, a short restart; changing the address only reloads the certificate. Needs the firewall with container filtering on and an access preset other than open.",
	}, func(ctx context.Context, in *pgReplEndpointIn) (*api.Accepted, error) {
		if err := name(ctx, in.ID); err != nil {
			return nil, err
		}
		if err := svc.SetEndpoint(ctx, in.ID, in.Body); err != nil {
			return nil, replErr(err)
		}
		audit.Detail(ctx, "advertise", in.Body.Advertise)
		return submit(ctx, in.ID)
	})

	api.Register(r, api.Op{
		ID: "deletePgReplEndpoint", Method: http.MethodDelete, Path: "/postgres/{id}/replication/endpoint", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary:     "Turn off the replication endpoint (job)",
		Description: "Recreates the container without the published port and TLS, then removes the certificates.",
	}, func(ctx context.Context, in *pgIDIn) (*api.Accepted, error) {
		if err := name(ctx, in.ID); err != nil {
			return nil, err
		}
		if err := svc.RemoveEndpoint(ctx, in.ID); err != nil {
			return nil, replErr(err)
		}
		return submit(ctx, in.ID)
	})

	api.Register(r, api.Op{
		ID: "addPgReplica", Method: http.MethodPost, Path: "/postgres/{id}/replicas", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, NoMCP: true,
		Summary:     "Register a standby of this instance",
		Description: "Creates the replication role and a physical slot for the standby, signs its certificate request, adds pg_hba lines for its addresses and opens the replication port to them. The answer carries the instance admin password: the standby has the same catalog. Called by the controller while it pairs two servers.",
	}, func(ctx context.Context, in *pgReplicaAddIn) (*pgReplicaAddOut, error) {
		if err := name(ctx, in.ID); err != nil {
			return nil, err
		}
		g, err := svc.AddReplica(ctx, in.ID, in.Body)
		if err != nil {
			return nil, replErr(err)
		}
		audit.Detail(ctx, "replica", g.Replica.ID)
		audit.Detail(ctx, "sources", g.Replica.Sources)
		return &pgReplicaAddOut{Body: *g}, nil
	})

	api.Register(r, api.Op{
		ID: "deletePgReplica", Method: http.MethodDelete, Path: "/postgres/{id}/replicas/{replica}", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, Status: http.StatusNoContent,
		Summary:     "Unregister a standby on the primary",
		Description: "Disconnects the standby, drops its slot and role, removes its pg_hba lines and closes the replication port to its addresses. The standby itself stays on its server. This is the primary's step of removePgReplication; call that on the controller to remove a standby.",
	}, func(ctx context.Context, in *pgReplicaIn) (*struct{}, error) {
		if err := name(ctx, in.ID); err != nil {
			return nil, err
		}
		if err := svc.RemoveReplica(ctx, in.ID, in.Replica); err != nil {
			return nil, replErr(err)
		}
		audit.Detail(ctx, "replica", in.Replica)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "preparePgStandby", Method: http.MethodPost, Path: "/postgres/standbys", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, NoMCP: true,
		Summary:     "Create an empty standby instance",
		Description: "Adds an instance that will hold a copy of a primary on another server, makes a client key and returns its certificate request and the address this server connects from. Called by the controller while it pairs two servers.",
	}, func(ctx context.Context, in *pgStandbyIn) (*pgStandbyOut, error) {
		audit.SetTarget(ctx, in.Body.Name)
		p, err := svc.PrepareStandby(ctx, in.Body)
		if err != nil {
			return nil, replErr(err)
		}
		return &pgStandbyOut{Body: *p}, nil
	})

	api.Register(r, api.Op{
		ID: "seedPgStandby", Method: http.MethodPost, Path: "/postgres/{id}/standby/seed", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, NoMCP: true, Status: http.StatusAccepted,
		Summary:     "Copy the primary into the standby (job)",
		Description: "Stores the certificate signed by the primary and its admin login, then runs pg_basebackup over TLS into an empty volume and starts the standby. Running it again throws away the copy and starts over.",
	}, func(ctx context.Context, in *pgStandbySeedIn) (*api.Accepted, error) {
		if err := name(ctx, in.ID); err != nil {
			return nil, err
		}
		if err := svc.SeedStandby(ctx, in.ID, in.Body); err != nil {
			return nil, replErr(err)
		}
		inst, err := svc.row(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return runner.Accept(ctx, jobs.Spec{Kind: JobStandbySeed, Target: inst.Name, LockKey: "pg:" + in.ID, Params: in.ID, Actor: auth.ActorOf(ctx)})
	})

	api.Register(r, api.Op{
		ID: "setPgStandbyLogin", Method: http.MethodPut, Path: "/postgres/{id}/standby/login", Tag: tag, Scope: "postgres:write", Sudo: true, NoMCP: true, Status: http.StatusNoContent,
		Summary:     "Store the primary's admin password on the standby",
		Description: "The standby has the primary's catalog: after the admin password changed there, the panel here needs the new one to reach the standby.",
	}, func(ctx context.Context, in *pgStandbyLoginIn) (*struct{}, error) {
		if err := name(ctx, in.ID); err != nil {
			return nil, err
		}
		return nil, replErr(svc.SetStandbyLogin(ctx, in.ID, in.Body.Password))
	})

	api.Register(r, api.Op{
		ID: "fencePgInstance", Method: http.MethodPost, Path: "/postgres/{id}/fence", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, ProxyTimeout: 90 * time.Second,
		Summary:     "Stop an instance for good before its standby takes over",
		Description: "Stops the server cleanly and keeps it from starting: start, restart, repair and recreate answer 409 fenced, and the panel stops it again if something starts it. Returns the shutdown checkpoint; a standby that replayed past it has every change. Calling it again on a fenced instance stops it again.",
	}, func(ctx context.Context, in *pgFenceIn) (*pgFenceOut, error) {
		if err := name(ctx, in.ID); err != nil {
			return nil, err
		}
		reason := in.Body.Reason
		if reason == "" {
			reason = "fenced by " + auth.ActorOf(ctx)
		}
		f, err := svc.Fence(ctx, in.ID, reason)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "lsn", f.LSN)
		return &pgFenceOut{Body: *f}, nil
	})

	api.Register(r, api.Op{
		ID: "unfencePgInstance", Method: http.MethodPost, Path: "/postgres/{id}/unfence", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, Status: http.StatusNoContent,
		Summary:     "Let a fenced instance start again",
		Description: "The instance stays stopped; start it after. Only when no other server took over as primary, or when this one was rebuilt: two primaries take writes apart from each other.",
	}, func(ctx context.Context, in *pgIDIn) (*struct{}, error) {
		if err := name(ctx, in.ID); err != nil {
			return nil, err
		}
		return nil, apiErr(svc.Unfence(ctx, in.ID))
	})

	api.Register(r, api.Op{
		ID: "promotePgStandby", Method: http.MethodPost, Path: "/postgres/{id}/promote", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary:     "Make a standby the primary (job)",
		Description: "Works on this server alone, for when the controller or the primary is gone. With wait_lsn from fencing the primary it first replays up to that point; without it primary_stopped must confirm the primary is down. promotePgReplication on the controller fences the primary and calls this.",
	}, func(ctx context.Context, in *pgPromoteIn) (*api.Accepted, error) {
		if err := name(ctx, in.ID); err != nil {
			return nil, err
		}
		p, err := svc.PreparePromote(ctx, in.ID, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		inst, err := svc.row(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return runner.Accept(ctx, jobs.Spec{Kind: JobStandbyPromote, Target: inst.Name, LockKey: "pg:" + in.ID, Params: p, Actor: auth.ActorOf(ctx)})
	})
}
