package app

import (
	"time"

	"github.com/ingrest-dev/ingrest/internal/alerts"
	"github.com/ingrest-dev/ingrest/internal/egress"
	"github.com/ingrest-dev/ingrest/internal/guard"
)

const edgeDenialRecent = time.Hour

func panelBinary() string {
	bin, err := egressBinary()
	if err != nil {
		return ""
	}
	return bin
}

func (a *App) runtimeFindings() []alerts.RuntimeTarget {
	list := a.Guard.Recent("")
	out := make([]alerts.RuntimeTarget, 0, len(list))
	for _, f := range list {
		out = append(out, alerts.RuntimeTarget{Rule: f.Rule, Name: f.Name, Severity: f.Severity, Workload: f.Workload, Target: f.Target})
	}
	return out
}

func (a *App) edgeDenials() []alerts.EdgeDenialTarget {
	since := time.Now().Add(-edgeDenialRecent)
	var out []alerts.EdgeDenialTarget
	for _, d := range a.Edge.Denials("", 0) {
		if d.Last.After(since) {
			out = append(out, alerts.EdgeDenialTarget{Class: d.Class, Site: d.Site, Path: d.Path, Command: d.Command})
		}
	}
	return out
}

func (a *App) egressConnect(c guard.Connect) {
	a.Egress.Observe(egress.Conn{At: c.At, Workload: c.Workload, Binary: c.Binary, IP: c.Addr, Port: c.Port})
}
