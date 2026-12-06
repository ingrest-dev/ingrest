package app

import (
	"context"

	"github.com/ingrest-dev/ingrest/internal/panel"
)

func (a *App) controllerHold(ctx context.Context, candidate string) (*panel.PanelUpdateHold, error) {
	if a.Agent == nil {
		return nil, nil
	}
	c, err := a.Agent.HeldBy(ctx, candidate)
	if c == nil || err != nil {
		return nil, err
	}
	return &panel.PanelUpdateHold{Controller: c.Name, Version: c.Version}, nil
}
