package postgres

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func rpcRig(t *testing.T, walgBody string) (*Service, func(args ...string) (string, int), string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "wal-g")
	if err := os.WriteFile(bin, []byte(walgBody), 0o700); err != nil {
		t.Fatal(err)
	}
	s := newPitrService(t, dir)
	s.fetchBackoff = time.Millisecond
	pitr, err := s.ensurePitrDir("inst")
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "walg.sh")
	body := strings.ReplaceAll(rpcScript, pitrMount+"/"+queueDir, filepath.Join(pitr, queueDir))
	if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.serveFetch("inst", &walg{bin: bin, env: []string{"PATH=" + os.Getenv("PATH"), "CTL=" + dir}}))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		for ctx.Err() == nil {
			s.pollQueues(ctx, map[string]bool{"inst": true})
			time.Sleep(5 * time.Millisecond)
		}
	}()
	run := func(args ...string) (string, int) {
		out, err := exec.CommandContext(ctx, "sh", append([]string{script}, args...)...).CombinedOutput()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return string(out), exit.ExitCode()
		}
		return string(out), 0
	}
	return s, run, dir
}

func TestFetchFailureAbortsRecovery(t *testing.T) {
	const segment = "000000010000000000000007"
	cases := []struct {
		name string
		body string
		want int
		logs string
	}{
		{"not found", "echo \"ERROR: 2026/10/23 19:17:34.073225 Archive '$2' does not exist.\" >&2; exit 1", 1, "does not exist"},
		{"network", "echo 'ERROR: 2026/10/23 19:17:34.073225 RequestError: send request failed' >&2; exit 1", 126, "send request failed"},
		{"credentials", "echo 'ERROR: 2026/10/23 19:17:34.073225 AccessDenied' >&2; exit 1", 126, "AccessDenied"},
		{"bad key", "echo 'crash' >&2; exit 2", 126, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, run, dir := rpcRig(t, "#!/bin/sh\n"+tc.body+"\n")
			out, code := run("fetch", filepath.Join(dir, "got"), segment)
			if code != tc.want || !strings.Contains(out, tc.logs) {
				t.Fatalf("exit %d, %q", code, out)
			}
		})
	}
}

func TestFetchRetriesTransientFailure(t *testing.T) {
	const segment = "000000010000000000000007"
	_, run, dir := rpcRig(t, `#!/bin/sh
n=$(cat "$CTL/n" 2>/dev/null || echo 0)
echo $((n+1)) > "$CTL/n"
if [ "$n" -lt 2 ]; then echo 'ERROR: 2026/10/23 19:17:34.073225 503 Slow Down' >&2; exit 1; fi
echo data > "$3"
`)
	if out, code := run("fetch", filepath.Join(dir, "got"), segment); code != 0 {
		t.Fatalf("exit %d, %q", code, out)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "got")); string(raw) != "data\n" {
		t.Fatalf("got %q", raw)
	}
}

func TestPushFailureKeepsExitOne(t *testing.T) {
	const segment = "000000010000000000000007"
	_, run, dir := rpcRig(t, "#!/bin/sh\nexit 1\n")
	wal := filepath.Join(dir, segment)
	if err := os.WriteFile(wal, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, code := run("push", wal, segment); code != 1 {
		t.Fatalf("exit %d", code)
	}
}

func pitrRow(t *testing.T, r *swapRig, enabled, applied int64) {
	t.Helper()
	now := store.Now()
	if err := r.st.Q.UpsertPgPitr(t.Context(), db.UpsertPgPitrParams{InstanceID: "pg1", StorageID: "st", Enabled: enabled, Schedule: "@daily", KeepFull: 1, Key: []byte("k"), CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := r.st.Q.SetPgPitrApplied(t.Context(), db.SetPgPitrAppliedParams{AppliedEnabled: applied, AppliedStorage: "st", InstanceID: "pg1"}); err != nil {
		t.Fatal(err)
	}
}

func TestSetPitrRetriesFailedApply(t *testing.T) {
	r := newSwapRig(t, 17)
	r.svc.deps.Storage = func(context.Context, string, string) (*WalgStorage, error) { return &WalgStorage{Name: "s"}, nil }
	ctx := t.Context()
	in := func(on bool, st string) PgPitrInput {
		return PgPitrInput{Enabled: on, Storage: st, Schedule: "@daily", KeepFull: 1}
	}
	steps := []struct {
		name    string
		input   PgPitrInput
		applied bool
		want    bool
	}{
		{"enable", in(true, "a"), false, true},
		{"retry after failure", in(true, "a"), true, true},
		{"nothing to do", in(true, "a"), false, false},
		{"schedule only", PgPitrInput{Enabled: true, Storage: "a", Schedule: "@weekly", KeepFull: 1}, false, false},
		{"new storage", in(true, "b"), true, true},
		{"disable", in(false, "b"), false, true},
		{"retry the disable", in(false, "b"), true, true},
		{"off stays off", in(false, "b"), false, false},
	}
	for _, step := range steps {
		got, err := r.svc.SetPitr(ctx, "pg1", step.input)
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if got != step.want {
			t.Fatalf("%s: apply = %v", step.name, got)
		}
		if step.applied {
			p, err := r.svc.pitrRow(ctx, "pg1")
			if err != nil {
				t.Fatal(err)
			}
			if err := r.svc.markApplied(ctx, p); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestFailedApplyIsRecorded(t *testing.T) {
	r := newSwapRig(t, 17)
	pitrRow(t, r, 1, 0)
	r.svc.walgOf = func(context.Context, db.PgInstance, db.PgPitr, Logger) (*walg, *WalgStorage, error) {
		return nil, nil, errors.New("storage unreachable")
	}
	if err := r.svc.RunPitrApply(t.Context(), nopLog{}, "pg1"); err == nil {
		t.Fatal("no error")
	}
	p, err := r.st.Q.GetPgPitr(t.Context(), "pg1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.LastError, "storage unreachable") || p.AppliedEnabled != 0 {
		t.Fatalf("row = %+v", p)
	}
}

func TestPitrMismatch(t *testing.T) {
	ours := "sh " + pitrMount + "/" + walgScript + " push %p %f"
	cases := []struct {
		name    string
		enabled bool
		a       *PgArchiver
		want    bool
	}{
		{"unknown", true, nil, false},
		{"on and ours", true, &PgArchiver{Mode: "on", Command: ours}, false},
		{"requested on, server off", true, &PgArchiver{Mode: "off"}, true},
		{"requested on, foreign command", true, &PgArchiver{Mode: "on", Command: "cp"}, true},
		{"requested off, server pushes", false, &PgArchiver{Mode: "on", Command: ours}, true},
		{"requested off, own archiving", false, &PgArchiver{Mode: "on", Command: "cp"}, false},
		{"off", false, &PgArchiver{Mode: "off"}, false},
	}
	for _, tc := range cases {
		if got := pitrMismatch(tc.enabled, tc.a) != ""; got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

func TestRecoveryResets(t *testing.T) {
	if slices.Contains(recoveryResets(false), "archive_mode") {
		t.Fatal("archiving reset while it stays on")
	}
	got := recoveryResets(true)
	for _, want := range []string{"archive_mode", "archive_command", "archive_timeout", "restore_command"} {
		if !slices.Contains(got, want) {
			t.Fatalf("missing %s", want)
		}
	}
}

func TestPitrRestoreTurnsArchivingOffWhenDisabled(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	var resets []string
	r.svc.recovered = func(_ context.Context, _ *client.Client, _ db.PgInstance, _ Logger, got []string) error {
		resets = got
		raw, err := os.ReadFile(filepath.Join(r.docker.volumes[ContainerName("x")].dir, "postgresql.auto.conf"))
		if err != nil {
			return err
		}
		if !strings.Contains(string(raw), "archive_mode = 'off'") {
			t.Errorf("auto.conf: %s", raw)
		}
		return nil
	}
	if err := r.restoreInPlace(); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(resets, "archive_command") {
		t.Fatalf("resets %v", resets)
	}
}

func TestPickBackup(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 10, d, 0, 0, 0, 0, time.UTC) }
	at := func(d int) *time.Time { v := day(d); return &v }
	list := []walgBackup{{Name: "a", Finish: day(2), PgVersion: 170002}, {Name: "b", Finish: day(5), PgVersion: 180001}}
	cases := []struct {
		name  string
		at    *time.Time
		major int
		mode  string
		want  string
		bad   string
	}{
		{"latest on 18", nil, 18, "inplace", "b", ""},
		{"latest after rollback", nil, 17, "inplace", "a", ""},
		{"old time in place", at(3), 18, "inplace", "", "new instance"},
		{"old time as new", at(3), 18, "new", "a", ""},
		{"current time", at(6), 18, "inplace", "b", ""},
		{"no backup of this major", nil, 16, "inplace", "", "no base backups of PostgreSQL 16"},
		{"before the first", at(1), 18, "new", "", "oldest"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, err := pickBackup(list, tc.at, tc.major, tc.mode, nil)
			if tc.bad != "" {
				if err == nil || !strings.Contains(err.Error(), tc.bad) {
					t.Fatalf("got %v, %v", b, err)
				}
				return
			}
			if err != nil || b.Name != tc.want {
				t.Fatalf("got %v, %v", b, err)
			}
		})
	}
	if len(sameMajor(list, 17)) != 1 || backupMajor(walgBackup{}, 17) != 17 {
		t.Fatal("major of a backup")
	}
}

func TestPickBackupSkipsAbandonedBranch(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 10, d, 0, 0, 0, 0, time.UTC) }
	at := func(d int) *time.Time { v := day(d); return &v }
	list := []walgBackup{{Name: "old", Finish: day(2)}, {Name: "branch", Finish: day(5)}, {Name: "after", Finish: day(8)}}
	abandoned := []pitrRange{{From: day(3), To: day(6)}}
	for _, tc := range []struct {
		name string
		list []walgBackup
		at   *time.Time
		want string
	}{
		{"latest", list, nil, "after"},
		{"latest without the backup after the restore", list[:2], nil, "old"},
		{"time after the restore", list[:2], at(7), "old"},
		{"time before the branch", list, at(3), "old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := pickBackup(tc.list, tc.at, 17, "inplace", abandoned)
			if err != nil || b.Name != tc.want {
				t.Fatalf("got %v, %v", b, err)
			}
		})
	}
	if _, err := pickBackup(list[1:2], nil, 17, "inplace", abandoned); err == nil || !strings.Contains(err.Error(), "abandoned") {
		t.Fatalf("only a backup of the branch: %v", err)
	}
	onEdges := []pitrRange{{From: day(2), To: day(5)}}
	if got := outsideRanges(list, onEdges); len(got) != 2 || got[1].Name != "after" {
		t.Fatalf("range edges: %v", got)
	}
}

func TestPrepareRestoreOfDroppedMajor(t *testing.T) {
	r := newSwapRig(t, 18)
	r.pitr(t)
	body := `#!/bin/sh
[ "$1" = backup-list ] && echo '[{"backup_name":"a","finish_time":"2020-01-01T00:00:00Z","pg_version":170002}]'
exit 0
`
	if err := os.WriteFile(r.bin, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, _, err := r.svc.PreparePitrRestore(t.Context(), "pg1", PgPitrRestoreInput{Mode: "inplace", Time: &at}); err == nil || !strings.Contains(err.Error(), "new instance") {
		t.Fatalf("in place: %v", err)
	}
	if _, _, err := r.svc.PreparePitrRestore(t.Context(), "pg1", PgPitrRestoreInput{Mode: "new", Name: "copy", Time: &at}); err == nil || !strings.Contains(err.Error(), "not supported any more") {
		t.Fatalf("new: %v", err)
	}
	rows, err := r.st.Q.ListPgInstances(t.Context(), store.LocalNode)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows %d %v", len(rows), err)
	}
	if err := r.st.Q.SetPgPrevious(t.Context(), db.SetPgPreviousParams{PrevMajor: 17, PrevImage: "postgres:17.1", PrevVolume: prevVolume("x", 17), PrevAt: "2020-06-01T00:00:00Z", UpdatedAt: store.Now(), ID: "pg1"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.svc.PreparePitrRestore(t.Context(), "pg1", PgPitrRestoreInput{Mode: "new", Name: "copy", Time: &at}); err != nil {
		t.Fatalf("new with the kept 17 image: %v", err)
	}
	rows, err = r.st.Q.ListPgInstances(t.Context(), store.LocalNode)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows %d %v", len(rows), err)
	}
	for _, cp := range rows {
		if cp.Name == "copy" && (cp.Major != 17 || cp.Image != "postgres:17.1") {
			t.Fatalf("copy %d %s", cp.Major, cp.Image)
		}
	}
}

func TestPrepareRestoreOnDroppedMajorKeepsImage(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	body := `#!/bin/sh
[ "$1" = backup-list ] && echo '[{"backup_name":"a","finish_time":"2020-01-01T00:00:00Z","pg_version":170002}]'
exit 0
`
	if err := os.WriteFile(r.bin, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC)
	p, _, err := r.svc.PreparePitrRestore(t.Context(), "pg1", PgPitrRestoreInput{Mode: "new", Name: "copy", Time: &at})
	if err != nil {
		t.Fatal(err)
	}
	row, err := r.st.Q.GetPgInstance(t.Context(), p.Target)
	if err != nil {
		t.Fatal(err)
	}
	if row.Major != 17 || row.Image != r.row.Image {
		t.Fatalf("row %d %s, want 17 %s", row.Major, row.Image, r.row.Image)
	}
}

func TestAbandonedHistoryIsRefused(t *testing.T) {
	base := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	r := newSwapRig(t, 17)
	r.pitr(t)
	r.svc.now = func() time.Time { return base.Add(2 * time.Hour) }
	if err := r.svc.RunPitrRestore(t.Context(), nopLog{}, PitrRestoreParams{Source: "pg1", Target: "pg1", Mode: "inplace", Time: &base}); err != nil {
		t.Fatal(err)
	}
	p, err := r.st.Q.GetPgPitr(t.Context(), "pg1")
	if err != nil {
		t.Fatal(err)
	}
	inside := base.Add(time.Hour)
	if err := checkAbandoned(p.Abandoned, &inside); err == nil {
		t.Fatal("abandoned time accepted")
	}
	for _, at := range []*time.Time{nil, &base} {
		if err := checkAbandoned(p.Abandoned, at); err != nil {
			t.Fatal(err)
		}
	}
	after := base.Add(3 * time.Hour)
	if err := checkAbandoned(p.Abandoned, &after); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.RunPitrRestore(t.Context(), nopLog{}, PitrRestoreParams{Source: "pg1", Target: "pg1", Mode: "inplace", Time: &inside}); err == nil {
		t.Fatal("restore into abandoned history ran")
	}
}

func TestGapCheck(t *testing.T) {
	at := time.Now()
	stuck := errors.New("x is not archived yet")
	down := errors.Join(errServerDown, errors.New("refused"))
	cases := []struct {
		name    string
		inplace bool
		at      *time.Time
		accept  bool
		err     error
		bad     bool
	}{
		{"archived", true, nil, false, nil, false},
		{"stuck, in place to latest", true, nil, false, stuck, true},
		{"stuck, accepted", true, nil, true, stuck, false},
		{"stuck, time target", true, &at, false, stuck, false},
		{"stuck, new instance", false, nil, false, stuck, false},
		{"server down", true, nil, false, down, false},
	}
	for _, tc := range cases {
		if err := gapCheck(nopLog{}, tc.inplace, tc.at, tc.accept, tc.err); (err != nil) != tc.bad {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestNextPitrBackupUsesLocalTime(t *testing.T) {
	loc := time.FixedZone("MSK", 3*3600)
	old := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = old })
	s := NewService(Deps{})
	created := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	next, err := s.nextPitrBackup(db.PgPitr{Schedule: "0 3 * * *", CreatedAt: created})
	if err != nil {
		t.Fatal(err)
	}
	if got := next.In(loc); got.Hour() != 3 || got.Day() != 2 {
		t.Fatalf("next = %v", got)
	}
}

func TestPitrHealth(t *testing.T) {
	now := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	next := now.Add(time.Hour)
	earlier, later := now.Add(-time.Hour), now.Add(-time.Minute)
	ours := pitrMount + "/" + walgScript
	on := &PgArchiver{Mode: "on", Command: ours}
	good := db.PgPitr{Enabled: 1, AppliedEnabled: 1}
	cases := []struct {
		name  string
		p     db.PgPitr
		a     *PgArchiver
		panel *PgArchiveStat
		next  time.Time
		want  string
	}{
		{"healthy", good, on, nil, next, ""},
		{"disabled", db.PgPitr{}, &PgArchiver{Mode: "off"}, nil, next, ""},
		{"not applied", db.PgPitr{Enabled: 1}, on, nil, next, "not on"},
		{"upload error", good, on, &PgArchiveStat{Error: "403"}, next, "403"},
		{"archiver failing", good, &PgArchiver{Mode: "on", Command: ours, FailedAt: &later, LastAt: &earlier}, nil, next, "fails"},
		{"archiver recovered", good, &PgArchiver{Mode: "on", Command: ours, FailedAt: &earlier, LastAt: &later}, nil, next, ""},
		{"base backup error", db.PgPitr{Enabled: 1, AppliedEnabled: 1, LastError: "no space"}, on, nil, next, "no space"},
		{"overdue", good, on, nil, now.Add(-pitrOverdue - time.Minute), "overdue"},
		{"server off", good, &PgArchiver{Mode: "off"}, nil, next, "archive_mode"},
	}
	for _, tc := range cases {
		got := pitrHealth(tc.p, tc.a, tc.panel, now, tc.next)
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
}

func TestFailedBaseBackupWaitsBeforeRetry(t *testing.T) {
	r := newSwapRig(t, 17)
	pitrRow(t, r, 1, 1)
	var mu sync.Mutex
	clock := time.Now().Add(48 * time.Hour)
	r.svc.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clock
	}
	advance := func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(d)
	}
	runner := jobs.NewRunner(r.st, events.NewBroker(), 1)
	r.svc.runner = runner
	runner.Register(jobs.Kind{Name: JobPitrBackup, Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
	r.svc.walgOf = func(context.Context, db.PgInstance, db.PgPitr, Logger) (*walg, *WalgStorage, error) {
		return nil, nil, errors.New("storage down")
	}
	submitted := func() int {
		rows, err := r.st.Q.ListJobsByStatus(t.Context(), string(jobs.StatusQueued))
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	rows, err := r.st.Q.ListPgPitr(t.Context(), store.LocalNode)
	if err != nil {
		t.Fatal(err)
	}
	r.svc.schedulePitr(t.Context(), rows)
	if submitted() != 1 {
		t.Fatalf("queued %d", submitted())
	}
	if err := r.svc.RunPitrBackup(t.Context(), nopLog{}, PitrBackupParams{ID: "pg1"}); err == nil {
		t.Fatal("no error")
	}
	advance(30 * time.Second)
	r.svc.schedulePitr(t.Context(), rows)
	if submitted() != 1 {
		t.Fatalf("resubmitted at once: %d", submitted())
	}
	advance(pitrRetry)
	r.svc.schedulePitr(t.Context(), rows)
	if submitted() != 2 {
		t.Fatalf("no retry after the pause: %d", submitted())
	}
}

func TestScheduleWaitsForRunningJob(t *testing.T) {
	r := newSwapRig(t, 17)
	pitrRow(t, r, 1, 1)
	r.svc.now = func() time.Time { return time.Now().Add(48 * time.Hour) }
	runner := jobs.NewRunner(r.st, events.NewBroker(), 1)
	r.svc.runner = runner
	runner.Register(jobs.Kind{Name: JobPitrBackup, Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
	release, ok := runner.TryHold("pg:pg1")
	if !ok {
		t.Fatal("hold")
	}
	rows, err := r.st.Q.ListPgPitr(t.Context(), store.LocalNode)
	if err != nil {
		t.Fatal(err)
	}
	count := func() int {
		list, err := r.st.Q.ListJobsByStatus(t.Context(), string(jobs.StatusQueued))
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	r.svc.schedulePitr(t.Context(), rows)
	if count() != 0 {
		t.Fatalf("queued behind a running job: %d", count())
	}
	release()
	r.svc.schedulePitr(t.Context(), rows)
	if count() != 1 {
		t.Fatalf("no backup after the job: %d", count())
	}
}

func TestScheduleSkipsUnappliedPitr(t *testing.T) {
	r := newSwapRig(t, 17)
	pitrRow(t, r, 1, 0)
	r.svc.now = func() time.Time { return time.Now().Add(48 * time.Hour) }
	runner := jobs.NewRunner(r.st, events.NewBroker(), 1)
	r.svc.runner = runner
	runner.Register(jobs.Kind{Name: JobPitrBackup, Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
	rows, err := r.st.Q.ListPgPitr(t.Context(), store.LocalNode)
	if err != nil {
		t.Fatal(err)
	}
	r.svc.schedulePitr(t.Context(), rows)
	queued, err := r.st.Q.ListJobsByStatus(t.Context(), string(jobs.StatusQueued))
	if err != nil || len(queued) != 0 {
		t.Fatalf("%d %v", len(queued), err)
	}
}

func TestWaitPromoted(t *testing.T) {
	const notReached = "FATAL:  recovery ended before configured recovery target was reached"
	cases := []struct {
		name  string
		state func(b *fakeBox, step int)
		probe func(step int) (bool, string, error)
		want  string
	}{
		{name: "promoted", probe: func(step int) (bool, string, error) { return step < 3, "0/1", nil }},
		{name: "wrong password does not matter", probe: func(step int) (bool, string, error) {
			if step < 2 {
				return false, "", errors.New("starting up")
			}
			return false, "0/2", nil
		}},
		{name: "crash loop", state: func(b *fakeBox, step int) { b.restarting = step > 1 }, probe: func(int) (bool, string, error) { return true, "", nil }, want: "stopped during recovery"},
		{name: "restart count", state: func(b *fakeBox, step int) { b.restarts = step }, probe: func(int) (bool, string, error) { return true, "", nil }, want: "stopped during recovery"},
		{name: "exited", state: func(b *fakeBox, step int) { b.running = step < 2 }, probe: func(int) (bool, string, error) { return true, "", nil }, want: "stopped during recovery"},
		{name: "target not reached", state: func(b *fakeBox, step int) {
			b.restarting = step > 1
			b.logs = notReached
		}, probe: func(int) (bool, string, error) { return true, "", nil }, want: "earlier time"},
		{name: "stall", probe: func(int) (bool, string, error) { return true, "0/1", nil }, want: "no progress"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newSwapRig(t, 17)
			r.svc.promoteTick = time.Millisecond
			r.svc.stall = 200 * time.Millisecond
			step := 0
			box := r.docker.boxes[ContainerName("x")]
			r.svc.probe = func(context.Context, *client.Client, db.PgInstance) (bool, string, error) {
				step++
				if tc.state != nil {
					r.docker.mu.Lock()
					tc.state(box, step)
					r.docker.mu.Unlock()
				}
				return tc.probe(step)
			}
			err := r.svc.waitPromoted(t.Context(), r.docker.cli, r.row, nopLog{})
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestPitrScheduleThatNeverRuns(t *testing.T) {
	r := newSwapRig(t, 17)
	r.svc.deps.Storage = func(context.Context, string, string) (*WalgStorage, error) { return &WalgStorage{Name: "s"}, nil }
	r.svc.deps.Drift = drift.New()
	ctx := t.Context()
	_, err := r.svc.SetPitr(ctx, "pg1", PgPitrInput{Enabled: true, Storage: "st", Schedule: "0 0 30 2 *", KeepFull: 1})
	var fe *fielderr.Error
	if !errors.As(err, &fe) || fe.Field != "schedule" {
		t.Fatalf("schedule on February 30: %v", err)
	}
	pitrRow(t, r, 1, 1)
	if _, err := r.st.DB.ExecContext(ctx, "UPDATE pg_pitr SET schedule = '0 0 30 2 *'"); err != nil {
		t.Fatal(err)
	}
	pr := &probe{s: r.svc, r: r.row}
	defer pr.close()
	r.svc.checkPitr(ctx, r.row, map[string]bool{}, pr)
	it, ok := r.svc.deps.Drift.Get("pg.pitr.pg1")
	if !ok || it.Code != "pitr_failing" || len(it.Args) < 2 || !strings.Contains(it.Args[1], "never runs") {
		t.Fatalf("drift %+v %v", it, ok)
	}
}

func TestPitrLeavesStoppedAndFencedAlone(t *testing.T) {
	r := newSwapRig(t, 17)
	r.svc.deps.Storage = func(context.Context, string, string) (*WalgStorage, error) { return &WalgStorage{Name: "s"}, nil }
	ctx := t.Context()
	r.svc.now = func() time.Time { return time.Now().Add(48 * time.Hour) }
	runner := jobs.NewRunner(r.st, events.NewBroker(), 1)
	r.svc.runner = runner
	runner.Register(jobs.Kind{Name: JobPitrBackup, Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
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
	in := func(storage, sched string) PgPitrInput {
		return PgPitrInput{Enabled: true, Storage: storage, Schedule: sched, KeepFull: 1}
	}

	r.svc.markStopped(ctx, "pg1", true)
	if _, err := r.svc.SetPitr(ctx, "pg1", in("st", "@daily")); !errors.Is(err, ErrStopped) {
		t.Fatalf("enable on a stopped instance: %v", err)
	}
	if _, err := r.svc.pitrRow(ctx, "pg1"); !errors.Is(err, ErrPitrOff) {
		t.Fatalf("settings saved for a stopped instance: %v", err)
	}
	pitrRow(t, r, 1, 1)
	if apply, err := r.svc.SetPitr(ctx, "pg1", in("st", "@hourly")); err != nil || apply {
		t.Fatalf("schedule change on a stopped instance: %v %v", apply, err)
	}
	if err := r.svc.applyPitr(ctx, nopLog{}, "pg1"); !errors.Is(err, ErrStopped) {
		t.Fatalf("apply on a stopped instance: %v", err)
	}
	if len(r.docker.removedBox) != 0 {
		t.Fatalf("apply touched a stopped instance: %v", r.docker.removedBox)
	}
	if schedule(); queued() != 0 {
		t.Fatal("base backup scheduled for a stopped instance")
	}

	r.svc.markStopped(ctx, "pg1", false)
	if err := r.svc.saveFence(ctx, "pg1", PgFence{At: time.Now(), Reason: "failover"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.SetPitr(ctx, "pg1", in("other", "@hourly")); !errors.Is(err, ErrFenced) {
		t.Fatalf("storage switch on a fenced instance: %v", err)
	}
	if schedule(); queued() != 0 {
		t.Fatal("base backup scheduled for a fenced instance")
	}
	if err := r.st.Q.DeleteSetting(ctx, fenceKey("pg1")); err != nil {
		t.Fatal(err)
	}
	if schedule(); queued() != 1 {
		t.Fatal("no base backup for a running instance")
	}
}

func TestFailedFirstBaseBackupIsRetried(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	runner := jobs.NewRunner(r.st, events.NewBroker(), 1)
	r.svc.runner = runner
	runner.Register(jobs.Kind{Name: JobPitrBackup, Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
	pitrRow(t, r, 1, 1)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := r.st.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	due := func(step string, want bool) {
		t.Helper()
		if _, err := r.st.DB.ExecContext(ctx, "DELETE FROM jobs"); err != nil {
			t.Fatal(err)
		}
		rows, err := r.st.Q.ListPgPitr(ctx, store.LocalNode)
		if err != nil {
			t.Fatal(err)
		}
		r.svc.pitr.pending = map[string]time.Time{}
		r.svc.schedulePitr(ctx, rows)
		list, err := r.st.Q.ListJobsByStatus(ctx, string(jobs.StatusQueued))
		if err != nil {
			t.Fatal(err)
		}
		if got := len(list) == 1; got != want {
			t.Fatalf("%s: backup queued %v, want %v", step, got, want)
		}
	}
	now := time.Now().UTC()
	due("applied, panel restarted before the first base backup", true)
	exec("UPDATE pg_pitr SET last_error = 'apply: base backup failed'")
	due("first base backup failed", true)
	exec("UPDATE pg_pitr SET last_backup_at = ?, last_error = '', updated_at = ?", now, now.Add(-time.Minute))
	due("base backup done", false)
	exec("UPDATE pg_pitr SET updated_at = ?", now.Add(time.Minute))
	due("settings changed after a good backup", false)
	exec("UPDATE pg_pitr SET last_error = 'storage unreachable'")
	due("backup on the new storage failed", true)
}

func TestScheduledBackupSkipsWhenTakenMeanwhile(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	pitrRow(t, r, 1, 1)
	ctx := t.Context()
	calls := 0
	r.svc.walgOf = func(context.Context, db.PgInstance, db.PgPitr, Logger) (*walg, *WalgStorage, error) {
		calls++
		return nil, nil, errors.New("injected")
	}
	if _, err := r.st.DB.ExecContext(ctx, "UPDATE pg_pitr SET last_backup_at = ?, last_error = ''", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.RunPitrBackup(ctx, nopLog{}, PitrBackupParams{ID: "pg1", Scheduled: true}); err != nil || calls != 0 {
		t.Fatalf("scheduled duplicate: %v, %d storage calls", err, calls)
	}
	if err := r.svc.RunPitrBackup(ctx, nopLog{}, PitrBackupParams{ID: "pg1"}); err == nil || calls != 1 {
		t.Fatalf("manual backup: %v, %d storage calls", err, calls)
	}
	if _, err := r.st.DB.ExecContext(ctx, "UPDATE pg_pitr SET last_backup_at = ?", time.Now().UTC().Add(-72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.RunPitrBackup(ctx, nopLog{}, PitrBackupParams{ID: "pg1", Scheduled: true}); err == nil || calls != 2 {
		t.Fatalf("due scheduled backup: %v, %d storage calls", err, calls)
	}
}

func TestScheduledBaseBackupsWaitForTheRestoreHold(t *testing.T) {
	r := newSwapRig(t, 17)
	pitrRow(t, r, 1, 1)
	clock := time.Now().Add(48 * time.Hour)
	r.svc.now = func() time.Time { return clock }
	runner := jobs.NewRunner(r.st, events.NewBroker(), 1)
	r.svc.runner = runner
	runner.Register(jobs.Kind{Name: JobPitrBackup, Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
	reached := false
	r.svc.walgOf = func(context.Context, db.PgInstance, db.PgPitr, Logger) (*walg, *WalgStorage, error) {
		reached = true
		return nil, nil, errors.New("storage down")
	}
	held := true
	r.svc.SetBackupHold(func(context.Context) bool { return held })
	submitted := func() int {
		rows, err := r.st.Q.ListJobsByStatus(t.Context(), string(jobs.StatusQueued))
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	rows, err := r.st.Q.ListPgPitr(t.Context(), store.LocalNode)
	if err != nil {
		t.Fatal(err)
	}
	r.svc.schedulePitr(t.Context(), rows)
	if submitted() != 0 {
		t.Fatalf("scheduled under the hold: %d", submitted())
	}
	if err := r.svc.RunPitrBackup(t.Context(), nopLog{}, PitrBackupParams{ID: "pg1", Scheduled: true}); err != nil || reached {
		t.Fatalf("queued scheduled base backup under the hold: %v, reached storage %v", err, reached)
	}
	if err := r.svc.RunPitrBackup(t.Context(), nopLog{}, PitrBackupParams{ID: "pg1"}); err == nil || !reached {
		t.Fatalf("manual base backup under the hold: %v, reached storage %v", err, reached)
	}
	held = false
	clock = clock.Add(pitrRetry + time.Second)
	r.svc.schedulePitr(t.Context(), rows)
	if submitted() != 1 {
		t.Fatalf("not scheduled after resume: %d", submitted())
	}
}
