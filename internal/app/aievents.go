package app

import (
	"context"
	"io"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/ingrest-dev/ingrest/internal/aievents"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/cron"
)

type aiReport struct{ a *App }

func (r aiReport) Check(ctx context.Context, sp cron.CronSpec) error {
	return r.a.AIEvents.Check(ctx, sp)
}

func (r aiReport) Run(ctx context.Context, sp cron.CronSpec, out io.Writer) error {
	return r.a.AIEvents.Run(ctx, sp, out)
}

type osUpdatesFact struct {
	Checked  bool `json:"checked"`
	Pending  int  `json:"pending"`
	Security int  `json:"security"`
	Reboot   bool `json:"reboot_required"`
}

type libraryUpdateFact struct {
	App     string `json:"app"`
	Version string `json:"version"`
	Latest  string `json:"latest"`
}

type backupFact struct {
	Name        string     `json:"name"`
	Scheduled   bool       `json:"scheduled"`
	LastSuccess *time.Time `json:"last_success,omitempty"`
	Failures    int        `json:"recent_failures"`
}

func (a *App) aiFacts() map[string]func(ctx context.Context) (any, error) {
	return map[string]func(ctx context.Context) (any, error){
		"updates": func(ctx context.Context) (any, error) {
			os, err := a.alertOSUpdates(ctx)
			if err != nil {
				return nil, err
			}
			out := map[string]any{"os": osUpdatesFact{Checked: os.Checked, Pending: os.Total, Security: os.Security, Reboot: os.Reboot}}
			if lib, err := a.alertLibraryUpdates(ctx); err == nil {
				apps := []libraryUpdateFact{}
				for _, l := range lib {
					apps = append(apps, libraryUpdateFact{App: l.Name, Version: l.Version, Latest: l.Latest})
				}
				out["library_apps"] = apps
			}
			return out, nil
		},
		"backups": func(ctx context.Context) (any, error) {
			list, err := a.Backups.Health(ctx)
			if err != nil {
				return nil, err
			}
			out := []backupFact{}
			for _, h := range list {
				out = append(out, backupFact{Name: h.Name, Scheduled: h.Scheduled, LastSuccess: h.LastSuccess, Failures: len(h.Failures)})
			}
			return out, nil
		},
	}
}

func (a *App) newAIEvents() *aievents.Service {
	return aievents.New(aievents.Deps{
		Store: a.Store, AI: a.AI, Alerts: a.Alerts, Metrics: a.Metrics, Logs: a.aiLogs, Drift: a.Drift.List, Egress: a.aiEgress,
		Series: a.Metrics, Facts: a.aiFacts(),
		GeoIP: func(ip netip.Addr) (string, string) {
			info := a.GeoIP.Lookup(ip)
			network := info.Org
			if info.ASN != 0 {
				network = "AS" + strconv.FormatUint(uint64(info.ASN), 10) + " " + network
			}
			return info.Country, network
		},
	})
}

func pickContainer(list []containers.ContainerSummary, ref aievents.LogRef) *containers.ContainerSummary {
	for i := range list {
		c := &list[i]
		switch {
		case ref.Container != "" && c.Name == ref.Container,
			ref.Stack != "" && c.Stack == ref.Stack && c.Service == ref.Service,
			ref.Site != "" && slices.ContainsFunc(c.Sites, func(s containers.ContainerSiteRef) bool { return s.Name == ref.Site }):
			return c
		}
	}
	return nil
}

func (a *App) aiLogs(ctx context.Context, ref aievents.LogRef, until time.Time, lines int) (string, []string) {
	list, err := a.Ctrs.Cached(ctx, time.Minute)
	if err != nil {
		return "", nil
	}
	c := pickContainer(list, ref)
	if c == nil {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var out []string
	_ = a.Ctrs.ReadLines(ctx, c.ID, time.Time{}, until, lines, func(l containers.ContainerLogLine) {
		out = append(out, l.Time.UTC().Format(time.TimeOnly)+" "+l.Text)
	})
	return c.Name, out
}

func (a *App) aiEgress() []aievents.EgressFact {
	if a.Egress == nil {
		return nil
	}
	var out []aievents.EgressFact
	for kind, finding := range egressKinds {
		for _, f := range a.Egress.Recent(finding) {
			out = append(out, aievents.EgressFact{Kind: kind, Workload: f.Workload, Target: f.Target})
		}
	}
	return out
}
