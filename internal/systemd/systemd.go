package systemd

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strings"
)

func Run(ctx context.Context, args ...string) error {
	out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %w: %s", strings.Join(args, " "), err, bytes.TrimSpace(out))
	}
	return nil
}

func IsActive(ctx context.Context, unit string) bool {
	return exec.CommandContext(ctx, "systemctl", "is-active", "--quiet", unit).Run() == nil
}

func State(ctx context.Context, unit string) string {
	out, _ := exec.CommandContext(ctx, "systemctl", "is-active", unit).Output()
	return strings.TrimSpace(string(out))
}

func Show(ctx context.Context, props []string, units ...string) (map[string]map[string]string, error) {
	return ShowIn(ctx, nil, props, units...)
}

func ShowIn(ctx context.Context, scope, props []string, units ...string) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	if len(units) == 0 {
		return out, nil
	}
	args := append(append(slices.Clone(scope), "show", "--timestamp=unix", "--property=Id,"+strings.Join(props, ","), "--"), units...)
	raw, err := exec.CommandContext(ctx, "systemctl", args...).Output()
	if err != nil {
		return nil, fmt.Errorf("systemctl show: %w", err)
	}
	return ParseShow(raw), nil
}

func ParseShow(raw []byte) map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, block := range bytes.Split(raw, []byte("\n\n")) {
		props := map[string]string{}
		for _, line := range strings.Split(string(block), "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				props[k] = v
			}
		}
		if id := props["Id"]; id != "" {
			out[id] = props
		}
	}
	return out
}

type Unit struct {
	Name        string
	Description string
}

func Failed(ctx context.Context) ([]Unit, error) {
	raw, err := exec.CommandContext(ctx, "systemctl", "list-units", "--state=failed", "--all", "--plain", "--no-legend", "--no-pager", "--full").Output()
	if err != nil {
		return nil, fmt.Errorf("systemctl list-units: %w", err)
	}
	return ParseUnits(raw), nil
}

func ParseUnits(raw []byte) []Unit {
	var out []Unit
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(strings.TrimPrefix(strings.TrimSpace(line), "●"))
		if len(f) == 0 {
			continue
		}
		u := Unit{Name: f[0]}
		if len(f) > 4 {
			u.Description = strings.Join(f[4:], " ")
		}
		out = append(out, u)
	}
	return out
}
