package postgres

import (
	"context"
	"net/http"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/metrics"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/updlog"
)

type pgPoolerOut struct {
	Body *PgPooler
}

type pgPoolerIn struct {
	ID   string `path:"id" format:"uuid"`
	Body PgPoolerSettings
}

type pgPoolsOut struct {
	Body []PgPool
}

func registerPooler(r *api.Registry, svc *Service, runner *jobs.Runner, tag string) {
	runner.Register(jobs.Kind{Name: JobPooler, Protected: true, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		return nil, svc.runPoolerJob(ctx, run)
	}})

	submit := func(ctx context.Context, name string, p PoolerParams) (*api.Accepted, error) {
		return runner.Accept(ctx, jobs.Spec{Kind: JobPooler, Target: name, LockKey: "pg:" + p.ID, Params: p, Actor: auth.ActorOf(ctx)})
	}

	api.Register(r, api.Op{
		ID: "getPgPooler", Method: http.MethodGet, Path: "/postgres/{id}/pooler", Tag: tag, Scope: "postgres:read", ReadOnly: true,
		Summary:     "Connection pooler of a managed instance",
		Description: "PgBouncer in a container next to the instance (" + PoolerName("<name>") + " on the instance network, port 6432). Apps choose per app whether they connect through it.",
	}, func(ctx context.Context, in *pgIDIn) (*pgPoolerOut, error) {
		p, err := svc.Pooler(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &pgPoolerOut{Body: p}, nil
	})

	api.Register(r, api.Op{
		ID: "updatePgPooler", Method: http.MethodPut, Path: "/postgres/{id}/pooler", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, Idempotent: true, Status: http.StatusAccepted, External: true,
		Summary: "Turn the pooler on or change its settings",
		Description: "Saves the settings and runs a job that pulls the pinned PgBouncer image, creates role " + poolerRole + " with a lookup function for SCRAM secrets of ordinary login roles, " +
			"adds its pg_hba.conf rules when a preset is in use, and starts or reloads the container. Superusers, replication roles and panel roles cannot log in through the pooler. " +
			"Transaction mode breaks session state (SET without LOCAL, advisory locks, LISTEN, temporary tables); list such databases with pool_mode session.",
	}, func(ctx context.Context, in *pgPoolerIn) (*api.Accepted, error) {
		inst, err := svc.managedRow(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, inst.Name)
		if svc.busy(ctx, inst.ID, inst.Name) {
			return nil, apiErr(ErrJobActive)
		}
		previous := svc.poolerImageOf(ctx, in.ID).image
		p, created, err := svc.SavePooler(ctx, in.ID, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		if created || previous == p.Image {
			previous = ""
		}
		audit.Detail(ctx, "pool_mode", p.Settings.PoolMode)
		audit.Detail(ctx, "max_db_connections", p.Settings.MaxDBConnections)
		acc, err := submit(ctx, inst.Name, PoolerParams{ID: inst.ID, Action: poolerApply, First: created, Previous: previous})
		if err != nil && created {
			_ = svc.forgetPooler(context.WithoutCancel(ctx), inst.ID)
		}
		return acc, err
	})

	api.Register(r, api.Op{
		ID: "deletePgPooler", Method: http.MethodDelete, Path: "/postgres/{id}/pooler", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary:     "Turn the pooler off",
		Description: "Removes the container, role " + poolerRole + " and its lookup function. Apps that connect through the pooler lose the database until they are switched to a direct connection.",
	}, func(ctx context.Context, in *pgIDIn) (*api.Accepted, error) {
		inst, err := svc.managedRow(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, inst.Name)
		if svc.busy(ctx, inst.ID, inst.Name) {
			return nil, apiErr(ErrJobActive)
		}
		if _, err := svc.poolerRow(ctx, in.ID); err != nil {
			return nil, apiErr(err)
		}
		return submit(ctx, inst.Name, PoolerParams{ID: inst.ID, Action: poolerRemove})
	})

	api.Register(r, api.Op{
		ID: "listPgPoolerPools", Method: http.MethodGet, Path: "/postgres/{id}/pooler/pools", Tag: tag, Scope: "postgres:read", ReadOnly: true,
		Summary: "Live pools of the pooler", Description: "SHOW POOLS from the PgBouncer admin console: clients active and waiting, server connections and the longest wait per database and user.",
	}, func(ctx context.Context, in *pgIDIn) (*pgPoolsOut, error) {
		list, err := svc.PoolerPools(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &pgPoolsOut{Body: list}, nil
	})

	api.Register(r, api.Op{
		ID: "getPgPoolerStats", Method: http.MethodGet, Path: "/postgres/{id}/pooler/stats", Tag: tag, Scope: "postgres:read", ReadOnly: true,
		Summary:     "Pooler traffic over time",
		Description: "Per database series from SHOW STATS, one point a minute: <database>.tps (transactions per second), <database>.qps (queries per second), <database>.wait (average client wait for a server, ms). Rolled up like host metrics.",
	}, func(ctx context.Context, in *pgPoolerStatsIn) (*pgPoolerStatsOut, error) {
		if _, err := svc.managedRow(ctx, in.ID); err != nil {
			return nil, apiErr(err)
		}
		out := &pgPoolerStatsOut{}
		out.Body.Range, out.Body.Series = in.Range, []metrics.MetricsSeries{}
		if svc.deps.Metrics == nil {
			return out, nil
		}
		prefix := PoolerSeries(in.ID)
		step, from, to, series, err := svc.deps.Metrics.Series(ctx, in.Range, prefix)
		if err != nil {
			return nil, err
		}
		for i := range series {
			series[i].Name = strings.TrimPrefix(series[i].Name, prefix)
		}
		out.Body.Step, out.Body.From, out.Body.To, out.Body.Series = step, from, to, series
		return out, nil
	})
}

type pgPoolerStatsIn struct {
	ID    string `path:"id" format:"uuid"`
	Range string `query:"range" enum:"1h,6h,24h,7d,30d" default:"1h"`
}

type pgPoolerStatsOut struct {
	Body struct {
		Range  string                  `json:"range"`
		Step   int64                   `json:"step"`
		From   int64                   `json:"from"`
		To     int64                   `json:"to"`
		Series []metrics.MetricsSeries `json:"series"`
	}
}

func (s *Service) runPoolerJob(ctx context.Context, run *jobs.Run) error {
	var p PoolerParams
	if err := run.Params(&p); err != nil {
		return err
	}
	before := s.poolerImageOf(ctx, p.ID)
	if p.Previous != "" {
		before.image = p.Previous
	}
	err := s.RunPooler(ctx, run, p)
	s.recordUpgrade(ctx, run, updlog.KindPooler, before, s.poolerImageOf(ctx, p.ID), p.Image, err)
	return err
}
