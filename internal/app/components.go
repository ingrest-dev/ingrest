package app

import (
	"context"
	"errors"

	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/guard"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/tools"
	"github.com/ingrest-dev/ingrest/internal/updates"
)

func (a *App) registerComponents() {
	c := a.Components
	c.Register(guard.Component, components.Applier{
		Used: a.Guard.Enabled,
		Verify: func(ctx context.Context, e components.Entry, logf components.Logf) error {
			return a.Guard.VerifyImage(ctx, e.Ref, logf)
		},
		Activate: func(ctx context.Context, logf components.Logf) error { return a.Guard.ApplyImage(ctx, logf) },
	})
	c.Register("trivy", components.Applier{
		Used: a.Vulns.InUse,
		Verify: func(ctx context.Context, e components.Entry, logf components.Logf) error {
			return a.Vulns.VerifyTrivy(ctx, e.Ref, logf)
		},
	})
	c.Register("buildkit", components.Applier{
		Used: a.Apps.BuilderPresent,
		Drop: a.Apps.DropBuilderImage,
		Verify: func(ctx context.Context, e components.Entry, logf components.Logf) error {
			return a.Apps.VerifyBuildkit(ctx, e.Ref, logf)
		},
		Activate: func(ctx context.Context, logf components.Logf) error { return a.Apps.RefreshBuilder(ctx, logf) },
	})
	c.Register("railpack", components.Applier{
		Drop: a.Apps.DropBuilderImage,
		Verify: func(ctx context.Context, e components.Entry, logf components.Logf) error {
			return a.Apps.VerifyRailpack(ctx, e.Ref, logf)
		},
	})
	toolsOf := []struct {
		name    string
		spec    func(string, map[string]string) tools.Spec
		current func() tools.Spec
		check   []string
	}{
		{backups.Restic.Name, backups.ResticSpec, backups.CurrentRestic, []string{"version"}},
		{backups.Rclone.Name, backups.RcloneSpec, backups.CurrentRclone, []string{"version"}},
		{postgres.WalG.Name, postgres.WalGSpec, postgres.CurrentWalG, []string{"--version"}},
	}
	for _, t := range toolsOf {
		c.Register(t.name, components.Applier{
			Verify: func(ctx context.Context, e components.Entry, logf components.Logf) error {
				err := a.Tools.Verify(ctx, t.spec(e.Tool.Version, e.Tool.SHA256), t.current(), t.check, logf)
				if errors.Is(err, tools.ErrBadBinary) {
					return components.Reject(err)
				}
				return err
			},
		})
	}
	components.RegisterAPI(a.Server.Registry(), c, a.Jobs, updates.Tag)
}

func (a *App) dropComponentImage(ctx context.Context, ref string) (bool, error) {
	rt, err := engine.Pick(ctx, a.Engines, string(engine.Docker))
	if err != nil {
		return false, err
	}
	return engine.RemoveUnusedImage(ctx, rt, ref)
}
