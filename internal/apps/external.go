package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"

	"github.com/compose-spec/compose-go/v2/types"
	"go.yaml.in/yaml/v3"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var noExternal = external{[]string{}, []string{}}

func (r *AppRun) fillExternal(from external) {
	if r.ExtVolumes == nil {
		r.ExtVolumes = from.volumes
	}
	if r.ExtNetworks == nil {
		r.ExtNetworks = from.networks
	}
}

func (r *AppRun) normalizeExternals() error {
	var err error
	if r.ExtVolumes, err = normalizeExternal("spec.run.external_volumes", r.ExtVolumes, extVolumeRe.MatchString); err != nil {
		return err
	}
	if r.ExtNetworks, err = normalizeExternal("spec.run.external_networks", r.ExtNetworks, extNetworkName); err != nil {
		return err
	}
	if slices.Contains(r.ExtNetworks, "host") {
		return invalid("spec.run.external_networks", "the host network needs host access")
	}
	return nil
}

func renderedProject(name string, file []byte) (*types.Project, error) {
	type named struct {
		Name     string `yaml:"name"`
		External bool   `yaml:"external"`
	}
	var f struct {
		Services map[string]struct {
			NetworkMode string `yaml:"network_mode"`
		} `yaml:"services"`
		Volumes  map[string]named `yaml:"volumes"`
		Networks map[string]named `yaml:"networks"`
	}
	if err := yaml.Unmarshal(bytes.ReplaceAll(file, []byte("$$"), []byte("$")), &f); err != nil {
		return nil, err
	}
	p := &types.Project{Name: name, Services: types.Services{}, Volumes: types.Volumes{}, Networks: types.Networks{}}
	for key, s := range f.Services {
		p.Services[key] = types.ServiceConfig{NetworkMode: s.NetworkMode}
	}
	for key, v := range f.Volumes {
		p.Volumes[key] = types.VolumeConfig{Name: v.Name, External: types.External(v.External)}
	}
	for key, n := range f.Networks {
		p.Networks[key] = types.NetworkConfig{Name: n.Name, External: types.External(n.External)}
	}
	return p, nil
}

func (s *Service) declaresAppNetwork(ctx context.Context, r db.App, sp AppSpec, m *composeMeta) (bool, error) {
	dir, ok := within(m.Code, m.Dir)
	if m.Source == "" || !ok {
		return false, errors.New("the release has no saved compose files")
	}
	vars, err := s.env(r)
	if err != nil {
		return false, err
	}
	env := map[string]string{}
	for _, e := range vars {
		env[e.Key] = e.Value
	}
	p, err := loadComposeAt(ctx, r.Name, m.Source, filepath.Join(m.Source, dir), m.File, env, sp.Build.Profiles, nil)
	if err != nil {
		return false, err
	}
	_, ok = p.Networks[appNetwork]
	return ok, nil
}

func (s *Service) releaseExternal(ctx context.Context, r db.App, sp AppSpec, dir string) (external, error) {
	m, file, err := readComposeMeta(dir)
	if err != nil {
		return external{}, err
	}
	p, err := renderedProject(ComposeProject(r.Name), file)
	if err != nil {
		return external{}, err
	}
	if n, ok := p.Networks[appNetwork]; ok {
		own, err := s.declaresAppNetwork(ctx, r, sp, m)
		if err != nil {
			slog.Warn("a network of the live release is not kept: its compose file cannot be read", "app", r.Name, "network", n.Name, "err", err)
		}
		if !own {
			delete(p.Networks, appNetwork)
		}
	}
	return externalOf(p), nil
}

func (s *Service) KeepExternal(ctx context.Context) error {
	rows, err := s.deps.Store.Q.ListApps(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range rows {
		if r.ParentID != "" {
			continue
		}
		if err := s.keepExternal(ctx, r); err != nil {
			errs = append(errs, fmt.Errorf("app %s: %w", r.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) keepExternal(ctx context.Context, r db.App) error {
	sp, err := s.spec(r)
	if err != nil {
		return err
	}
	if !sp.Compose() || sp.Run.ExtVolumes != nil && sp.Run.ExtNetworks != nil {
		return nil
	}
	ext := noExternal
	if r.CurrentRelease != "" {
		rel, err := s.deps.Store.Q.GetAppRelease(ctx, r.CurrentRelease)
		if err != nil {
			return err
		}
		if ext, err = s.releaseExternal(ctx, r, sp, rel.Path); err != nil {
			return err
		}
		ext.networks = slices.DeleteFunc(ext.networks, func(n string) bool { return n == sp.Run.Network })
	}
	sp.Run.fillExternal(external{append([]string{}, ext.volumes...), append([]string{}, ext.networks...)})
	if err := sp.Run.normalizeExternals(); err != nil {
		return err
	}
	raw, err := json.Marshal(sp)
	if err != nil {
		return err
	}
	n, err := s.deps.Store.Q.SetAppSpec(ctx, db.SetAppSpecParams{Spec: string(raw), UpdatedAt: nextStamp(r.UpdatedAt), ID: r.ID, Base: r.UpdatedAt})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrStale
	}
	if len(ext.volumes)+len(ext.networks) > 0 {
		slog.Info("app keeps the volumes and networks outside it that its live release uses", "app", r.Name, "volumes", sp.Run.ExtVolumes, "networks", sp.Run.ExtNetworks)
	}
	return nil
}
