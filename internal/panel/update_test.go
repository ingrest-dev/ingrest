package panel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/minisign"
	"github.com/ingrest-dev/ingrest/internal/relchan"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
	"github.com/ingrest-dev/ingrest/internal/updlog"
	"github.com/ingrest-dev/ingrest/internal/updpolicy"
	"github.com/ingrest-dev/ingrest/internal/version"
)

func TestUpdateFlow(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	pub, sec, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	binary := []byte("#!/bin/sh\necho 9.9.9\n")
	sum := sha256.Sum256(binary)
	rel := Release{
		Version: "9.9.9", Channel: "stable", PublishedAt: time.Now().UTC(), Security: true,
		Notes:  []ReleaseNote{{Kind: "sec", Text: "fix"}},
		Assets: map[string]ReleaseAsset{Platform(): {URL: "ingrest_" + Platform(), SHA256: hex.EncodeToString(sum[:]), Size: int64(len(binary))}},
	}
	manifest, _ := json.Marshal(rel)
	sig := sec.Sign(manifest, "file:stable.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stable.json":
			_, _ = w.Write(manifest)
		case "/stable.json.minisig":
			_, _ = w.Write([]byte(sig))
		case "/ingrest_" + Platform():
			_, _ = w.Write(binary)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	if _, err := svc.CheckUpdate(t.Context()); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("want not configured, got %v", err)
	}
	cfg.Update = config.Update{URL: srv.URL, PublicKey: pub.String()}
	st, err := svc.CheckUpdate(t.Context())
	if err == nil && (st.StartedAt.IsZero() || !st.StartedAt.Equal(svc.System().StartedAt)) {
		t.Fatalf("started at %v", st.StartedAt)
	}
	if err != nil || !st.Available || st.Latest.Version != "9.9.9" || st.Error != "" {
		t.Fatalf("check: %+v %v", st, err)
	}

	bin := filepath.Join(t.TempDir(), "ingrest")
	if err := os.WriteFile(bin, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	restarted := false
	svc.d.Binary = bin
	svc.d.Restart = func() error { restarted = true; return nil }
	runner := jobs.NewRunner(svc.d.Store, events.NewBroker(), 1)
	svc.d.Jobs = runner
	svc.RegisterJobs(runner)
	startRunner(t, runner)
	id, err := svc.SubmitUpdate(t.Context(), "admin", "")
	if err != nil {
		t.Fatal(err)
	}
	var j *jobs.Job
	for range 100 {
		if j, _ = runner.Get(t.Context(), id); j != nil && j.Done() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if j == nil || j.Status != jobs.StatusSucceeded {
		t.Fatalf("job %+v", j)
	}
	got, _ := os.ReadFile(bin)
	if string(got) != string(binary) || !restarted {
		t.Fatalf("binary not replaced: %q restarted=%v", got, restarted)
	}
	if _, err := svc.CheckBinary(t.Context()); !errors.Is(err, ErrUpdatePending) {
		t.Fatalf("binary check before the restart: %v", err)
	}
	afterRestart(t, svc, "9.9.9", func(next *Service) {
		if st, err := next.CheckBinary(t.Context()); err != nil || st.Changed || st.Path != bin {
			t.Fatalf("installed binary against its signed sum: %+v %v", st, err)
		}
		if err := os.WriteFile(bin, append([]byte("x"), binary...), 0o755); err != nil {
			t.Fatal(err)
		}
		if st, err := next.CheckBinary(t.Context()); err != nil || !st.Changed {
			t.Fatalf("edited binary: %+v %v", st, err)
		}
		if err := os.WriteFile(bin, binary, 0o755); err != nil {
			t.Fatal(err)
		}
	})
	second, err := svc.SubmitUpdate(t.Context(), "admin", "")
	if err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if j, _ = runner.Get(t.Context(), second); j != nil && j.Done() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if j == nil || j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "restart the panel") {
		t.Fatalf("second update before the restart: %+v", j)
	}
	prev := svc.previous()
	if prev == nil || prev.Version != version.Version || !prev.Database || prev.Installed != "9.9.9" || prev.Binary != bin {
		t.Fatalf("previous %+v", prev)
	}
	restored := filepath.Join(t.TempDir(), "restored.db")
	if err := RollbackFiles(t.Context(), bin, cfg.Paths.Data, restored, DBAuto, "test", &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(bin); string(got) != "old" {
		t.Fatalf("rollback binary %q", got)
	}
	if info, err := os.Stat(restored); err != nil || info.Size() == 0 {
		t.Fatalf("database not restored: %v", err)
	}
	if svc.previous() != nil {
		t.Fatal("previous kept after rollback")
	}

	manifest = append(manifest, ' ')
	st, err = svc.CheckUpdate(t.Context())
	if err != nil || st.Error == "" || !strings.Contains(st.Error, "signature") {
		t.Fatalf("tampered manifest: %+v %v", st, err)
	}
	if st.Latest == nil || st.Latest.Version != "9.9.9" || !st.Available {
		t.Fatalf("a failed check forgot the known release: %+v", st)
	}
	if err := svc.UpdateTask().Run(t.Context(), true); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("manual check with a failing manifest: %v", err)
	}
}

func startRunner(t *testing.T, runner *jobs.Runner) {
	t.Helper()
	if err := runner.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runner.Wait)
}

func releaseBuild(t *testing.T, v string) {
	t.Helper()
	old := version.Version
	version.Version = v
	t.Cleanup(func() { version.Version = old })
}

func TestAutoUpdateSkipsRolledBackRelease(t *testing.T) {
	releaseBuild(t, "9.0.0")
	svc, _, _, cfg := newTest(t)
	pub, _, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Update.PublicKey = pub.String()
	runner := jobs.NewRunner(svc.d.Store, events.NewBroker(), 1)
	svc.d.Jobs = runner
	svc.RegisterJobs(runner)
	if err := svc.SaveUpdateSettings(t.Context(), UpdateSettings{Channel: "stable", Auto: "security"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rel := &Release{Version: "9.9.9", Channel: "stable", Security: true, Assets: map[string]ReleaseAsset{Platform(): {URL: "http://127.0.0.1:1/bin"}}}
	if err := svc.saveJSON(t.Context(), updateStateKey, updateState{CheckedAt: &now, Latest: rel}); err != nil {
		t.Fatal(err)
	}
	submitted := func() int {
		t.Helper()
		list, err := runner.List(t.Context(), jobs.ListFilter{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}

	data := cfg.Paths.Data
	prev := PreviousPath(data)
	if err := os.MkdirAll(prev, 0o700); err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(PreviousRelease{Version: version.Version, ReplacedAt: now})
	bin := filepath.Join(t.TempDir(), "ingrest")
	for path, body := range map[string]string{filepath.Join(prev, "release.json"): string(meta), filepath.Join(prev, "ingrest"): "old", bin: "new"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", t.TempDir())
	old := version.Version
	version.Version = "9.9.9"
	err = RollbackFiles(t.Context(), bin, data, filepath.Join(data, "db"), DBKeep, "test", &strings.Builder{})
	version.Version = old
	if err != nil {
		t.Fatal(err)
	}
	if svc.skipped() != "9.9.9" {
		t.Fatalf("skipped %q", svc.skipped())
	}
	svc.autoUpdate(t.Context())
	if n := submitted(); n != 0 {
		t.Fatalf("auto update reinstalled the rolled back release: %d jobs", n)
	}

	rel.Version = "9.9.10"
	if err := svc.saveJSON(t.Context(), updateStateKey, updateState{CheckedAt: &now, Latest: rel, Error: "release manifest: signature"}); err != nil {
		t.Fatal(err)
	}
	svc.autoUpdate(t.Context())
	if n := submitted(); n != 0 {
		t.Fatalf("auto update installed after a failed check: %d jobs", n)
	}

	if err := svc.saveJSON(t.Context(), updateStateKey, updateState{CheckedAt: &now, Latest: rel}); err != nil {
		t.Fatal(err)
	}
	pending := "9.9.8"
	svc.installed.Store(&pending)
	svc.autoUpdate(t.Context())
	if n := submitted(); n != 0 {
		t.Fatalf("auto update started before the restart into an installed release: %d jobs", n)
	}
	rel.Version = "10.0.0"
	if err := svc.saveJSON(t.Context(), updateStateKey, updateState{CheckedAt: &now, Latest: rel}); err != nil {
		t.Fatal(err)
	}
	svc.installed.Store(nil)
	svc.autoUpdate(t.Context())
	if n := submitted(); n != 0 {
		t.Fatalf("auto update installed a new major security release: %d jobs", n)
	}

	rel.Version = "9.9.10"
	if err := svc.saveJSON(t.Context(), updateStateKey, updateState{CheckedAt: &now, Latest: rel}); err != nil {
		t.Fatal(err)
	}
	svc.autoUpdate(t.Context())
	if n := submitted(); n != 1 {
		t.Fatalf("a newer security release was not installed: %d jobs", n)
	}
}

func TestRollbackRefusedWhileUpdating(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	prev := PreviousPath(cfg.Paths.Data)
	if err := os.MkdirAll(prev, 0o700); err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(PreviousRelease{Version: "1.0.0", ReplacedAt: time.Now().UTC()})
	if err := os.WriteFile(filepath.Join(prev, "release.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	runner := jobs.NewRunner(svc.d.Store, events.NewBroker(), 1)
	svc.d.Jobs = runner
	release, ok := runner.TryHold(JobUpdate)
	if !ok {
		t.Fatal("hold")
	}
	if err := svc.Rollback(t.Context(), "admin"); !errors.Is(err, ErrUpdating) {
		t.Fatalf("rollback during an update: %v", err)
	}
	release()
	t.Setenv("INVOCATION_ID", "")
	if err := svc.Rollback(t.Context(), "admin"); errors.Is(err, ErrUpdating) {
		t.Fatal("rollback still refused after the update")
	}
}

func TestRollbackTouchesNothingWhenTheSnapshotIsMissing(t *testing.T) {
	data, bin := t.TempDir(), filepath.Join(t.TempDir(), "ingrest")
	prev := PreviousPath(data)
	if err := os.MkdirAll(prev, 0o700); err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(PreviousRelease{Version: "1.0.0", ReplacedAt: time.Now().UTC(), Database: true})
	for path, body := range map[string]string{filepath.Join(prev, "release.json"): string(meta), filepath.Join(prev, "ingrest"): "old", bin: "new"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	shim := t.TempDir()
	calls := filepath.Join(shim, "calls")
	if err := os.WriteFile(filepath.Join(shim, "systemctl"), []byte("#!/bin/sh\necho \"$1\" >> "+calls+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim)
	database := filepath.Join(t.TempDir(), "ingrest.db")
	if err := os.WriteFile(database+"-wal", []byte("recent"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RollbackFiles(t.Context(), bin, data, database, DBAuto, "test", &strings.Builder{}); err == nil {
		t.Fatal("a missing database snapshot passed")
	}
	if got, _ := os.ReadFile(calls); len(got) != 0 {
		t.Fatalf("the service was touched before the snapshot was ready: %q", got)
	}
	if got, _ := os.ReadFile(database + "-wal"); string(got) != "recent" {
		t.Fatal("the live WAL was dropped for a snapshot that could not be copied")
	}
	if got, _ := os.ReadFile(bin); string(got) != "new" {
		t.Fatalf("binary replaced by a failed rollback: %q", got)
	}
	if _, err := os.Stat(filepath.Join(prev, "release.json")); err != nil {
		t.Fatalf("a failed rollback dropped the previous release: %v", err)
	}
}

func TestUpdateSettingsErrors(t *testing.T) {
	svc, _, _, _ := newTest(t)
	if err := svc.d.Store.Q.SetSetting(t.Context(), db.SetSettingParams{Key: updateKey, Value: "{", UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateSettings(t.Context()); err == nil {
		t.Fatal("broken settings read as defaults")
	}
}

func TestUpdateStatusConfigured(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	st, err := svc.UpdateStatus(t.Context())
	if err != nil || st.Configured {
		t.Fatalf("no key: %+v %v", st, err)
	}
	pub, _, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Update.PublicKey = pub.String()
	st, err = svc.UpdateStatus(t.Context())
	if err != nil || !st.Configured {
		t.Fatalf("with key: %+v %v", st, err)
	}
}

func TestUpdateAssetChecks(t *testing.T) {
	binary := []byte("#!/bin/sh\necho 9.9.9\n")
	sum := sha256.Sum256(binary)
	good := hex.EncodeToString(sum[:])
	size := int64(len(binary))
	cases := []struct {
		name    string
		asset   ReleaseAsset
		wantErr string
	}{
		{"exact", ReleaseAsset{URL: "bin", SHA256: good, Size: size}, ""},
		{"no size in the manifest", ReleaseAsset{URL: "bin", SHA256: good}, ""},
		{"wrong size", ReleaseAsset{URL: "bin", SHA256: good, Size: size + 1}, "checksum mismatch"},
		{"wrong sum", ReleaseAsset{URL: "bin", SHA256: strings.Repeat("0", 64), Size: size}, "checksum mismatch"},
		{"download fails", ReleaseAsset{URL: "missing", SHA256: good, Size: size}, "404"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			svc, _, _, cfg := newTest(t)
			pub, sec, err := minisign.GenerateKey()
			if err != nil {
				t.Fatal(err)
			}
			rel := Release{Version: "9.9.9", Channel: "stable", Assets: map[string]ReleaseAsset{Platform(): c.asset}}
			manifest, _ := json.Marshal(rel)
			sig := sec.Sign(manifest, "file:stable.json")
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/stable.json":
					_, _ = w.Write(manifest)
				case "/stable.json.minisig":
					_, _ = w.Write([]byte(sig))
				case "/bin":
					_, _ = w.Write(binary)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			cfg.Update = config.Update{URL: srv.URL, PublicKey: pub.String()}
			bin := filepath.Join(t.TempDir(), "ingrest")
			if err := os.WriteFile(bin, []byte("old"), 0o755); err != nil {
				t.Fatal(err)
			}
			svc.d.Binary = bin
			j := runUpdateJob(t, svc)
			got, _ := os.ReadFile(bin)
			if c.wantErr == "" {
				if j.Status != jobs.StatusSucceeded || string(got) != string(binary) {
					t.Fatalf("job %+v, binary %q", j, got)
				}
				return
			}
			if j.Status != jobs.StatusFailed || !strings.Contains(j.Error, c.wantErr) {
				t.Fatalf("job %+v", j)
			}
			if string(got) != "old" {
				t.Fatalf("binary replaced: %q", got)
			}
		})
	}
}

func runUpdateJob(t *testing.T, svc *Service) *jobs.Job {
	t.Helper()
	runner := jobs.NewRunner(svc.d.Store, events.NewBroker(), 1)
	svc.d.Jobs = runner
	svc.RegisterJobs(runner)
	startRunner(t, runner)
	id, err := svc.SubmitUpdate(t.Context(), "admin", "")
	if err != nil {
		t.Fatal(err)
	}
	for range 250 {
		if j, _ := runner.Get(t.Context(), id); j != nil && j.Done() {
			return j
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("update job did not finish")
	return nil
}

func TestRollbackStartsServiceAndDropsWAL(t *testing.T) {
	data, bin := t.TempDir(), filepath.Join(t.TempDir(), "ingrest")
	prev := PreviousPath(data)
	if err := os.MkdirAll(prev, 0o700); err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(PreviousRelease{Version: "1.0.0", ReplacedAt: time.Now().UTC(), Database: true})
	files := map[string]string{
		filepath.Join(prev, "release.json"): string(meta),
		filepath.Join(prev, "ingrest"):      "old binary",
		filepath.Join(prev, "ingrest.db"):   "old db",
	}
	database := filepath.Join(t.TempDir(), "ingrest.db")
	files[database] = "new db"
	files[database+"-wal"] = "new wal"
	files[database+"-shm"] = "new shm"
	files[bin] = "new binary"
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	shim := t.TempDir()
	calls := filepath.Join(shim, "calls")
	script := "#!/bin/sh\necho \"$1\" >> " + calls + "\n"
	if err := os.WriteFile(filepath.Join(shim, "systemctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim)
	if err := RollbackFiles(t.Context(), bin, data, database, DBAuto, "test", &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(database + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s kept beside the restored database: %v", suffix, err)
		}
	}
	if got, _ := os.ReadFile(database); string(got) != "old db" {
		t.Fatalf("database %q", got)
	}
	if got, _ := os.ReadFile(bin); string(got) != "old binary" {
		t.Fatalf("binary %q", got)
	}
	if _, err := os.Stat(prev); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("previous kept: %v", err)
	}
	got, _ := os.ReadFile(calls)
	if want := "is-active\nstop\nstop\nstart\n"; string(got) != want {
		t.Fatalf("systemctl calls %q", got)
	}
}

func writePrevious(t *testing.T, data string, p PreviousRelease, files map[string]string) {
	t.Helper()
	prev := PreviousPath(data)
	if err := os.MkdirAll(prev, 0o700); err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(p)
	files[filepath.Join(prev, "release.json")] = string(meta)
	files[filepath.Join(prev, "ingrest")] = "old"
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRollbackKeepDBRefusesANewerSchema(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	schema := laterSchema(t, svc)
	bin := filepath.Join(t.TempDir(), "ingrest")
	writePrevious(t, cfg.Paths.Data, PreviousRelease{Version: "1.0.0", Database: true, Schema: schema - 1}, map[string]string{bin: "new"})
	t.Setenv("PATH", t.TempDir())
	database := filepath.Join(cfg.Paths.Data, "db")
	if err := RollbackFiles(t.Context(), bin, cfg.Paths.Data, database, DBKeep, "test", &strings.Builder{}); !errors.Is(err, ErrKeepDBNewer) {
		t.Fatalf("keep-db over a newer schema: %v", err)
	}
	if got, _ := os.ReadFile(bin); string(got) != "new" {
		t.Fatalf("refused rollback replaced the binary: %q", got)
	}
	if svc.previous() == nil {
		t.Fatal("refused rollback dropped the previous release")
	}
	if _, err := os.Stat(filepath.Join(cfg.Paths.Data, "updates", pendingFile)); !os.IsNotExist(err) {
		t.Fatalf("a refused rollback is not a failed one: %v", err)
	}
	writePrevious(t, cfg.Paths.Data, PreviousRelease{Version: "1.0.0", Database: true, Schema: schema}, map[string]string{})
	if err := RollbackFiles(t.Context(), bin, cfg.Paths.Data, database, DBKeep, "test", &strings.Builder{}); err != nil {
		t.Fatalf("keep-db with the same schema: %v", err)
	}
	if got, _ := os.ReadFile(bin); string(got) != "old" {
		t.Fatalf("binary %q", got)
	}
}

func TestRollbackRestoresTheReplacedBinary(t *testing.T) {
	data := t.TempDir()
	installed, invoked := filepath.Join(t.TempDir(), "ingrest"), filepath.Join(t.TempDir(), "ingrest")
	writePrevious(t, data, PreviousRelease{Version: "1.0.0", Binary: installed}, map[string]string{installed: "#!/bin/sh\necho v2.0.0\n", invoked: "upload"})
	if err := os.Chmod(installed, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	if err := RollbackFiles(t.Context(), invoked, data, filepath.Join(data, "db"), DBAuto, "test", &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(installed); string(got) != "old" {
		t.Fatalf("installed binary %q", got)
	}
	if got, _ := os.ReadFile(invoked); string(got) != "upload" {
		t.Fatalf("invoking binary overwritten: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(data, "updates", skipFile)); string(got) != "v2.0.0\n" {
		t.Fatalf("skipped %q, want the version of the replaced binary", got)
	}
	writePrevious(t, data, PreviousRelease{Version: "1.0.0", Binary: installed, Installed: "3.0.0"}, map[string]string{installed: "#!/bin/sh\necho v2.0.0\n"})
	if err := RollbackFiles(t.Context(), invoked, data, filepath.Join(data, "db"), DBAuto, "test", &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(data, "updates", skipFile)); string(got) != "3.0.0\n" {
		t.Fatalf("skipped %q, want the recorded installed version", got)
	}

	moved := filepath.Join(t.TempDir(), "ingrest")
	writePrevious(t, data, PreviousRelease{Version: "1.0.0", Binary: filepath.Join(t.TempDir(), "gone")}, map[string]string{moved: "new"})
	if err := RollbackFiles(t.Context(), moved, data, filepath.Join(data, "db"), DBAuto, "test", &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(moved); string(got) != "old" {
		t.Fatalf("a missing recorded binary must fall back to the invoking one: %q", got)
	}
}

func TestAutoUpdateBacksOffAfterAFailure(t *testing.T) {
	releaseBuild(t, "9.0.0")
	svc, _, _, cfg := newTest(t)
	pub, sec, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	broken := []byte("#!/bin/sh\necho 1.0.0\n")
	brokenSum := sha256.Sum256(broken)
	rel := Release{Version: "9.9.9", Channel: "stable", Security: true, Assets: map[string]ReleaseAsset{Platform(): {URL: "ingrest_" + Platform(), SHA256: hex.EncodeToString(brokenSum[:])}}}
	manifest, _ := json.Marshal(rel)
	sig := sec.Sign(manifest, "file:stable.json")
	var downloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stable.json":
			_, _ = w.Write(manifest)
		case "/stable.json.minisig":
			_, _ = w.Write([]byte(sig))
		case "/ingrest_" + Platform():
			downloads.Add(1)
			_, _ = w.Write(broken)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg.Update = config.Update{URL: srv.URL, PublicKey: pub.String()}
	runner := jobs.NewRunner(svc.d.Store, events.NewBroker(), 1)
	svc.d.Jobs = runner
	svc.RegisterJobs(runner)
	startRunner(t, runner)
	if err := svc.SaveUpdateSettings(t.Context(), UpdateSettings{Channel: "stable", Auto: "security"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CheckUpdate(t.Context()); err != nil {
		t.Fatal(err)
	}
	finished := func(want int) {
		t.Helper()
		for range 200 {
			list, err := runner.List(t.Context(), jobs.ListFilter{Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			done := 0
			for _, j := range list {
				if j.Done() {
					done++
				}
			}
			if len(list) == want && done == want {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("want %d finished jobs", want)
	}
	svc.autoUpdate(t.Context())
	finished(1)
	for range 3 {
		svc.autoUpdate(t.Context())
	}
	finished(1)
	if n := downloads.Load(); n != 1 {
		t.Fatalf("downloads %d", n)
	}
	old := fmt.Sprintf("9.9.9 %d\n", time.Now().Add(-retryFailed-time.Minute).Unix())
	if err := os.WriteFile(filepath.Join(svc.updatesDir(), failedFile), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	svc.autoUpdate(t.Context())
	finished(2)
	future := fmt.Sprintf("9.9.9 %d\n", time.Now().Add(48*time.Hour).Unix())
	if err := os.WriteFile(filepath.Join(svc.updatesDir(), failedFile), []byte(future), 0o600); err != nil {
		t.Fatal(err)
	}
	if svc.failedRecently("v9.9.9", time.Now()) {
		t.Fatal("a failure stamped in the future blocks auto updates")
	}
	if err := os.WriteFile(filepath.Join(svc.updatesDir(), failedFile), []byte(fmt.Sprintf("9.9.9 %d\n", time.Now().Unix())), 0o600); err != nil {
		t.Fatal(err)
	}
	if !svc.failedRecently("v9.9.9", time.Now()) {
		t.Fatal("a v-prefixed version escapes the backoff")
	}
	if id, err := svc.SubmitUpdate(t.Context(), "admin", ""); err != nil || id == "" {
		t.Fatalf("manual install after a failure: %v", err)
	}
}

func TestRollbackWaitsForTheUpdateLock(t *testing.T) {
	data := t.TempDir()
	bin := filepath.Join(t.TempDir(), "ingrest")
	writePrevious(t, data, PreviousRelease{Version: "1.0.0"}, map[string]string{bin: "new"})
	t.Setenv("PATH", t.TempDir())
	unlock, err := lockUpdates(filepath.Join(data, "updates"))
	if err != nil {
		t.Fatal(err)
	}
	if err := RollbackFiles(t.Context(), bin, data, filepath.Join(data, "db"), DBAuto, "test", &strings.Builder{}); !errors.Is(err, ErrUpdating) {
		t.Fatalf("rollback under the update lock: %v", err)
	}
	if got, _ := os.ReadFile(bin); string(got) != "new" {
		t.Fatalf("binary %q", got)
	}
	unlock()
	if err := RollbackFiles(t.Context(), bin, data, filepath.Join(data, "db"), DBAuto, "test", &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
}

func TestTransientUpdateErrorsDoNotBackOff(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	relchan.RetryDelay = 0
	var binReqs atomic.Int32
	pub, sec, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	rel := Release{Version: "9.9.9", Channel: "stable", Security: true, Assets: map[string]ReleaseAsset{Platform(): {URL: "ingrest_" + Platform(), SHA256: strings.Repeat("0", 64)}}}
	manifest, _ := json.Marshal(rel)
	sig := sec.Sign(manifest, "file:stable.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stable.json":
			_, _ = w.Write(manifest)
		case "/stable.json.minisig":
			_, _ = w.Write([]byte(sig))
		default:
			binReqs.Add(1)
			http.Error(w, "down", http.StatusBadGateway)
		}
	}))
	defer srv.Close()
	cfg.Update = config.Update{URL: srv.URL, PublicKey: pub.String()}
	runner := jobs.NewRunner(svc.d.Store, events.NewBroker(), 1)
	svc.d.Jobs = runner
	svc.RegisterJobs(runner)
	startRunner(t, runner)
	id, err := svc.SubmitUpdate(t.Context(), "admin", "")
	if err != nil {
		t.Fatal(err)
	}
	var j *jobs.Job
	for range 200 {
		if j, _ = runner.Get(t.Context(), id); j != nil && j.Done() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if j == nil || j.Status != jobs.StatusFailed {
		t.Fatalf("job %+v", j)
	}
	if svc.failedRecently("9.9.9", time.Now()) {
		t.Fatal("a download error blocked automatic updates for a day")
	}
	if n := binReqs.Load(); n != 3 {
		t.Fatalf("a 502 on the binary was tried %d times, want 3", n)
	}
}

func TestDevBuildNeverInstallsOnItsOwn(t *testing.T) {
	for _, v := range []string{"0.1.1-dev.3.g07a21ad6", "0.2.0-beta.1.dev.1.gabc.dirty", "07a21ad6", "dev"} {
		t.Run(v, func(t *testing.T) {
			releaseBuild(t, v)
			svc, _, _, cfg := newTest(t)
			pub, _, err := minisign.GenerateKey()
			if err != nil {
				t.Fatal(err)
			}
			cfg.Update.PublicKey = pub.String()
			runner := jobs.NewRunner(svc.d.Store, events.NewBroker(), 1)
			svc.d.Jobs = runner
			svc.RegisterJobs(runner)
			if err := svc.SaveUpdateSettings(t.Context(), UpdateSettings{Channel: "stable", Auto: "security"}); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			rel := &Release{Version: "9.9.9", Channel: "stable", Security: true, Assets: map[string]ReleaseAsset{Platform(): {URL: "http://127.0.0.1:1/bin"}}}
			if err := svc.saveJSON(t.Context(), updateStateKey, updateState{CheckedAt: &now, Latest: rel}); err != nil {
				t.Fatal(err)
			}
			svc.autoUpdate(t.Context())
			list, err := runner.List(t.Context(), jobs.ListFilter{Limit: 10})
			if err != nil || len(list) != 0 {
				t.Fatalf("a %s build started %d update jobs (%v)", v, len(list), err)
			}
			st, err := svc.UpdateStatus(t.Context())
			if err != nil || !st.Available {
				t.Fatalf("the release must still show as available: %+v %v", st, err)
			}
			if id, err := svc.SubmitUpdate(t.Context(), "admin", ""); err != nil || id == "" {
				t.Fatalf("manual install from a dev build: %v", err)
			}
		})
	}
}

func TestUpdateRefusesAReleaseOlderThanTheDatabase(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	schema := laterSchema(t, svc)
	pub, sec, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	binary := []byte("#!/bin/sh\necho 9.9.9\n")
	sum := sha256.Sum256(binary)
	serve := func(rel Release) *httptest.Server {
		manifest, _ := json.Marshal(rel)
		sig := sec.Sign(manifest, "file:stable.json")
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/stable.json":
				_, _ = w.Write(manifest)
			case "/stable.json.minisig":
				_, _ = w.Write([]byte(sig))
			case "/bin":
				_, _ = w.Write(binary)
			default:
				http.NotFound(w, r)
			}
		}))
	}
	bin := filepath.Join(t.TempDir(), "ingrest")
	if err := os.WriteFile(bin, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	svc.d.Binary = bin
	svc.d.Restart = func() error { return nil }
	asset := map[string]ReleaseAsset{Platform(): {URL: "bin", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(binary))}}
	older := serve(Release{Version: "9.9.9", Channel: "stable", Schema: schema - 1, Assets: asset})
	defer older.Close()
	cfg.Update = config.Update{URL: older.URL, PublicKey: pub.String()}
	j := runUpdateJob(t, svc)
	if j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "migration") {
		t.Fatalf("older schema: %+v", j)
	}
	if got, _ := os.ReadFile(bin); string(got) != "old" {
		t.Fatalf("binary replaced: %q", got)
	}
	if svc.previous() != nil {
		t.Fatal("a snapshot was taken for a refused release")
	}
	if !svc.failedRecently("9.9.9", time.Now()) {
		t.Fatal("automatic updates retry the refused release every hour")
	}
	same := serve(Release{Version: "9.9.9", Channel: "stable", Schema: schema, Assets: asset})
	defer same.Close()
	cfg.Update.URL = same.URL
	if j := runUpdateJob(t, svc); j.Status != jobs.StatusSucceeded {
		t.Fatalf("same schema: %+v", j)
	}
}

func TestRollbackGuardStandsDownAfterACleanStart(t *testing.T) {
	guardAfter = 0
	t.Cleanup(func() { guardAfter = 30 * time.Second })
	t.Setenv("PATH", t.TempDir())
	t.Setenv("INVOCATION_ID", "")
	releaseBuild(t, "2.0.0")
	data := t.TempDir()
	bin := filepath.Join(t.TempDir(), "ingrest")
	writePrevious(t, data, PreviousRelease{Version: "1.0.0", Installed: "2.0.0"}, map[string]string{bin: "new"})
	ConfirmUpdate(t.Context(), data, nil)
	if err := GuardRollback(t.Context(), bin, data, filepath.Join(data, "db"), &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(bin); string(got) != "new" {
		t.Fatalf("a confirmed update was rolled back: %q", got)
	}
	ConfirmUpdate(t.Context(), data, nil)
	raw, _ := os.ReadFile(filepath.Join(PreviousPath(data), "release.json"))
	var p PreviousRelease
	if err := json.Unmarshal(raw, &p); err != nil || !p.Confirmed || p.Installed != "2.0.0" || p.Version != "1.0.0" {
		t.Fatalf("previous after confirm: %+v %v", p, err)
	}
}

func TestRollbackGuardRunsThePreviousBinary(t *testing.T) {
	args := guardArgs("/data/updates/previous/ingrest", "/opt/ingrest/bin/ingrest", "/opt/ingrest/etc/config.yaml")
	i := slices.Index(args, "rollback")
	if i < 1 || args[i-1] != "/data/updates/previous/ingrest" {
		t.Fatalf("the guard must run the saved binary, not the new one: %v", args)
	}
	if !slices.Contains(args, "--setenv="+RollbackBinaryEnv+"=/opt/ingrest/bin/ingrest") || slices.Contains(args, "--binary") {
		t.Fatalf("the guard must pass the installed path in a way older binaries accept: %v", args)
	}
}

func TestRollbackGuardRetriesAFailedRun(t *testing.T) {
	args := guardArgs("/data/updates/previous/ingrest", "/opt/ingrest/bin/ingrest", "/opt/ingrest/etc/config.yaml")
	cmd := slices.Index(args, "/data/updates/previous/ingrest")
	for _, want := range []string{"Restart=on-failure", "RestartSec=60s", "StartLimitBurst=30", "StartLimitIntervalSec=7200s"} {
		if i := slices.Index(args, "--property="+want); i < 0 || i > cmd {
			t.Fatalf("the guard unit lacks %s before the command: %v", want, args)
		}
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("INVOCATION_ID", "")
	data := t.TempDir()
	bin := filepath.Join(t.TempDir(), "ingrest")
	writePrevious(t, data, PreviousRelease{Version: "1.0.0", Installed: "2.0.0"}, map[string]string{bin: "new"})
	unlock, err := lockUpdates(filepath.Join(data, "updates"))
	if err != nil {
		t.Fatal(err)
	}
	if err := GuardRollback(t.Context(), bin, data, filepath.Join(data, "db"), &strings.Builder{}); !errors.Is(err, ErrUpdating) {
		t.Fatalf("a guard run that cannot take the lock must fail so systemd runs it again: %v", err)
	}
	if got, _ := os.ReadFile(bin); string(got) != "new" {
		t.Fatalf("binary changed under a held lock: %q", got)
	}
	unlock()
	if err := GuardRollback(t.Context(), bin, data, filepath.Join(data, "db"), &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(bin); string(got) != "old" {
		t.Fatalf("the second run kept the unconfirmed update: %q", got)
	}
}

func TestRollbackGuardRollsBackAnUnconfirmedUpdate(t *testing.T) {
	guardAfter = 0
	t.Cleanup(func() { guardAfter = 30 * time.Second })
	t.Setenv("PATH", t.TempDir())
	t.Setenv("INVOCATION_ID", "")
	data := t.TempDir()
	bin := filepath.Join(t.TempDir(), "ingrest")
	writePrevious(t, data, PreviousRelease{Version: "1.0.0", Installed: "2.0.0"}, map[string]string{bin: "new"})
	releaseBuild(t, "3.0.0")
	ConfirmUpdate(t.Context(), data, nil)
	if err := GuardRollback(t.Context(), bin, data, filepath.Join(data, "db"), &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(bin); string(got) != "old" {
		t.Fatalf("an unconfirmed update kept its binary: %q", got)
	}
	if err := GuardRollback(t.Context(), bin, data, filepath.Join(data, "db"), &strings.Builder{}); err != nil {
		t.Fatalf("a second guard run after the rollback: %v", err)
	}
}

func panelHistory(t *testing.T, l *updlog.Log) []updlog.UpdateEntry {
	t.Helper()
	all, err := l.List(t.Context(), []string{updlog.KindPanel}, time.Time{}, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func TestPanelHistorySurvivesARollbackOfTheDatabase(t *testing.T) {
	guardAfter = 0
	t.Cleanup(func() { guardAfter = 30 * time.Second })
	t.Setenv("PATH", t.TempDir())
	t.Setenv("INVOCATION_ID", "")
	svc, _, _, cfg := newTest(t)
	data := cfg.Paths.Data
	live := updlog.New(svc.d.Store)
	bin := filepath.Join(t.TempDir(), "ingrest")
	replaced := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	writePrevious(t, data, PreviousRelease{Version: "0.1.0", Installed: "0.1.1", ReplacedAt: replaced, Database: true, Actor: "admin", JobID: "job-1"}, map[string]string{bin: "new"})
	if err := os.WriteFile(filepath.Join(PreviousPath(data), "ingrest.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	releaseBuild(t, "0.1.1")
	ConfirmUpdate(t.Context(), data, live)
	if h := panelHistory(t, live); len(h) != 1 || h[0].From != "0.1.0" || h[0].To != "0.1.1" || h[0].Actor != "admin" || h[0].JobID != "job-1" || h[0].Result != updlog.ResultOK {
		t.Fatalf("after the confirmed start: %+v", h)
	}
	ConfirmUpdate(t.Context(), data, live)
	if h := panelHistory(t, live); len(h) != 1 {
		t.Fatalf("a second start recorded the update again: %+v", h)
	}

	restored := filepath.Join(t.TempDir(), "restored.db")
	if err := RollbackFiles(t.Context(), bin, data, restored, DBAuto, "admin", &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	snapshot := storetest.Open(t)
	old := updlog.New(snapshot)
	for range 2 {
		DrainHistory(t.Context(), data, old)
		h := panelHistory(t, old)
		if len(h) != 3 || h[0].Result != updlog.ResultRollback || h[0].From != "0.1.1" || h[0].To != "0.1.0" || h[0].Actor != "admin" || h[0].Error != "" {
			t.Fatalf("after the drain: %+v", h)
		}
		if h[1].Result != updlog.ResultFail || !strings.Contains(h[1].Error, "were not carried over") {
			t.Fatalf("the empty snapshot's failed carry over: %+v", h[1])
		}
		if h[2].Result != updlog.ResultOK || h[2].JobID != "job-1" || !h[2].At.Equal(replaced) {
			t.Fatalf("the update before the rollback: %+v", h[2])
		}
	}
	if _, err := os.Stat(filepath.Join(data, "updates", pendingFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pending file kept after the drain: %v", err)
	}
}

func TestPanelHistoryOfAGuardRollback(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("INVOCATION_ID", "")
	svc, _, _, cfg := newTest(t)
	data := cfg.Paths.Data
	live := updlog.New(svc.d.Store)
	bin := filepath.Join(t.TempDir(), "ingrest")
	writePrevious(t, data, PreviousRelease{Version: "0.1.0", Installed: "0.1.1", ReplacedAt: time.Now().UTC().Add(-time.Hour), Actor: "system", JobID: "job-2"}, map[string]string{bin: "new"})
	if err := GuardRollback(t.Context(), bin, data, filepath.Join(data, "db"), &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	DrainHistory(t.Context(), data, live)
	h := panelHistory(t, live)
	if len(h) != 2 || h[0].Result != updlog.ResultRollback || h[0].Actor != "guard" || h[1].Result != updlog.ResultFail || h[1].To != "0.1.1" || h[1].JobID != "job-2" {
		t.Fatalf("guard rollback history: %+v", h)
	}
}

func TestPanelHistoryOfARefusedRelease(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	live := updlog.New(svc.d.Store)
	svc.d.History = live
	pub, sec, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	rel := Release{Version: "9.9.9", Channel: "stable", Assets: map[string]ReleaseAsset{Platform(): {URL: "missing", SHA256: strings.Repeat("0", 64)}}}
	manifest, _ := json.Marshal(rel)
	sig := sec.Sign(manifest, "file:stable.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stable.json":
			_, _ = w.Write(manifest)
		case "/stable.json.minisig":
			_, _ = w.Write([]byte(sig))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg.Update = config.Update{URL: srv.URL, PublicKey: pub.String()}
	bin := filepath.Join(t.TempDir(), "ingrest")
	if err := os.WriteFile(bin, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	svc.d.Binary = bin
	j := runUpdateJob(t, svc)
	h := panelHistory(t, live)
	if j.Status != jobs.StatusFailed || len(h) != 1 || h[0].Result != updlog.ResultFail || h[0].To != "9.9.9" || h[0].JobID != j.ID || h[0].Actor != "admin" {
		t.Fatalf("job %+v history %+v", j, h)
	}
}

type flakyInserter struct {
	next HistoryInserter
	left int
}

func (f *flakyInserter) Insert(ctx context.Context, e updlog.UpdateEntry) error {
	if f.left == 0 {
		return errors.New("disk full")
	}
	f.left--
	return f.next.Insert(ctx, e)
}

func TestPanelHistoryDrainResumesWithoutDuplicates(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("INVOCATION_ID", "")
	svc, _, _, cfg := newTest(t)
	data := cfg.Paths.Data
	live := updlog.New(svc.d.Store)
	bin := filepath.Join(t.TempDir(), "ingrest")
	writePrevious(t, data, PreviousRelease{Version: "0.1.0", Installed: "0.1.1", ReplacedAt: time.Now().UTC().Add(-time.Hour), Actor: "system", JobID: "job-3"}, map[string]string{bin: "new"})
	if err := GuardRollback(t.Context(), bin, data, filepath.Join(data, "db"), &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	pending := filepath.Join(data, "updates", pendingFile)
	saved, err := os.ReadFile(pending)
	if err != nil {
		t.Fatal(err)
	}
	for _, left := range []int{1, 0, 5, 5} {
		DrainHistory(t.Context(), data, &flakyInserter{next: live, left: left})
		if h := panelHistory(t, live); len(h) > 2 {
			t.Fatalf("drain after %d inserts duplicated entries: %+v", left, h)
		}
		if err := os.WriteFile(pending, saved, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if h := panelHistory(t, live); len(h) != 2 || h[0].Result != updlog.ResultRollback || h[1].Result != updlog.ResultFail {
		t.Fatalf("history after the resumed drain: %+v", h)
	}
}

func TestPanelHistoryDrainOfIDlessLinesHasNoDuplicates(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	live := updlog.New(svc.d.Store)
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	var b strings.Builder
	for _, e := range []updlog.UpdateEntry{
		{At: at, Kind: updlog.KindPanel, Object: "ingrest", From: "0.1.0", To: "0.1.1", Result: updlog.ResultFail},
		{At: at.Add(time.Second), Kind: updlog.KindPanel, Object: "ingrest", From: "0.1.1", To: "0.1.0", Actor: "guard", Result: updlog.ResultRollback},
	} {
		line, _ := json.Marshal(e)
		b.Write(line)
		b.WriteByte('\n')
	}
	pending := filepath.Join(cfg.Paths.Data, "updates", pendingFile)
	if err := os.MkdirAll(filepath.Dir(pending), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pending, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, left := range []int{1, 0, 5, 5} {
		DrainHistory(t.Context(), cfg.Paths.Data, &flakyInserter{next: live, left: left})
		if h := panelHistory(t, live); len(h) > 2 {
			t.Fatalf("drain after %d inserts duplicated id-less entries: %+v", left, h)
		}
	}
	if h := panelHistory(t, live); len(h) != 2 {
		t.Fatalf("history after the resumed drain: %+v", h)
	}
}

type fakeChannel struct {
	sec      *minisign.SecretKey
	manifest atomic.Pointer[[]byte]
	binary   []byte
}

func (c *fakeChannel) serve(t *testing.T, v string, at time.Time) {
	t.Helper()
	sum := sha256.Sum256(c.binary)
	rel := Release{
		Version: v, Channel: "stable", PublishedAt: at,
		Assets: map[string]ReleaseAsset{Platform(): {URL: "bin", SHA256: hex.EncodeToString(sum[:])}},
	}
	raw, _ := json.Marshal(rel)
	c.manifest.Store(&raw)
}

func newFakeChannel(t *testing.T, svc *Service, cfg *config.Config, binary []byte) *fakeChannel {
	t.Helper()
	pub, sec, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	c := &fakeChannel{sec: sec, binary: binary}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := *c.manifest.Load()
		switch r.URL.Path {
		case "/stable.json":
			_, _ = w.Write(m)
		case "/stable.json.minisig":
			_, _ = w.Write([]byte(c.sec.Sign(m, "file:stable.json")))
		case "/bin":
			_, _ = w.Write(c.binary)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	cfg.Update = config.Update{URL: srv.URL, PublicKey: pub.String()}
	bin := filepath.Join(t.TempDir(), "ingrest")
	if err := os.WriteFile(bin, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	svc.d.Binary = bin
	return c
}

func TestReplayedOlderManifestIsRefused(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	c := newFakeChannel(t, svc, cfg, []byte("#!/bin/sh\necho 9.9.8\n"))
	now := time.Now().UTC().Truncate(time.Second)
	steps := []struct {
		version string
		at      time.Time
		latest  string
		refused bool
	}{
		{"9.9.9", now, "9.9.9", false},
		{"9.9.8", now.Add(-time.Hour), "9.9.9", true},
		{"9.9.9", now, "9.9.9", false},
		{"9.9.10", now.Add(time.Hour), "9.9.10", false},
		{"9.9.9", now, "9.9.10", true},
	}
	for i, s := range steps {
		c.serve(t, s.version, s.at)
		st, err := svc.CheckUpdate(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if st.Latest == nil || st.Latest.Version != s.latest || (st.Error != "") != s.refused {
			t.Fatalf("step %d: latest %+v error %q", i, st.Latest, st.Error)
		}
	}
	c.serve(t, "9.9.8", now)
	j := runUpdateJob(t, svc)
	if j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "before the accepted") {
		t.Fatalf("update job on a replayed manifest: %+v", j)
	}
	if got, _ := os.ReadFile(svc.d.Binary); string(got) != "old" {
		t.Fatalf("binary replaced: %q", got)
	}
	for _, ch := range []string{"beta", "stable"} {
		if err := svc.SaveUpdateSettings(t.Context(), UpdateSettings{Channel: ch, Auto: "off"}); err != nil {
			t.Fatal(err)
		}
	}
	var st updateState
	if err := svc.loadJSON(t.Context(), updateStateKey, &st); err != nil || st.accept("beta", &Release{Version: "9.9.8", PublishedAt: now.Add(-time.Hour)}) != nil {
		t.Fatalf("another channel has its own floor: %v", err)
	}
	c.serve(t, "9.9.9", now)
	if st, err := svc.CheckUpdate(t.Context()); err != nil || !strings.Contains(st.Error, "before the accepted") {
		t.Fatalf("a channel switch back and forth reset the floor: %+v %v", st, err)
	}
}

func TestUpdateJobInstallsOnlyTheApprovedRelease(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	c := newFakeChannel(t, svc, cfg, []byte("#!/bin/sh\necho 1.0.0\n"))
	now := time.Now().UTC()
	c.serve(t, "9.9.9", now)
	if _, err := svc.CheckUpdate(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.serve(t, "1.0.0", now.Add(time.Minute))
	runner := jobs.NewRunner(svc.d.Store, events.NewBroker(), 1)
	svc.d.Jobs = runner
	svc.RegisterJobs(runner)
	startRunner(t, runner)
	id, err := svc.SubmitUpdate(t.Context(), "system", "9.9.9")
	if err != nil {
		t.Fatal(err)
	}
	var j *jobs.Job
	for range 250 {
		if j, _ = runner.Get(t.Context(), id); j != nil && j.Done() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if j == nil || j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "instead of the approved 9.9.9") {
		t.Fatalf("job %+v", j)
	}
	if got, _ := os.ReadFile(svc.d.Binary); string(got) != "old" {
		t.Fatalf("binary replaced: %q", got)
	}
	if svc.failedRecently("1.0.0", time.Now()) {
		t.Fatal("a changed channel marked the release failed")
	}
}

func TestConfirmUpdateRetriesAFailedWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	guardAfter, confirmRetry = 0, 10*time.Millisecond
	t.Cleanup(func() { guardAfter, confirmRetry = 30*time.Second, 15*time.Second })
	t.Setenv("PATH", t.TempDir())
	t.Setenv("INVOCATION_ID", "")
	releaseBuild(t, "2.0.0")
	data := t.TempDir()
	bin := filepath.Join(t.TempDir(), "ingrest")
	writePrevious(t, data, PreviousRelease{Version: "1.0.0", Installed: "2.0.0"}, map[string]string{bin: "new"})
	dir := PreviousPath(data)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	done := make(chan struct{})
	go func() {
		ConfirmUpdate(t.Context(), data, nil)
		close(done)
	}()
	time.Sleep(100 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("confirmation gave up after a failed write")
	default:
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("confirmation did not retry")
	}
	if err := GuardRollback(t.Context(), bin, data, filepath.Join(data, "db"), &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(bin); string(got) != "new" {
		t.Fatalf("a healthy update was rolled back after a transient write error: %q", got)
	}
}

func TestBadDownloadDoesNotHoldTheRelease(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	c := newFakeChannel(t, svc, cfg, []byte("#!/bin/sh\necho 9.9.9\n"))
	c.serve(t, "9.9.9", time.Now().UTC())
	good := c.binary
	c.binary = []byte("tampered")
	j := runUpdateJob(t, svc)
	if j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "checksum mismatch") {
		t.Fatalf("job %+v", j)
	}
	if svc.failedRecently("9.9.9", time.Now()) {
		t.Fatal("bytes served wrong once hold a signed release for a day")
	}
	c.binary = good
	if j := runUpdateJob(t, svc); j.Status != jobs.StatusSucceeded {
		t.Fatalf("retry after the network recovered: %+v", j)
	}
}

func TestSlowCheckKeepsTheNewerManifest(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	pub, sec, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	bodies := [][]byte{}
	for _, r := range []Release{{Version: "9.9.8", Channel: "stable", PublishedAt: now.Add(-time.Hour)}, {Version: "9.9.9", Channel: "stable", PublishedAt: now}} {
		raw, _ := json.Marshal(r)
		bodies = append(bodies, raw)
	}
	var manifests, sigs atomic.Int32
	entered, gate := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stable.json":
			_, _ = w.Write(bodies[min(int(manifests.Add(1))-1, 1)])
		case "/stable.json.minisig":
			n := int(sigs.Add(1)) - 1
			if n == 0 {
				close(entered)
				<-gate
			}
			_, _ = w.Write([]byte(sec.Sign(bodies[min(n, 1)], "file:stable.json")))
		}
	}))
	defer srv.Close()
	cfg.Update = config.Update{URL: srv.URL, PublicKey: pub.String()}
	slow := make(chan error, 1)
	go func() {
		_, err := svc.CheckUpdate(t.Context())
		slow <- err
	}()
	<-entered
	if st, err := svc.CheckUpdate(t.Context()); err != nil || st.Latest == nil || st.Latest.Version != "9.9.9" {
		t.Fatalf("fast check: %+v %v", st, err)
	}
	close(gate)
	if err := <-slow; err != nil {
		t.Fatal(err)
	}
	st, err := svc.UpdateStatus(t.Context())
	if err != nil || st.Latest == nil || st.Latest.Version != "9.9.9" || !strings.Contains(st.Error, "before the accepted") {
		t.Fatalf("a slow check overwrote the newer manifest: %+v %v", st, err)
	}
}

func TestRollbackStopsACrashLoopingUnit(t *testing.T) {
	for state, want := range map[string]string{"activating": "is-active\nstop\nstop\nstart\n", "failed": "is-active\nstop\nstop\nstart\n", "inactive": "is-active\nstop\n"} {
		data, bin := t.TempDir(), filepath.Join(t.TempDir(), "ingrest")
		writePrevious(t, data, PreviousRelease{Version: "1.0.0", Installed: "2.0.0"}, map[string]string{bin: "new"})
		shim := t.TempDir()
		calls := filepath.Join(shim, "calls")
		script := "#!/bin/sh\necho \"$1\" >> " + calls + "\nif [ \"$1\" = is-active ]; then echo " + state + "; exit 3; fi\n"
		if err := os.WriteFile(filepath.Join(shim, "systemctl"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", shim)
		_ = RollbackFiles(t.Context(), bin, data, filepath.Join(t.TempDir(), "ingrest.db"), DBKeep, "test", &strings.Builder{})
		if got, _ := os.ReadFile(calls); string(got) != want {
			t.Fatalf("%s: systemctl calls %q, want %q", state, got, want)
		}
	}
}

func TestUpdateWaitsForRunningJobsBeforeTheRestart(t *testing.T) {
	othersPoll = 10 * time.Millisecond
	t.Cleanup(func() { othersWait, othersPoll = 30*time.Minute, 5*time.Second })
	svc, _, _, cfg := newTest(t)
	c := newFakeChannel(t, svc, cfg, []byte("#!/bin/sh\necho 9.9.9\n"))
	c.serve(t, "9.9.9", time.Now().UTC())
	if _, err := svc.CheckUpdate(t.Context()); err != nil {
		t.Fatal(err)
	}
	var restarts atomic.Int32
	svc.d.Restart = func() error { restarts.Add(1); return nil }
	runner := jobs.NewRunner(svc.d.Store, events.NewBroker(), 4)
	svc.d.Jobs = runner
	svc.RegisterJobs(runner)
	release := make(chan struct{})
	runner.Register(jobs.Kind{Name: "test.busy", Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, nil
	}})
	startRunner(t, runner)
	wait := func(id string) *jobs.Job {
		t.Helper()
		for range 500 {
			if j, _ := runner.Get(t.Context(), id); j != nil && j.Done() {
				return j
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("job %s did not finish", id)
		return nil
	}
	installed := func() bool {
		got, _ := os.ReadFile(svc.d.Binary)
		return string(got) != "old"
	}

	othersWait = 100 * time.Millisecond
	busy, err := runner.Submit(t.Context(), jobs.Spec{Kind: "test.busy", Target: "a", Actor: "system"})
	if err != nil {
		t.Fatal(err)
	}
	id, err := svc.SubmitUpdate(t.Context(), "system", "9.9.9")
	if err != nil {
		t.Fatal(err)
	}
	if j := wait(id); j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "still running") {
		t.Fatalf("update over a running job: %+v", j)
	}
	if installed() || restarts.Load() != 0 {
		t.Fatal("installed and restarted while another job ran")
	}
	if svc.failedRecently("9.9.9", time.Now()) {
		t.Fatal("a busy panel marked the release failed")
	}

	othersWait = time.Minute
	id, err = svc.SubmitUpdate(t.Context(), "system", "9.9.9")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if installed() || restarts.Load() != 0 {
		t.Fatal("installed before the running job finished")
	}
	close(release)
	wait(busy.ID)
	if j := wait(id); j.Status != jobs.StatusSucceeded {
		t.Fatalf("update after the job finished: %+v", j)
	}
	if !installed() || restarts.Load() != 1 {
		t.Fatalf("installed %v, restarts %d", installed(), restarts.Load())
	}
}

func TestUpdateHoldsNewJobsUntilTheRestart(t *testing.T) {
	othersPoll = 10 * time.Millisecond
	t.Cleanup(func() { othersWait, othersPoll = 30*time.Minute, 5*time.Second })
	svc, _, _, cfg := newTest(t)
	c := newFakeChannel(t, svc, cfg, []byte("#!/bin/sh\necho 9.9.9\n"))
	c.serve(t, "9.9.9", time.Now().UTC())
	if _, err := svc.CheckUpdate(t.Context()); err != nil {
		t.Fatal(err)
	}
	runner := jobs.NewRunner(svc.d.Store, events.NewBroker(), 4)
	svc.d.Jobs = runner
	svc.RegisterJobs(runner)
	var ran atomic.Bool
	runner.Register(jobs.Kind{Name: "test.late", Handler: func(context.Context, *jobs.Run) (any, error) {
		ran.Store(true)
		return nil, nil
	}})
	startRunner(t, runner)
	var during atomic.Bool
	svc.d.Restart = func() error {
		if _, err := runner.Submit(t.Context(), jobs.Spec{Kind: "test.late", Target: "a", Actor: "system"}); err != nil {
			return err
		}
		time.Sleep(100 * time.Millisecond)
		during.Store(ran.Load())
		return nil
	}
	id, err := svc.SubmitUpdate(t.Context(), "system", "9.9.9")
	if err != nil {
		t.Fatal(err)
	}
	for range 500 {
		if j, _ := runner.Get(t.Context(), id); j != nil && j.Done() {
			if j.Status != jobs.StatusSucceeded {
				t.Fatalf("update %+v", j)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if during.Load() {
		t.Fatal("a job started between the wait and the restart")
	}
	for range 500 {
		if ran.Load() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the held job never ran")
}

func TestUpdateDecidesAfterTheWait(t *testing.T) {
	othersPoll = 10 * time.Millisecond
	t.Cleanup(func() { othersWait, othersPoll, stuckAfter = 30*time.Minute, 5*time.Second, 6*time.Hour })
	svc, _, _, cfg := newTest(t)
	c := newFakeChannel(t, svc, cfg, []byte("#!/bin/sh\necho 9.9.9\n"))
	now := time.Now().UTC()
	c.serve(t, "9.9.9", now)
	if _, err := svc.CheckUpdate(t.Context()); err != nil {
		t.Fatal(err)
	}
	var restarts atomic.Int32
	svc.d.Restart = func() error { restarts.Add(1); return nil }
	runner := jobs.NewRunner(svc.d.Store, events.NewBroker(), 4)
	svc.d.Jobs = runner
	svc.RegisterJobs(runner)
	release := make(chan struct{})
	runner.Register(jobs.Kind{Name: "test.busy", Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, nil
	}})
	startRunner(t, runner)
	wait := func(id string) *jobs.Job {
		t.Helper()
		for range 500 {
			if j, _ := runner.Get(t.Context(), id); j != nil && j.Done() {
				return j
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("job %s did not finish", id)
		return nil
	}
	if _, err := runner.Submit(t.Context(), jobs.Spec{Kind: "test.busy", Target: "a", Actor: "system"}); err != nil {
		t.Fatal(err)
	}
	id, err := svc.SubmitUpdate(t.Context(), "system", "9.9.9")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	c.binary = []byte("#!/bin/sh\necho 9.9.10\n")
	c.serve(t, "9.9.10", now.Add(time.Minute))
	close(release)
	if j := wait(id); j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "instead of the approved") {
		t.Fatalf("installed a decision taken before the wait: %+v", j)
	}
	if restarts.Load() != 0 {
		t.Fatal("restarted")
	}

	othersWait, stuckAfter = 50*time.Millisecond, 20*time.Millisecond
	stuck := make(chan struct{})
	defer close(stuck)
	runner.Register(jobs.Kind{Name: "test.stuck", Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		select {
		case <-stuck:
		case <-ctx.Done():
		}
		return nil, nil
	}})
	if _, err := runner.Submit(t.Context(), jobs.Spec{Kind: "test.stuck", Target: "b", Actor: "system"}); err != nil {
		t.Fatal(err)
	}
	id, err = svc.SubmitUpdate(t.Context(), "system", "9.9.10")
	if err != nil {
		t.Fatal(err)
	}
	if j := wait(id); j.Status != jobs.StatusSucceeded || restarts.Load() != 1 {
		t.Fatalf("a stuck job blocks the update: %+v", j)
	}
}

func TestChannelSwitchDuringACheckDropsItsResult(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	c := newFakeChannel(t, svc, cfg, []byte("#!/bin/sh\necho 9.9.9\n"))
	now := time.Now().UTC()
	c.serve(t, "9.9.9", now)
	r, err := svc.fetchRelease(t.Context(), "stable")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SaveUpdateSettings(t.Context(), UpdateSettings{Channel: "beta", Auto: "off"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.recordCheck(t.Context(), "stable", r, nil); !errors.Is(err, errChannelChanged) {
		t.Fatalf("a stable result stored after the switch to beta: %v", err)
	}
	st, err := svc.UpdateStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.Latest != nil {
		t.Fatalf("the beta channel shows the stable release %+v", st.Latest)
	}
}

func TestRollbackGuardSparesAPanelTheUpdateNeverReached(t *testing.T) {
	guardAfter = 0
	t.Cleanup(func() { guardAfter = 30 * time.Second })
	t.Setenv("PATH", t.TempDir())
	t.Setenv("INVOCATION_ID", "")
	bin := filepath.Join(t.TempDir(), "ingrest")
	script := func(v string) {
		t.Helper()
		if err := os.WriteFile(bin, []byte("#!/bin/sh\necho "+v+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []string{"guard", "start", "guard 3.0.0", "start 3.0.0"} {
		data := t.TempDir()
		writePrevious(t, data, PreviousRelease{Version: "1.0.0", Installed: "2.0.0", Binary: bin, Database: true}, map[string]string{filepath.Join(PreviousPath(data), "ingrest.db"): "snapshot"})
		on := "1.0.0"
		if strings.HasSuffix(step, " 3.0.0") {
			on = "3.0.0"
		}
		script(on)
		db := filepath.Join(data, "db")
		if err := os.WriteFile(db, []byte("live"), 0o600); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(step, "guard") {
			if err := GuardRollback(t.Context(), bin, data, db, &strings.Builder{}); err != nil {
				t.Fatal(err)
			}
		} else {
			releaseBuild(t, on)
			ConfirmUpdate(t.Context(), data, nil)
		}
		if got, _ := os.ReadFile(db); string(got) != "live" {
			t.Fatalf("%s: the database of a panel that never updated was replaced", step)
		}
		if _, err := os.Stat(PreviousPath(data)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: rollback point kept: %v", step, err)
		}
		if _, err := os.Stat(filepath.Join(data, "updates", skipFile)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: the release that was never tried is skipped", step)
		}
	}
	data := t.TempDir()
	writePrevious(t, data, PreviousRelease{Version: "1.0.0", Installed: "2.0.0", Binary: bin}, map[string]string{})
	script("2.0.0")
	releaseBuild(t, "1.0.0")
	ConfirmUpdate(t.Context(), data, nil)
	if _, err := os.Stat(PreviousPath(data)); err != nil {
		t.Fatalf("installed but not restarted yet: rollback point dropped: %v", err)
	}
}

func TestConfirmWaitsForAnUpdateInProgress(t *testing.T) {
	guardAfter, confirmRetry = 0, 10*time.Millisecond
	t.Cleanup(func() { guardAfter, confirmRetry = 30*time.Second, 15*time.Second })
	t.Setenv("PATH", t.TempDir())
	t.Setenv("INVOCATION_ID", "")
	releaseBuild(t, "2.0.0")
	data := t.TempDir()
	writePrevious(t, data, PreviousRelease{Version: "1.0.0", Installed: "2.0.0"}, map[string]string{})
	unlock, err := lockUpdates(filepath.Join(data, "updates"))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		ConfirmUpdate(t.Context(), data, nil)
		close(done)
	}()
	confirmed := func() bool {
		raw, _ := os.ReadFile(filepath.Join(PreviousPath(data), "release.json"))
		var p PreviousRelease
		return json.Unmarshal(raw, &p) == nil && p.Confirmed
	}
	time.Sleep(50 * time.Millisecond)
	if confirmed() {
		t.Fatal("confirmed while an update job held the lock")
	}
	unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("confirm never retried")
	}
	if !confirmed() {
		t.Fatal("not confirmed after the lock was free")
	}
}

func TestRollbackRefusesWhenTheServiceStateIsUnknown(t *testing.T) {
	data, bin := t.TempDir(), filepath.Join(t.TempDir(), "ingrest")
	writePrevious(t, data, PreviousRelease{Version: "1.0.0", Installed: "2.0.0", Database: true}, map[string]string{bin: "new", filepath.Join(PreviousPath(data), "ingrest.db"): "snapshot"})
	shim := t.TempDir()
	if err := os.WriteFile(filepath.Join(shim, "systemctl"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim)
	database := filepath.Join(t.TempDir(), "ingrest.db")
	if err := os.WriteFile(database, []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for name, ctx := range map[string]context.Context{"canceled": canceled, "silent systemctl": t.Context()} {
		if err := RollbackFiles(ctx, bin, data, database, DBAuto, "test", &strings.Builder{}); err == nil {
			t.Fatalf("%s: rolled back without knowing whether the panel runs", name)
		}
		if got, _ := os.ReadFile(database); string(got) != "live" {
			t.Fatalf("%s: database replaced under a panel that may run", name)
		}
		if got, _ := os.ReadFile(bin); string(got) != "new" {
			t.Fatalf("%s: binary replaced", name)
		}
	}
}

func TestUpdateRefusesWithoutARollbackGuard(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	binary := []byte("#!/bin/sh\necho 9.9.9\n")
	sum := sha256.Sum256(binary)
	pub, sec, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	rel := Release{Version: "9.9.9", Channel: "stable", Assets: map[string]ReleaseAsset{Platform(): {URL: "bin", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(binary))}}}
	manifest, _ := json.Marshal(rel)
	sig := sec.Sign(manifest, "file:stable.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stable.json":
			_, _ = w.Write(manifest)
		case "/stable.json.minisig":
			_, _ = w.Write([]byte(sig))
		case "/bin":
			_, _ = w.Write(binary)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg.Update = config.Update{URL: srv.URL, PublicKey: pub.String()}
	shim := t.TempDir()
	for name, body := range map[string]string{"systemctl": "#!/bin/sh\nexit 0\n", "systemd-run": "#!/bin/sh\necho no bus >&2\nexit 1\n"} {
		if err := os.WriteFile(filepath.Join(shim, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", shim)
	t.Setenv("INVOCATION_ID", "test")
	old := unitDir
	unitDir = t.TempDir()
	t.Cleanup(func() { unitDir = old })
	bin := filepath.Join(t.TempDir(), "ingrest")
	if err := os.WriteFile(bin, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	svc.d.Binary = bin
	stale := filepath.Join(cfg.Paths.Data, "updates", "ingrest-1.2.3.download")
	if err := os.MkdirAll(filepath.Dir(stale), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	j := runUpdateJob(t, svc)
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a download left by a crash is kept: %v", err)
	}
	if j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "rollback guard") {
		t.Fatalf("job %+v", j)
	}
	if got, _ := os.ReadFile(bin); string(got) != "old" {
		t.Fatalf("installed without a rollback guard: %q", got)
	}
	if _, err := os.Stat(PreviousPath(cfg.Paths.Data)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rollback point kept for an install that never happened: %v", err)
	}
	if left, _ := os.ReadDir(unitDir); len(left) != 0 {
		t.Fatalf("boot guard left: %v", left)
	}
}

func laterSchema(t *testing.T, svc *Service) int64 {
	t.Helper()
	schema, err := svc.d.Store.SchemaVersion(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.d.Store.DB.ExecContext(t.Context(), "INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)", schema+1); err != nil {
		t.Fatal(err)
	}
	return schema + 1
}

func shimSystemctl(t *testing.T, stopCode string) (calls string) {
	t.Helper()
	shim := t.TempDir()
	calls = filepath.Join(shim, "calls")
	script := "#!/bin/sh\necho \"$1\" >> " + calls + "\n[ \"$1\" = stop ] && exit " + stopCode + "\nexit 0\n"
	if err := os.WriteFile(filepath.Join(shim, "systemctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("INVOCATION_ID", "")
	return calls
}

func TestRollbackGuardDecidesUnderTheLock(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("flock(1) is missing")
	}
	t.Setenv("INVOCATION_ID", "")
	data := t.TempDir()
	bin := filepath.Join(t.TempDir(), "ingrest")
	writePrevious(t, data, PreviousRelease{Version: "1.0.0", Installed: "2.0.0"}, map[string]string{})
	confirmed, _ := json.Marshal(PreviousRelease{Version: "1.0.0", Installed: "2.0.0", Confirmed: true})
	if err := os.WriteFile(filepath.Join(data, "confirmed.json"), confirmed, 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\n[ \"$1\" = version ] || exit 1\nflock -n %[1]s/updates/.lock cp %[1]s/confirmed.json %[2]s/release.json && touch %[1]s/confirmed-meanwhile\necho 2.0.0\n", data, PreviousPath(data))
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := GuardRollback(t.Context(), bin, data, filepath.Join(data, "db"), &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	_, statErr := os.Stat(filepath.Join(data, "confirmed-meanwhile"))
	got, _ := os.ReadFile(bin)
	if statErr == nil && string(got) == "old" {
		t.Fatal("the guard rolled back an update confirmed after it looked")
	}
	if string(got) != "old" {
		t.Fatalf("the guard holds the lock, so no confirm can land and the update must roll back: %q", got)
	}
}

func TestRollbackKeepsThePanelStoppedWhenOnlyTheDatabaseWasRestored(t *testing.T) {
	calls := shimSystemctl(t, "0")
	data := t.TempDir()
	bin := filepath.Join(t.TempDir(), "ingrest")
	if err := os.MkdirAll(filepath.Join(bin, "busy"), 0o700); err != nil {
		t.Fatal(err)
	}
	database := filepath.Join(t.TempDir(), "ingrest.db")
	writePrevious(t, data, PreviousRelease{Version: "1.0.0", Installed: "2.0.0", Database: true}, map[string]string{
		filepath.Join(PreviousPath(data), "ingrest.db"): "old db",
		database: "new db",
	})
	var log strings.Builder
	if err := RollbackFiles(t.Context(), bin, data, database, DBAuto, "cli", &log); err == nil {
		t.Fatal("a binary that cannot be replaced must fail the rollback")
	}
	if got, _ := os.ReadFile(calls); string(got) != "is-active\nstop\n" {
		t.Fatalf("the new binary must not start on the restored database; systemctl calls %q", got)
	}
	if got, _ := os.ReadFile(database); string(got) != "old db" {
		t.Fatalf("database %q", got)
	}
	if _, err := os.Stat(filepath.Join(PreviousPath(data), "release.json")); err != nil {
		t.Fatalf("the rollback point must stay for the next run: %v", err)
	}
	if !strings.Contains(log.String(), "run ingrest rollback again") {
		t.Fatalf("log:\n%s", log.String())
	}
	mark := filepath.Join(data, "updates", stoppedFile)
	if _, err := os.Stat(mark); err != nil {
		t.Fatalf("the stopped panel must be remembered for the next run: %v", err)
	}
	inactive := "#!/bin/sh\necho \"$1\" >> " + calls + "\n[ \"$1\" = is-active ] && echo inactive && exit 3\nexit 0\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(calls), "systemctl"), []byte(inactive), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(bin, "busy")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(calls); err != nil {
		t.Fatal(err)
	}
	if err := RollbackFiles(t.Context(), bin, data, database, DBAuto, "cli", &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(calls); !slices.Contains(strings.Fields(string(got)), "start") {
		t.Fatalf("the re-run must start the panel it left stopped; systemctl calls %q", got)
	}
	if _, err := os.Stat(mark); !os.IsNotExist(err) {
		t.Fatalf("the marker must go once the panel starts: %v", err)
	}
	if err := os.Remove(calls); err != nil {
		t.Fatal(err)
	}
	writePrevious(t, data, PreviousRelease{Version: "1.0.0", Installed: "2.0.0"}, map[string]string{bin: "new"})
	if err := RollbackFiles(t.Context(), bin, data, database, DBAuto, "cli", &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(calls); slices.Contains(strings.Fields(string(got)), "start") {
		t.Fatalf("a panel stopped by the admin must stay stopped; systemctl calls %q", got)
	}
}

func TestRollbackStartsThePanelWhenTheStopFails(t *testing.T) {
	calls := shimSystemctl(t, "1")
	data := t.TempDir()
	bin := filepath.Join(t.TempDir(), "ingrest")
	writePrevious(t, data, PreviousRelease{Version: "1.0.0", Installed: "2.0.0"}, map[string]string{bin: "new"})
	if err := RollbackFiles(t.Context(), bin, data, filepath.Join(data, "db"), DBAuto, "cli", &strings.Builder{}); err == nil {
		t.Fatal("want the stop error")
	}
	if got, _ := os.ReadFile(calls); string(got) != "is-active\nstop\nstart\n" {
		t.Fatalf("systemctl calls %q", got)
	}
	if got, _ := os.ReadFile(bin); string(got) != "new" {
		t.Fatalf("binary %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(data, "updates", skipFile)); strings.TrimSpace(string(got)) != "2.0.0" {
		t.Fatalf("skip %q: auto-update would reinstall the release", got)
	}
	raw, _ := os.ReadFile(filepath.Join(data, "updates", pendingFile))
	var e updlog.UpdateEntry
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &e); err != nil || e.Result != updlog.ResultFail || e.Actor != "cli" || !strings.Contains(e.Error, "systemctl stop") || e.From != "2.0.0" || e.To != "1.0.0" {
		t.Fatalf("history of the failed rollback: %s %v", raw, err)
	}
}

func TestCommitCopyKeepsARenameWhenTheDirectorySyncFails(t *testing.T) {
	old := syncDir
	syncDir = func(string) error { return errors.New("sync failed") }
	t.Cleanup(func() { syncDir = old })
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	if err := os.WriteFile(src, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(src, dst, 0o755); err != nil {
		t.Fatalf("a rename that happened must not count as a failed install: %v", err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "new" {
		t.Fatalf("dst %q", got)
	}
}

func TestSecurityModeTakesAReleaseAfterASkippedSecurityFix(t *testing.T) {
	releaseBuild(t, "1.1.0")
	svc, _, _, _ := newTest(t)
	sec := updpolicy.KindPolicy{What: relchan.WhatSecurity, When: updpolicy.WhenNow}
	st := func(current string, r Release) *PanelUpdate {
		return &PanelUpdate{Current: current, Latest: &r, Available: true}
	}
	cases := []struct {
		name    string
		current string
		r       Release
		want    bool
	}{
		{"plain release", "1.1.0", Release{Version: "1.3.0"}, false},
		{"security release", "1.1.0", Release{Version: "1.3.0", Security: true}, true},
		{"after a skipped security release", "1.1.0", Release{Version: "1.3.0", SecurityVersion: "1.2.0"}, true},
		{"security fix already installed", "1.2.0", Release{Version: "1.3.0", SecurityVersion: "1.2.0"}, false},
	}
	for _, c := range cases {
		releaseBuild(t, c.current)
		if got := svc.Installable(st(c.current, c.r), sec); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestUpdateAndRollbackWaitForAPanelRestore(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	prev := PreviousPath(cfg.Paths.Data)
	if err := os.MkdirAll(prev, 0o700); err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(PreviousRelease{Version: "1.0.0", ReplacedAt: time.Now().UTC()})
	if err := os.WriteFile(filepath.Join(prev, "release.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(cfg.Paths.Data, "restore", "swap.json")
	if err := os.MkdirAll(filepath.Dir(journal), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("INVOCATION_ID", "")
	now := time.Now().UTC().Format(time.RFC3339)
	old := time.Now().Add(-11 * time.Minute).UTC().Format(time.RFC3339)
	for state, held := range map[string]bool{
		`"swapping"`: true, `"swapped"`: true, `"undoing"`: true, `"confirmed"`: false, `"undone"`: false, `"ended"`: false,
		`"prepared","at":"` + now + `"`: true, `"prepared","at":"` + old + `"`: false,
	} {
		if err := os.WriteFile(journal, []byte(`{"state":`+state+`}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.SubmitUpdate(t.Context(), "admin", "9.9.9"); errors.Is(err, ErrRestoring) != held {
			t.Fatalf("%s: update %v", state, err)
		}
		if err := svc.Rollback(t.Context(), "admin"); errors.Is(err, ErrRestoring) != held {
			t.Fatalf("%s: rollback %v", state, err)
		}
	}
}

func TestUpdateStopsForARestorePreparedDuringItsCheck(t *testing.T) {
	svc, _, _, cfg := newTest(t)
	pub, sec, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	binary := []byte("#!/bin/sh\necho 9.9.9\n")
	sum := sha256.Sum256(binary)
	rel := Release{
		Version: "9.9.9", Channel: "stable", PublishedAt: time.Now().UTC(),
		Assets: map[string]ReleaseAsset{Platform(): {URL: "ingrest_" + Platform(), SHA256: hex.EncodeToString(sum[:]), Size: int64(len(binary))}},
	}
	manifest, _ := json.Marshal(rel)
	sig := sec.Sign(manifest, "file:stable.json")
	journal := filepath.Join(cfg.Paths.Data, "restore", "swap.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stable.json":
			_ = os.MkdirAll(filepath.Dir(journal), 0o700)
			_ = os.WriteFile(journal, []byte(`{"state":"swapping"}`), 0o600)
			_, _ = w.Write(manifest)
		case "/stable.json.minisig":
			_, _ = w.Write([]byte(sig))
		case "/ingrest_" + Platform():
			_, _ = w.Write(binary)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg.Update = config.Update{URL: srv.URL, PublicKey: pub.String()}
	bin := filepath.Join(t.TempDir(), "ingrest")
	if err := os.WriteFile(bin, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	svc.d.Binary = bin
	svc.d.Restart = func() error { return nil }
	runner := jobs.NewRunner(svc.d.Store, events.NewBroker(), 1)
	svc.d.Jobs = runner
	svc.RegisterJobs(runner)
	startRunner(t, runner)
	id, err := svc.SubmitUpdate(t.Context(), "admin", "")
	if err != nil {
		t.Fatal(err)
	}
	var j *jobs.Job
	for range 100 {
		if j, _ = runner.Get(t.Context(), id); j != nil && j.Done() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if j == nil || j.Status != jobs.StatusFailed || !strings.Contains(j.Error, ErrRestoring.Error()) {
		t.Fatalf("job %+v", j)
	}
	if got, _ := os.ReadFile(bin); string(got) != "old" {
		t.Fatalf("binary replaced during a restore: %q", got)
	}
}

func TestRollbackFilesWaitForAPanelRestore(t *testing.T) {
	data := t.TempDir()
	journal := filepath.Join(data, "restore", "swap.json")
	if err := os.MkdirAll(filepath.Dir(journal), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal, []byte(`{"state":"swapped"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RollbackFiles(t.Context(), filepath.Join(data, "ingrest"), data, filepath.Join(data, "db"), DBAuto, "test", &strings.Builder{}); !errors.Is(err, ErrRestoring) {
		t.Fatalf("rollback during a restore: %v", err)
	}
}
