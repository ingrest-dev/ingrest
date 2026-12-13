package app

import (
	"context"
	"time"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/report"
)

func (a *App) reportSources() report.Sources {
	src := report.Sources{
		Q:                a.Store.Q,
		MetricStats:      a.Metrics.Stats,
		Mounts:           a.Metrics.Mounts,
		DiskScan:         a.Maint.LastScan,
		Sites:            a.Sites.List,
		SiteTotals:       a.Analytics.Totals,
		ShieldConfig:     a.Shield.Config,
		Certs:            a.Certs.List,
		ShieldOverview:   a.Monitor.Overview,
		ShieldTop:        a.Monitor.Top,
		FirewallCounters: a.FW.Counters,
		FirewallLists:    a.FW.Lists,
		Fail2ban:         a.Fail2ban.Status,
		SSH:              a.Logs.SSHSummary,
		Incidents:        a.Alerts.Incidents,
		Drift:            a.Drift.List,
		GuardState:       a.Guard.AgentState,
		VulnStatus:       a.Vulns.Status,
		VulnAdvisories:   a.Vulns.Advisories,
		VulnResponses:    a.Vulns.Responses,
		Outbound:         a.Egress.Summary,
		Backups:          a.Backups.Health,
		CronFailing:      a.Cron.Failing,
		SysTasks:         a.Sys.List,
		OSUpdates:        a.OS.Status,
		UpdateLog:        a.History.List,
		Crashes:          a.Crash.List,
		PanelUpdate:      a.Panel.UpdateStatus,
		Engine:           a.dockerInfo,
		LogCounts:        a.Logs.LevelCounts,
		Containers: func(ctx context.Context) ([]containers.ContainerSummary, error) {
			return a.Ctrs.Cached(ctx, time.Minute)
		},
		Nodes: a.alertNodes,
	}
	if a.PG != nil {
		src.PgStats, src.PgReplicas = a.PG.Stats, a.PG.ReplicaLags
	}
	return src
}
