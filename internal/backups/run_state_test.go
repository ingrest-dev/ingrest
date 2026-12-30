package backups

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/mounts"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const fakeResticBody = `#!/bin/sh
ctl=__CTL__
url=$2
shift 2
echo "$*" >> "$ctl/calls"
if [ "$1" = unlock ]; then
	[ -f "$ctl/stale_lock" ] && rm "$ctl/stale_lock"
	exit 0
fi
if [ -f "$ctl/stale_lock" ] || [ -f "$ctl/live_lock" ]; then
	echo "Fatal: unable to create lock in backend" >&2
	exit 11
fi
case "$1" in
cat)
	[ -f "$url/config" ] && exit 0
	exit 10
	;;
init)
	if [ -f "$ctl/init_fail" ]; then
		echo "Fatal: create repository failed" >&2
		exit 1
	fi
	mkdir -p "$url"
	: > "$url/config"
	echo "created restic repository 0123 at $url"
	echo "Please note that knowledge of your password is required to access"
	;;
backup)
	if [ -f "$ctl/backup_fail" ]; then
		echo "Fatal: backup failed" >&2
		exit 1
	fi
	if [ -f "$ctl/backup_fail_once" ]; then
		rm "$ctl/backup_fail_once"
		echo "Fatal: connection reset" >&2
		exit 1
	fi
	if [ -f "$ctl/backup_wrong_password" ]; then
		echo "Fatal: wrong password" >&2
		exit 12
	fi
	n=$(($(wc -l < "$url/snaps" 2>/dev/null || echo 0) + 1))
	id=$(printf '%016d' "$n")
	echo "$id" >> "$url/snaps"
	echo '{"message_type":"summary","snapshot_id":"'"$id"'","data_added":1,"total_bytes_processed":2,"total_files_processed":3}'
	if [ -f "$ctl/backup_incomplete" ]; then
		echo "Warning: at least one source file could not be read" >&2
		exit 3
	fi
	;;
ls)
	for a in "$@"; do dir=$a; done
	if [ -d "$dir" ]; then
		echo '{"struct_type":"node","type":"dir","path":"'"$dir"'","uid":'"$(id -u)"',"gid":'"$(id -g)"',"mode":2147484141}'
	fi
	find "$dir" -type f | while read -r f; do
		if [ -f "$ctl/ls_lost" ] && grep -qx "$(basename "$f")" "$ctl/ls_lost"; then
			continue
		fi
		echo '{"struct_type":"node","path":"'"$f"'"}'
	done
	;;
forget)
	if [ -f "$ctl/forget_fail" ]; then
		echo "Fatal: repository is locked" >&2
		exit 1
	fi
	if [ -f "$url/snaps" ]; then
		tail -n 1 "$url/snaps" > "$url/snaps.new"
		mv "$url/snaps.new" "$url/snaps"
	fi
	;;
snapshots)
	if [ -f "$ctl/snapshots.json" ]; then
		cat "$ctl/snapshots.json"
		exit 0
	fi
	echo '[]'
	;;
stats)
	if [ -f "$ctl/stats.json" ]; then
		cat "$ctl/stats.json"
		exit 0
	fi
	echo '{"total_size":1}'
	;;
dump)
	if [ -f "$ctl/dump_fail" ]; then
		echo "Fatal: dump failed" >&2
		exit 1
	fi
	if [ "$2" = --archive ]; then
		if [ -f "$ctl/swap" ]; then
			read -r dir outside < "$ctl/swap"
			mv "$dir" "$dir.moved" && ln -s "$outside" "$dir"
		fi
		if [ -f "$ctl/restore_fail" ]; then
			printf partial
			echo "Fatal: connection lost" >&2
			exit 1
		fi
		if [ -d "$ctl/tree" ]; then
			tar -C "$ctl/tree" -cf - .
		else
			tar -cf - -T /dev/null
		fi
	fi
	;;
restore)
	if [ -f "$ctl/restore_fail" ]; then
		echo "Fatal: connection lost" >&2
		exit 1
	fi
	prev=
	for a in "$@"; do
		[ "$prev" = --target ] && target=$a
		prev=$a
	done
	[ -d "$ctl/tree" ] && mkdir -p "$target" && cp -R "$ctl/tree/." "$target/"
	;;
esac
exit 0
`

type resticRig struct {
	*testing.T
	s    *Service
	ctl  string
	repo string
	set  string
	st   string
}

func newResticRig(t *testing.T, sources []BackupSource, keep BackupKeep, excludes ...string) *resticRig {
	t.Helper()
	s := newTestService(t)
	ctl := t.TempDir()
	if err := os.MkdirAll(s.deps.Tools.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.deps.Tools.Path(Restic), []byte(strings.ReplaceAll(fakeResticBody, "__CTL__", ctl)), 0o700); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(t.TempDir(), "repo")
	st, err := s.CreateStorage(t.Context(), BackupStorageInput{Name: "local", Kind: KindLocal, Path: repo})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := s.deps.Store.Q.InsertPgInstance(t.Context(), db.InsertPgInstanceParams{Password: []byte{}, ID: "i1", NodeID: store.LocalNode, Name: "main", Kind: "managed", Major: 17, Host: "127.0.0.1", Port: 5432, Username: "postgres", Sslmode: "disable", Dbname: "postgres", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	set, err := s.CreateSet(t.Context(), BackupSetInput{Name: "set", Spec: BackupSetSpec{Sources: sources, Storages: []string{st.ID}, Keep: keep, Excludes: excludes, Notify: true}})
	if err != nil {
		t.Fatal(err)
	}
	return &resticRig{T: t, s: s, ctl: ctl, repo: filepath.Join(repo, set.ID), set: set.ID, st: st.ID}
}

func (r *resticRig) flag(name string, on bool) {
	r.Helper()
	p := filepath.Join(r.ctl, name)
	if !on {
		_ = os.Remove(p)
		return
	}
	if err := os.WriteFile(p, []byte("\n"), 0o600); err != nil {
		r.Fatal(err)
	}
}

func (r *resticRig) write(name, body string) {
	r.Helper()
	p := filepath.Join(r.ctl, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		r.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		r.Fatal(err)
	}
}

func (r *resticRig) target() target {
	r.Helper()
	row, err := r.s.setRow(r.Context(), r.set)
	if err != nil {
		r.Fatal(err)
	}
	sp, err := setSpec(row)
	if err != nil {
		r.Fatal(err)
	}
	t, err := r.s.targetOf(r.Context(), row, sp, r.st, time.Time{})
	if err != nil {
		r.Fatal(err)
	}
	return t
}

func (r *resticRig) update(edit func(*BackupSetSpec)) {
	r.Helper()
	row, err := r.s.setRow(r.Context(), r.set)
	if err != nil {
		r.Fatal(err)
	}
	sp, err := setSpec(row)
	if err != nil {
		r.Fatal(err)
	}
	edit(&sp)
	if _, err := r.s.UpdateSet(r.Context(), r.set, BackupSetInput{Name: row.Name, Spec: sp}); err != nil {
		r.Fatal(err)
	}
}

func (r *resticRig) lost(names ...string) {
	r.Helper()
	if err := os.WriteFile(filepath.Join(r.ctl, "ls_lost"), []byte(strings.Join(names, "\n")+"\n"), 0o600); err != nil {
		r.Fatal(err)
	}
}

func (r *resticRig) calls(prefix string) int {
	raw, _ := os.ReadFile(filepath.Join(r.ctl, "calls"))
	n := 0
	for line := range strings.Lines(string(raw)) {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

func (r *resticRig) snapshots() []string {
	raw, _ := os.ReadFile(filepath.Join(r.repo, "snaps"))
	return strings.Fields(string(raw))
}

func (r *resticRig) newRun(kind string) string {
	r.Helper()
	id := uuid.Must(uuid.NewV7()).String()
	if err := r.s.deps.Store.Q.InsertBackupRun(r.Context(), db.InsertBackupRunParams{ID: id, SetID: r.set, Kind: kind, Trigger: "manual", Status: "running", StartedAt: time.Now().UTC()}); err != nil {
		r.Fatal(err)
	}
	return id
}

func (r *resticRig) run(kind string, restore *BackupRestoreInput) (*BackupRun, error) {
	r.Helper()
	id := r.newRun(kind)
	err := r.s.Handle(r.Context(), &testLog{t: r.T}, RunParams{Run: id, Set: r.set, Restore: restore})
	row, gerr := r.s.deps.Store.Q.GetBackupRun(r.Context(), id)
	if gerr != nil {
		r.Fatal(gerr)
	}
	return runView(row), err
}

func (r *resticRig) healthFailed() bool {
	r.Helper()
	h, err := r.s.Health(r.Context())
	if err != nil {
		r.Fatal(err)
	}
	return len(h) == 1 && len(h[0].Failures) > 0
}

func (r *resticRig) lastSuccess() *time.Time {
	r.Helper()
	h, err := r.s.Health(r.Context())
	if err != nil || len(h) != 1 {
		r.Fatalf("health %v %v", h, err)
	}
	return h[0].LastSuccess
}

type fakePG struct {
	fail     map[string]error
	dumps    []string
	onRest   func()
	restores []postgres.RestoreParams
	panicky  bool
	checked  []string
	check    error
	holds    int
	modes    []string
	facts    map[string]postgres.RestoreFacts
	factsErr error
	onHold   func()
}

func (f *fakePG) RestoreFacts(_ context.Context, id, database, copyName string) (postgres.RestoreFacts, error) {
	if f.factsErr != nil {
		return postgres.RestoreFacts{}, f.factsErr
	}
	out, ok := f.facts[id+"/"+database]
	if !ok {
		out = postgres.RestoreFacts{Exists: true, Owner: database, Role: true}
	}
	out.CopyExists = f.facts[id+"/"+copyName].Exists
	out.User = "postgres"
	return out, nil
}

func (f *fakePG) DumpTo(_ context.Context, _ postgres.Logger, id, database, format string, raw bool, dst string) error {
	if f.panicky {
		panic("dump exploded")
	}
	f.modes = append(f.modes, fmt.Sprintf("%s raw=%v", format, raw))
	if err := f.fail[id+"/"+database]; err != nil {
		return err
	}
	f.dumps = append(f.dumps, id+"/"+database)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	body := "PGDMP-fake"
	if format == "plain" {
		body = "--\n-- PostgreSQL database dump\n--\n\nCREATE TABLE t (id int);\n"
	}
	return os.WriteFile(dst, []byte(body), 0o600)
}

func (f *fakePG) Hold(context.Context, postgres.Logger, string) (func(), error) {
	if f.onHold != nil {
		f.onHold()
	}
	f.holds++
	return func() { f.holds-- }, nil
}

func (f *fakePG) PrepareRestore(_ context.Context, id string, in postgres.RestoreInput, _ string) (*postgres.RestoreParams, string, error) {
	p := &postgres.RestoreParams{Instance: id, Database: in.Database, Mode: in.Mode, Owner: in.Owner, Source: in.Path, Temp: true}
	if in.Mode == "clean" {
		p.SafetyID = "dump-" + in.Database
	}
	return p, in.Database, nil
}

func (f *fakePG) RunRestore(_ context.Context, _ postgres.Logger, p postgres.RestoreParams) error {
	if f.onRest != nil {
		f.onRest()
	}
	f.restores = append(f.restores, p)
	if err := f.fail["restore"]; err != nil {
		return err
	}
	if p.Mode == "new" {
		if f.facts == nil {
			f.facts = map[string]postgres.RestoreFacts{}
		}
		f.facts[p.Instance+"/"+p.Database] = postgres.RestoreFacts{Exists: true, Owner: p.Owner}
	}
	return nil
}

func (f *fakePG) PitrKeys(context.Context) ([]postgres.PitrKey, error) { return nil, nil }

func TestMissingSourceKeepsSnapshots(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newResticRig(t, []BackupSource{{Kind: SourcePath, Path: src}, {Kind: SourceVolume, Runtime: "docker", Volume: "data"}}, BackupKeep{Daily: 1})
	fv := &fakeVolumes{root: t.TempDir()}
	r.s.deps.Containers = fv
	vol, err := fv.CreateVolume(t.Context(), "docker", "data")
	if err != nil {
		t.Fatal(err)
	}

	if run, err := r.run("backup", nil); err != nil || run.Status != "succeeded" {
		t.Fatalf("complete run %+v %v", run, err)
	}
	if got := len(r.snapshots()); got != 1 || r.calls("forget") != 1 || r.lastSuccess() == nil {
		t.Fatalf("after the first run: %d snapshots, %d forgets", got, r.calls("forget"))
	}
	good := r.lastSuccess()

	all := fv.vols
	fv.vols = nil
	for i := range 3 {
		run, err := r.run("backup", nil)
		var pe *PartialError
		if !errors.As(err, &pe) || run.Status != "partial" || !strings.Contains(run.Error, "data") {
			t.Fatalf("step %d: %+v %v", i, run, err)
		}
		if got := len(r.snapshots()); got != 2+i {
			t.Fatalf("step %d: retention ran, %d snapshots left", i, got)
		}
		if r.calls("forget") != 1 || !r.healthFailed() || !r.lastSuccess().Equal(*good) {
			t.Fatalf("step %d: forgets %d, health failed %v, last success %v", i, r.calls("forget"), r.healthFailed(), r.lastSuccess())
		}
	}

	fv.vols = all
	if run, err := r.run("backup", nil); err != nil || run.Status != "succeeded" || r.healthFailed() {
		t.Fatalf("restored source: %+v %v %v", run, err, r.healthFailed())
	}
	if r.calls("forget") != 2 {
		t.Fatalf("retention after a complete run: %d", r.calls("forget"))
	}
	if vol.Mountpoint == "" {
		t.Fatal("volume without a mountpoint")
	}
}

func TestOptionalSourceStaysAWarning(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourcePanel}, {Kind: SourcePath, Path: "/nonexistent-ingrest", Optional: true}}, BackupKeep{Daily: 1})
	run, err := r.run("backup", nil)
	if err != nil || run.Status != "succeeded" || len(run.Warnings) != 1 || r.calls("forget") != 1 {
		t.Fatalf("optional source %+v %v", run, err)
	}
}

func TestNoSourceReadFails(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourceVolume, Runtime: "docker", Volume: "data"}}, BackupKeep{Daily: 1})
	r.s.deps.Containers = nil
	run, err := r.run("backup", nil)
	if err == nil || run.Status != "failed" || r.calls("backup") != 0 {
		t.Fatalf("no runtime %+v %v, %d backups", run, err, r.calls("backup"))
	}
}

func TestPartialSources(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourcePanel}, {Kind: SourcePG, Instance: "i1", Database: "a"}, {Kind: SourcePG, Instance: "i1", Database: "b"}}, BackupKeep{Daily: 1})
	pg := &fakePG{fail: map[string]error{"i1/a": errors.New("instance stopped")}}
	r.s.deps.PG = pg
	run, err := r.run("backup", nil)
	var pe *PartialError
	if !errors.As(err, &pe) || run.Status != "partial" || !slices.Equal(pg.dumps, []string{"i1/b"}) || r.calls("forget") != 0 {
		t.Fatalf("one database failed: %+v %v %v", run, err, pg.dumps)
	}
	if !slices.Equal(pg.modes, []string{"custom raw=true", "custom raw=true"}) {
		t.Fatalf("restic dumps %v", pg.modes)
	}
}

func TestIncompleteSnapshotSkipsRetention(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourcePanel}}, BackupKeep{Daily: 1})
	if run, err := r.run("backup", nil); err != nil || run.Status != "succeeded" {
		t.Fatalf("first %+v %v", run, err)
	}
	r.flag("backup_incomplete", true)
	run, err := r.run("backup", nil)
	if err == nil || run.Status != "partial" || !strings.Contains(run.Error, "could not be read") {
		t.Fatalf("exit 3: %+v %v", run, err)
	}
	if len(r.snapshots()) != 2 || r.calls("forget") != 1 || !r.healthFailed() {
		t.Fatalf("snapshots %v, forgets %d", r.snapshots(), r.calls("forget"))
	}
	r.flag("backup_incomplete", false)
	if run, err := r.run("backup", nil); err != nil || run.Status != "succeeded" || r.healthFailed() {
		t.Fatalf("recovered %+v %v", run, err)
	}
}

func TestStaleLockIsRemoved(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourcePanel}}, BackupKeep{Daily: 1})
	if run, err := r.run("backup", nil); err != nil || run.Status != "succeeded" {
		t.Fatalf("first %+v %v", run, err)
	}
	r.flag("stale_lock", true)
	if run, err := r.run("backup", nil); err != nil || run.Status != "succeeded" {
		t.Fatalf("after a crash %+v %v", run, err)
	}
	if r.calls("unlock") != 1 || len(r.snapshots()) == 0 {
		t.Fatalf("unlocks %d, snapshots %v", r.calls("unlock"), r.snapshots())
	}
	r.flag("live_lock", true)
	if run, err := r.run("backup", nil); err == nil || run.Status == "succeeded" {
		t.Fatalf("live lock %+v %v", run, err)
	}
}

func TestRetentionFailureIsVisible(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourcePanel}}, BackupKeep{Daily: 1})
	r.flag("forget_fail", true)
	run, err := r.run("backup", nil)
	if err != nil || run.Status != "partial" || !strings.Contains(run.Error, "retention") || !r.healthFailed() {
		t.Fatalf("retention failure %+v %v", run, err)
	}
	r.flag("forget_fail", false)
	if run, err := r.run("backup", nil); err != nil || run.Status != "succeeded" || r.healthFailed() {
		t.Fatalf("after recovery %+v %v", run, err)
	}
}

func TestExcludedStageFile(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourcePG, Instance: "i1", Database: "a"}}, BackupKeep{Daily: 1}, "*.dump")
	r.s.deps.PG = &fakePG{}
	r.lost("a.dump")
	run, err := r.run("backup", nil)
	if err == nil || run.Status != "partial" || !strings.Contains(run.Error, "a.dump") || r.calls("forget") != 0 {
		t.Fatalf("excluded dump %+v %v", run, err)
	}
}

func TestMissingStorageIsAFailedTarget(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourcePanel}}, BackupKeep{Daily: 1})
	ctx := t.Context()
	row, _ := r.s.setRow(ctx, r.set)
	sp, _ := setSpec(row)
	gone := uuid.Must(uuid.NewV7()).String()
	sp.Storages = append(sp.Storages, gone)
	raw, _ := json.Marshal(sp)
	if err := r.s.deps.Store.Q.UpdateBackupSet(ctx, db.UpdateBackupSetParams{Name: row.Name, Spec: string(raw), Enabled: 1, UpdatedAt: time.Now().UTC(), ID: row.ID}); err != nil {
		t.Fatal(err)
	}
	run, err := r.run("backup", nil)
	var pe *PartialError
	if !errors.As(err, &pe) || run.Status != "partial" || !strings.Contains(run.Error, gone) || len(r.snapshots()) != 1 {
		t.Fatalf("missing storage %+v %v", run, err)
	}
	if run, _ := r.run("check", nil); run.Status != "partial" {
		t.Fatalf("check %+v", run)
	}
}

func TestUnreadableStorageIsAFailedTarget(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourcePanel}}, BackupKeep{Daily: 1})
	ctx := t.Context()
	bad, err := r.s.CreateStorage(ctx, BackupStorageInput{Name: "broken", Kind: KindLocal, Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	row, _ := r.s.setRow(ctx, r.set)
	sp, _ := setSpec(row)
	sp.Storages = append(sp.Storages, bad.ID)
	raw, _ := json.Marshal(sp)
	if err := r.s.deps.Store.Q.UpdateBackupSet(ctx, db.UpdateBackupSetParams{Name: row.Name, Spec: string(raw), Enabled: 1, UpdatedAt: time.Now().UTC(), ID: row.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.deps.Store.DB.ExecContext(ctx, "UPDATE backup_storages SET config = '{' WHERE id = ?", bad.ID); err != nil {
		t.Fatal(err)
	}
	run, err := r.run("backup", nil)
	var pe *PartialError
	if !errors.As(err, &pe) || run.Status != "partial" || !strings.Contains(run.Error, "broken") || len(r.snapshots()) != 1 {
		t.Fatalf("unreadable storage %+v %v", run, err)
	}
}

func TestPauseFailureIsPartial(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourceVolume, Runtime: "docker", Volume: "data", Pause: true}}, BackupKeep{Daily: 1})
	fv := &fakeVolumes{root: t.TempDir(), fail: map[string]error{"pause:c1": errors.New("system container")}}
	r.s.deps.Containers = fv
	if _, err := fv.CreateVolume(t.Context(), "docker", "data"); err != nil {
		t.Fatal(err)
	}
	fv.vols[0].Containers = []containers.ContainerRef{{ID: "c1", State: "running"}}
	run, err := r.run("backup", nil)
	if err == nil || run.Status != "partial" || !strings.Contains(strings.Join(run.Warnings, " "), "pause c1") || r.calls("forget") != 0 {
		t.Fatalf("pause failure %+v %v", run, err)
	}
}

func TestPausedContainersSurviveARestart(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourceVolume, Runtime: "docker", Volume: "data", Pause: true}}, BackupKeep{Daily: 1})
	ctx := t.Context()
	fv := &fakeVolumes{root: t.TempDir()}
	r.s.deps.Containers = fv
	var seen []string
	fv.onAction = func(id, action string) {
		if action == "pause" {
			ids, err := r.s.pausedIDs(ctx)
			if err != nil {
				t.Error(err)
			}
			seen = ids
		}
	}
	if _, err := fv.CreateVolume(ctx, "docker", "data"); err != nil {
		t.Fatal(err)
	}
	fv.vols[0].Containers = []containers.ContainerRef{{ID: "c1", State: "running"}, {ID: "c2", State: "running"}}
	if run, err := r.run("backup", nil); err != nil || run.Status != "succeeded" {
		t.Fatalf("run %+v %v", run, err)
	}
	if !slices.Equal(seen, []string{"c1", "c2"}) {
		t.Fatalf("the marker was not written before pausing: %v", seen)
	}
	if ids, _ := r.s.pausedIDs(ctx); len(ids) != 0 {
		t.Fatalf("marker left after a normal run: %v", ids)
	}
	if err := r.s.notePaused(ctx, []string{"c1", "c2"}, nil); err != nil {
		t.Fatal(err)
	}
	fv.calls = nil
	fv.fail = map[string]error{"unpause:c2": errors.New("docker is down")}
	if err := r.s.FailStale(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fv.calls, []string{"unpause:c1", "unpause:c2"}) {
		t.Fatalf("calls %v", fv.calls)
	}
	if ids, _ := r.s.pausedIDs(ctx); !slices.Equal(ids, []string{"c2"}) {
		t.Fatalf("failed unpause must stay recorded: %v", ids)
	}
	fv.fail, fv.calls = nil, nil
	if err := r.s.FailStale(ctx); err != nil {
		t.Fatal(err)
	}
	if ids, _ := r.s.pausedIDs(ctx); len(ids) != 0 || !slices.Equal(fv.calls, []string{"unpause:c2"}) {
		t.Fatalf("second start: %v %v", ids, fv.calls)
	}
}

func newRunnerRig(t *testing.T) (*resticRig, *jobs.Runner, context.Context) {
	t.Helper()
	r := newResticRig(t, []BackupSource{{Kind: SourcePanel}}, BackupKeep{Daily: 1})
	runner := jobs.NewRunner(r.s.deps.Store, events.NewBroker(), 4)
	r.s.deps.Runner = runner
	for _, kind := range []string{JobBackup, JobCheck, JobTest, JobRestore} {
		runner.Register(jobs.Kind{Name: kind, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
			var p RunParams
			if err := run.Params(&p); err != nil {
				return nil, err
			}
			return nil, r.s.Handle(ctx, run, p)
		}, Canceled: func(ctx context.Context, j *jobs.Job) {
			var p RunParams
			if err := json.Unmarshal(j.Params, &p); err == nil {
				r.s.finish(ctx, p.Run, j.CreatedAt, result{status: "failed", err: "canceled before start"})
			}
		}})
	}
	return r, runner, t.Context()
}

func TestCanceledQueuedJobFinishesTheRun(t *testing.T) {
	r, runner, ctx := newRunnerRig(t)
	run, _, err := r.s.Start(ctx, r.set, "backup", "manual", "", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Cancel(ctx, run.JobID); err != nil {
		t.Fatal(err)
	}
	got, _ := r.s.deps.Store.Q.GetBackupRun(ctx, run.ID)
	if got.Status != "failed" || !strings.Contains(got.Error, "canceled") {
		t.Fatalf("run %+v", got)
	}
	if _, _, err := r.s.Start(ctx, r.set, "backup", "schedule", "", nil, false); err != nil {
		t.Fatalf("a canceled run blocks the set: %v", err)
	}
	s2, _ := r.s.deps.Store.Q.ActiveBackupRuns(ctx)
	for _, a := range s2 {
		_ = runner.Cancel(ctx, a.JobID)
	}
	if _, err := r.s.DeleteSet(ctx, r.set); err != nil {
		t.Fatalf("delete: %v", err)
	}
}

func TestPanicFinishesTheRun(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourcePG, Instance: "i1", Database: "a"}}, BackupKeep{Daily: 1})
	r.s.deps.PG = &fakePG{panicky: true}
	id := r.newRun("backup")
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic was swallowed")
			}
		}()
		_ = r.s.Handle(t.Context(), &testLog{t: t}, RunParams{Run: id, Set: r.set})
	}()
	got, _ := r.s.deps.Store.Q.GetBackupRun(t.Context(), id)
	if got.Status != "failed" || !strings.Contains(got.Error, "exploded") {
		t.Fatalf("run %+v", got)
	}
}

func TestReconcileFreesStuckRuns(t *testing.T) {
	r, runner, ctx := newRunnerRig(t)
	run, _, err := r.s.Start(ctx, r.set, "backup", "manual", "", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	r.s.reconcile(ctx)
	if got, _ := r.s.deps.Store.Q.GetBackupRun(ctx, run.ID); got.Status != "running" {
		t.Fatalf("a queued job lost its run: %+v", got)
	}
	if err := runner.Cancel(ctx, run.JobID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.deps.Store.DB.ExecContext(ctx, "UPDATE backup_runs SET status = 'running', finished_at = NULL WHERE id = ?", run.ID); err != nil {
		t.Fatal(err)
	}
	r.s.reconcile(ctx)
	if got, _ := r.s.deps.Store.Q.GetBackupRun(ctx, run.ID); got.Status != "failed" {
		t.Fatalf("stuck run %+v", got)
	}
	orphan := r.newRun("backup")
	r.s.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	r.s.reconcile(ctx)
	if got, _ := r.s.deps.Store.Q.GetBackupRun(ctx, orphan); got.Status != "failed" {
		t.Fatalf("run without a job %+v", got)
	}
}

func TestStartUnrecordedJob(t *testing.T) {
	r, runner, ctx := newRunnerRig(t)
	exec := func(q string) {
		t.Helper()
		if _, err := r.s.deps.Store.DB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	invariants := func(step string) {
		t.Helper()
		runs, err := r.s.deps.Store.Q.ListBackupRuns(ctx, db.ListBackupRunsParams{SetID: r.set, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		for _, run := range runs {
			if run.Status != "running" {
				continue
			}
			if run.JobID == "" {
				t.Fatalf("%s: run %s is running without a job", step, run.ID)
			}
			j, err := runner.Get(ctx, run.JobID)
			if err != nil || j.Done() {
				t.Fatalf("%s: run %s is running on a finished job: %+v %v", step, run.ID, j, err)
			}
		}
		live, err := runner.List(ctx, jobs.ListFilter{Kind: JobBackup, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		for _, j := range live {
			if j.Done() {
				continue
			}
			if !slices.ContainsFunc(runs, func(run db.BackupRun) bool { return run.JobID == j.ID && run.Status == "running" }) {
				t.Fatalf("%s: job %s is live without a running run", step, j.ID)
			}
		}
	}

	exec("CREATE TRIGGER fail_job BEFORE UPDATE OF job_id ON backup_runs BEGIN SELECT RAISE(ABORT, 'job write failed'); END")
	if _, _, err := r.s.Start(ctx, r.set, "backup", "manual", "", nil, false); err == nil || !strings.Contains(err.Error(), "job write failed") {
		t.Fatalf("start with a failing job write: %v", err)
	}
	invariants("failed start")
	runs, _ := r.s.deps.Store.Q.ListBackupRuns(ctx, db.ListBackupRunsParams{SetID: r.set, Limit: 100})
	if len(runs) != 1 || runs[0].Status != "failed" || !strings.Contains(runs[0].Error, "job write failed") {
		t.Fatalf("failed start left %+v", runs)
	}
	r.s.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	r.s.reconcile(ctx)
	invariants("reconcile after the failed start")

	exec("DROP TRIGGER fail_job")
	run, _, err := r.s.Start(ctx, r.set, "backup", "manual", "", nil, false)
	if err != nil {
		t.Fatalf("a failed start blocks the set: %v", err)
	}
	invariants("start")
	r.s.reconcile(ctx)
	if got, _ := r.s.deps.Store.Q.GetBackupRun(ctx, run.ID); got.Status != "running" || got.JobID != run.JobID {
		t.Fatalf("reconcile failed a live run: %+v", got)
	}
	invariants("reconcile")

	if err := runner.Cancel(ctx, run.JobID); err != nil {
		t.Fatal(err)
	}
	invariants("cancel")
}

func TestFailStaleKeepsQueuedRuns(t *testing.T) {
	r, runner, ctx := newRunnerRig(t)
	run, _, err := r.s.Start(ctx, r.set, "backup", "manual", "", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	stale := r.newRun("check")
	if err := r.s.FailStale(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.s.deps.Store.Q.GetBackupRun(ctx, run.ID); got.Status != "running" {
		t.Fatalf("queued run was failed: %+v", got)
	}
	if got, _ := r.s.deps.Store.Q.GetBackupRun(ctx, stale); got.Status != "failed" {
		t.Fatalf("stale run %+v", got)
	}
	if err := runner.Cancel(ctx, run.JobID); err != nil {
		t.Fatal(err)
	}
}

func TestRunAndWaitReportsPartial(t *testing.T) {
	r, runner, ctx := newRunnerRig(t)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := runner.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	row, _ := r.s.setRow(ctx, r.set)
	sp, _ := setSpec(row)
	sp.Sources = append(sp.Sources, BackupSource{Kind: SourcePath, Path: "/nonexistent-ingrest"})
	raw, _ := json.Marshal(sp)
	if err := r.s.deps.Store.Q.UpdateBackupSet(ctx, db.UpdateBackupSetParams{Name: row.Name, Spec: string(raw), Enabled: 1, UpdatedAt: time.Now().UTC(), ID: row.ID}); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	err := r.s.RunAndWait(ctx, r.set, "test", &syncWriter{w: &out})
	if err == nil || !strings.Contains(err.Error(), "nonexistent") {
		t.Fatalf("partial run: %v", err)
	}
	cancel()
	runner.Wait()
}

type syncWriter struct {
	mu sync.Mutex
	w  *strings.Builder
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(p)
}

func TestMarkRestoredCancelsJobs(t *testing.T) {
	r, _, ctx := newRunnerRig(t)
	run, _, err := r.s.Start(ctx, r.set, "backup", "manual", "", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: restoreFailedSetting, Value: `{"error":"old"}`, UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(r.s.deps.Data, "..", "db")
	if err := markRestored(ctx, path, RestoreHold{SetID: r.set, Snapshot: "01234567", Taken: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if f := r.s.RestoreFailed(ctx); f != nil {
		t.Fatalf("the backup's failure notice survived the restore: %+v", f)
	}
	j, err := r.s.deps.Runner.Get(ctx, run.JobID)
	if err != nil || j.Status != jobs.StatusCanceled {
		t.Fatalf("job %+v %v", j, err)
	}
	if got, _ := r.s.deps.Store.Q.GetBackupRun(ctx, run.ID); got.Status != "succeeded" {
		t.Fatalf("run %+v", got)
	}
}

const noHoldTrigger = "CREATE TRIGGER no_hold BEFORE INSERT ON settings WHEN NEW.key = 'backups.restore_hold' BEGIN SELECT RAISE(ABORT, 'disk full'); END"

func TestMarkRestoredIsAllOrNothing(t *testing.T) {
	r, _, ctx := newRunnerRig(t)
	run, _, err := r.s.Start(ctx, r.set, "backup", "manual", "", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.deps.Store.DB.ExecContext(ctx, noHoldTrigger); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(r.s.deps.Data, "..", "db")
	if err := markRestored(ctx, path, RestoreHold{SetID: r.set, Snapshot: "01234567", Taken: time.Now()}); err == nil {
		t.Fatal("hold write failure not reported")
	}
	if j, err := r.s.deps.Runner.Get(ctx, run.JobID); err != nil || j.Status == jobs.StatusCanceled {
		t.Fatalf("job canceled without the hold: %+v %v", j, err)
	}
	if got, _ := r.s.deps.Store.Q.GetBackupRun(ctx, run.ID); got.Status == "succeeded" {
		t.Fatalf("run marked restored without the hold: %+v", got)
	}
}

func TestDiscardRestoredPutsTheOldDatabaseBack(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "ingrest.db")
	for name, body := range map[string]string{db: "old", db + "-wal": "old wal"} {
		if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	putBack, kept, err := setAside(db)
	if err != nil || kept != 2 {
		t.Fatalf("set aside %d %v", kept, err)
	}
	for name, body := range map[string]string{db: "new", db + "-shm": "new shm"} {
		if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	discardRestored(db, putBack)
	for name, want := range map[string]string{db: "old", db + "-wal": "old wal", db + "-shm": ""} {
		got, err := os.ReadFile(name)
		if want == "" {
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s left: %q %v", name, got, err)
			}
			continue
		}
		if err != nil || string(got) != want {
			t.Fatalf("%s: %q %v", name, got, err)
		}
	}
}

func TestDeleteSetSurfacesReadError(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourcePanel}}, BackupKeep{Daily: 1})
	if _, err := r.s.deps.Store.DB.ExecContext(t.Context(), "ALTER TABLE backup_runs RENAME TO backup_runs_x"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.DeleteSet(t.Context(), r.set); err == nil {
		t.Fatal("deleted without knowing the active runs")
	}
	if _, err := r.s.setRow(t.Context(), r.set); err != nil {
		t.Fatalf("set gone: %v", err)
	}
}

func TestDeleteSetWaitsForAStartingRun(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourcePanel}}, BackupKeep{Daily: 1})
	ctx := t.Context()
	r.s.mu.Lock()
	done := make(chan error, 1)
	go func() {
		_, err := r.s.DeleteSet(ctx, r.set)
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	err := r.s.deps.Store.Q.InsertBackupRun(ctx, db.InsertBackupRunParams{ID: "run-starting", SetID: r.set, Kind: "backup", Trigger: "manual", Actor: "t", Status: "running", StartedAt: time.Now().UTC()})
	r.s.mu.Unlock()
	if err != nil {
		t.Fatalf("a start between the check and the delete: %v", err)
	}
	if err := <-done; !errors.Is(err, ErrBusy) {
		t.Fatalf("delete during a start: %v", err)
	}
}

func keyRig(t *testing.T) *Service {
	t.Helper()
	s := newTestService(t)
	if err := os.MkdirAll(s.safetyPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSafetyPasswordIsNeverReplaced(t *testing.T) {
	s := keyRig(t)
	ctx := t.Context()
	pw, err := s.safetyPassword(ctx)
	if err != nil || pw == "" {
		t.Fatalf("first password %q %v", pw, err)
	}
	again, err := s.safetyPassword(ctx)
	if err != nil || again != pw {
		t.Fatalf("password changed: %q %v", again, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.safetyPassword(canceled); err == nil {
		t.Fatal("a failed read generated a password")
	}
	if got, err := s.safetyPassword(ctx); err != nil || got != pw {
		t.Fatalf("after a failed read %q %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(s.safetyPath(), "config"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.deps.Store.DB.ExecContext(ctx, "DELETE FROM settings WHERE key = ?", safetySetting); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Safety(ctx); !errors.Is(err, ErrSafetyKey) {
		t.Fatalf("Safety: %v", err)
	}
	s.deps.Containers = &fakeVolumes{vols: []containers.VolumeItem{{Name: "v", Runtime: "docker", Mountpoint: t.TempDir()}}}
	if err := s.SnapshotVolumes(ctx, &testLog{t: t}, "x", "docker", []string{"v"}); !errors.Is(err, ErrSafetyKey) {
		t.Fatalf("SnapshotVolumes: %v", err)
	}
	if v, err := s.deps.Store.Q.GetSetting(ctx, safetySetting); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a password was stored for an existing repository: %q %v", v, err)
	}
}

func TestSafetyPasswordConcurrent(t *testing.T) {
	s := keyRig(t)
	ctx := t.Context()
	var wg sync.WaitGroup
	got := make([]string, 8)
	for i := range got {
		wg.Go(func() {
			pw, err := s.safetyPassword(ctx)
			if err != nil {
				t.Error(err)
			}
			got[i] = pw
		})
	}
	wg.Wait()
	for _, pw := range got {
		if pw != got[0] {
			t.Fatal("two passwords were generated")
		}
	}
}

func TestSafetySnapshotRefusesIncomplete(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourcePanel}}, BackupKeep{Daily: 1})
	fv := &fakeVolumes{root: t.TempDir()}
	r.s.deps.Containers = fv
	if _, err := fv.CreateVolume(t.Context(), "docker", "v"); err != nil {
		t.Fatal(err)
	}
	r.flag("backup_incomplete", true)
	if err := r.s.SnapshotVolumes(t.Context(), &testLog{t: t}, "x", "docker", []string{"v"}); err == nil {
		t.Fatal("an incomplete safety snapshot counted as safe")
	}
}

type failingKeysPG struct{ *fakePG }

func (failingKeysPG) PitrKeys(context.Context) ([]postgres.PitrKey, error) {
	return []postgres.PitrKey{{Instance: "main", StorageID: "gone", Sub: "pitr/x", Key: "abcdef", UpdatedAt: time.Now().UTC().Add(-time.Hour)}}, nil
}

func TestKeysExportWithStorageDown(t *testing.T) {
	s := newTestService(t)
	s.deps.PG = failingKeysPG{&fakePG{}}
	ctx := t.Context()
	out, err := s.ExportKeys(ctx)
	if err != nil || !strings.Contains(string(out), "WALG_LIBSODIUM_KEY='abcdef'") {
		t.Fatalf("export %s %v", out, err)
	}
	if ks := s.KeysState(ctx); !ks.Stale || ks.ExportedAt != nil {
		t.Fatalf("an incomplete export counted: %+v", ks)
	}
}

type hostileKeysPG struct {
	*fakePG
	marker string
}

func (h hostileKeysPG) PitrKeys(context.Context) ([]postgres.PitrKey, error) {
	run := "\ntouch " + h.marker + "\n"
	return []postgres.PitrKey{{Instance: "main" + run, StorageID: "gone", Sub: "pitr/x" + run, Key: "ab'$(touch " + h.marker + ")'cd", UpdatedAt: time.Now().UTC()}}, nil
}

func TestKeysFileIsSafeToSource(t *testing.T) {
	s := newTestService(t)
	marker := filepath.Join(t.TempDir(), "ran")
	s.deps.PG = hostileKeysPG{&fakePG{}, marker}
	if _, err := s.CreateStorage(t.Context(), BackupStorageInput{Name: "dav", Kind: KindRclone, Provider: "webdav", Path: "b$(touch " + marker + ")", Encrypt: new(true), Options: map[string]string{"url": "http://127.0.0.1:1", "vendor": "other"}}); err != nil {
		t.Fatal(err)
	}
	raw, _, err := s.KeysFile(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "keys.txt")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), "sh", "-c", `. "$1" && printf %s "$WALG_LIBSODIUM_KEY"`, "sh", file).CombinedOutput()
	if err != nil {
		t.Fatalf("source the keys file: %v %s\n%s", err, out, raw)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatalf("sourcing the keys file ran a command:\n%s", raw)
	}
	if want := "ab'$(touch " + marker + ")'cd"; string(out) != want {
		t.Fatalf("key %q, want %q", out, want)
	}
}

func volumeRig(t *testing.T, ids ...string) (*resticRig, *fakeVolumes, *manifest, BackupItem, target) {
	t.Helper()
	r := newResticRig(t, []BackupSource{{Kind: SourcePanel}}, BackupKeep{Daily: 1})
	fv := &fakeVolumes{root: t.TempDir(), fail: map[string]error{}}
	r.s.deps.Containers = fv
	v, err := fv.CreateVolume(t.Context(), "docker", "data")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		fv.vols[0].Containers = append(fv.vols[0].Containers, containers.ContainerRef{ID: id, State: "running"})
	}
	src := BackupSource{Kind: SourceVolume, Runtime: "docker", Volume: "data"}
	it := BackupItem{Key: sourceKey(src), Kind: SourceVolume, Label: "data", Paths: []string{v.Mountpoint}}
	row, _ := r.s.setRow(t.Context(), r.set)
	sp, _ := setSpec(row)
	tgt, err := r.s.targetOf(t.Context(), row, sp, r.st, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.ensureRepo(t.Context(), tgt.repo, &testLog{t: t}, false); err != nil {
		t.Fatal(err)
	}
	return r, fv, &manifest{Sources: []BackupSource{src}, Items: []BackupItem{it}}, it, tgt
}

func tarRoute(t *testing.T) {
	saved := stableDir
	stableDir = func(*unix.Stat_t) bool { return false }
	t.Cleanup(func() { stableDir = saved })
}

func TestVolumeRestoreFailureInjection(t *testing.T) {
	const snap = "0123456789abcdef"
	tarRoute(t)
	t.Run("restic fails: containers stay stopped, safety snapshot exists", func(t *testing.T) {
		r, fv, m, it, tgt := volumeRig(t, "c1")
		r.flag("restore_fail", true)
		_, _, err := r.s.restoreVolume(t.Context(), &testLog{t: t}, tgt, snap, it, m, nil)
		if err == nil || !strings.Contains(err.Error(), "safety snapshot") {
			t.Fatalf("error %v", err)
		}
		if !slices.Equal(fv.calls, []string{"stop:c1"}) {
			t.Fatalf("containers restarted on a half restored volume: %v", fv.calls)
		}
		if r.calls("backup") != 1 || r.calls("forget") != 0 {
			t.Fatalf("safety snapshot: %d backups, %d forgets", r.calls("backup"), r.calls("forget"))
		}
	})
	t.Run("no safety snapshot: nothing is restored, containers start", func(t *testing.T) {
		r, fv, m, it, tgt := volumeRig(t, "c1")
		r.flag("backup_fail", true)
		if _, _, err := r.s.restoreVolume(t.Context(), &testLog{t: t}, tgt, snap, it, m, nil); err == nil {
			t.Fatal("restored without a safety snapshot")
		}
		if r.calls("dump --archive") != 0 || !slices.Equal(fv.calls, []string{"stop:c1", "start:c1"}) {
			t.Fatalf("restores %d, calls %v", r.calls("dump --archive"), fv.calls)
		}
	})
	t.Run("a failed stop restarts the ones already stopped", func(t *testing.T) {
		r, fv, m, it, tgt := volumeRig(t, "c1", "c2", "c3")
		fv.fail["stop:c2"] = errors.New("system container")
		if _, _, err := r.s.restoreVolume(t.Context(), &testLog{t: t}, tgt, snap, it, m, nil); err == nil {
			t.Fatal("no error")
		}
		if !slices.Equal(fv.calls, []string{"stop:c1", "stop:c2", "start:c1"}) || r.calls("dump --archive") != 0 {
			t.Fatalf("calls %v", fv.calls)
		}
	})
	t.Run("a system container is refused before anything stops", func(t *testing.T) {
		r, fv, m, it, tgt := volumeRig(t, "c1")
		fv.vols[0].System = true
		if _, _, err := r.s.restoreVolume(t.Context(), &testLog{t: t}, tgt, snap, it, m, nil); err == nil || len(fv.calls) != 0 {
			t.Fatalf("%v %v", err, fv.calls)
		}
	})
	t.Run("a failed start is a warning", func(t *testing.T) {
		r, fv, m, it, tgt := volumeRig(t, "c1")
		fv.fail["start:c1"] = errors.New("port in use")
		warns, _, err := r.s.restoreVolume(t.Context(), &testLog{t: t}, tgt, snap, it, m, nil)
		if err != nil || len(warns) != 1 || !strings.Contains(warns[0], "port in use") {
			t.Fatalf("%v %v", warns, err)
		}
		if want := "dump --archive tar " + snap + ":" + it.Paths[0] + " /"; !strings.HasPrefix(r.lastCall("dump"), want) {
			t.Fatalf("restore %q, want %q", r.lastCall("dump"), want)
		}
	})
}

func (r *resticRig) lastCall(prefix string) string {
	raw, _ := os.ReadFile(filepath.Join(r.ctl, "calls"))
	last := ""
	for line := range strings.Lines(string(raw)) {
		if strings.HasPrefix(line, prefix) {
			last = line
		}
	}
	return last
}

func TestVolumeSwappedDuringRestore(t *testing.T) {
	tarRoute(t)
	r, fv, m, it, tgt := volumeRig(t)
	dir := fv.vols[0].Mountpoint
	outside := t.TempDir()
	for _, f := range []string{filepath.Join(dir, "old"), filepath.Join(outside, "keep")} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tree := filepath.Join(r.ctl, "tree")
	if err := os.MkdirAll(tree, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, "restored"), []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.ctl, "swap"), []byte(dir+" "+outside+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := r.s.restoreVolume(t.Context(), &testLog{t: t}, tgt, "0123456789abcdef", it, m, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Fatalf("cleared the folder the swapped link points to: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "restored")); err == nil {
		t.Fatal("restored into the folder the swapped link points to")
	}
	if b, err := os.ReadFile(filepath.Join(dir+".moved", "restored")); err != nil || string(b) != "y" {
		t.Fatalf("the checked folder was not restored: %q %v", b, err)
	}
}

func TestNewVolumeSwappedDuringRestore(t *testing.T) {
	tarRoute(t)
	r, fv, m, it, tgt := volumeRig(t)
	name := "data-restored-01234567"
	dir, outside := filepath.Join(fv.root, name), t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(r.ctl, "tree")
	if err := os.MkdirAll(tree, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, "restored"), []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.ctl, "swap"), []byte(dir+" "+outside+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.s.restoreNewVolume(t.Context(), &testLog{t: t}, tgt, "0123456789abcdef", it, m, name); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outside, "restored")); err == nil {
		t.Fatal("restored into the folder the swapped link points to")
	}
	if b, err := os.ReadFile(filepath.Join(dir+".moved", "restored")); err != nil || string(b) != "y" {
		t.Fatalf("the new volume was not restored: %q %v", b, err)
	}
}

func TestFailedCopyRemovesTheVolume(t *testing.T) {
	r, fv, m, it, tgt := volumeRig(t)
	r.flag("restore_fail", true)
	name := "data-restored-01234567"
	l := &testLog{t: t}
	if err := r.s.restoreNewVolume(t.Context(), l, tgt, "0123456789abcdef", it, m, name); err == nil {
		t.Fatal("no error")
	}
	if slices.ContainsFunc(fv.vols, func(v containers.VolumeItem) bool { return v.Name == name }) {
		t.Fatal("the partial volume stayed")
	}
	r.flag("restore_fail", false)
	if err := r.s.restoreNewVolume(t.Context(), l, tgt, "0123456789abcdef", it, m, name); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

func (f *fakePG) CheckDump(_ context.Context, _ postgres.Logger, _, path string) error {
	f.checked = append(f.checked, path)
	return f.check
}

func TestPanelItemHasTheDatabase(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourcePanel}}, BackupKeep{Daily: 1})
	row, _ := r.s.setRow(t.Context(), r.set)
	sp, _ := setSpec(row)
	st, err := r.s.stage(t.Context(), &testLog{t: t}, row, sp)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(st.items[0].Paths[0], "panel/ingrest.db") || slices.Contains(st.paths[1:], st.items[0].Paths[0]) {
		t.Fatalf("items %+v paths %v", st.items, st.paths)
	}
}

func TestVerifyPicksNewestAndChecksSpace(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourcePanel}}, BackupKeep{Daily: 1})
	bin := r.s.deps.Tools.Path(Restic)
	body, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	listing := `[{"id":"newestaaaa","short_id":"newest","time":"2026-10-30T10:00:00Z"},{"id":"olderbbbb","short_id":"older","time":"2026-01-01T10:00:00Z"}]`
	patched := strings.Replace(string(body), `echo '[]'`, "echo '"+listing+"'", 1)
	if err := os.WriteFile(bin, []byte(patched), 0o700); err != nil {
		t.Fatal(err)
	}
	row, _ := r.s.setRow(t.Context(), r.set)
	sp, _ := setSpec(row)
	tgt, err := r.s.targetOf(t.Context(), row, sp, r.st, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	r.s.free = func(string) (int64, error) { return 0, nil }
	if _, err := r.s.verify(t.Context(), &testLog{t: t}, r.set, tgt); err == nil || !strings.Contains(err.Error(), "disk space") {
		t.Fatalf("space check: %v", err)
	}
	if r.calls("dump --archive") != 0 {
		t.Fatal("a restore started without space")
	}
	r.s.free = func(string) (int64, error) { return 1 << 40, nil }
	_, err = r.s.verify(t.Context(), &testLog{t: t}, r.set, tgt)
	if err == nil || !strings.Contains(r.lastCall("restore"), "newestaaaa") {
		t.Fatalf("picked %q: %v", r.lastCall("restore"), err)
	}
}

func TestVerifyDump(t *testing.T) {
	s := newTestService(t)
	dir := t.TempDir()
	good := filepath.Join(dir, "good.dump")
	bad := filepath.Join(dir, "bad.dump")
	_ = os.WriteFile(good, []byte("PGDMP-body"), 0o600)
	_ = os.WriteFile(bad, []byte("garbage"), 0o600)
	src := BackupSource{Kind: SourcePG, Instance: "i1", Database: "a"}
	it := BackupItem{Key: sourceKey(src), Label: "a"}
	sources := []BackupSource{src}
	l := &testLog{t: t}
	pg := &fakePG{}
	s.deps.PG = pg
	if err := s.verifyDump(t.Context(), l, sources, it, good); err != nil || len(pg.checked) != 1 {
		t.Fatalf("good dump %v %v", err, pg.checked)
	}
	if err := s.verifyDump(t.Context(), l, sources, it, bad); err == nil {
		t.Fatal("garbage accepted")
	}
	pg.check = &postgres.ToolError{Tool: "pg_restore", Code: 1}
	if err := s.verifyDump(t.Context(), l, sources, it, good); err == nil {
		t.Fatal("pg_restore -l failure ignored")
	}
	pg.check = errors.New("the instance is stopped")
	if err := s.verifyDump(t.Context(), l, sources, it, good); err != nil {
		t.Fatalf("a stopped instance fails the test restore: %v", err)
	}
}

func TestScheduleUsesServerTime(t *testing.T) {
	old := time.Local
	time.Local = time.FixedZone("MSK", 3*3600)
	defer func() { time.Local = old }()
	r := newResticRig(t, []BackupSource{{Kind: SourcePanel}}, BackupKeep{Daily: 1})
	row, _ := r.s.setRow(t.Context(), r.set)
	row.CreatedAt = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	next, err := r.s.nextRun(t.Context(), row, BackupSetSpec{Schedule: "0 3 * * *"})
	if err != nil {
		t.Fatal(err)
	}
	if got := next.In(time.Local); got.Hour() != 3 {
		t.Fatalf("next run %v", got)
	}
}

func TestStorageMoveWithPitr(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourcePanel}}, BackupKeep{Daily: 1})
	ctx := t.Context()
	now := time.Now().UTC()
	if err := r.s.deps.Store.Q.UpsertPgPitr(ctx, db.UpsertPgPitrParams{InstanceID: "i1", StorageID: r.st, Enabled: 1, Schedule: "@daily", KeepFull: 7, Key: []byte("x"), CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	st, err := r.s.Storage(ctx, r.st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.UpdateStorage(ctx, r.st, BackupStorageInput{Name: "renamed", Kind: KindLocal, Path: st.Path}); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if _, err := r.s.UpdateStorage(ctx, r.st, BackupStorageInput{Name: "renamed", Kind: KindLocal, Path: st.Path + "-new"}); fieldOf(err) != "path" {
		t.Fatalf("moved under active PITR: %v", err)
	}
	if _, err := r.s.deps.Store.DB.ExecContext(ctx, "UPDATE pg_pitr SET storage_id = 'other', applied_storage = ?, applied_enabled = 1", r.st); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.UpdateStorage(ctx, r.st, BackupStorageInput{Name: "renamed", Kind: KindLocal, Path: st.Path + "-new"}); fieldOf(err) != "path" {
		t.Fatalf("moved while a switch away is not applied: %v", err)
	}
	if _, err := r.s.DeleteStorage(ctx, r.st); !errors.Is(err, ErrInUse) {
		t.Fatalf("deleted while a switch away is not applied: %v", err)
	}
}

func TestSourceOverlap(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "local", Kind: KindLocal, Path: "/srv/backups"})
	if err != nil {
		t.Fatal(err)
	}
	spec := func(path string, excludes ...string) BackupSetInput {
		return BackupSetInput{Name: "x", Spec: BackupSetSpec{Sources: []BackupSource{{Kind: SourcePath, Path: path}}, Storages: []string{st.ID}, Keep: BackupKeep{Daily: 1}, Excludes: excludes}}
	}
	for _, c := range []struct {
		in   BackupSetInput
		fail bool
	}{
		{spec("/srv"), true},
		{spec("/srv/backups"), true},
		{spec("/srv/backups/x"), true},
		{spec("/srv", "/srv/backups"), false},
		{spec("/srv/other"), false},
		{spec(s.backupsDir()), true},
	} {
		in := c.in
		err := s.checkRefs(ctx, in.Spec, "")
		if (err != nil) != c.fail {
			t.Errorf("%v: %v", in.Spec.Sources, err)
		}
	}
}

func TestSetAside(t *testing.T) {
	dir := t.TempDir()
	dbFile := filepath.Join(dir, "ingrest.db")
	for _, n := range []string{"", "-wal", "-shm"} {
		_ = os.WriteFile(dbFile+n, []byte("live"+n), 0o600)
	}
	_, kept, err := setAside(dbFile)
	if err != nil || kept != 3 {
		t.Fatalf("%v %v", kept, err)
	}
	if _, err := os.Stat(dbFile); err == nil {
		t.Fatal("the database stayed in place")
	}
	if b, _ := os.ReadFile(dbFile + "-wal" + preRestore); string(b) != "live-wal" {
		t.Fatalf("wal %q", b)
	}
	_ = os.WriteFile(dbFile, []byte("second"), 0o600)
	undo, kept, err := setAside(dbFile)
	if err != nil || kept != 1 {
		t.Fatalf("%v %v", kept, err)
	}
	if b, _ := os.ReadFile(dbFile + preRestore); string(b) != "second" {
		t.Fatalf("kept %q", b)
	}
	undo()
	if b, _ := os.ReadFile(dbFile); string(b) != "second" {
		t.Fatalf("undo left %q", b)
	}
	if _, err := os.Stat(dbFile + preRestore); !os.IsNotExist(err) {
		t.Fatalf("undo kept the set-aside copy: %v", err)
	}
}

func TestURLHost(t *testing.T) {
	s := newTestService(t)
	st, err := s.CreateStorage(t.Context(), BackupStorageInput{Name: "v6", Kind: KindSFTP, Host: "2001:db8::1", User: "u", Path: "/abs"})
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.WalgStorage(t.Context(), st.ID, "pitr/x")
	if err != nil || w.Prefix != "WALG_SSH_PREFIX=ssh://[2001:db8::1]/abs/pitr/x" {
		t.Fatalf("%+v %v", w, err)
	}
}

func TestDisablingNeedsSudo(t *testing.T) {
	if err := sudoFor(t.Context(), true); err != nil {
		t.Fatalf("enabling: %v", err)
	}
	if err := sudoFor(t.Context(), false); err == nil {
		t.Fatal("turning a schedule off without sudo")
	}
}

func TestDatabaseRestoreHoldsTheInstance(t *testing.T) {
	src := BackupSource{Kind: SourcePG, Instance: "i1", Database: "shop"}
	r := newResticRig(t, []BackupSource{src}, BackupKeep{Daily: 1})
	pg := &fakePG{}
	held := -1
	pg.onRest = func() { held = pg.holds }
	r.s.deps.PG = pg
	row, _ := r.s.setRow(t.Context(), r.set)
	sp, _ := setSpec(row)
	tgt, err := r.s.targetOf(t.Context(), row, sp, r.st, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	it := BackupItem{Key: sourceKey(src), Kind: SourcePG, Paths: []string{"/pg/shop.dump"}}
	if _, _, _, err := r.s.restorePG(t.Context(), &testLog{t: t}, tgt, BackupRestoreInput{Snapshot: "s1", Mode: "original"}, it, &manifest{Sources: []BackupSource{src}}, "tester", newPlanItem(it)); err != nil {
		t.Fatal(err)
	}
	if held != 1 || pg.holds != 0 {
		t.Fatalf("held during restore %d, after %d", held, pg.holds)
	}
}

func pathRig(t *testing.T) *resticRig {
	t.Helper()
	return newResticRig(t, []BackupSource{{Kind: SourcePath, Path: t.TempDir()}}, BackupKeep{Daily: 1})
}

func TestUnreadableSetSpecIsAHealthFailure(t *testing.T) {
	r := pathRig(t)
	ctx := t.Context()
	set, err := r.s.Set(ctx, r.set)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.deps.Store.DB.ExecContext(ctx, "UPDATE backup_sets SET spec = '{' WHERE id = ?", r.set); err != nil {
		t.Fatal(err)
	}
	h, err := r.s.Health(ctx)
	if err != nil || len(h) != 1 {
		t.Fatalf("health %v %v", h, err)
	}
	if !h[0].Notify || len(h[0].Failures) != 1 || h[0].Failures[0].Kind != "spec" {
		t.Fatalf("a set nobody can run stays quiet: %+v", h[0])
	}
	spec := set.Spec
	spec.Format = FormatArchive
	arch, err := r.s.CreateSet(ctx, BackupSetInput{Name: "arch", Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.deps.Store.DB.ExecContext(ctx, "UPDATE backup_sets SET spec = '{' WHERE id = ?", arch.ID); err != nil {
		t.Fatal(err)
	}
	for _, s := range []*BackupSet{set, arch} {
		if _, err := r.s.UpdateSet(ctx, s.ID, BackupSetInput{Name: s.Name, Spec: s.Spec}); err != nil {
			t.Fatalf("saving the settings again does not repair %s: %v", s.Name, err)
		}
	}
	h, err = r.s.Health(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range h {
		if len(x.Failures) > 0 {
			t.Fatalf("%s after the repair: %+v", x.Name, x.Failures)
		}
	}
}

func TestHealthReport(t *testing.T) {
	r := pathRig(t)
	ctx := t.Context()
	report := func() Health {
		t.Helper()
		h, err := r.s.Health(ctx)
		if err != nil || len(h) != 1 {
			t.Fatalf("health %v %v", h, err)
		}
		return h[0]
	}
	if report().Scheduled {
		t.Fatal("a set without a schedule reported as scheduled")
	}
	r.update(func(sp *BackupSetSpec) { sp.Schedule = "@daily" })
	if !report().Scheduled {
		t.Fatal("a schedule not reported")
	}
	for _, c := range []struct{ status, msg, want string }{
		{"partial", "", "the run finished only in part"},
		{"partial", "disk full", "disk full"},
		{"failed", "", ""},
	} {
		r.s.finish(ctx, r.newRun("backup"), time.Now().UTC(), result{status: c.status, err: c.msg})
		h := report()
		if len(h.Failures) != 1 || h.Failures[0].Error != c.want {
			t.Fatalf("%s %q: %+v", c.status, c.msg, h.Failures)
		}
	}
}

func TestEndpointAndKeepRules(t *testing.T) {
	bad := []BackupStorageInput{
		{Name: "s", Kind: KindS3, Endpoint: "https://s3.example.com/sub", Bucket: "bucket"},
		{Name: "r", Kind: KindREST, Endpoint: "ftp://rest.example.com"},
	}
	for _, in := range bad {
		if fieldOf(normalizeStorage(&in)) != "endpoint" {
			t.Errorf("%+v accepted", in)
		}
	}
	good := BackupStorageInput{Name: "r", Kind: KindREST, Endpoint: "http://rest.example.com"}
	if err := normalizeStorage(&good); err != nil {
		t.Errorf("plain http rest server: %v", err)
	}
	for _, k := range []BackupKeep{{Hourly: 1, Daily: 1}, {Daily: 1, Weekly: 1}, {Weekly: 1, Monthly: 1}, {Monthly: 1, Yearly: 1}} {
		in := BackupSetInput{Name: "x", Spec: BackupSetSpec{Sources: []BackupSource{{Kind: SourcePanel}}, Storages: []string{"s"}, Keep: k}}
		if err := normalizeSet(&in); err != nil {
			t.Errorf("%+v refused: %v", k, err)
		}
	}
}

func TestResticErrorText(t *testing.T) {
	for _, c := range []struct {
		stderr, want string
	}{
		{"Fatal: repository locked\n", "repository locked"},
		{"reading\nFatal: wrong password\n", "wrong password"},
		{"plain failure", "plain failure"},
		{"", "restic exited with status 7"},
	} {
		if got := (&ResticError{Code: 7, Stderr: c.stderr}).Error(); got != c.want {
			t.Errorf("%q: %q", c.stderr, got)
		}
	}
	if got := (&ResticError{Stderr: strings.Repeat("x", 2500)}).Error(); len(got) != 2000 {
		t.Errorf("long error kept %d bytes", len(got))
	}
}

func TestRepoEnvironment(t *testing.T) {
	s := newTestService(t)
	t.Setenv("HOME", "/home/backup")
	if homeDir() != "/home/backup" {
		t.Fatalf("home %s", homeDir())
	}
	t.Setenv("HOME", "")
	if homeDir() != "/root" {
		t.Fatalf("home %s", homeDir())
	}
	const region = "AWS_DEFAULT_REGION=eu-north-1"
	v := storageView{kind: KindS3, cfg: storageConfig{Endpoint: "https://s3.example.com", Bucket: "b", Region: "eu-north-1"}}
	r, err := s.repoAt(v, "set", "pw")
	if err != nil || !slices.Contains(r.env, region) {
		t.Fatalf("region missing: %v %v", r, err)
	}
	v.cfg.Region = ""
	r, err = s.repoAt(v, "set", "pw")
	if err != nil || slices.ContainsFunc(r.env, func(e string) bool { return strings.HasPrefix(e, "AWS_DEFAULT_REGION") }) {
		t.Fatalf("empty region set: %v %v", r, err)
	}
}

func TestWriteKeyFollowsRotation(t *testing.T) {
	s := newTestService(t)
	for _, key := range []string{"first key\n", "second key\n"} {
		if err := s.writeKey("st", key); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(s.keyFile("st")); string(got) != key {
			t.Fatalf("key on disk %q, want %q", got, key)
		}
	}
}

func TestProbeLocalCleansUpAndFails(t *testing.T) {
	dir := t.TempDir()
	if err := probeLocal(dir); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("probe left %v", left)
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := probeLocal(dir); err == nil {
		t.Fatal("a read-only directory passed the probe")
	}
}

func TestEnsureRepoReportsInit(t *testing.T) {
	r := pathRig(t)
	tgt := r.target()
	log := &testLog{t: t}
	r.flag("init_fail", true)
	if created, err := r.s.ensureRepo(t.Context(), tgt.repo, log, false); err == nil || created {
		t.Fatalf("failed init: %v %v", created, err)
	}
	r.flag("init_fail", false)
	created, err := r.s.ensureRepo(t.Context(), tgt.repo, log, false)
	if err != nil || !created {
		t.Fatalf("init: %v %v", created, err)
	}
	if created, err := r.s.ensureRepo(t.Context(), tgt.repo, log, false); err != nil || created {
		t.Fatalf("existing repository: %v %v", created, err)
	}
}

func TestFinishNotifies(t *testing.T) {
	r := pathRig(t)
	var ops []string
	r.s.deps.OnChange = func(op, target string) { ops = append(ops, op+":"+target) }
	if _, err := r.run("backup", nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(ops, "finishBackupRun:set") {
		t.Fatalf("changes %v", ops)
	}
}

type cancelLog struct {
	*testLog
	cancel context.CancelFunc
}

func (l cancelLog) Logf(format string, args ...any) {
	if strings.HasPrefix(format, "== ") {
		l.cancel()
	}
	l.testLog.Logf(format, args...)
}

func TestCancelDuringBackupIsReported(t *testing.T) {
	r := pathRig(t)
	id := r.newRun("backup")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := r.s.Handle(ctx, cancelLog{&testLog{t: t}, cancel}, RunParams{Run: id, Set: r.set}); err == nil {
		t.Fatal("no error")
	}
	row, err := r.s.deps.Store.Q.GetBackupRun(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "failed" || row.Error != "canceled" {
		t.Fatalf("run %s %q", row.Status, row.Error)
	}
}

func TestPreAndPostCommands(t *testing.T) {
	r := pathRig(t)
	pre, post := filepath.Join(r.ctl, "pre"), filepath.Join(r.ctl, "post")
	r.update(func(sp *BackupSetSpec) {
		sp.PreCommand = "touch " + pre
		sp.PostCommand = "touch " + post
	})
	if _, err := r.run("backup", nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{pre, post} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("command did not run: %v", err)
		}
	}
	r.update(func(sp *BackupSetSpec) { sp.PreCommand = "false" })
	before := r.calls("backup")
	run, err := r.run("backup", nil)
	if err == nil || run.Status != "failed" || r.calls("backup") != before {
		t.Fatalf("failing pre command: %+v %v", run, err)
	}
}

func TestRuntimeDownLeavesOtherSources(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourcePath, Path: t.TempDir()}, {Kind: SourceVolume, Runtime: "docker", Volume: "data"}}, BackupKeep{Daily: 1})
	r.s.deps.Containers = &fakeVolumes{listErr: errors.New("docker is down")}
	run, err := r.run("backup", nil)
	if err == nil || run.Status != "partial" || !strings.Contains(run.Error, "docker is down") {
		t.Fatalf("run %+v %v", run, err)
	}
}

func TestSymlinkSourceWarns(t *testing.T) {
	dir, plain := t.TempDir(), t.TempDir()
	link := filepath.Join(dir, "link")
	if err := os.Symlink(plain, link); err != nil {
		t.Fatal(err)
	}
	r := newResticRig(t, []BackupSource{{Kind: SourcePath, Path: link}, {Kind: SourcePath, Path: plain}}, BackupKeep{Daily: 1})
	run, err := r.run("backup", nil)
	if err != nil || len(run.Warnings) != 1 || !strings.HasPrefix(run.Warnings[0], link+" is") {
		t.Fatalf("warnings %v %v", run.Warnings, err)
	}
}

func TestStagePanelSnapshotsTheDatabase(t *testing.T) {
	s := newTestService(t)
	dir, keep := t.TempDir(), filepath.Join(t.TempDir(), "master.key")
	if err := os.WriteFile(keep, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.deps.Panel = []string{keep, filepath.Join(dir, "absent")}
	paths, err := s.stagePanel(t.Context(), &testLog{t: t}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(paths, []string{keep}) {
		t.Fatalf("paths %v", paths)
	}
	if fi, err := os.Stat(filepath.Join(dir, "panel", "ingrest.db")); err != nil || fi.Size() == 0 {
		t.Fatalf("no database snapshot: %v", err)
	}
}

func TestFailedPauseLeavesNoRecord(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourceVolume, Runtime: "docker", Volume: "data", Pause: true}}, BackupKeep{Daily: 1})
	fv := &fakeVolumes{root: t.TempDir(), fail: map[string]error{"pause:c1": errors.New("refused")}}
	r.s.deps.Containers = fv
	if _, err := fv.CreateVolume(t.Context(), "docker", "data"); err != nil {
		t.Fatal(err)
	}
	fv.vols[0].Containers = []containers.ContainerRef{{ID: "c1", State: "running"}}
	if _, err := r.run("backup", nil); err == nil {
		t.Fatal("no error")
	}
	if ids, err := r.s.pausedIDs(t.Context()); err != nil || len(ids) != 0 {
		t.Fatalf("a container that never paused stays on record: %v %v", ids, err)
	}
}

func TestBackupRecordsAndCleansUp(t *testing.T) {
	r := pathRig(t)
	run, err := r.run("backup", nil)
	if err != nil || run.Status != "succeeded" {
		t.Fatalf("run %+v %v", run, err)
	}
	if run.Snapshot != "00000000" || run.Added != 1 || run.Total != 2 || run.Files != 3 {
		t.Fatalf("snapshot not recorded: %+v", run)
	}
	if _, err := os.Stat(r.s.backupsDir("stage", r.set)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stage directory kept: %v", err)
	}
}

func TestFailedBackupIsAFailure(t *testing.T) {
	r := pathRig(t)
	r.flag("backup_fail", true)
	run, err := r.run("backup", nil)
	if err == nil || run.Status != "failed" || run.Snapshot != "" || !strings.Contains(run.Error, "backup failed") {
		t.Fatalf("run %+v %v", run, err)
	}
	if r.calls("forget") != 0 {
		t.Fatal("retention after a failed backup")
	}
}

func TestStatsAreRecorded(t *testing.T) {
	r := pathRig(t)
	r.write("snapshots.json", `[{"id":"aaaaaaaa"},{"id":"bbbbbbbb"}]`)
	r.write("stats.json", `{"total_size":7}`)
	if _, err := r.run("backup", nil); err != nil {
		t.Fatal(err)
	}
	row, err := r.s.deps.Store.Q.GetBackupRepo(t.Context(), db.GetBackupRepoParams{SetID: r.set, StorageID: r.st})
	if err != nil {
		t.Fatal(err)
	}
	if row.Snapshots != 2 || row.Size != 7 || row.RawSize != 7 {
		t.Fatalf("repo %+v", row)
	}
}

func TestLostRepositoryIsNotRecreated(t *testing.T) {
	r := pathRig(t)
	r.write("snapshots.json", `[{"id":"aaaaaaaa"}]`)
	if _, err := r.run("backup", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(r.repo, "config")); err != nil {
		t.Fatal(err)
	}
	inits := r.calls("init")
	run, err := r.run("backup", nil)
	if err == nil || run.Status != "failed" || !strings.Contains(run.Error, "is missing although it held 1 snapshots") {
		t.Fatalf("run %+v %v", run, err)
	}
	if r.calls("init") != inits {
		t.Fatal("an empty repository replaced the lost one")
	}
	id := r.newRun("backup")
	if err := r.s.Handle(t.Context(), &testLog{t: t}, RunParams{Run: id, Set: r.set, NewRepo: true}); err != nil {
		t.Fatalf("new repository on request: %v", err)
	}
	if r.calls("init") != inits+1 {
		t.Fatal("no new repository on request")
	}
}

func TestBackupRetries(t *testing.T) {
	for _, c := range []struct {
		name   string
		flag   string
		status string
		calls  int
	}{
		{"success once", "", "succeeded", 1},
		{"transient failure", "backup_fail_once", "succeeded", 2},
		{"lasting failure", "backup_fail", "failed", 3},
		{"wrong password", "backup_wrong_password", "failed", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := pathRig(t)
			r.s.delay = []time.Duration{time.Millisecond, time.Millisecond}
			if c.flag != "" {
				r.flag(c.flag, true)
			}
			run, _ := r.run("backup", nil)
			if run.Status != c.status || r.calls("backup") != c.calls {
				t.Fatalf("status %s, %d attempts", run.Status, r.calls("backup"))
			}
		})
	}
}

func TestVerifySpaceMargin(t *testing.T) {
	r := pathRig(t)
	r.write("snapshots.json", `[{"id":"aaaaaaaa","short_id":"aaaa","time":"2026-10-30T10:00:00Z"}]`)
	r.write("stats.json", `{"total_size":1000}`)
	tgt := r.target()
	r.s.free = func(string) (int64, error) { return 1050, nil }
	if _, err := r.s.verify(t.Context(), &testLog{t: t}, r.set, tgt); err == nil || !strings.Contains(err.Error(), "disk space") {
		t.Fatalf("free space under the margin: %v", err)
	}
	r.s.free = func(string) (int64, error) { return 1200, nil }
	if _, err := r.s.verify(t.Context(), &testLog{t: t}, r.set, tgt); err != nil && strings.Contains(err.Error(), "disk space") {
		t.Fatalf("free space over the margin: %v", err)
	}
	if r.calls("restore") != 1 {
		t.Fatalf("%d restores", r.calls("restore"))
	}
}

func TestVerifyReadsTheManifest(t *testing.T) {
	r := pathRig(t)
	r.write("snapshots.json", `[{"id":"aaaaaaaa","short_id":"aaaa","time":"2026-10-30T10:00:00Z"}]`)
	tgt := r.target()
	path := filepath.Join("tree", r.s.backupsDir("stage", r.set), "manifest.json")
	r.write(path, `{"sources":[{"kind":"path","path":"/srv/app"}],"items":[]}`)
	if _, err := r.s.verify(t.Context(), &testLog{t: t}, r.set, tgt); err == nil || !strings.Contains(err.Error(), "not in the snapshot") {
		t.Fatalf("source missing from the snapshot: %v", err)
	}
	r.write(path, `not json`)
	if _, err := r.s.verify(t.Context(), &testLog{t: t}, r.set, tgt); err == nil || !strings.Contains(err.Error(), "manifest") {
		t.Fatalf("broken manifest: %v", err)
	}
	r.write(path, `{"sources":[],"items":[]}`)
	snap, err := r.s.verify(t.Context(), &testLog{t: t}, r.set, tgt)
	if err != nil || snap != "aaaa" {
		t.Fatalf("good manifest: %q %v", snap, err)
	}
}

func TestDatabaseRestoreStopsOnFailedDump(t *testing.T) {
	r := pathRig(t)
	pg := &fakePG{}
	r.s.deps.PG = pg
	src := BackupSource{Kind: SourcePG, Instance: "i1", Database: "app"}
	it := BackupItem{Key: sourceKey(src), Kind: SourcePG, Label: "app", Paths: []string{"/stage/app.dump"}}
	r.flag("dump_fail", true)
	_, _, _, err := r.s.restorePG(t.Context(), &testLog{t: t}, r.target(), BackupRestoreInput{Snapshot: "0123456789abcdef", Mode: "original"}, it, &manifest{Sources: []BackupSource{src}}, "admin", newPlanItem(it))
	if err == nil || len(pg.restores) != 0 {
		t.Fatalf("restored from a failed dump: %v %+v", err, pg.restores)
	}
}

func TestIdleSystemVolumeRestores(t *testing.T) {
	r, fv, m, it, tgt := volumeRig(t)
	fv.vols[0].System = true
	if _, _, err := r.s.restoreVolume(t.Context(), &testLog{t: t}, tgt, "0123456789abcdef", it, m, nil); err != nil {
		t.Fatalf("no container runs on it: %v", err)
	}
}

func TestFailStaleSweepsLeftovers(t *testing.T) {
	s := newTestService(t)
	dump, stage, other := s.backupsDir("tmp", "restore-1.dump"), s.backupsDir("stage", "set", "db.dump"), s.backupsDir("tmp", "keep")
	for _, p := range []string{dump, stage, other} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.FailStale(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dump, stage} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s kept: %v", p, err)
		}
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("unrelated file removed: %v", err)
	}
}

func TestFirstCheckWaitsForABackup(t *testing.T) {
	now := time.Now()
	for status, want := range map[string]bool{"succeeded": true, "partial": true, "failed": false} {
		r := pathRig(t)
		r.s.finish(t.Context(), r.newRun("backup"), now.UTC(), result{status: status})
		if got := r.s.due(t.Context(), r.set, "check", checkEvery, now); got != want {
			t.Errorf("after a %s backup: %v", status, got)
		}
	}
}

func TestSafetyJobTagsVolumes(t *testing.T) {
	var job safetyJob
	job.add(BackupSource{Kind: SourcePath, Path: "/srv/a"}, "a", "/srv/a")
	if len(job.tags) != 0 {
		t.Fatalf("path tagged: %v", job.tags)
	}
	job.add(BackupSource{Kind: SourceVolume, Runtime: "docker", Volume: "data"}, "data", "/v/data")
	if !slices.Equal(job.tags, []string{"--tag", "vol:docker/data"}) {
		t.Fatalf("tags %v", job.tags)
	}
}

func TestOtherNodeRowsAreHidden(t *testing.T) {
	r := pathRig(t)
	ctx := t.Context()
	if _, err := r.s.deps.Store.DB.ExecContext(ctx, "INSERT INTO nodes (id, name, address, fingerprint, created_at) VALUES ('other', 'other', '', '', ?)", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"UPDATE backup_storages SET node_id = 'other' WHERE id = ?", "UPDATE backup_sets SET node_id = 'other' WHERE id = ?"} {
		id := r.st
		if strings.Contains(q, "backup_sets") {
			id = r.set
		}
		if _, err := r.s.deps.Store.DB.ExecContext(ctx, q, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.s.Storage(ctx, r.st); !errors.Is(err, ErrNotFound) {
		t.Fatalf("storage of another node: %v", err)
	}
	if _, err := r.s.Set(ctx, r.set); !errors.Is(err, ErrNotFound) {
		t.Fatalf("set of another node: %v", err)
	}
}

func TestStorageDisplayHelpers(t *testing.T) {
	if got := maskKey("abcdef"); got != "••••••" {
		t.Fatalf("short key shown: %q", got)
	}
	if got := maskKey("abcdefgh"); got != "abcd…gh" {
		t.Fatalf("mask %q", got)
	}
	for port, want := range map[int]string{0: "sftp://u@h/p", 22: "sftp://u@h/p", 2222: "sftp://u@h:2222/p"} {
		v := storageView{kind: KindSFTP, cfg: storageConfig{User: "u", Host: "h", Port: port, Path: "p"}}
		if got := storageURL(v); got != want {
			t.Errorf("port %d: %s", port, got)
		}
	}
	dir := t.TempDir()
	if got := existingParent(filepath.Join(dir, "a", "b")); got != dir {
		t.Fatalf("parent %s", got)
	}
	if got := existingParent(dir); got != dir {
		t.Fatalf("existing path %s", got)
	}
}

func TestLocalStorageView(t *testing.T) {
	r := pathRig(t)
	ctx := t.Context()
	if err := os.MkdirAll(r.repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(r.s.deps.Data, 0o700); err != nil {
		t.Fatal(err)
	}
	v, err := r.s.Storage(ctx, r.st)
	if err != nil {
		t.Fatal(err)
	}
	if v.HasSecret || v.Sets != 1 || v.Free == nil || v.Total == nil {
		t.Fatalf("view %+v", v)
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(existingParent(v.Path), &fs); err != nil {
		t.Fatal(err)
	}
	if want := mounts.Bytes(fs.Blocks * uint64(fs.Bsize)); *v.Total != want {
		t.Fatalf("total %d, want %d", *v.Total, want)
	}
	if want := mounts.Bytes(fs.Bavail * uint64(fs.Bsize)); *v.Free < want/2 || *v.Free > want*2 {
		t.Fatalf("free %d, want about %d", *v.Free, want)
	}
	a, _ := device(v.Path)
	b, _ := device(r.s.deps.Data)
	if v.SameDisk != (a == b) {
		t.Fatalf("same disk %v, devices %d %d", v.SameDisk, a, b)
	}
	s3, err := r.s.CreateStorage(ctx, BackupStorageInput{Name: "s3", Kind: KindS3, Endpoint: "https://s3.example.com", Bucket: "bucket", AccessKey: ptr("access-key"), SecretKey: ptr("secret")})
	if err != nil {
		t.Fatal(err)
	}
	if !s3.HasSecret || s3.Sets != 0 || s3.Free != nil {
		t.Fatalf("s3 view %+v", s3)
	}
}

func TestStorageUpdateAndDeleteResults(t *testing.T) {
	r := pathRig(t)
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "other")
	st, err := r.s.CreateStorage(ctx, BackupStorageInput{Name: "spare", Kind: KindLocal, Path: dir})
	if err != nil {
		t.Fatal(err)
	}
	up, err := r.s.UpdateStorage(ctx, st.ID, BackupStorageInput{Name: "renamed", Kind: KindLocal, Path: dir})
	if err != nil || up == nil || up.Name != "renamed" {
		t.Fatalf("update %+v %v", up, err)
	}
	if _, err := r.s.UpdateStorage(ctx, st.ID, BackupStorageInput{Name: "local", Kind: KindLocal, Path: dir}); fieldOf(err) != "name" {
		t.Fatalf("duplicate name: %v", err)
	}
	name, err := r.s.DeleteStorage(ctx, st.ID)
	if err != nil || name != "renamed" {
		t.Fatalf("delete %q %v", name, err)
	}
	if _, err := r.s.Storage(ctx, st.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("storage kept: %v", err)
	}
}

func TestSetViewAndUpdate(t *testing.T) {
	r := pathRig(t)
	ctx := t.Context()
	if d := runView(db.BackupRun{DurationMs: 1500}).Duration; d != 1.5 {
		t.Fatalf("duration %v", d)
	}
	if _, err := r.run("backup", nil); err != nil {
		t.Fatal(err)
	}
	v, err := r.s.Set(ctx, r.set)
	if err != nil || len(v.Spec.Sources) != 1 || v.LastRun == nil {
		t.Fatalf("view %+v %v", v, err)
	}
	in := BackupSetInput{Name: "set", Spec: v.Spec}
	up, err := r.s.UpdateSet(ctx, r.set, in)
	if err != nil || up == nil || !up.Enabled {
		t.Fatalf("an update without the flag changed an enabled set: %+v %v", up, err)
	}
	if _, err := r.s.SetEnabled(ctx, r.set, false); err != nil {
		t.Fatal(err)
	}
	up, err = r.s.UpdateSet(ctx, r.set, in)
	if err != nil || up == nil || up.Enabled {
		t.Fatalf("an update without the flag changed a disabled set: %+v %v", up, err)
	}
	name, err := r.s.DeleteSet(ctx, r.set)
	if err != nil || name != "set" {
		t.Fatalf("delete %q %v", name, err)
	}
}

func TestNextRunFollowsTheLastRun(t *testing.T) {
	r := pathRig(t)
	ctx := t.Context()
	old := time.Now().Add(-5 * time.Hour).UTC()
	if _, err := r.s.deps.Store.DB.ExecContext(ctx, "UPDATE backup_sets SET created_at = ? WHERE id = ?", old, r.set); err != nil {
		t.Fatal(err)
	}
	r.newRun("backup")
	row, err := r.s.setRow(ctx, r.set)
	if err != nil {
		t.Fatal(err)
	}
	next, err := r.s.nextRun(ctx, row, BackupSetSpec{Schedule: "@hourly"})
	if err != nil {
		t.Fatal(err)
	}
	if !next.After(time.Now()) {
		t.Fatalf("next run %v is in the past, the set would run on every tick", next)
	}
}

func TestKeysStateAndSafetyBlock(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	if s.KeysState(ctx).Stale {
		t.Fatal("nothing to export yet")
	}
	if _, err := s.safetyPassword(ctx); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(s.safetyPath(), "config")
	if err := os.MkdirAll(s.safetyPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !s.KeysState(ctx).Stale {
		t.Fatal("a safety repository was never exported")
	}
	raw, _, err := s.KeysFile(ctx)
	if err != nil || !strings.Contains(string(raw), "RESTIC_REPOSITORY='"+s.safetyPath()+"'") {
		t.Fatalf("no safety block: %q %v", raw, err)
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(config, past, past); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkKeysExported(ctx); err != nil {
		t.Fatal(err)
	}
	if s.KeysState(ctx).Stale {
		t.Fatal("exported after the repository appeared")
	}
}

func TestWalgSSHPort(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	for port, want := range map[int]string{0: "SSH_PORT=22", 2222: "SSH_PORT=2222"} {
		st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "s" + itoa(port), Kind: KindSFTP, Host: "backup.example.com", Port: port, User: "u", Path: "/srv/backups"})
		if err != nil {
			t.Fatal(err)
		}
		w, err := s.WalgStorage(ctx, st.ID, "pitr")
		if err != nil || !slices.Contains(w.Env, want) {
			t.Fatalf("port %d: %+v %v", port, w, err)
		}
	}
}

func TestRunAndWaitDrainsLongLogs(t *testing.T) {
	r, runner, ctx := newRunnerRig(t)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := runner.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	r.update(func(sp *BackupSetSpec) { sp.PreCommand = "seq 1 1200" })
	var out strings.Builder
	if err := r.s.RunAndWait(ctx, r.set, "test", &syncWriter{w: &out}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Applying retention") {
		t.Fatalf("output stopped early, %d bytes", out.Len())
	}
	cancel()
	runner.Wait()
}

func TestKeysExportWithUnreadableSet(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "l", Kind: KindLocal, Path: filepath.Join(t.TempDir(), "repo")})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"good", "broken"} {
		if _, err := s.CreateSet(ctx, BackupSetInput{Name: name, Spec: BackupSetSpec{Sources: []BackupSource{{Kind: SourcePanel}}, Storages: []string{st.ID}, Keep: BackupKeep{Daily: 1}}}); err != nil {
			t.Fatal(err)
		}
	}
	export := func(step string, wantComplete bool) string {
		t.Helper()
		if _, err := s.ExportKeys(ctx); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		raw, complete, err := s.KeysFile(ctx)
		if err != nil || complete != wantComplete {
			t.Fatalf("%s: complete %v, want %v (%v)", step, complete, wantComplete, err)
		}
		return string(raw)
	}
	var spec string
	if err := s.deps.Store.DB.QueryRowContext(ctx, "SELECT spec FROM backup_sets WHERE name = 'broken'").Scan(&spec); err != nil {
		t.Fatal(err)
	}
	if _, err := s.deps.Store.DB.ExecContext(ctx, "UPDATE backup_sets SET spec = '{' WHERE name = 'broken'"); err != nil {
		t.Fatal(err)
	}
	raw := export("one unreadable", false)
	if strings.Count(raw, "RESTIC_REPOSITORY=") != 1 || !strings.Contains(raw, "# set: broken · its settings could not be read") {
		t.Fatalf("one unreadable:\n%s", raw)
	}
	if ks := s.KeysState(ctx); !ks.Stale || ks.ExportedAt != nil {
		t.Fatalf("an export that missed a set must not count as done: %+v", ks)
	}

	if _, err := s.deps.Store.DB.ExecContext(ctx, "UPDATE backup_sets SET spec = ? WHERE name = 'broken'", spec); err != nil {
		t.Fatal(err)
	}
	raw = export("both readable", true)
	if ks := s.KeysState(ctx); strings.Count(raw, "RESTIC_REPOSITORY=") != 2 || ks.Stale || ks.ExportedAt == nil {
		t.Fatalf("both readable: %+v\n%s", ks, raw)
	}

	if _, err := s.deps.Store.DB.ExecContext(ctx, "ALTER TABLE backup_storages RENAME TO backup_storages_off"); err != nil {
		t.Fatal(err)
	}
	if !s.KeysState(ctx).Stale {
		t.Fatal("a failed read must show the keys as stale")
	}
}

func TestCanceledPauseKeepsTheRecordTrue(t *testing.T) {
	r := newResticRig(t, []BackupSource{{Kind: SourceVolume, Runtime: "docker", Volume: "data", Pause: true}}, BackupKeep{Daily: 1})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fv := &fakeVolumes{root: t.TempDir(), fail: map[string]error{"pause:c2": context.Canceled}}
	fv.onAction = func(id, action string) {
		if id == "c1" && action == "pause" {
			cancel()
		}
	}
	r.s.deps.Containers = fv
	unpause, warns := r.s.pause(ctx, &testLog{}, []string{"c1", "c2"})
	if len(warns) != 1 {
		t.Fatalf("warnings %v", warns)
	}
	if ids, err := r.s.pausedIDs(t.Context()); err != nil || !slices.Equal(ids, []string{"c1"}) {
		t.Fatalf("after a canceled pause the record holds %v %v, want only the paused one", ids, err)
	}
	unpause()
	if ids, err := r.s.pausedIDs(t.Context()); err != nil || len(ids) != 0 {
		t.Fatalf("after unpause: %v %v", ids, err)
	}
}

func TestVolumeRestoreKeepsTheKeyAndSkipsPlantedLinks(t *testing.T) {
	r, fv, m, it, tgt := volumeRig(t)
	dir := fv.vols[0].Mountpoint
	outside := t.TempDir()
	r.s.deps.MasterKey = filepath.Join(dir, "etc", "master.key")
	put(t, dir, map[string]string{"etc/master.key": "KEY", "old": "x"})
	if err := os.Symlink(outside, filepath.Join(dir, "sub")); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(r.ctl, "tree"), map[string]string{"sub/new": "y", "top": "z", "etc/master.key": "OLD", "etc/other": "o"})
	for round := range 2 {
		if _, _, err := r.s.restoreVolume(t.Context(), &testLog{t: t}, tgt, "0123456789abcdef", it, m, nil); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		if b, err := os.ReadFile(r.s.deps.MasterKey); err != nil || string(b) != "KEY" {
			t.Fatalf("round %d: live master key %q %v", round, b, err)
		}
		if entries, _ := os.ReadDir(outside); len(entries) != 0 {
			t.Fatalf("round %d: wrote through the planted link: %v", round, entries)
		}
		if fi, err := os.Lstat(filepath.Join(dir, "sub")); err != nil || !fi.IsDir() {
			t.Fatalf("round %d: sub is not a folder: %v", round, err)
		}
		for name, want := range map[string]string{"sub/new": "y", "top": "z", "etc/other": "o"} {
			if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != want {
				t.Fatalf("round %d: %s = %q %v", round, name, b, err)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "old")); err == nil {
			t.Fatalf("round %d: old file survived", round)
		}
		if err := os.RemoveAll(filepath.Join(dir, "sub")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "sub")); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStagedVolumeRestore(t *testing.T) {
	saved := stableDir
	stableDir = func(*unix.Stat_t) bool { return true }
	t.Cleanup(func() { stableDir = saved })
	r, fv, m, it, tgt := volumeRig(t)
	dir := fv.vols[0].Mountpoint
	outside := t.TempDir()
	r.s.deps.MasterKey = filepath.Join(dir, "etc", "master.key")
	put(t, dir, map[string]string{"etc/master.key": "KEY", "old": "x", "top/inner": "dir"})
	if err := os.Symlink(outside, filepath.Join(dir, "sub")); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(r.ctl, "tree"), map[string]string{"sub/new": "y", "top": "z", "etc/master.key": "OLD", "etc/other": "o"})
	staged := func() []string {
		left, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), ".ingrest-restore-*"))
		return left
	}

	put(t, r.ctl, map[string]string{"restore_fail": ""})
	_, _, err := r.s.restoreVolume(t.Context(), &testLog{t: t}, tgt, "0123456789abcdef", it, m, nil)
	if !errors.Is(err, errUnchanged) {
		t.Fatalf("failed restic restore: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "old")); err != nil || string(b) != "x" {
		t.Fatalf("a failed restore touched the volume: %q %v", b, err)
	}
	if left := staged(); len(left) != 0 {
		t.Fatalf("staging folder left: %v", left)
	}

	if err := os.Remove(filepath.Join(r.ctl, "restore_fail")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.s.restoreVolume(t.Context(), &testLog{t: t}, tgt, "0123456789abcdef", it, m, nil); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"etc/master.key": "KEY", "etc/other": "o", "sub/new": "y", "top": "z"} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != want {
			t.Fatalf("%s = %q %v", name, b, err)
		}
	}
	if fi, err := os.Lstat(filepath.Join(dir, "sub")); err != nil || !fi.IsDir() {
		t.Fatalf("sub is not a folder: %v", err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("wrote through the planted link: %v", entries)
	}
	if _, err := os.Stat(filepath.Join(dir, "old")); err == nil {
		t.Fatal("old file survived")
	}
	if left := staged(); len(left) != 0 {
		t.Fatalf("staging folder left: %v", left)
	}
}

func TestRestoreStagesAreRefusedOrSwept(t *testing.T) {
	saved := stableDir
	stableDir = func(*unix.Stat_t) bool { return true }
	t.Cleanup(func() { stableDir = saved })
	r, fv, m, it, tgt := volumeRig(t)
	dir := fv.vols[0].Mountpoint
	parent := filepath.Dir(dir)
	put(t, filepath.Join(r.ctl, "tree"), map[string]string{"new": "y"})
	staged := func() []string {
		left, _ := filepath.Glob(filepath.Join(parent, stagePrefix+"*"))
		return left
	}
	tracked := func() []string {
		list, err := r.s.stages(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	restore := func() error {
		_, _, err := r.s.restoreVolume(t.Context(), &testLog{t: t}, tgt, "0123456789abcdef", it, m, nil)
		return err
	}

	put(t, dir, map[string]string{"old": "x", "disk/data": "d"})
	info := filepath.Join(t.TempDir(), "mountinfo")
	line := "1 0 8:1 / / rw - ext4 /dev/sda1 rw\n2 1 8:2 / " + filepath.Join(dir, "disk") + " rw - ext4 /dev/sdb1 rw\n"
	if err := os.WriteFile(info, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	prev := mounts.MountinfoPath
	mounts.MountinfoPath = info
	err := restore()
	mounts.MountinfoPath = prev
	if !errors.Is(err, errUnchanged) || !strings.Contains(err.Error(), "holds other mounts") {
		t.Fatalf("restore over a nested mount: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "disk", "data")); string(b) != "d" {
		t.Fatalf("the nested mount was touched: %q", b)
	}
	if len(staged()) != 0 || len(tracked()) != 0 {
		t.Fatalf("stage after a refused restore: %v %v", staged(), tracked())
	}

	if os.Geteuid() != 0 {
		ro := filepath.Join(dir, "ro")
		put(t, ro, map[string]string{"f": "x"})
		if err := os.Chmod(ro, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(ro, 0o755) })
		err := restore()
		if err == nil || errors.Is(err, errUnchanged) {
			t.Fatalf("failed clear: %v", err)
		}
		if len(staged()) != 0 || len(tracked()) != 0 {
			t.Fatalf("stage after a failed clear: %v %v", staged(), tracked())
		}
		if err := os.Chmod(ro, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if err := restore(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "new")); string(b) != "y" {
		t.Fatalf("restored = %q", b)
	}
	if len(staged()) != 0 || len(tracked()) != 0 {
		t.Fatalf("stage after a restore: %v %v", staged(), tracked())
	}

	free := r.s.free
	r.s.free = func(string) (int64, error) { return stageHeadroom - 1, nil }
	dumps, stages := r.calls("dump --archive tar"), r.calls("restore 0123456789abcdef:")
	put(t, dir, map[string]string{"late": "z"})
	err = restore()
	r.s.free = free
	if err != nil {
		t.Fatalf("restore without room for a copy: %v", err)
	}
	if r.calls("restore 0123456789abcdef:") != stages || r.calls("dump --archive tar") != dumps+1 {
		t.Fatalf("restore without room for a copy staged it: %d %d", r.calls("restore 0123456789abcdef:")-stages, r.calls("dump --archive tar")-dumps)
	}
	if _, err := os.Stat(filepath.Join(dir, "late")); err == nil {
		t.Fatal("in-place restore kept a file added after the snapshot")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "new")); string(b) != "y" {
		t.Fatalf("in-place restore = %q", b)
	}

	room := r.s.room
	r.s.free = func(string) (int64, error) { return 0, nil }
	r.s.room = func(int) (int64, bool) { return -1 << 40, true }
	put(t, dir, map[string]string{"late": "z"})
	err = restore()
	if !errors.Is(err, errUnchanged) || !strings.Contains(err.Error(), "free up space") {
		t.Fatalf("restore into a full disk: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "late")); string(b) != "z" {
		t.Fatal("a refused restore cleared the folder")
	}
	r.s.room = func(int) (int64, bool) { return 0, true }
	if err := restore(); err != nil {
		t.Fatalf("the space of the current files was not counted: %v", err)
	}
	r.s.free, r.s.room = free, room

	stale := filepath.Join(parent, stagePrefix+"stale1")
	put(t, stale, map[string]string{"a/b": "x"})
	for _, p := range []string{stale, "/etc", filepath.Join(parent, stagePrefix+"gone")} {
		if err := r.s.noteStage(t.Context(), p, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.s.FailStale(t.Context()); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(parent, stagePrefix+"live1")
	put(t, live, map[string]string{"f": "x"})
	if err := r.s.noteStage(t.Context(), live, true); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); !slices.Equal(tracked(), []string{live}) && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(live, "f")); err != nil {
		t.Fatalf("the sweep removed a stage made after the start: %v", err)
	}
	if err := r.s.noteStage(t.Context(), live, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale stage not swept: %v", err)
	}
	if _, err := os.Stat("/etc"); err != nil {
		t.Fatal(err)
	}
	if len(tracked()) != 0 {
		t.Fatalf("tracked after the sweep: %v", tracked())
	}
}
