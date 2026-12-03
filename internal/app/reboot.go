package app

import (
	"context"
	"io"
	"time"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/cron"
	"github.com/ingrest-dev/ingrest/internal/hostsys"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/reboot"
)

func (a *App) newReboot() *reboot.Service {
	return reboot.New(reboot.Deps{
		Store: a.Store,
		Required: func(ctx context.Context) bool {
			st, err := a.OS.Status(ctx)
			return err == nil && st.RebootRequired
		},
		Busy:       a.rebootBusy,
		Containers: a.rebootContainers,
		Unsafe:     a.PG.Unsafe,
		Recovered:  a.PG.Recovered,
		Notify:     a.Alerts.Reboot,
		Silence: func(ctx context.Context, until time.Time) error {
			return a.Alerts.Silence(ctx, until, "reboot")
		},
		Unsilence: a.Alerts.Unsilence,
		Reboot:    a.Host.Reboot,
		BootID:    hostsys.BootID,
	})
}

func (a *App) cronReboot(ctx context.Context, run cron.RebootRun, out io.Writer) (func(ok bool), error) {
	return a.Reboot.Run(ctx, reboot.Params{RunID: run.RunID, JobID: run.JobID, OnlyRequired: run.Required, Lead: run.Lead}, out)
}

func (a *App) rebootBusy(ctx context.Context, runID string) ([]string, error) {
	var out []string
	for _, st := range []jobs.Status{jobs.StatusRunning, jobs.StatusQueued} {
		list, err := a.Jobs.List(ctx, jobs.ListFilter{Status: string(st), Limit: hostJobLimit})
		if err != nil {
			return nil, err
		}
		for _, j := range list {
			name := j.Kind
			if j.Target != "" {
				name += " " + j.Target
			}
			out = append(out, name)
		}
	}
	return append(out, a.Cron.Active(runID)...), nil
}

func (a *App) rebootContainers(ctx context.Context) ([]string, error) {
	list, err := a.Ctrs.List(ctx)
	if err != nil {
		return nil, err
	}
	return rebootNames(list), nil
}

func rebootNames(list []containers.ContainerSummary) []string {
	var out []string
	for _, c := range list {
		if c.State != "running" || (c.System && c.RestartPolicy == "no") {
			continue
		}
		name := c.Name
		if c.Runtime != "docker" {
			name = c.Runtime + "/" + name
		}
		out = append(out, name)
	}
	return out
}
