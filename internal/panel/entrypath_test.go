package panel

import (
	"errors"
	"net/netip"
	"os"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func TestEntryPathChangeSequence(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	restarts := 0
	svc.d.Restart = func() error { restarts++; return nil }
	client := netip.MustParseAddr("203.0.113.7")
	check := func(step, entry string, wantRestarts int) {
		t.Helper()
		if cfg.EntryPath != entry {
			t.Fatalf("%s: running config %s, want %s", step, cfg.EntryPath, entry)
		}
		saved, err := config.Load(cfg.Path())
		if err != nil {
			t.Fatal(err)
		}
		if saved.EntryPath != entry {
			t.Fatalf("%s: saved config %s, want %s", step, saved.EntryPath, entry)
		}
		if restarts != wantRestarts {
			t.Fatalf("%s: restarts %d, want %d", step, restarts, wantRestarts)
		}
		v, err := svc.Access(t.Context(), client)
		if err != nil {
			t.Fatal(err)
		}
		if v.EntryPath != entry {
			t.Fatalf("%s: view %s", step, v.EntryPath)
		}
		for _, u := range v.URLs {
			if !strings.HasSuffix(u, entry) {
				t.Fatalf("%s: url %s", step, u)
			}
		}
	}
	update := func(in PanelAccess) (*PanelAccessView, error) {
		if in.Port == 0 {
			in.Port = svc.port()
		}
		return svc.Update(t.Context(), in, client, false, "admin")
	}
	start := cfg.EntryPath
	check("start", start, 0)
	for _, bad := range []string{"short12", "no-slash-path", "/with space in", "/with.dot.12345", "/" + strings.Repeat("a", 65), "/../../etc/x", "/firewall", "/container-settings"} {
		_, err := update(PanelAccess{EntryPath: bad})
		var fe *fielderr.Error
		if !errors.As(err, &fe) || fe.Field != "entry_path" {
			t.Fatalf("%q accepted: %v", bad, err)
		}
		check("refused "+bad, start, 0)
	}
	if v, err := update(PanelAccess{EntryPath: start}); err != nil || v.Restart {
		t.Fatalf("same path: %+v %v", v, err)
	}
	check("same path", start, 0)
	v, err := update(PanelAccess{EntryPath: "/New_Entry-path-42"})
	if err != nil || !v.Restart {
		t.Fatalf("new path: %+v %v", v, err)
	}
	check("new path", "/New_Entry-path-42", 1)
	if v, err := update(PanelAccess{}); err != nil || v.Restart {
		t.Fatalf("omitted path: %+v %v", v, err)
	}
	check("omitted keeps it", "/New_Entry-path-42", 1)
	data, _ := os.ReadFile(cfg.Path())
	if strings.Contains(string(data), start) {
		t.Fatalf("old path left in the config:\n%s", data)
	}
}

func TestPublicPathChangeSequence(t *testing.T) {
	svc, _, srv, cfg := newTest(t)
	restarts := 0
	svc.d.Restart = func() error { restarts++; return nil }
	cfg.PublicPath = "/StartPublic_123"
	if err := cfg.Save(cfg.Path()); err != nil {
		t.Fatal(err)
	}
	port := 0
	update := func(in PanelAccess) (*PanelAccessView, error) {
		in.Port = svc.port()
		if in.Public != nil {
			in.Public.Enabled, in.Public.Port = true, port
		}
		v, err := svc.Update(t.Context(), in, netip.Addr{}, true, "admin")
		if err == nil && v.Public.Enabled {
			port = v.Public.Port
		}
		return v, err
	}
	check := func(step, want string, wantRestarts int) {
		t.Helper()
		saved, err := config.Load(cfg.Path())
		if err != nil {
			t.Fatal(err)
		}
		if cfg.PublicPath != want || saved.PublicPath != want || restarts != wantRestarts {
			t.Fatalf("%s: running %s saved %s restarts %d, want %s %d", step, cfg.PublicPath, saved.PublicPath, restarts, want, wantRestarts)
		}
		v, err := svc.Access(t.Context(), netip.Addr{})
		if err != nil {
			t.Fatal(err)
		}
		if srv.public != "" && v.Public.Path != want {
			t.Fatalf("%s: view %q", step, v.Public.Path)
		}
	}
	if _, err := update(PanelAccess{Public: &PanelPublic{}}); err != nil {
		t.Fatal(err)
	}
	check("on keeps the generated path", "/StartPublic_123", 0)
	for _, bad := range []string{"short12", "/with space in", "/firewall", cfg.EntryPath} {
		if _, err := update(PanelAccess{Public: &PanelPublic{Path: bad}}); !refused(err, "public.path") {
			t.Fatalf("%q: %v", bad, err)
		}
		check("refused "+bad, "/StartPublic_123", 0)
	}
	if _, err := update(PanelAccess{EntryPath: "/StartPublic_123"}); !refused(err, "entry_path") {
		t.Fatalf("entry path equal to the public path: %v", err)
	}
	check("entry path clash", "/StartPublic_123", 0)
	if v, err := update(PanelAccess{Public: &PanelPublic{Path: "/StartPublic_123"}}); err != nil || v.Restart {
		t.Fatalf("same path: %v", err)
	}
	check("same path", "/StartPublic_123", 0)
	v, err := update(PanelAccess{Public: &PanelPublic{Path: "/Rotated_Path_9"}})
	if err != nil || !v.Restart {
		t.Fatalf("rotate: %v", err)
	}
	check("rotated", "/Rotated_Path_9", 1)
	if _, err := update(PanelAccess{Public: &PanelPublic{}}); err != nil {
		t.Fatal(err)
	}
	check("omitted keeps it", "/Rotated_Path_9", 1)
	if _, err := svc.Update(t.Context(), PanelAccess{Port: svc.port(), Public: &PanelPublic{}}, netip.Addr{}, true, "admin"); err != nil {
		t.Fatal(err)
	}
	check("off keeps it", "/Rotated_Path_9", 1)
	if _, err := update(PanelAccess{Public: &PanelPublic{}}); err != nil {
		t.Fatal(err)
	}
	check("on again", "/Rotated_Path_9", 1)
}

func TestEnsurePublicPath(t *testing.T) {
	_, _, _, cfg := newTest(t)
	cfg.PublicPath = ""
	if err := EnsurePublicPath(cfg); err != nil {
		t.Fatal(err)
	}
	first := cfg.PublicPath
	saved, err := config.Load(cfg.Path())
	if err != nil || saved.PublicPath != first || !config.ValidEntryPath(first) || config.PageLike(first) || first == cfg.EntryPath {
		t.Fatalf("generated %q, saved %q (%v)", first, saved.PublicPath, err)
	}
	if err := EnsurePublicPath(cfg); err != nil || cfg.PublicPath != first {
		t.Fatalf("a second start changed it: %q", cfg.PublicPath)
	}
}
