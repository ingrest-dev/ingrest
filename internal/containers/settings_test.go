package containers

import (
	"errors"
	"slices"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func TestSettingsNormalize(t *testing.T) {
	c := ContainerSettings{Defaults: ContainerDefaults{Restart: "always", Memory: " 512m ", Network: "web"}, Prune: PrunePolicy{MinAgeHours: 48, Auto: true, Categories: []string{PruneDangling, PruneDangling, PruneContainers}}}
	if err := c.normalize(); err != nil {
		t.Fatal(err)
	}
	if c.Defaults.Memory != "512m" || !slices.Equal(c.Prune.Categories, []string{PruneDangling, PruneContainers}) {
		t.Errorf("normalized %+v", c)
	}
	var fe *fielderr.Error
	for field, bad := range map[string]ContainerSettings{
		"defaults.memory":     {Defaults: ContainerDefaults{Memory: "1k"}},
		"defaults.restart":    {Defaults: ContainerDefaults{Restart: "sometimes"}},
		"prune.categories":    {Prune: PrunePolicy{Auto: true}},
		"prune.min_age_hours": {Prune: PrunePolicy{MinAgeHours: -1}},
	} {
		if err := bad.normalize(); !errors.As(err, &fe) || fe.Field != field {
			t.Errorf("%s: %v", field, err)
		}
	}
	v := ContainerSettings{Prune: PrunePolicy{Categories: []string{PruneVolumes}}}
	if err := v.normalize(); !errors.As(err, &fe) || fe.Field != "prune.categories" {
		t.Errorf("volumes accepted: %v", err)
	}
}
