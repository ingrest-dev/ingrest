package cli

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/config"
)

func TestRemoteArchive(t *testing.T) {
	for p, want := range map[string]bool{
		"/srv/backups/set/20261108T030000Z":        false,
		"./set/20261108T030000Z":                   false,
		"igabc:set/20261108T030000Z":               true,
		"igabcc:set/20261108T030000Z":              true,
		"dir/with:colon/20261108T030000Z":          false,
		"":                                         false,
		":local:/srv/backups/set/20261108T030000Z": false,
	} {
		if got := remoteArchive(p); got != want {
			t.Errorf("remoteArchive(%q) = %v", p, got)
		}
	}
}

func TestArchiveStage(t *testing.T) {
	for remote, want := range map[string]string{
		"igc:set/20261108T030000Z":        "/t/set/20261108T030000Z",
		"igc:a/b/set/20261108T030000Z/":   "/t/set/20261108T030000Z",
		"ig:path/to/set/20261108T030000Z": "/t/set/20261108T030000Z",
	} {
		if got := archiveStage("/t", remote); got != want {
			t.Errorf("archiveStage(%q) = %q", remote, got)
		}
	}
}

func TestRestoreSwapAndUndoNeedAJournal(t *testing.T) {
	cfgPath := initTemp(t)
	for args, want := range map[string]string{
		"--undo --force": "no panel restore to undo",
		"--swap":         "no prepared panel restore",
	} {
		err := runRestore(t.Context(), flag.NewFlagSet("restore", flag.ContinueOnError), append(strings.Fields(args), "--config", cfgPath))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v", args, err)
		}
	}
}

func TestInPlaceRestoreKeepsTheJournalUntilItRestores(t *testing.T) {
	cfgPath := initTemp(t)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(cfg.Paths.Data, "restore", "swap.json")
	if err := os.MkdirAll(filepath.Dir(journal), 0o700); err != nil {
		t.Fatal(err)
	}
	const confirmed = `{"state":"confirmed","dirs":[],"database":"/nonexistent/ingrest.db"}`
	if err := os.WriteFile(journal, []byte(confirmed), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--force"}, {"--force", "--repo", "/nonexistent"}, {"--force", "--repo", "/nonexistent", "--password-file", "/nonexistent", "--restic", "/bin/false"}} {
		if err := runRestore(t.Context(), flag.NewFlagSet("restore", flag.ContinueOnError), append(args, "--config", cfgPath)); err == nil {
			t.Fatalf("%v: restored", args)
		}
		if raw, _ := os.ReadFile(journal); string(raw) != confirmed {
			t.Fatalf("%v: a restore without --forget-undo ended the journal: %s", args, raw)
		}
	}
	args := []string{"--force", "--forget-undo", "--repo", "/nonexistent", "--password-file", "/nonexistent", "--restic", "/bin/false", "--config", cfgPath}
	if err := runRestore(t.Context(), flag.NewFlagSet("restore", flag.ContinueOnError), args); err == nil {
		t.Fatal("restored")
	}
	if raw, _ := os.ReadFile(journal); string(raw) != confirmed {
		t.Fatalf("--forget-undo dropped the undo before the backup was read: %s", raw)
	}
}

func TestSwapNeedsAConfirmWindow(t *testing.T) {
	cfgPath := initTemp(t)
	err := runRestore(t.Context(), flag.NewFlagSet("restore", flag.ContinueOnError), []string{"--swap", "--confirm-timeout", "30s", "--config", cfgPath})
	if err == nil || !strings.Contains(err.Error(), "at least 1m") {
		t.Fatalf("swap with a 30 s window: %v", err)
	}
}

func TestDataDirWithoutAConfig(t *testing.T) {
	cfgPath := initTemp(t)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := dataDir(cfgPath); got != cfg.Paths.Data {
		t.Fatalf("data %s", got)
	}
	if err := os.WriteFile(cfgPath, []byte("listen: [broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := dataDir(cfgPath); got != config.Default().Paths.Data {
		t.Fatalf("data for an unreadable config %s", got)
	}
}
