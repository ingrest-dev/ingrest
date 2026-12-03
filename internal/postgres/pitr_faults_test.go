package postgres

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/crash"
	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func (r *swapRig) lastBackup(t *testing.T, sealed []byte) {
	t.Helper()
	if _, err := r.st.DB.ExecContext(t.Context(), "UPDATE pg_pitr SET key = ?, last_backup_at = ?", sealed, store.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentDeletesKeepEveryKey(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	sealed, err := r.box.Seal([]byte("hexkey"), "pg-pitr:pg1")
	if err != nil {
		t.Fatal(err)
	}
	r.lastBackup(t, sealed)
	const deletes = 12
	var wg sync.WaitGroup
	for range deletes {
		wg.Go(func() {
			if err := r.svc.keepPitrKey(context.Background(), r.row); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	list, err := tombstones(t.Context(), r.st.Q)
	if err != nil || len(list) != deletes {
		t.Fatalf("%d tombstones, %v", len(list), err)
	}
}

func TestUnreadableTombstonesAreNotOverwritten(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	r.lastBackup(t, []byte("k"))
	bad := db.SetSettingParams{Key: tombstoneKey, Value: "{broken", UpdatedAt: store.Now()}
	if err := r.st.Q.SetSetting(t.Context(), bad); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.keepPitrKey(t.Context(), r.row); err == nil {
		t.Fatal("a broken list was replaced")
	}
	if _, err := r.svc.PitrKeys(t.Context()); err == nil {
		t.Fatal("export hides a broken list")
	}
	if raw, _ := r.st.Q.GetSetting(t.Context(), tombstoneKey); raw != "{broken" {
		t.Fatalf("list changed: %s", raw)
	}
}

func (r *swapRig) newCopy(t *testing.T) string {
	t.Helper()
	body := "#!/bin/sh\n[ \"$1\" = backup-list ] && echo '[{\"backup_name\":\"a\",\"finish_time\":\"2020-01-01T00:00:00Z\"}]'\nexit 0\n"
	if err := os.WriteFile(r.bin, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	p, _, err := r.svc.PreparePitrRestore(t.Context(), "pg1", PgPitrRestoreInput{Mode: "new", Name: "copy"})
	if err != nil {
		t.Fatal(err)
	}
	return p.Target
}

func TestFailedNewRestoreLeavesNoInstance(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spoil func(r *swapRig)
	}{
		{"wal-g", func(r *swapRig) {
			r.svc.walgOf = func(context.Context, db.PgInstance, db.PgPitr, Logger) (*walg, *WalgStorage, error) {
				return nil, nil, errors.New("no space for wal-g")
			}
		}},
		{"storage", func(r *swapRig) {
			if err := os.WriteFile(r.bin, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
				r.t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSwapRig(t, 18)
			r.pitr(t)
			target := r.newCopy(t)
			tc.spoil(r)
			err := r.svc.RunPitrRestore(t.Context(), nopLog{}, PitrRestoreParams{Source: "pg1", Target: target, Mode: "new"})
			if err == nil {
				t.Fatal("restore succeeded")
			}
			if _, err := r.st.Q.GetPgInstance(t.Context(), target); err == nil {
				t.Fatal("the instance of a failed restore stays")
			}
		})
	}
}

func TestInPlaceRestoreRefusesWithoutFlushOnRunningServer(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	if _, err := r.st.DB.ExecContext(t.Context(), "UPDATE pg_pitr SET enabled = 1, applied_enabled = 1, applied_storage = storage_id"); err != nil {
		t.Fatal(err)
	}
	if err := r.restoreInPlace(); err == nil || !strings.Contains(err.Error(), "could not be archived") {
		t.Fatalf("running server: %v", err)
	}
	if r.running() == "" {
		t.Fatal("the server was stopped")
	}
	r.docker.boxes[ContainerName("x")].running = false
	if err := r.svc.flushWAL(t.Context(), nopLog{}, r.row); !errors.Is(err, errServerDown) {
		t.Fatalf("stopped server: %v", err)
	}
}

func TestRestoreNeedsSpaceBeforeStopping(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	body := "#!/bin/sh\n[ \"$1\" = backup-list ] && echo '[{\"backup_name\":\"a\",\"finish_time\":\"2020-01-01T00:00:00Z\",\"uncompressed_size\":1125899906842624}]'\nexit 0\n"
	if err := os.WriteFile(r.bin, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r.restoreInPlace(); err == nil || !strings.Contains(err.Error(), "MB free") {
		t.Fatal(err)
	}
	if r.running() == "" {
		t.Fatal("the server was stopped")
	}
}

func TestWALFollowsAppliedStorage(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	var used string
	r.svc.walgOf = func(_ context.Context, _ db.PgInstance, p db.PgPitr, _ Logger) (*walg, *WalgStorage, error) {
		used = p.StorageID
		return &walg{}, &WalgStorage{}, nil
	}
	if _, err := r.st.DB.ExecContext(t.Context(), "UPDATE pg_pitr SET storage_id = 'new', applied_storage = 'old', applied_enabled = 1, enabled = 1"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.instanceWalg(t.Context(), "pg1", nil); err != nil || used != "old" {
		t.Fatalf("%q %v", used, err)
	}
	if _, err := r.st.DB.ExecContext(t.Context(), "UPDATE pg_pitr SET applied_storage = 'new'"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.instanceWalg(t.Context(), "pg1", nil); err != nil || used != "new" {
		t.Fatalf("%q %v", used, err)
	}
}

func TestInterruptedDatabaseSwapReopens(t *testing.T) {
	r := newSwapRig(t, 17)
	if err := r.svc.saveIntent(t.Context(), "pg1", &pgIntent{Op: opDbSwap, Database: "shop"}); err != nil {
		t.Fatal(err)
	}
	r.reload()
	before := r.running()
	calls := []string{}
	down := true
	r.svc.reopenDB = func(_ context.Context, _ db.PgInstance, target string) error {
		calls = append(calls, target)
		if down {
			return errors.New("server is down")
		}
		return nil
	}
	got, err := r.svc.settle(t.Context(), nopLog{}, r.row)
	if err != nil || got.Intent == "" {
		t.Fatalf("server down must not block: %v, intent %q", err, got.Intent)
	}
	r.reload()
	if r.row.Intent == "" || r.running() != before {
		t.Fatalf("intent %q, container %q", r.row.Intent, r.running())
	}
	r.svc.retryDbSwap(t.Context(), r.row)
	r.reload()
	if r.row.Intent == "" {
		t.Fatal("intent cleared while the database stays refused")
	}
	down = false
	r.svc.retryDbSwap(t.Context(), r.row)
	r.reload()
	if r.row.Intent != "" || len(calls) != 3 || calls[2] != "shop" {
		t.Fatalf("intent %q, calls %v", r.row.Intent, calls)
	}
}

func TestQueueRefusesFIFO(t *testing.T) {
	dir := t.TempDir()
	s := newPitrService(t, dir)
	pitr, err := s.ensurePitrDir("a")
	if err != nil {
		t.Fatal(err)
	}
	wal := "000000010000000000000005"
	if err := syscall.Mkfifo(filepath.Join(pitr, queueDir, wal), 0o600); err != nil {
		t.Fatal(err)
	}
	q, err := s.queue("a")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = q.Close() }()
	done := make(chan error, 1)
	go func() { done <- s.pushWAL(context.Background(), &walg{bin: "/bin/true"}, q, wal) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a FIFO blocks the queue")
	}
}

func TestSweepRemovesLeftWALCopies(t *testing.T) {
	r := newSwapRig(t, 17)
	tmp := filepath.Join(r.dir, "data", "postgres", "tmp")
	for _, d := range []string{"push-1", "fetch-2", "keep"} {
		if err := os.MkdirAll(filepath.Join(tmp, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	r.svc.sweepDumpFiles(t.Context())
	entries, err := os.ReadDir(tmp)
	if err != nil || len(entries) != 1 || entries[0].Name() != "keep" {
		t.Fatalf("%v %v", entries, err)
	}
}

func TestWALTimelineIgnoresOtherFiles(t *testing.T) {
	dir := t.TempDir()
	if walTimeline(dir) != 0 {
		t.Fatal("no pg_wal")
	}
	wal := filepath.Join(dir, "pg_wal")
	if err := os.Mkdir(wal, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"000000010000000000000004", "0000000A0000000000000001", "0000000B.history", "0000000C0000000000000001.partial", "0000000D0000000000000001.00000028.backup"} {
		if err := os.WriteFile(filepath.Join(wal, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := walTimeline(dir); got != 10 {
		t.Fatalf("timeline %d", got)
	}
}

func TestRestoreFollowsLiveTimeline(t *testing.T) {
	for _, tc := range []struct {
		name    string
		segment string
		asOf    bool
		want    string
	}{
		{"rolled back to timeline 1", "000000010000000000000007", false, "recovery_target_timeline = '1'"},
		{"after an earlier restore", "000000030000000000000007", false, "recovery_target_timeline = '3'"},
		{"no WAL in the source", "", false, "recovery_target_timeline = 'latest'"},
		{"storage view older than the live timeline", "000000030000000000000007", true, "recovery_target_timeline = 'latest'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSwapRig(t, 17)
			r.pitr(t)
			r.svc.replayEnd = func(context.Context, *client.Client, db.PgInstance) (time.Time, error) {
				return time.Time{}, errors.New("no transaction was replayed")
			}
			r.svc.viewOf = func(ctx context.Context, row db.PgInstance, p db.PgPitr, _ time.Time, log Logger) (*walg, *WalgStorage, error) {
				w, st, err := r.svc.walgOf(ctx, row, p, log)
				if err != nil {
					return nil, nil, err
				}
				view := *st
				view.Stop = func() {}
				return w, &view, nil
			}
			vol := r.docker.volumes[ContainerName("x")].dir
			if tc.segment != "" {
				if err := os.MkdirAll(filepath.Join(vol, "pg_wal"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(vol, "pg_wal", tc.segment), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			params := PitrRestoreParams{Source: "pg1", Target: "pg1", Mode: "inplace"}
			if tc.asOf {
				at := time.Now().Add(-time.Hour).UTC()
				params.At = &at
			}
			if err := r.svc.RunPitrRestore(t.Context(), nopLog{}, params); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(vol, "postgresql.auto.conf"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), tc.want) {
				t.Fatalf("missing %q in:\n%s", tc.want, raw)
			}
		})
	}
}

func TestRecreateKeepsContainerWhenPullFails(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	cli, err := r.svc.client(t.Context(), r.row)
	if err != nil {
		t.Fatal(err)
	}
	r.docker.inject("image")
	err = r.svc.recreate(t.Context(), cli, r.row, nopLog{})
	r.docker.inject()
	if err == nil {
		t.Fatal("recreate reported success")
	}
	if r.running() == "" {
		t.Fatal("the running container was removed before the image was there")
	}
}

func TestRollbackAbandonsUpgradePeriod(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	before := time.Now().UTC().Truncate(time.Second)
	if err := r.upgrade(); err != nil {
		t.Fatal(err)
	}
	r.reload()
	if err := r.rollback(); err != nil {
		t.Fatal(err)
	}
	p, err := r.svc.pitrRow(t.Context(), "pg1")
	if err != nil {
		t.Fatal(err)
	}
	ranges := parseRanges(p.Abandoned)
	if len(ranges) != 1 || ranges[0].From.Before(before) || ranges[0].To.Before(ranges[0].From) {
		t.Fatalf("abandoned %v", ranges)
	}
	inside := ranges[0].From.Add(time.Nanosecond)
	if checkAbandoned(p.Abandoned, &inside) == nil {
		t.Fatal("a time inside the rolled back upgrade was accepted")
	}
	r.reload()
	if r.row.PrevAt != "" || r.row.PrevVolume != "" {
		t.Fatalf("previous stays: %+v", r.row)
	}
}

func TestRollbackWithoutPitrRecordsNothing(t *testing.T) {
	r := newSwapRig(t, 17)
	if err := r.upgrade(); err != nil {
		t.Fatal(err)
	}
	r.reload()
	if err := r.rollback(); err != nil {
		t.Fatal(err)
	}
}

func TestStatusDoesNotClearPreviousVolume(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	if err := r.st.Q.SetPgPitrPrevious(t.Context(), db.SetPgPitrPreviousParams{Previous: "gone", InstanceID: "pg1"}); err != nil {
		t.Fatal(err)
	}
	st, err := r.svc.Pitr(t.Context(), "pg1")
	if err != nil {
		t.Fatal(err)
	}
	if st.Previous != "" {
		t.Fatalf("a missing volume is shown: %q", st.Previous)
	}
	p, err := r.svc.pitrRow(t.Context(), "pg1")
	if err != nil {
		t.Fatal(err)
	}
	if p.Previous != "gone" {
		t.Fatal("a read changed the row")
	}
	if err := r.svc.DeletePitrPrevious(t.Context(), "pg1"); err != nil {
		t.Fatalf("delete of a missing volume: %v", err)
	}
}

func TestMissingContainerComesBack(t *testing.T) {
	for _, action := range []string{actionRepair, "start"} {
		t.Run(action, func(t *testing.T) {
			r := newSwapRig(t, 17)
			r.docker.mu.Lock()
			delete(r.docker.boxes, ContainerName("x"))
			r.docker.mu.Unlock()
			if err := r.svc.RunAction(t.Context(), nopLog{}, ActionParams{ID: "pg1", Action: action}); err != nil {
				t.Fatal(err)
			}
			if r.running() == "" {
				t.Fatal("no container after the action")
			}
		})
	}
}

func TestRestoreRefusesGapInArchive(t *testing.T) {
	const archived = "000000010000000000000007"
	for _, tc := range []struct {
		name   string
		wal    string
		at     *time.Time
		failed bool
	}{
		{"stopped before the archived segment", "000000020000000000000005", nil, true},
		{"stopped at its start", "000000020000000000000007", nil, true},
		{"reached the end", "000000020000000000000008", nil, false},
		{"a chosen time stops earlier", "000000020000000000000005", new(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSwapRig(t, 17)
			r.pitr(t)
			vol := r.docker.volumes[ContainerName("x")].dir
			status := filepath.Join(vol, "pg_wal", "archive_status")
			if err := os.MkdirAll(status, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{archived + ".done", "000000010000000000000009.ready", "00000002.history.done"} {
				if err := os.WriteFile(filepath.Join(status, name), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before := r.running()
			r.svc.currentWAL = func(context.Context, *client.Client, db.PgInstance) (string, error) { return tc.wal, nil }
			err := r.svc.RunPitrRestore(t.Context(), nopLog{}, PitrRestoreParams{Source: "pg1", Target: "pg1", Mode: "inplace", Time: tc.at})
			if tc.failed != (err != nil) {
				t.Fatalf("failed %v: %v", tc.failed, err)
			}
			if tc.failed {
				if !strings.Contains(err.Error(), "missing") {
					t.Fatalf("error: %v", err)
				}
				r.reload()
				if r.row.Intent != "" || r.running() != before {
					t.Fatalf("not rolled back: intent %q, running %q", r.row.Intent, r.running())
				}
			}
		})
	}
}

func TestRepairRequeuedAfterAFailedSubmit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		kind    string
		breakIt func(r *swapRig)
	}{
		{"server missing", JobAction, func(r *swapRig) { delete(r.docker.boxes, ContainerName("x")) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSwapRig(t, 17)
			ctx := t.Context()
			r.svc.deps.Drift = drift.New()
			runner := jobs.NewRunner(r.st, events.NewBroker(), 1)
			runner.Register(jobs.Kind{Name: JobAction, Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
			runner.Register(jobs.Kind{Name: JobPooler, Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
			r.svc.runner = runner
			r.docker.mu.Lock()
			tc.breakIt(r)
			r.docker.mu.Unlock()
			queued := func() int {
				rows, err := r.st.Q.ListJobsByStatus(ctx, string(jobs.StatusQueued))
				if err != nil {
					t.Fatal(err)
				}
				n := 0
				for _, j := range rows {
					if j.Kind == tc.kind {
						n++
					}
				}
				return n
			}
			if _, err := r.st.DB.ExecContext(ctx, `CREATE TRIGGER no_jobs BEFORE INSERT ON jobs BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
				t.Fatal(err)
			}
			if err := r.svc.checkDrift(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := r.st.DB.ExecContext(ctx, `DROP TRIGGER no_jobs`); err != nil {
				t.Fatal(err)
			}
			if n := queued(); n != 0 {
				t.Fatalf("queued %d with inserts failing", n)
			}
			if err := r.svc.checkDrift(ctx); err != nil {
				t.Fatal(err)
			}
			if n := queued(); n != 1 {
				t.Fatalf("the next drift pass queued %d repairs, want 1", n)
			}
			if err := r.svc.checkDrift(ctx); err != nil {
				t.Fatal(err)
			}
			if n := queued(); n != 1 {
				t.Fatalf("a third pass queued %d repairs, want still 1", n)
			}
		})
	}
}

func TestPendingSwitchFollowsAppliedStorage(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	pitrRow(t, r, 1, 1)
	ctx := t.Context()
	r.svc.now = func() time.Time { return time.Now().Add(48 * time.Hour) }
	runner := jobs.NewRunner(r.st, events.NewBroker(), 1)
	r.svc.runner = runner
	runner.Register(jobs.Kind{Name: JobPitrBackup, Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
	var used []string
	r.svc.walgOf = func(_ context.Context, _ db.PgInstance, p db.PgPitr, _ Logger) (*walg, *WalgStorage, error) {
		used = append(used, p.StorageID)
		return &walg{bin: r.bin}, &WalgStorage{Name: p.StorageID}, nil
	}
	r.svc.deps.Storage = func(_ context.Context, id, _ string) (*WalgStorage, error) {
		used = append(used, id)
		return &WalgStorage{Name: id}, nil
	}
	only := func(step, want string) {
		t.Helper()
		if len(used) == 0 {
			t.Fatalf("%s: no storage used", step)
		}
		for _, u := range used {
			if u != want {
				t.Fatalf("%s: used %v, want only %s", step, used, want)
			}
		}
		used = nil
	}
	queued := func() int {
		t.Helper()
		list, err := r.st.Q.ListJobsByStatus(ctx, string(jobs.StatusQueued))
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	schedule := func() {
		t.Helper()
		rows, err := r.st.Q.ListPgPitr(ctx, store.LocalNode)
		if err != nil {
			t.Fatal(err)
		}
		r.svc.pitr.pending = map[string]time.Time{}
		r.svc.schedulePitr(ctx, rows)
	}
	health := func() string {
		t.Helper()
		p, err := r.st.Q.GetPgPitr(ctx, "pg1")
		if err != nil {
			t.Fatal(err)
		}
		return pitrHealth(p, nil, nil, time.Now(), time.Now())
	}

	if _, err := r.st.DB.ExecContext(ctx, "UPDATE pg_pitr SET storage_id = 'new'"); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.RunPitrBackup(ctx, nopLog{}, PitrBackupParams{ID: "pg1"}); err == nil || len(used) != 0 {
		t.Fatalf("backup during a pending switch: %v %v", err, used)
	}
	if schedule(); queued() != 0 {
		t.Fatal("scheduled a backup during a pending switch")
	}
	if !strings.Contains(health(), "not applied") {
		t.Fatalf("health %q", health())
	}
	if _, err := r.svc.Pitr(ctx, "pg1"); err != nil {
		t.Fatal(err)
	}
	only("view", "st")
	if err := r.svc.RunPitrRestore(ctx, nopLog{}, PitrRestoreParams{Source: "pg1", Target: "pg1", Mode: "inplace", AcceptGap: true}); err != nil {
		t.Fatal(err)
	}
	only("restore", "st")

	if err := r.st.Q.SetPgPitrApplied(ctx, db.SetPgPitrAppliedParams{AppliedEnabled: 1, AppliedStorage: "new", InstanceID: "pg1"}); err != nil {
		t.Fatal(err)
	}
	if health() != "" {
		t.Fatalf("health after the apply %q", health())
	}
	if schedule(); queued() != 1 {
		t.Fatal("no backup after the apply")
	}
	if _, err := r.svc.Pitr(ctx, "pg1"); err != nil {
		t.Fatal(err)
	}
	only("view after the apply", "new")
	_ = r.svc.RunPitrBackup(ctx, nopLog{}, PitrBackupParams{ID: "pg1"})
	only("backup after the apply", "new")
}

func TestKeysNameTheStorageHoldingTheChain(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	pitrRow(t, r, 1, 1)
	ctx := t.Context()
	row := func() db.PgPitr {
		t.Helper()
		p, err := r.st.Q.GetPgPitr(ctx, "pg1")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	exec := func(q string) {
		t.Helper()
		if _, err := r.st.DB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	sealed, err := r.box.Seal([]byte("key"), "pg-pitr:pg1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.DB.ExecContext(ctx, "UPDATE pg_pitr SET key = ?", sealed); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE pg_pitr SET storage_id = 'new', last_backup_at = CURRENT_TIMESTAMP")
	keys, err := r.svc.PitrKeys(ctx)
	if err != nil || len(keys) != 1 || keys[0].StorageID != "st" || keys[0].Requested != "new" {
		t.Fatalf("pending switch: %+v %v", keys, err)
	}
	exec("UPDATE pg_pitr SET enabled = 0")
	if err := r.svc.markApplied(ctx, row()); err != nil {
		t.Fatal(err)
	}
	if p := row(); p.AppliedEnabled != 0 || p.AppliedStorage != "st" {
		t.Fatalf("disable with another storage: %+v", p)
	}
	if err := r.svc.keepPitrKey(ctx, r.row); err != nil {
		t.Fatal(err)
	}
	list, err := tombstones(ctx, r.st.Q)
	if err != nil || len(list) != 1 || list[0].StorageID != "st" {
		t.Fatalf("tombstone %+v %v", list, err)
	}
	stamp := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := r.st.DB.ExecContext(ctx, "UPDATE pg_pitr SET updated_at = ?", stamp); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.markApplied(ctx, row()); err != nil {
		t.Fatal(err)
	}
	if p := row(); !p.UpdatedAt.Equal(stamp) {
		t.Fatalf("a repeated disable on the same storage marked the keys changed: %v", p.UpdatedAt)
	}
	exec("UPDATE pg_pitr SET enabled = 1")
	if err := r.svc.markApplied(ctx, row()); err != nil {
		t.Fatal(err)
	}
	if p := row(); p.AppliedEnabled != 1 || p.AppliedStorage != "new" || !p.UpdatedAt.After(stamp) {
		t.Fatalf("enable on the new storage: %+v", p)
	}
	keys, err = r.svc.PitrKeys(ctx)
	if err != nil || len(keys) == 0 || keys[0].Deleted || keys[0].StorageID != "new" || !keys[0].UpdatedAt.After(stamp) {
		t.Fatalf("keys after the applied switch: %+v %v", keys, err)
	}
}

func TestHandoverCountsArchivingServer(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	for _, tc := range []struct {
		enabled, applied int
		want             bool
	}{{0, 0, false}, {0, 1, true}, {1, 0, true}, {1, 1, true}} {
		if _, err := r.st.DB.ExecContext(t.Context(), "UPDATE pg_pitr SET enabled = ?, applied_enabled = ?", tc.enabled, tc.applied); err != nil {
			t.Fatal(err)
		}
		list, err := r.svc.Handover(t.Context())
		if err != nil || len(list) != 1 || list[0].Pitr != tc.want {
			t.Fatalf("enabled %d applied %d: %+v %v", tc.enabled, tc.applied, list, err)
		}
	}
}

func TestDataFilesStayInsideTheVolume(t *testing.T) {
	dir := t.TempDir()
	vol := filepath.Join(dir, "vol")
	data := filepath.Join(vol, pgdataRel(17))
	if err := os.MkdirAll(filepath.Join(data, "global"), 0o700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(dir, "secret.pem")
	if err := os.WriteFile(secret, []byte("PRIVATE KEY 17"), 0o600); err != nil {
		t.Fatal(err)
	}
	version := filepath.Join(data, "PG_VERSION")
	control := filepath.Join(data, "global", "pg_control")
	read := func(step string) error {
		t.Helper()
		done := make(chan error, 2)
		go func() {
			_, err := dataMajor(vol, 17)
			done <- err
			_, _, err = readControl(vol, filepath.Join(pgdataRel(17), "global", "pg_control"))
			done <- err
		}()
		var errs []error
		for range 2 {
			select {
			case err := <-done:
				errs = append(errs, err)
			case <-time.After(5 * time.Second):
				t.Fatalf("%s: read hangs", step)
			}
		}
		for _, err := range errs {
			if err != nil && strings.Contains(err.Error(), "PRIVATE") {
				t.Fatalf("%s: file content in the error: %v", step, err)
			}
		}
		return errors.Join(errs...)
	}
	for _, p := range []string{version, control} {
		if err := os.Symlink(secret, p); err != nil {
			t.Fatal(err)
		}
	}
	if read("link out") == nil {
		t.Fatal("link out: read through a link that leaves the volume")
	}
	for _, p := range []string{version, control} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if read("fifo") == nil {
		t.Fatal("fifo: read a pipe")
	}
	for _, p := range []string{version, control} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(version, []byte("PRIVATE KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := dataMajor(vol, 17); err == nil || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatalf("garbage: %v", err)
	}
	if err := os.WriteFile(version, []byte("17\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(control, make([]byte, 64), 0o600); err != nil {
		t.Fatal(err)
	}
	if m, err := dataMajor(vol, 17); err != nil || m != 17 {
		t.Fatalf("cluster: %d %v", m, err)
	}
	if _, _, err := readControl(vol, filepath.Join(pgdataRel(17), "global", "pg_control")); err != nil {
		t.Fatalf("control: %v", err)
	}
}

func TestQueuePanicIsContained(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	dir, err := r.svc.ensurePitrDir("pg1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, queueDir, "000000010000000000000005.push"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	reported := make(chan string, 1)
	crash.SetSink(func(e crash.Event) { reported <- e.Source })
	t.Cleanup(func() { crash.SetSink(nil) })
	r.svc.walgOf = func(context.Context, db.PgInstance, db.PgPitr, Logger) (*walg, *WalgStorage, error) {
		panic("injected")
	}
	r.svc.pollQueues(t.Context(), map[string]bool{"pg1": true})
	select {
	case src := <-reported:
		if src != "postgres.walg_queue" {
			t.Fatalf("reported by %s", src)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no crash report")
	}
	st := r.svc.rpc()
	for range 100 {
		st.mu.Lock()
		busy := st.busy["pg1"]
		st.mu.Unlock()
		if !busy {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the queue stays busy after a panic")
}

func TestPitrDirBelongsToRoot(t *testing.T) {
	dir := t.TempDir()
	s := newPitrService(t, dir)
	owners := map[string]int{}
	s.chownDir = func(p string, uid, _ int) error {
		owners[p] = uid
		return nil
	}
	s.chownFile = func(f *os.File, uid, _ int) error {
		owners[filepath.Base(f.Name())] = uid
		return nil
	}
	pitr, err := s.ensurePitrDir("a")
	if err != nil {
		t.Fatal(err)
	}
	if uid, ok := owners[pitr]; !ok || uid != 0 || owners[queueDir] != pgUID {
		t.Fatalf("owners %v", owners)
	}
	if fi, err := os.Stat(pitr); err != nil || fi.Mode().Perm() != 0o711 {
		t.Fatalf("pitr dir mode %v %v", fi.Mode(), err)
	}

	outside := t.TempDir()
	q := filepath.Join(pitr, queueDir)
	if err := os.RemoveAll(q); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, q); err != nil {
		t.Fatal(err)
	}
	w := newQueueWatch(make(chan struct{}, 1))
	if w == nil {
		t.Skip("no inotify")
	}
	defer w.close()
	w.sync([]string{"a"}, s.pitrDir)
	if _, ok := w.wds["a"]; ok {
		t.Fatal("watching a queue link")
	}
}

func TestStalledPushFreesTheQueue(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	pitrRow(t, r, 1, 1)
	bin := filepath.Join(r.dir, "stall-walg")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.svc.walgOf = func(context.Context, db.PgInstance, db.PgPitr, Logger) (*walg, *WalgStorage, error) {
		return &walg{bin: bin}, &WalgStorage{}, nil
	}
	r.svc.rpcWait = 300 * time.Millisecond
	dir, err := r.svc.ensurePitrDir("pg1")
	if err != nil {
		t.Fatal(err)
	}
	wal := "000000010000000000000005"
	q := filepath.Join(dir, queueDir)
	for _, name := range []string{wal, wal + ".push"} {
		if err := os.WriteFile(filepath.Join(q, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	r.svc.serveQueue(t.Context(), "pg1", nil, []rpcRequest{{name: wal, op: "push"}})
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("a stalled push held the queue for %s", took)
	}
	if _, err := os.Stat(filepath.Join(q, wal+".err")); err != nil {
		t.Fatal("no error answer for the stalled push")
	}
}

func TestWALTailStaysInsideTheVolume(t *testing.T) {
	dir := t.TempDir()
	vol, outside := filepath.Join(dir, "vol"), filepath.Join(dir, "outside")
	for _, d := range []string{filepath.Join(vol, "18"), filepath.Join(outside, "pg_wal")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(vol, "18", "docker")); err != nil {
		t.Fatal(err)
	}
	if _, err := openVolumeDir(vol, "18/docker"); err == nil {
		t.Fatal("followed a link out of the volume")
	}
	if _, err := openVolumeDir(vol, filepath.Join("18/docker", "pg_wal")); err == nil {
		t.Fatal("followed a link out of the volume to pg_wal")
	}
	root, err := openVolumeDir(vol, "")
	if err != nil {
		t.Fatal(err)
	}
	_ = root.Close()
}
