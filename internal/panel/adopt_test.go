package panel

import (
	"database/sql"
	"errors"
	"slices"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestAdoptMeshPanel(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	st := svc.d.Store
	put := func(raw string) {
		t.Helper()
		if err := st.Q.SetSetting(t.Context(), db.SetSettingParams{Key: meshPanelKey, Value: raw, UpdatedAt: store.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	gone := func(step string) {
		t.Helper()
		if _, err := st.Q.GetSetting(t.Context(), meshPanelKey); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("%s: old setting kept: %v", step, err)
		}
	}

	if err := AdoptMeshPanel(t.Context(), st, cfg); err != nil || cfg.ListenInterfaces != nil {
		t.Fatalf("nothing to adopt: %v %v", err, cfg.ListenInterfaces)
	}

	cfg.Listen = "203.0.113.5:24817"
	if err := cfg.Save(cfg.Path()); err != nil {
		t.Fatal(err)
	}
	put(`{"interface":"tailscale0"}`)
	if err := AdoptMeshPanel(t.Context(), st, cfg); err != nil {
		t.Fatal(err)
	}
	gone("pinned listen")
	pinned, err := config.Load(cfg.Path())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*config.Config{cfg, pinned} {
		if c.Listen != ":24817" || !slices.Equal(c.ListenInterfaces, []string{"tailscale0"}) || !slices.Equal(c.Binds(), []string{":24817@tailscale0"}) {
			t.Fatalf("pinned listen kept the restriction as %q %v, binds %v", c.Listen, c.ListenInterfaces, c.Binds())
		}
	}

	cfg.ListenInterfaces = nil
	cfg.ListenFamily = config.FamilyIPv4
	put(`{"interface":"tailscale0"}`)
	if err := AdoptMeshPanel(t.Context(), st, cfg); err != nil {
		t.Fatal(err)
	}
	gone("adopted")
	disk, err := config.Load(cfg.Path())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*config.Config{cfg, disk} {
		if c.ListenFamily != "" || !slices.Equal(c.ListenInterfaces, []string{"tailscale0"}) {
			t.Fatalf("adopted listen %q %v", c.ListenFamily, c.ListenInterfaces)
		}
	}

	put(`{"interface":"bad name!"}`)
	if err := AdoptMeshPanel(t.Context(), st, cfg); err != nil {
		t.Fatal(err)
	}
	gone("bad name")
	if !slices.Equal(cfg.ListenInterfaces, []string{"tailscale0"}) {
		t.Fatalf("a bad name changed the listen: %v", cfg.ListenInterfaces)
	}
}
