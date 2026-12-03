package app

import (
	"context"
	"os/exec"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/hostsys"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/runtimes"
	"github.com/ingrest-dev/ingrest/internal/systemd"
)

const hostJobLimit = 100

func (a *App) hostEngines(ctx context.Context) []hostsys.EngineUse {
	var out []hostsys.EngineUse
	if _, err := exec.LookPath("dockerd"); err == nil {
		u := hostsys.EngineUse{Runtime: string(engine.Docker), Active: systemd.IsActive(ctx, "docker.service")}
		if cfgs, err := a.Runtimes.EngineConfigs(ctx); err == nil {
			for _, c := range cfgs {
				if c.Kind == runtimes.Docker {
					u.LiveRestore = c.Settings.LiveRestore
				}
			}
		}
		if u.Active {
			if i, err := a.dockerInfo(ctx); err == nil {
				u.Containers, u.Running = i.Containers, i.ContainersRunning
			}
		}
		out = append(out, u)
	}
	if st, err := a.Rootless.Status(ctx); err == nil {
		for _, r := range st.Users {
			out = append(out, hostsys.EngineUse{Runtime: r.Runtime, User: r.Name, Active: r.Active, Containers: r.Containers, Running: r.Running})
		}
	}
	return out
}

func (a *App) hostJobs(ctx context.Context) int {
	list, err := a.Jobs.List(ctx, jobs.ListFilter{Status: string(jobs.StatusRunning), Limit: hostJobLimit})
	if err != nil {
		return 0
	}
	return len(list)
}

func (a *App) hostSites(ctx context.Context) int {
	list, err := a.Sites.List(ctx)
	if err != nil {
		return 0
	}
	return len(list)
}
