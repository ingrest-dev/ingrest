package app

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/alerts"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/egress"
)

func egressBinary() (string, error) {
	bin, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(bin)
}

type logFunc func(string)

func (f logFunc) Write(p []byte) (int, error) {
	if s := strings.TrimSpace(string(p)); s != "" {
		f(s)
	}
	return len(p), nil
}

func logWriter(f func(string)) io.Writer { return logFunc(f) }

func (a *App) egressUsers(ctx context.Context) ([]egress.RootlessUser, error) {
	list, err := a.Rootless.Status(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]egress.RootlessUser, 0, len(list.Users))
	for _, u := range list.Users {
		out = append(out, egress.RootlessUser{Name: u.Name, UID: u.UID})
	}
	return out, nil
}

func (a *App) egressContainers(ctx context.Context) (containers.Inventory, error) {
	list, err := a.Rootless.Status(ctx)
	if err != nil {
		return containers.Inventory{}, err
	}
	expected := make([]string, 0, len(list.Users)+1)
	if _, _, err := a.Runtimes.DockerDNS(ctx); err == nil {
		expected = append(expected, "docker")
	}
	for _, u := range list.Users {
		if u.Home != "" {
			expected = append(expected, u.Runtime)
		}
	}
	return a.Ctrs.Inventory(ctx, expected)
}

var egressKinds = map[string]string{
	alerts.KindEgressNew:   egress.FindingNew,
	alerts.KindEgressNoDNS: egress.FindingNoDNS,
	alerts.KindEgressBlock: egress.FindingBlock,
	alerts.KindDNSNXDomain: egress.FindingNX,
	alerts.KindDNSEntropy:  egress.FindingEntropy,
}

func (a *App) egressFindings(kind string) []alerts.EgressTarget {
	list := a.Egress.Recent(egressKinds[kind])
	out := make([]alerts.EgressTarget, 0, len(list))
	for _, f := range list {
		out = append(out, alerts.EgressTarget{Workload: f.Workload, Target: f.Target})
	}
	return out
}
