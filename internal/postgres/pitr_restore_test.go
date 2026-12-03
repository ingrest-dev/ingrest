package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type restoreState struct {
	previous  string
	abandoned string
}

func (r *swapRig) restoreState() restoreState {
	r.t.Helper()
	p, err := r.st.Q.GetPgPitr(r.t.Context(), "pg1")
	if err != nil {
		r.t.Fatal(err)
	}
	return restoreState{previous: p.Previous, abandoned: p.Abandoned}
}

const clusterWalg = `#!/bin/sh
case "$1" in
backup-list) echo '[{"backup_name":"base_1","finish_time":"2020-01-01T00:00:00Z","start_time":"2020-01-01T00:00:00Z"}]' ;;
backup-fetch)
  [ -f "$0.fail" ] && exit 1
  mkdir -p "$2/base" "$2/global" "$2/pg_wal"
  printf '17\n' > "$2/PG_VERSION"
  printf base-17 > "$2/base/1"
  printf global-17 > "$2/global/1"
  printf wal-17 > "$2/pg_wal/000"
  ;;
esac
`

func (r *swapRig) restoreRig() {
	r.t.Helper()
	r.pitr(r.t)
	if err := os.WriteFile(r.bin, []byte(clusterWalg), 0o700); err != nil {
		r.t.Fatal(err)
	}
}

func (r *swapRig) overrides() int {
	st := r.svc.rpc()
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.overrides)
}

func (r *swapRig) newTarget() string {
	r.t.Helper()
	p, _, err := r.svc.PreparePitrRestore(r.t.Context(), "pg1", PgPitrRestoreInput{Mode: "new", Name: "copy"})
	if err != nil {
		r.t.Fatal(err)
	}
	return p.Target
}

func (r *swapRig) restore(ctx context.Context, mode, target string) error {
	return r.svc.RunPitrRestore(ctx, nopLog{}, PitrRestoreParams{Source: "pg1", Target: target, Mode: mode})
}

func (r *swapRig) assertNoCopy(step, target string) {
	r.t.Helper()
	if _, err := r.st.Q.GetPgInstance(r.t.Context(), target); err == nil {
		r.t.Fatalf("%s: the instance of a failed restore stays", step)
	}
	r.docker.mu.Lock()
	defer r.docker.mu.Unlock()
	if _, ok := r.docker.boxes[ContainerName("copy")]; ok {
		r.t.Fatalf("%s: container of a failed restore stays", step)
	}
	if _, ok := r.docker.volumes[ContainerName("copy")]; ok {
		r.t.Fatalf("%s: volume of a failed restore stays", step)
	}
}

func (r *swapRig) assertCopy(step, target string) {
	r.t.Helper()
	row, err := r.st.Q.GetPgInstance(r.t.Context(), target)
	if err != nil {
		r.t.Fatalf("%s: %v", step, err)
	}
	if row.Intent != "" {
		r.t.Fatalf("%s: intent left on the copy: %s", step, row.Intent)
	}
	r.docker.mu.Lock()
	defer r.docker.mu.Unlock()
	if b, ok := r.docker.boxes[ContainerName("copy")]; !ok || !b.running {
		r.t.Fatalf("%s: the copy is not running", step)
	}
}

func (r *swapRig) assertRestoreFailed(step, mode, target string, before restoreState) {
	r.t.Helper()
	r.docker.inject()
	if n := r.overrides(); n != 0 {
		r.t.Fatalf("%s: %d fetch overrides left", step, n)
	}
	r.assertHealthy(step)
	if got := r.restoreState(); got != before {
		r.t.Fatalf("%s: PITR state %+v, was %+v", step, got, before)
	}
	if mode == "new" {
		r.assertNoCopy(step, target)
	}
}

func (r *swapRig) assertRestored(step, mode, target string, before restoreState) {
	r.t.Helper()
	if n := r.overrides(); n != 0 {
		r.t.Fatalf("%s: %d fetch overrides left", step, n)
	}
	r.assertHealthy(step)
	got := r.restoreState()
	if mode == "new" {
		if got != before {
			r.t.Fatalf("%s: a restore into a new instance changed the source %+v, was %+v", step, got, before)
		}
		r.assertCopy(step, target)
		return
	}
	if got.previous == "" || got.previous == before.previous {
		r.t.Fatalf("%s: previous %q, was %q", step, got.previous, before.previous)
	}
	if _, ok := r.docker.volumes[got.previous]; !ok {
		r.t.Fatalf("%s: previous volume %s is missing", step, got.previous)
	}
	if before.previous != "" {
		if _, ok := r.docker.volumes[before.previous]; ok {
			r.t.Fatalf("%s: older previous volume %s stays", step, before.previous)
		}
	}
}

func TestPitrRestoreStepFailures(t *testing.T) {
	failWalg := func(r *swapRig) {
		if err := os.WriteFile(r.bin, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
			r.t.Fatal(err)
		}
	}
	steps := []struct {
		name  string
		modes string
		spoil func(r *swapRig)
	}{
		{"walg", "inplace new", func(r *swapRig) {
			r.svc.walgOf = func(context.Context, db.PgInstance, db.PgPitr, Logger) (*walg, *WalgStorage, error) {
				return nil, nil, errors.New("injected walg")
			}
		}},
		{"list", "inplace new", failWalg},
		{"volume", "inplace new", func(r *swapRig) { r.docker.inject("volume_create") }},
		{"stash", "inplace", func(r *swapRig) { r.moveAt = 0 }},
		{"fetch", "inplace new", func(r *swapRig) {
			if err := os.WriteFile(r.bin+".fail", nil, 0o600); err != nil {
				r.t.Fatal(err)
			}
		}},
		{"create", "inplace new", func(r *swapRig) { r.docker.failOnce("container_create") }},
		{"start", "inplace new", func(r *swapRig) { r.docker.failOnce("container_start") }},
		{"recovery", "inplace new", func(r *swapRig) { r.docker.inject("recovered") }},
		{"replayed", "inplace new", func(r *swapRig) {
			r.svc.currentWAL = func(context.Context, *client.Client, db.PgInstance) (string, error) {
				return "", errors.New("injected current wal")
			}
		}},
	}
	for _, mode := range []string{"inplace", "new"} {
		for _, st := range steps {
			if !strings.Contains(st.modes, mode) {
				continue
			}
			t.Run(mode+"/"+st.name, func(t *testing.T) {
				r := newSwapRig(t, 17)
				r.restoreRig()
				target := "pg1"
				if mode == "new" {
					target = r.newTarget()
				}
				before := r.restoreState()
				st.spoil(r)
				if err := r.restore(t.Context(), mode, target); err == nil {
					if st.name == "replayed" {
						return
					}
					t.Fatal("restore reported success")
				}
				r.assertRestoreFailed(st.name, mode, target, before)
			})
		}
	}
}

func TestPitrRestoreSequence(t *testing.T) {
	r := newSwapRig(t, 17)
	r.restoreRig()
	ctx := t.Context()
	for i, mode := range []string{"inplace", "inplace", "new", "inplace"} {
		step := fmt.Sprintf("step %d %s", i, mode)
		target := "pg1"
		if mode == "new" {
			target = r.newTarget()
		}
		before := r.restoreState()
		r.svc.now = func() time.Time { return time.Unix(int64(1000+i), 0) }
		if err := r.restore(ctx, mode, target); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		r.assertRestored(step, mode, target, before)
		if mode == "new" {
			if _, err := r.svc.Forget(ctx, target); err != nil {
				t.Fatal(err)
			}
			r.docker.mu.Lock()
			delete(r.docker.boxes, ContainerName("copy"))
			delete(r.docker.volumes, ContainerName("copy"))
			r.docker.mu.Unlock()
		}
	}
}

func TestPitrRestoreRollbackOrder(t *testing.T) {
	r := newSwapRig(t, 17)
	r.restoreRig()
	var events []string
	r.svc.viewOf = func(context.Context, db.PgInstance, db.PgPitr, time.Time, Logger) (*walg, *WalgStorage, error) {
		return &walg{bin: r.bin}, &WalgStorage{Name: "view", Stop: func() { events = append(events, "view stop") }}, nil
	}
	move := r.svc.move
	r.svc.move = func(src, dst string) error {
		events = append(events, fmt.Sprintf("move overrides=%d", r.overrides()))
		return move(src, dst)
	}
	r.svc.recovered = func(context.Context, *client.Client, db.PgInstance, Logger, []string) error {
		events = append(events, fmt.Sprintf("recovery overrides=%d", r.overrides()))
		return errors.New("injected recovered")
	}
	before := r.restoreState()
	at := time.Now().Add(-time.Minute)
	if err := r.svc.RunPitrRestore(t.Context(), nopLog{}, PitrRestoreParams{Source: "pg1", Target: "pg1", Mode: "inplace", At: &at}); err == nil {
		t.Fatal("restore reported success")
	}
	want := []string{"move overrides=0", "recovery overrides=1", "move overrides=0", "view stop"}
	if strings.Join(events, ", ") != strings.Join(want, ", ") {
		t.Fatalf("events %v, want %v", events, want)
	}
	r.assertRestoreFailed("rollback", "inplace", "pg1", before)
}

func TestPitrNewRestoreKillRecovers(t *testing.T) {
	for at := 0; ; at++ {
		r := newSwapRig(t, 17)
		r.restoreRig()
		target := r.newTarget()
		walgOf := r.svc.walgOf
		r.svc.walgOf = func(ctx context.Context, row db.PgInstance, p db.PgPitr, log Logger) (*walg, *WalgStorage, error) {
			r.step("walg")
			return walgOf(ctx, row, p, log)
		}
		r.killAt = at
		dead, err := catchKill(func() error { return r.restore(t.Context(), "new", target) })
		if !dead {
			if err != nil {
				t.Fatal(err)
			}
			if at < 2 {
				t.Fatalf("only %d steps", at)
			}
			r.assertCopy("no kill", target)
			return
		}
		step := fmt.Sprintf("kill %d", at)
		r.svc = r.service()
		if err := r.svc.RunRecover(t.Context(), nopLog{}, target); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		r.assertNoCopy(step, target)
		r.assertHealthy(step)
	}
}

func TestPitrNewRestoreRestartBeforeTheJob(t *testing.T) {
	r := newSwapRig(t, 17)
	r.restoreRig()
	target := r.newTarget()
	r.svc = r.service()
	if err := r.svc.RunRecover(t.Context(), nopLog{}, target); err != nil {
		t.Fatal(err)
	}
	r.assertNoCopy("restart", target)
	r.assertHealthy("restart")
}

type eventLog struct{ add func(string) }

func (l eventLog) Logf(format string, args ...any) { l.add(fmt.Sprintf(format, args...)) }
func (l eventLog) Write(p []byte) (int, error)     { return len(p), nil }

func TestPitrRestoreResumesPoolerBeforeBaseBackup(t *testing.T) {
	r := newSwapRig(t, 17)
	r.restoreRig()
	if _, err := r.st.DB.ExecContext(t.Context(), "UPDATE pg_pitr SET enabled = 1, applied_enabled = 1, applied_storage = storage_id"); err != nil {
		t.Fatal(err)
	}
	r.docker.boxes[ContainerName("x")].running = false
	var events []string
	add := func(e string) { events = append(events, e) }
	r.svc.poolerCmd = func(_ context.Context, _ db.PgInstance, _ time.Duration, command string) (bool, error) {
		add(command)
		return true, nil
	}
	if err := r.svc.RunPitrRestore(t.Context(), eventLog{add: add}, PitrRestoreParams{Source: "pg1", Target: "pg1", Mode: "inplace", AcceptGap: true}); err != nil {
		t.Fatal(err)
	}
	resume, backup := slices.Index(events, "RESUME"), slices.IndexFunc(events, func(e string) bool { return strings.HasPrefix(e, "Taking a base backup") })
	if resume < 0 || backup < 0 || backup < resume {
		t.Fatalf("pooler resumed at %d, base backup at %d: %q", resume, backup, events)
	}
	if n := r.overrides(); n != 0 {
		t.Fatalf("%d fetch overrides left", n)
	}
}

func TestInPlaceRestoreRechecksReplicasAndFence(t *testing.T) {
	r := newSwapRig(t, 17)
	r.restoreRig()
	ctx := t.Context()
	p, _, err := r.svc.PreparePitrRestore(ctx, "pg1", PgPitrRestoreInput{Mode: "inplace"})
	if err != nil {
		t.Fatal(err)
	}
	untouched := func(step string, err, want error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Fatalf("%s: %v", step, err)
		}
		if len(r.docker.removedBox) != 0 || r.running() == "" {
			t.Fatalf("%s: server touched", step)
		}
		r.assertHealthy(step)
	}
	if err := r.st.Q.InsertPgReplica(ctx, db.InsertPgReplicaParams{ID: "r1", InstanceID: "pg1", ReplicaInstance: "01a1ccce-7958-7e9b-b117-1728a2089d12", Label: "b", Role: "ingrest_repl_1728a2089d12", Sources: `["192.0.2.7"]`, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	untouched("replica added while queued", r.svc.RunPitrRestore(ctx, nopLog{}, *p), ErrHasReplicas)
	if _, err := r.st.DB.ExecContext(ctx, "DELETE FROM pg_replicas"); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.saveFence(ctx, "pg1", PgFence{At: time.Now(), Reason: "failover"}); err != nil {
		t.Fatal(err)
	}
	untouched("fenced while queued", r.svc.RunPitrRestore(ctx, nopLog{}, *p), ErrFenced)
}

func TestInPlaceRestoreKeepsUnarchivedWAL(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled int
		at      bool
		want    []string
	}{
		{"archiving", 1, false, []string{"000000010000000000000002", "000000010000000000000003"}},
		{"archiving off", 0, false, nil},
		{"storage view", 1, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSwapRig(t, 17)
			r.restoreRig()
			if _, err := r.st.DB.ExecContext(t.Context(), "UPDATE pg_pitr SET enabled = ?, applied_enabled = ?, applied_storage = storage_id", tc.enabled, tc.enabled); err != nil {
				t.Fatal(err)
			}
			wal := filepath.Join(r.docker.volumes[ContainerName("x")].dir, pgdataRel(17), "pg_wal")
			if err := os.MkdirAll(filepath.Join(wal, "archive_status"), 0o700); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(t.TempDir(), "secret")
			if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			for name, age := range map[string]time.Duration{
				"000000010000000000000001":         300 * time.Second,
				"000000010000000000000002":         200 * time.Second,
				"000000010000000000000003":         100 * time.Second,
				"000000010000000000000004":         time.Hour,
				"000000010000000000000003.partial": 0,
				"00000001.history":                 0,
			} {
				p := filepath.Join(wal, name)
				if err := os.WriteFile(p, []byte("wal "+name), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(p, now.Add(-age), now.Add(-age)); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(outside, filepath.Join(wal, "000000010000000000000005")); err != nil {
				t.Fatal(err)
			}
			for _, st := range []string{"000000010000000000000001.done", "000000010000000000000002.ready"} {
				if err := os.WriteFile(filepath.Join(wal, "archive_status", st), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			p := PitrRestoreParams{Source: "pg1", Target: "pg1", Mode: "inplace", AcceptGap: true}
			if tc.at {
				at := now.Add(-time.Minute)
				p.At = &at
				r.svc.viewOf = func(context.Context, db.PgInstance, db.PgPitr, time.Time, Logger) (*walg, *WalgStorage, error) {
					return &walg{bin: r.bin}, &WalgStorage{Name: "view", Stop: func() {}}, nil
				}
			}
			if err := r.svc.RunPitrRestore(t.Context(), nopLog{}, p); err != nil {
				t.Fatal(err)
			}
			r.assertHealthy(tc.name)
			entries, err := os.ReadDir(wal)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range entries {
				if segmentRe.MatchString(e.Name()) {
					got = append(got, e.Name())
					raw, err := os.ReadFile(filepath.Join(wal, e.Name()))
					if err != nil || string(raw) != "wal "+e.Name() {
						t.Fatalf("%s: %q %v", e.Name(), raw, err)
					}
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("copied %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNoBaseBackupWhileArchivingFails(t *testing.T) {
	r := newSwapRig(t, 17)
	r.restoreRig()
	if _, err := r.st.DB.ExecContext(t.Context(), "UPDATE pg_pitr SET enabled = 1, applied_enabled = 1, applied_storage = storage_id"); err != nil {
		t.Fatal(err)
	}
	var events []string
	add := func(e string) { events = append(events, e) }
	if err := r.svc.RunPitrRestore(t.Context(), eventLog{add: add}, PitrRestoreParams{Source: "pg1", Target: "pg1", Mode: "inplace", AcceptGap: true}); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(events, func(e string) bool { return strings.HasPrefix(e, "Taking a base backup") }) {
		t.Fatalf("base backup while archiving fails: %q", events)
	}
	r.assertHealthy("restore")
}

func TestLatestRestoreMarksHistoryAfterReplayEnd(t *testing.T) {
	r := newSwapRig(t, 17)
	r.restoreRig()
	replayed := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	r.svc.replayEnd = func(context.Context, *client.Client, db.PgInstance) (time.Time, error) { return replayed, nil }
	if err := r.restore(t.Context(), "inplace", "pg1"); err != nil {
		t.Fatal(err)
	}
	ranges := parseRanges(r.restoreState().abandoned)
	if len(ranges) != 1 || !ranges[0].From.Equal(replayed) {
		t.Fatalf("abandoned %+v, want from the end of replay %s", ranges, replayed)
	}
	r.svc.replayEnd = func(context.Context, *client.Client, db.PgInstance) (time.Time, error) {
		return time.Time{}, errors.New("no transaction was replayed")
	}
	if err := r.restore(t.Context(), "inplace", "pg1"); err != nil {
		t.Fatal(err)
	}
	if got := parseRanges(r.restoreState().abandoned); len(got) != 1 {
		t.Fatalf("unknown replay end marked history: %+v", got)
	}
}

func TestFailedNewRestoreKeepsRowWhenVolumeStays(t *testing.T) {
	r := newSwapRig(t, 17)
	r.restoreRig()
	target := r.newTarget()
	r.docker.inject("recovered", "volume_remove")
	if err := r.restore(t.Context(), "new", target); err == nil {
		t.Fatal("restore reported success")
	}
	row, err := r.st.Q.GetPgInstance(t.Context(), target)
	if err != nil {
		t.Fatalf("row forgotten while its volume stays: %v", err)
	}
	if !strings.Contains(row.Intent, opPitrNew) {
		t.Fatalf("intent %q", row.Intent)
	}
	r.docker.inject()
	if err := r.svc.RunRecover(t.Context(), nopLog{}, target); err != nil {
		t.Fatal(err)
	}
	r.assertNoCopy("recovery", target)
	r.assertHealthy("recovery")
}
