package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestPanelURLsFollowTheClosedPort(t *testing.T) {
	cfg, err := config.Load(initTemp(t))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.Context(), cfg.DatabasePath())
	if err != nil {
		t.Fatal(err)
	}
	set := func(v string) {
		t.Helper()
		if err := st.Q.SetSetting(t.Context(), db.SetSettingParams{Key: "panel.access", Value: v, UpdatedAt: store.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	edge := []string{"https://panel.example.com" + cfg.EntryPath}
	for _, step := range []struct {
		name    string
		setting string
		closed  bool
		want    []string
	}{
		{"open, domain through the web server", `{"domain":"panel.example.com","web_server":true}`, false, nil},
		{"closed", `{"domain":"panel.example.com","web_server":true}`, true, edge},
		{"closed, no web server in the database", `{"domain":"panel.example.com"}`, true, nil},
		{"open again", `{"domain":"panel.example.com","web_server":true}`, false, nil},
	} {
		set(step.setting)
		cfg.ListenEdgeOnly = step.closed
		got := panelURLs(cfg)
		if step.want != nil && !slices.Equal(got, step.want) {
			t.Fatalf("%s: %v", step.name, got)
		}
		if step.want == nil && (len(got) == 0 || slices.ContainsFunc(got, func(u string) bool { return strings.HasPrefix(u, "https://panel.example.com/") })) {
			t.Fatalf("%s: want port URLs, got %v", step.name, got)
		}
	}
	st.Close()
}
