package app

import (
	"context"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/crash"
	"github.com/ingrest-dev/ingrest/internal/node"
	"github.com/ingrest-dev/ingrest/internal/version"
)

func (a *App) crashHost(local *node.Local) func(ctx context.Context) crash.Host {
	return func(ctx context.Context) crash.Host {
		h := crash.Host{Version: version.Version}
		if us, err := a.Panel.UpdateSettings(ctx); err == nil {
			h.Channel = us.Channel
		}
		if info, err := local.Host(ctx); err == nil {
			h.OS = strings.TrimSpace(info.Platform + " " + info.Version)
			h.Kernel, h.Arch, h.Virtualization = info.Kernel, info.Arch, info.Virtualization
		}
		return h
	}
}
