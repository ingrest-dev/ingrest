package report

import (
	"context"
	"time"

	"github.com/ingrest-dev/ingrest/internal/alerts"
	"github.com/ingrest-dev/ingrest/internal/analytics"
	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/certs"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/crash"
	"github.com/ingrest-dev/ingrest/internal/cron"
	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/egress"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fail2ban"
	"github.com/ingrest-dev/ingrest/internal/firewall"
	"github.com/ingrest-dev/ingrest/internal/logs"
	"github.com/ingrest-dev/ingrest/internal/maint"
	"github.com/ingrest-dev/ingrest/internal/metrics"
	"github.com/ingrest-dev/ingrest/internal/osupdates"
	"github.com/ingrest-dev/ingrest/internal/panel"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/shield"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/systasks"
	"github.com/ingrest-dev/ingrest/internal/updlog"
	"github.com/ingrest-dev/ingrest/internal/vulns"
)

type Sources struct {
	Now func() time.Time
	Q   *db.Queries

	MetricStats func(ctx context.Context, prefix string, from, to time.Time) (map[string]metrics.MetricStat, time.Time, error)
	Mounts      func(ctx context.Context) []metrics.MetricsMount
	DiskScan    func(ctx context.Context) (maint.DiskScan, bool, error)

	Sites        func(ctx context.Context) ([]sites.Site, error)
	SiteTotals   func(ctx context.Context, from, to time.Time) ([]analytics.SiteTotal, error)
	ShieldConfig func(ctx context.Context) (shield.Config, error)
	Certs        func(ctx context.Context) ([]certs.Certificate, error)

	ShieldOverview func(ctx context.Context, hours int) (*shield.ShieldOverview, error)
	ShieldTop      func(ctx context.Context, hours, limit int) ([]shield.ShieldSource, error)

	FirewallCounters func(ctx context.Context, hours int) ([]firewall.Counter, error)
	FirewallLists    func(ctx context.Context) ([]firewall.ListStatus, error)
	Fail2ban         func(ctx context.Context) (*fail2ban.Fail2banStatus, error)

	SSH func(ctx context.Context, from time.Time) (logs.SSHSummary, error)

	Incidents func(ctx context.Context, resolved int) ([]alerts.AlertIncident, []alerts.AlertIncident, error)
	Drift     func() []drift.Item

	GuardState func(ctx context.Context) string

	VulnStatus     func(ctx context.Context) (*vulns.VulnStatus, error)
	VulnAdvisories func(ctx context.Context, all bool) ([]vulns.VulnAdvisory, error)
	VulnResponses  func(ctx context.Context, live bool) ([]vulns.VulnResponse, error)

	Outbound func(ctx context.Context, rng string) (*egress.OutboundSummary, error)

	Backups func(ctx context.Context) ([]backups.Health, error)

	CronFailing func(ctx context.Context) ([]cron.Health, error)
	SysTasks    func(ctx context.Context) []systasks.SystemTask

	OSUpdates func(ctx context.Context) (*osupdates.OSUpdates, error)
	UpdateLog func(ctx context.Context, kinds []string, before time.Time, beforeID string, limit int) ([]updlog.UpdateEntry, error)

	PanelUpdate func(ctx context.Context) (*panel.PanelUpdate, error)
	Engine      func(ctx context.Context) (engine.Info, error)

	PgStats    func(ctx context.Context) ([]postgres.PgStat, error)
	PgReplicas func(ctx context.Context) ([]postgres.ReplicaLag, error)

	LogCounts func(ctx context.Context, from, to time.Time) ([]logs.LevelCount, time.Time, error)

	Crashes    func(ctx context.Context) ([]crash.CrashEntry, error)
	Containers func(ctx context.Context) ([]containers.ContainerSummary, error)
	Nodes      func(ctx context.Context) ([]alerts.NodeTarget, error)
}
