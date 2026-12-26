package app

import (
	"context"

	"github.com/ingrest-dev/ingrest/internal/agent"
	"github.com/ingrest-dev/ingrest/internal/panel"
	"github.com/ingrest-dev/ingrest/internal/updates"
	"github.com/ingrest-dev/ingrest/internal/updpolicy"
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

func (a *App) panelPolicy(ctx context.Context) (agent.PanelPolicy, error) {
	when, pending, err := a.Panel.PendingUpdate(ctx)
	if err != nil {
		return agent.PanelPolicy{}, err
	}
	task := panel.UpdateTaskKey
	if when == updpolicy.WhenWindow {
		task = updates.WindowTaskKey
	}
	if a.Sys.Paused(ctx, task) {
		return agent.PanelPolicy{When: updpolicy.WhenNotify}, nil
	}
	return agent.PanelPolicy{When: when, Pending: pending}, nil
}

func (a *App) nodePanels() []updates.NodePanel {
	if a.Controller == nil {
		return nil
	}
	var out []updates.NodePanel
	for _, st := range a.Controller.Statuses() {
		if st.Online && st.Panel != nil {
			out = append(out, updates.NodePanel{When: st.Panel.When, Pending: st.Panel.Pending})
		}
	}
	return out
}
