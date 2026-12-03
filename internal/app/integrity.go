package app

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/panel"
)

const (
	driftPanelBinary = "integrity.panel"
	driftTool        = "integrity.tool."
	driftImage       = "integrity.image."
)

func (a *App) checkIntegrity(ctx context.Context, _ bool) error {
	var errs []error
	st, err := a.Panel.CheckBinary(ctx)
	switch {
	case errors.Is(err, panel.ErrUpdatePending):
	case err != nil:
		errs = append(errs, err)
	case st.Changed:
		a.Drift.Set(drift.Item{Key: driftPanelBinary, Code: "panel_binary", Args: []string{st.Path, st.Version}, Link: "/updates"})
	default:
		a.Drift.Clear(driftPanelBinary)
	}
	if changed, err := a.Tools.Changed(); err != nil {
		errs = append(errs, err)
	} else {
		keep := map[string]bool{}
		for _, name := range changed {
			keep[driftTool+name] = true
			a.Drift.Set(drift.Item{Key: driftTool + name, Code: "tool_binary", Args: []string{name}, Link: "/updates"})
		}
		a.Drift.ClearPrefix(driftTool, func(k string) bool { return keep[k] })
	}
	if err := a.checkImages(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		slog.Warn("integrity check", "err", err)
		return err
	}
	return nil
}

func (a *App) checkImages(ctx context.Context) error {
	var list []engine.SystemImage
	if rt, err := a.Engines.Runtime(ctx, engine.Docker); err == nil {
		if list, err = engine.SystemImages(ctx, rt, edge.LabelSystem); err != nil {
			return err
		}
	}
	var edgeWant string
	if es, err := a.Edge.State(ctx); err == nil && es != nil && !es.Built() {
		edgeWant = es.Image
	}
	keep := map[string]bool{}
	for _, it := range imageDrift(list, edgeWant) {
		keep[it.Key] = true
		a.Drift.Set(it)
	}
	a.Drift.ClearPrefix(driftImage, func(k string) bool { return keep[k] })
	return nil
}

func imageDrift(list []engine.SystemImage, edgeWant string) []drift.Item {
	var out []drift.Item
	for _, si := range list {
		want := engine.PinnedDigest(si.Ref)
		ok := engine.RunsPinned(si)
		if si.Name == edge.ContainerName && edgeWant != "" && si.Ref != edgeWant {
			want, ok = edgeWant, false
		}
		if ok {
			continue
		}
		got := si.ImageID
		if len(si.Digests) > 0 {
			got = strings.Join(si.Digests, ", ")
		}
		out = append(out, drift.Item{Key: driftImage + si.Name, Code: "container_image", Args: []string{si.Name, want, got}, Link: "/containers"})
	}
	return out
}
