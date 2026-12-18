package app

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestRestoreLockoutsNameTheLostPanelDomain(t *testing.T) {
	a, _ := newTestApp(t)
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "ingrest.db")
	backup := storetest.OpenAt(t, db)
	fields := func() ([]string, string) {
		t.Helper()
		locks, err := a.restoreLockouts(ctx, db, nil, nil, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		var msg string
		for _, l := range locks {
			out = append(out, l.Field)
			if l.Field == "domain" {
				msg = l.Message
			}
		}
		return out, msg
	}
	set := func(st *store.Store, v map[string]any) {
		t.Helper()
		if err := store.SaveJSON(ctx, st.Q, "panel.access", v); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := fields(); slices.Contains(got, "domain") {
		t.Fatalf("no panel domain on either side %v", got)
	}
	set(a.Store, map[string]any{"domain": "panel.example.com", "web_server": true})
	if got, msg := fields(); !slices.Contains(got, "domain") || !strings.Contains(msg, "no panel domain") {
		t.Fatalf("the backup drops this panel's domain %v %q", got, msg)
	}
	set(backup, map[string]any{"domain": "old.example.com", "web_server": true})
	if got, msg := fields(); !slices.Contains(got, "domain") || !strings.Contains(msg, "old.example.com") {
		t.Fatalf("the backup has another domain %v %q", got, msg)
	}
	set(backup, map[string]any{"domain": "panel.example.com", "web_server": true})
	if got, _ := fields(); slices.Contains(got, "domain") {
		t.Fatalf("same domain on both sides %v", got)
	}
	set(a.Store, map[string]any{"domain": "panel.example.com"})
	if got, _ := fields(); slices.Contains(got, "domain") {
		t.Fatalf("the panel domain does not go through the web server %v", got)
	}
}
