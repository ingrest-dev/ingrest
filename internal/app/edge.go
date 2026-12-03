package app

import (
	"context"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/updpolicy"
	"github.com/ingrest-dev/ingrest/internal/version"
)

func edgeChannel(cfg *config.Config, policy func(context.Context) (updpolicy.KindPolicy, error)) edge.ImageChannel {
	c := edge.ImageChannel{URL: version.EdgeURL, PublicKey: version.EdgeKey, Policy: policy}
	if cfg.Update.EdgeURL != "" {
		c.URL = strings.TrimRight(cfg.Update.EdgeURL, "/")
	}
	if cfg.Update.EdgePublicKey != "" {
		c.PublicKey = cfg.Update.EdgePublicKey
	}
	return c
}

func (a *App) edgeDeploying(ctx context.Context) bool {
	for _, kind := range []string{edge.JobDeploy, edge.JobImageUpdate, edge.JobImageRollback} {
		for _, st := range []jobs.Status{jobs.StatusQueued, jobs.StatusRunning} {
			if js, err := a.Jobs.List(ctx, jobs.ListFilter{Kind: kind, Status: string(st), Limit: 1}); err == nil && len(js) > 0 {
				return true
			}
		}
	}
	return false
}

func (a *App) edgeUp(ctx context.Context) error {
	deadline := time.Now().Add(5 * time.Minute)
	for {
		err := a.Edge.Healthy(ctx)
		if err == nil || time.Now().After(deadline) || !a.edgeDeploying(ctx) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}
