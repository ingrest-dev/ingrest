package containers

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
)

const (
	settingsKey      = "containers.settings"
	defaultMinAge    = 24
	maxMinAgeHours   = 24 * 365
	autoPruneLogSize = 20
)

var autoPruneKeys = []string{PruneContainers, PruneDangling, PruneImages, PruneNetworks, PruneBuildCache}

type ContainerDefaults struct {
	Restart string  `json:"restart,omitempty" enum:"no,unless-stopped,always,on-failure," doc:"Prefilled restart policy; empty means unless-stopped"`
	Network string  `json:"network,omitempty" maxLength:"128"`
	CPUs    float64 `json:"cpus,omitempty" minimum:"0" maximum:"1024"`
	Memory  string  `json:"memory,omitempty" maxLength:"16" example:"512m"`
	PIDs    int64   `json:"pids,omitempty" minimum:"0" maximum:"1000000"`
}

type PrunePolicy struct {
	MinAgeHours int      `json:"min_age_hours" minimum:"0" maximum:"8760" doc:"Objects created or stopped less than this many hours ago are kept by every prune"`
	Auto        bool     `json:"auto" doc:"Prune the selected categories every day"`
	Categories  []string `json:"categories" maxItems:"5" uniqueItems:"true" enum:"containers,dangling,images,networks,build_cache" doc:"Categories of the daily prune; volumes are never pruned automatically"`
}

type ContainerSettings struct {
	Defaults ContainerDefaults `json:"defaults"`
	Prune    PrunePolicy       `json:"prune"`
}

func DefaultContainerSettings() ContainerSettings {
	return ContainerSettings{Prune: PrunePolicy{MinAgeHours: defaultMinAge, Categories: []string{PruneDangling, PruneBuildCache}}}
}

func (c *ContainerSettings) normalize() error {
	d := &c.Defaults
	d.Network = strings.TrimSpace(d.Network)
	d.Memory = strings.TrimSpace(d.Memory)
	if d.Restart != "" && !slices.Contains([]string{"no", "unless-stopped", "always", "on-failure"}, d.Restart) {
		return invalid("defaults.restart", "no, unless-stopped, always or on-failure")
	}
	if d.Network != "" && !objectNameRe.MatchString(d.Network) {
		return invalid("defaults.network", "use letters, digits, '.', '_' or '-'")
	}
	if d.CPUs < 0 || d.CPUs > 1024 {
		return invalid("defaults.cpus", "0-1024")
	}
	if d.Memory != "" {
		if _, err := parseMemory(d.Memory); err != nil {
			return invalid("defaults.memory", "%v", err)
		}
	}
	if d.PIDs < 0 || d.PIDs > 1_000_000 {
		return invalid("defaults.pids", "0-1000000")
	}
	p := &c.Prune
	if p.MinAgeHours < 0 || p.MinAgeHours > maxMinAgeHours {
		return invalid("prune.min_age_hours", "0-8760 hours")
	}
	cats := []string{}
	for _, k := range p.Categories {
		if !slices.Contains(autoPruneKeys, k) {
			return invalid("prune.categories", "unknown category %q", k)
		}
		if !slices.Contains(cats, k) {
			cats = append(cats, k)
		}
	}
	p.Categories = cats
	if p.Auto && len(cats) == 0 {
		return invalid("prune.categories", "pick at least one category")
	}
	return nil
}

func (s *Service) Settings(ctx context.Context) (ContainerSettings, error) {
	out := DefaultContainerSettings()
	if s.deps.Store == nil {
		return out, nil
	}
	if _, err := store.LoadJSON(ctx, s.deps.Store.Q, settingsKey, &out); err != nil {
		return DefaultContainerSettings(), err
	}
	if out.Prune.Categories == nil {
		out.Prune.Categories = []string{}
	}
	return out, nil
}

func (s *Service) SaveSettings(ctx context.Context, in ContainerSettings) (ContainerSettings, error) {
	if err := in.normalize(); err != nil {
		return in, err
	}
	return in, store.SaveJSON(ctx, s.deps.Store.Q, settingsKey, in)
}

func (s *Service) minAge(ctx context.Context) time.Duration {
	st, err := s.Settings(ctx)
	if err != nil {
		return defaultMinAge * time.Hour
	}
	return time.Duration(st.Prune.MinAgeHours) * time.Hour
}

func (s *Service) AutoPrune(ctx context.Context, manual bool) error {
	st, err := s.Settings(ctx)
	if err != nil {
		return err
	}
	if !st.Prune.Auto && !manual || len(st.Prune.Categories) == 0 {
		return nil
	}
	age := time.Duration(st.Prune.MinAgeHours) * time.Hour
	res, err := s.Prune(ctx, st.Prune.Categories, PruneOptions{MinAge: &age})
	if err != nil {
		return err
	}
	slog.Info("containers auto prune", "removed", res.Removed, "freed", res.Freed, "errors", len(res.Errors))
	if len(res.Errors) > 0 {
		return errors.New(strings.Join(res.Errors[:min(len(res.Errors), autoPruneLogSize)], "; "))
	}
	return nil
}
