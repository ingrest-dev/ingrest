package runtimes

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

const (
	JobControl  = "runtimes.control"
	JobSettings = "runtimes.settings"
	AllEngines  = "all"
)

type ControlInput struct {
	Runtime string `json:"runtime" minLength:"1" maxLength:"64" doc:"docker, docker@<user> or all"`
	Action  string `json:"action" enum:"start,stop,restart"`
}

func (s *Service) engines(ctx context.Context) []string {
	var out []string
	if s.d.Host.LookPath("dockerd") {
		out = append(out, string(Docker))
	}
	if s.d.RootlessUsers != nil {
		for _, u := range s.d.RootlessUsers(ctx) {
			out = append(out, engine.RuntimeName(engine.Docker, u))
		}
	}
	return out
}

func (s *Service) ValidateControl(ctx context.Context, in ControlInput) error {
	list := s.engines(ctx)
	if len(list) == 0 {
		return errors.New("docker is not installed")
	}
	if in.Runtime != AllEngines && !slices.Contains(list, in.Runtime) {
		return fmt.Errorf("unknown runtime %s", in.Runtime)
	}
	return nil
}

func (s *Service) Control(ctx context.Context, w io.Writer, in ControlInput) error {
	if s.d.Refresh != nil {
		defer s.d.Refresh()
	}
	if s.d.OnChange != nil {
		defer s.d.OnChange()
	}
	targets := []string{in.Runtime}
	if in.Runtime == AllEngines {
		targets = s.engines(ctx)
	}
	var errs []error
	for _, name := range targets {
		_, _ = fmt.Fprintf(w, "%s: %s\n", name, in.Action)
		if err := s.control(ctx, w, name, in.Action); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) control(ctx context.Context, w io.Writer, name, action string) error {
	if name != string(Docker) {
		return s.d.RootlessCtl(ctx, engine.UserOf(name), action)
	}
	units := []string{"docker.service"}
	if l := s.d.Layout(ctx); l.Source == "" || l.Source == engine.SourceDefault {
		units = []string{"docker.socket", "docker.service"}
	}
	if action != "start" {
		if err := s.settleLive(ctx, w); err != nil {
			return err
		}
	}
	switch action {
	case "stop":
		return s.d.Host.Run(ctx, w, "systemctl", append([]string{"stop"}, units...)...)
	case "start":
		if err := s.d.Host.Run(ctx, w, "systemctl", append([]string{"start"}, units...)...); err != nil {
			return err
		}
	default:
		if err := s.d.Host.Run(ctx, w, "systemctl", "restart", "docker.service"); err != nil {
			return err
		}
		if len(units) > 1 {
			if err := s.d.Host.Run(ctx, w, "systemctl", "start", "docker.socket"); err != nil {
				return err
			}
		}
	}
	return s.waitActive(ctx)
}
