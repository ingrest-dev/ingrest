package cli

import (
	"net"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/hostaddr"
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

func TestPanelURLsNameTheExternalAddress(t *testing.T) {
	cfg, err := config.Load(initTemp(t))
	if err != nil {
		t.Fatal(err)
	}
	plain := panelURLs(cfg)
	host := ""
	for _, u := range plain {
		if p, err := url.Parse(u); err == nil && net.ParseIP(p.Hostname()).To4() != nil {
			host = p.Hostname()
		}
	}
	if host == "" {
		t.Skip("no IPv4 address on this host")
	}
	st, err := store.Open(t.Context(), cfg.DatabasePath())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, step := range []struct {
		value string
		shown bool
	}{
		{`{"address":"9.9.9.9","interface":"` + host + `"}`, true},
		{`{"address":"9.9.9.9","interface":"10.255.255.1"}`, false},
		{`{"dismissed":true,"interface":"` + host + `"}`, false},
	} {
		if err := st.Q.SetSetting(t.Context(), db.SetSettingParams{Key: hostaddr.SettingKey, Value: step.value, UpdatedAt: store.Now()}); err != nil {
			t.Fatal(err)
		}
		got := panelURLs(cfg)
		if shown := slices.ContainsFunc(got, func(u string) bool { return strings.HasPrefix(u, "https://9.9.9.9:") }); shown != step.shown {
			t.Fatalf("%s: %v", step.value, got)
		}
		if len(got) != len(plain) && !step.shown {
			t.Fatalf("%s: %v, want %v", step.value, got, plain)
		}
	}
}
