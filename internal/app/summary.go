package app

import (
	"context"
	"slices"
	"time"

	"github.com/ingrest-dev/ingrest/internal/alerts"
	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/node"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/summary"
)

func (a *App) summaryDeps() summary.Deps {
	return summary.Deps{
		Store: a.Store, Host: a.summaryHost, Address: a.HostAddr.Main, Metrics: a.summaryMetrics, Incidents: a.summaryIncidents, Backup: a.summaryBackup, Devices: a.summaryDevices,
		Fingerprint: func() string { return a.Controller.Fingerprint() },
		Remote: func(id string) (summary.Remote, bool) {
			st, ok := a.Controller.Status(id)
			return summary.Remote{Online: st.Online, Version: st.Version, Node: st.Node, Part: st.Summary}, ok
		},
	}
}

func (a *App) summaryHost(ctx context.Context) (*summary.SummaryHost, error) {
	n, ok := a.Nodes.Get(node.LocalID)
	if !ok {
		return nil, nil
	}
	h, err := n.Host(ctx)
	if err != nil {
		return nil, err
	}
	return &summary.SummaryHost{Hostname: h.Hostname, Platform: h.Platform, Version: h.Version, UptimeSeconds: int64(h.Uptime.Seconds())}, nil
}

func (a *App) summaryMetrics(ctx context.Context) (cpu *float64, memory, disk *summary.SummaryUsage) {
	if smp, ok := a.Metrics.Latest(); ok {
		cpu, memory = &smp.CPU, &summary.SummaryUsage{Used: uint64(smp.MemUsed), Total: uint64(smp.MemTotal)}
	}
	for _, m := range a.Metrics.Mounts(ctx) {
		if m.Path == "/" {
			disk = &summary.SummaryUsage{Used: uint64(max(m.Used, 0)), Total: uint64(max(m.Total, 0))}
		}
	}
	return cpu, memory, disk
}

func (a *App) summaryIncidents(ctx context.Context) ([]summary.SummaryIncident, error) {
	open, _, err := a.Alerts.Incidents(ctx, 0)
	if err != nil {
		return nil, err
	}
	now := store.Now()
	out := make([]summary.SummaryIncident, 0, len(open))
	for _, i := range open {
		if i.RuleKind == alerts.KindNodeOffline {
			continue
		}
		if i.MutedUntil != nil && !i.MutedUntil.After(now) {
			i.MutedUntil = nil
		}
		out = append(out, summary.SummaryIncident{ID: i.ID, Kind: i.RuleKind, Severity: i.Severity, Title: i.Title, StartedAt: i.StartedAt, MutedUntil: i.MutedUntil})
	}
	return out, nil
}

func (a *App) summaryBackup(ctx context.Context) (*summary.SummaryBackup, error) {
	sets, err := a.Backups.Health(ctx)
	if err != nil || len(sets) == 0 {
		return nil, err
	}
	out := &summary.SummaryBackup{OK: true}
	var last time.Time
	for _, s := range sets {
		if s.LastStored != nil && s.LastStored.After(last) {
			last = *s.LastStored
		}
		out.OK = out.OK && !slices.ContainsFunc(s.Failures, func(f backups.HealthFailure) bool { return f.Kind == "backup" })
	}
	if !last.IsZero() {
		out.At = &last
	}
	return out, nil
}

func (a *App) summaryDevices(ctx context.Context) ([]summary.SummaryDevice, error) {
	list, err := a.Backups.DeviceSignals(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]summary.SummaryDevice, 0, len(list))
	for _, d := range list {
		out = append(out, summary.SummaryDevice{ID: d.ID, Due: d.Due, Wanted: d.Wanted})
	}
	return out, nil
}
