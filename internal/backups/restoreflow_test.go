package backups

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type panelRestoreRig struct {
	s        *Service
	keys     string
	set      string
	etc      string
	certs    string
	password string
}

func newPanelRestoreRig(t *testing.T, before ...func(*Service)) *panelRestoreRig {
	t.Helper()
	bin := os.Getenv("INGREST_TEST_RESTIC")
	if bin == "" {
		t.Skip("set INGREST_TEST_RESTIC to a restic 0.19 binary")
	}
	s := newTestService(t)
	ctx := t.Context()
	if err := os.MkdirAll(s.deps.Tools.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bin, s.deps.Tools.Path(Restic)); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	r := &panelRestoreRig{s: s, etc: filepath.Join(root, "etc"), certs: filepath.Join(root, "edge", "certs")}
	writeTree(t, root, map[string]string{"etc/config.yaml": "listen: :1\nentry_path: /backupentry\nallow_ips: [192.0.2.0/24]\ntls:\n  cert: /b/cert.pem\n  key: /b/key.pem\n", "etc/master.key": "backup key", "edge/certs/a.pem": "a"})
	s.deps.Panel = []string{r.etc, r.certs}
	s.deps.ConfigPath = filepath.Join(r.etc, "config.yaml")
	s.deps.MasterKey = filepath.Join(r.etc, "master.key")
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "local", Kind: KindLocal, Path: filepath.Join(root, "repo")})
	if err != nil {
		t.Fatal(err)
	}
	set, err := s.CreateSet(ctx, BackupSetInput{Name: "panel", Spec: BackupSetSpec{Sources: []BackupSource{{Kind: SourcePanel}}, Storages: []string{st.ID}, Keep: BackupKeep{Daily: 7}}})
	if err != nil {
		t.Fatal(err)
	}
	r.set = set.ID
	id := uuid.Must(uuid.NewV7()).String()
	if err := s.deps.Store.Q.InsertBackupRun(ctx, db.InsertBackupRunParams{ID: id, SetID: set.ID, Kind: "backup", Trigger: "manual", Status: "running", StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	for _, f := range before {
		f(s)
	}
	l := &testLog{t: t}
	if err := s.Handle(ctx, l, RunParams{Run: id, Set: set.ID}); err != nil {
		t.Fatalf("backup: %v\n%s", err, strings.Join(l.lines, "\n"))
	}
	keys, _, err := s.KeysFile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.keys = string(keys)
	row, _ := s.setRow(ctx, set.ID)
	r.password, _ = s.setPassword(row)
	return r
}

func TestInspectPanelRestore(t *testing.T) {
	r := newPanelRestoreRig(t)
	ctx := t.Context()
	srcs, err := r.s.InspectPanelRestore(ctx, r.keys, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(srcs) != 1 || srcs[0].Problem != "" || srcs[0].SetID != r.set || srcs[0].Set != "panel" || len(srcs[0].Snapshots) != 1 || !srcs[0].Snapshots[0].Panel {
		t.Fatalf("sources %+v", srcs)
	}
	wrong := strings.Replace(r.keys, r.password, "not-the-password", 1)
	if srcs, err = r.s.InspectPanelRestore(ctx, wrong, ""); err != nil || len(srcs) != 1 || !strings.Contains(srcs[0].Problem, "wrong password") {
		t.Fatalf("wrong password %+v %v", srcs, err)
	}
	extra := r.keys + "\n# set: other · storage: far (s3)\nRESTIC_REPOSITORY='s3:https://s3.example.com/b/" + uuid.Must(uuid.NewV7()).String() + "'\nRESTIC_PASSWORD='x'\n" +
		"\n# set: gone · storage: disk (local)\nRESTIC_REPOSITORY='/nonexistent/" + uuid.Must(uuid.NewV7()).String() + "'\nRESTIC_PASSWORD='x'\n"
	srcs, err = r.s.InspectPanelRestore(ctx, extra, "")
	if err != nil || len(srcs) != 3 {
		t.Fatalf("sources %+v %v", srcs, err)
	}
	if !srcs[1].NeedsAccess || srcs[1].Snapshots == nil || !strings.Contains(srcs[2].Problem, "not on this server") || len(srcs[0].Snapshots) != 1 {
		t.Fatalf("sources %+v", srcs)
	}
	if left, _ := filepath.Glob(filepath.Join(r.s.backupsDir("tmp"), "panel-restore-*")); len(left) != 0 {
		t.Fatalf("temporary folders left: %v", left)
	}
	if _, err := r.s.InspectPanelRestore(ctx, "nothing", ""); fieldOf(err) != "keys" {
		t.Fatalf("no keys: %v", err)
	}
	if _, err := r.s.InspectPanelRestore(ctx, r.keys, "[x y]\n"); fieldOf(err) != "access" {
		t.Fatalf("bad access: %v", err)
	}
}

func (r *panelRestoreRig) start(t *testing.T) *jobs.Runner {
	t.Helper()
	runner := jobs.NewRunner(r.s.deps.Store, events.NewBroker(), 2)
	r.s.deps.Runner = runner
	registerPanelRestoreJobs(runner, r.s)
	ctx, cancel := context.WithCancel(context.Background())
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		runner.Wait()
	})
	return runner
}

func waitJob(t *testing.T, runner *jobs.Runner, id string) *jobs.Job {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		if j, err := runner.Get(t.Context(), id); err == nil && j.Done() {
			return j
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("job %s did not finish", id)
	return nil
}

func (r *panelRestoreRig) credentialsLeft(t *testing.T) []string {
	t.Helper()
	left, _ := filepath.Glob(filepath.Join(r.s.backupsDir("tmp"), "panel-restore-*"))
	r.s.panelRestore.mu.Lock()
	defer r.s.panelRestore.mu.Unlock()
	for id := range r.s.panelRestore.reqs {
		left = append(left, "request "+id)
	}
	return left
}

func (r *panelRestoreRig) liveFiles(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, dir := range []string{r.etc, r.certs} {
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				b, _ := os.ReadFile(p)
				out[p] = string(b)
			}
			return nil
		})
	}
	return out
}

func TestPanelRestoreStageAndApply(t *testing.T) {
	r := newPanelRestoreRig(t)
	ctx := t.Context()
	runner := r.start(t)
	writeTree(t, filepath.Dir(r.etc), map[string]string{"etc/config.yaml": "listen: 127.0.0.1:2\nentry_path: /currententry\ntls:\n  cert: /c/cert.pem\n  key: /c/key.pem\n", "etc/master.key": "live key", "edge/certs/b.pem": "b"})
	live := r.liveFiles(t)
	var started int
	r.s.deps.StartSwap = func(context.Context) error { started++; return nil }
	var lockoutCalls [][]string
	var lockoutPorts [][]int
	r.s.deps.Lockouts = func(_ context.Context, dbPath string, allow []string, ports []int, _ bool, _ *BackupListen) ([]PanelRestoreLockout, error) {
		if _, err := os.Stat(dbPath); err != nil {
			return nil, err
		}
		lockoutCalls = append(lockoutCalls, allow)
		lockoutPorts = append(lockoutPorts, ports)
		if slices.Equal(allow, []string{"192.0.2.0/24"}) {
			return []PanelRestoreLockout{{Field: "allow_ips", Address: "192.0.2.1", Message: "blocked"}}, nil
		}
		return nil, nil
	}
	srcs, err := r.s.InspectPanelRestore(ctx, r.keys, "")
	if err != nil || len(srcs) != 1 || len(srcs[0].Snapshots) != 1 {
		t.Fatalf("sources %+v %v", srcs, err)
	}
	src, snap := srcs[0].ID, srcs[0].Snapshots[0].ID
	check := func(step string) {
		t.Helper()
		if left := r.credentialsLeft(t); len(left) != 0 {
			t.Fatalf("%s: credentials left: %v", step, left)
		}
		if got := r.liveFiles(t); !maps.Equal(got, live) {
			t.Fatalf("%s: the live panel changed\n got %v\nwant %v", step, got, live)
		}
	}
	for name, args := range map[string][2]string{"latest": {src, "latest"}, "bad id": {src, "../x"}, "unknown source": {"0011223344556677", snap}} {
		if _, err := r.s.StagePanelRestore(ctx, r.keys, "", args[0], args[1], "", "admin"); err == nil {
			t.Fatalf("%s: staged", name)
		}
	}
	check("refused stages")
	if _, err := r.s.PanelRestoreReport(ctx); !errors.Is(err, ErrNoStage) {
		t.Fatalf("report before a stage: %v", err)
	}
	stage := func(step string) {
		t.Helper()
		id, err := r.s.StagePanelRestore(ctx, r.keys, "", src, snap, "", "admin")
		if err != nil {
			t.Fatal(err)
		}
		if j := waitJob(t, runner, id); j.Status != jobs.StatusSucceeded {
			t.Fatalf("%s: stage job %+v", step, j)
		}
		check(step)
	}
	writeTree(t, filepath.Dir(r.etc), map[string]string{"etc.post-restore/old": "x"})
	stage("stage")
	rep, err := r.s.PanelRestoreReport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rep.OldCopies, []string{r.etc + postRestore}) {
		t.Fatalf("old copies %v", rep.OldCopies)
	}
	if rep.Set != "panel" || rep.SetID != r.set || rep.Listen != ":1" || len(rep.Lockouts) != 0 || len(rep.LockoutsBackupAddress) != 1 || rep.Backup.Sets != 1 {
		t.Fatalf("report %+v", rep)
	}
	if err := r.s.DropPanelRestore(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.PanelRestoreReport(ctx); !errors.Is(err, ErrNoStage) {
		t.Fatalf("report after drop: %v", err)
	}
	check("drop")
	stage("stage again")
	stageID := func() string {
		rep, err := r.s.PanelRestoreReport(ctx)
		if err != nil {
			return ""
		}
		return rep.Stage
	}
	if rep.Stage == "" || stageID() == "" || rep.Stage == stageID() {
		t.Fatalf("stage ids %q %q", rep.Stage, stageID())
	}
	if _, err := r.s.ApplyPanelRestore(ctx, rep.Stage, true, true, "admin"); !errors.Is(err, ErrStageChanged) {
		t.Fatalf("apply of the report seen before a new stage: %v", err)
	}
	if _, err := r.s.ApplyPanelRestore(ctx, stageID(), false, false, "admin"); !errors.Is(err, ErrLockouts) {
		t.Fatalf("apply over a lockout: %v", err)
	}
	writeTree(t, r.s.deps.Data, map[string]string{"updates/previous/release.json": `{"confirmed":false}`})
	if _, err := r.s.ApplyPanelRestore(ctx, stageID(), true, false, "admin"); !errors.Is(err, ErrUpdateUnconfirmed) {
		t.Fatalf("apply over an unconfirmed update: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(r.s.deps.Data, "updates/previous")); err != nil {
		t.Fatal(err)
	}
	hold, err := newSwapper(r.s.deps.Data).updatesLock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.ApplyPanelRestore(ctx, stageID(), true, false, "admin"); !errors.Is(err, ErrUpdateRunning) {
		t.Fatalf("apply during an update: %v", err)
	}
	hold()
	stagedCerts := r.s.panelRestoreDir("tree", r.certs)
	if err := os.Rename(stagedCerts, stagedCerts+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(stagedCerts+".real", stagedCerts); err != nil {
		t.Fatal(err)
	}
	res, err := r.s.ApplyPanelRestore(ctx, stageID(), true, false, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, runner, res.Job); j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "link") || started != 0 {
		t.Fatalf("apply through a staged link %+v", j)
	}
	if exists(r.etc+restoreNew) || exists(r.certs+restoreNew) {
		t.Fatal("a refused apply left its copies")
	}
	check("staged link")
	if err := os.Remove(stagedCerts); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(stagedCerts+".real", stagedCerts); err != nil {
		t.Fatal(err)
	}
	r.s.deps.StartSwap = func(context.Context) error { return errors.New("no systemd") }
	res, err = r.s.ApplyPanelRestore(ctx, stageID(), true, false, "admin")
	id := res.Job
	if err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, runner, id); j.Status != jobs.StatusFailed {
		t.Fatalf("apply without the helper %+v", j)
	}
	if _, err := r.s.PanelRestoreReport(ctx); err != nil {
		t.Fatalf("the stage went with a helper that did not start: %v", err)
	}
	check("helper did not start")
	r.s.deps.StartSwap = func(context.Context) error { started++; return nil }
	var entryKey, entryPath string
	r.s.deps.EntryNext = func(key []byte, path string) (*http.Cookie, error) {
		entryKey, entryPath = string(key), path
		return &http.Cookie{Name: "next"}, nil
	}
	res, err = r.s.ApplyPanelRestore(ctx, stageID(), true, false, "admin")
	id = res.Job
	if err != nil {
		t.Fatal(err)
	}
	if res.Entry == nil || entryKey != "backup key" || entryPath != "/currententry" {
		t.Fatalf("entry cookie %+v from %q for %q", res.Entry, entryKey, entryPath)
	}
	if j := waitJob(t, runner, id); j.Status != jobs.StatusSucceeded || started != 1 {
		t.Fatalf("apply job %+v, helper started %d", j, started)
	}
	check("apply")
	if _, err := r.s.PanelRestoreReport(ctx); !errors.Is(err, ErrNoStage) {
		t.Fatalf("the stage outlived the apply: %v", err)
	}
	if _, err := r.s.ApplyPanelRestore(ctx, stageID(), true, false, "admin"); !errors.Is(err, ErrNoStage) {
		t.Fatalf("applied twice: %v", err)
	}
	j, err := newSwapper(r.s.deps.Data).load()
	if err != nil || j == nil || j.State != swapPrepared || j.Actor != "admin" || j.SetID != r.set || len(j.Dirs) != 2 || j.Database != filepath.Join(r.s.deps.Data, "ingrest.db") {
		t.Fatalf("journal %+v %v", j, err)
	}
	if b, _ := os.ReadFile(filepath.Join(r.etc+restoreNew, "master.key")); string(b) != "backup key" {
		t.Fatalf("restored key %q", b)
	}
	if exists(filepath.Join(r.certs+restoreNew, "b.pem")) || !exists(filepath.Join(r.certs+restoreNew, "a.pem")) {
		t.Fatal("restored certs are not the backup's")
	}
	cfg, err := config.Load(filepath.Join(r.etc+restoreNew, "config.yaml"))
	if err != nil || cfg.Listen != "127.0.0.1:2" || cfg.EntryPath != "/currententry" || cfg.TLS.Cert != "/c/cert.pem" {
		t.Fatalf("kept address: %+v %v", cfg, err)
	}
	st, err := store.Open(ctx, j.Database+restoreNew)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := st.Q.GetSetting(ctx, restoreHoldSetting)
	_ = st.Close()
	if err != nil || !strings.Contains(raw, `"actor":"admin"`) {
		t.Fatalf("hold %q %v", raw, err)
	}
	if err := r.s.DropPanelRestore(ctx); err != nil {
		t.Fatal(err)
	}
	if j, _ := newSwapper(r.s.deps.Data).load(); j.State != swapFailed || j.Failure != "" {
		t.Fatalf("dropped journal %+v", j)
	}
	if exists(r.etc+restoreNew) || exists(r.certs+restoreNew) || exists(filepath.Join(r.s.deps.Data, "ingrest.db"+restoreNew)) {
		t.Fatal("restored copies left after the drop")
	}
	check("drop after apply")
	if !slices.ContainsFunc(lockoutCalls, func(a []string) bool { return a == nil }) {
		t.Fatalf("lockouts for this address never checked: %v", lockoutCalls)
	}
	if !slices.ContainsFunc(lockoutPorts, func(p []int) bool { return slices.Equal(p, []int{1}) }) {
		t.Fatalf("lockouts for the backup address not checked on its port: %v", lockoutPorts)
	}
}

func TestPanelRestoreJobsQueue(t *testing.T) {
	r := newPanelRestoreRig(t)
	ctx := t.Context()
	runner := r.start(t)
	r.s.deps.StartSwap = func(context.Context) error { return nil }
	prev := restoreStagePoll
	restoreStagePoll = 5 * time.Millisecond
	t.Cleanup(func() { restoreStagePoll = prev })
	block := make(chan struct{})
	runner.Register(jobs.Kind{Name: "test.block", Handler: func(ctx context.Context, _ *jobs.Run) (any, error) {
		select {
		case <-block:
		case <-ctx.Done():
		}
		return nil, nil
	}})
	srcs, err := r.s.InspectPanelRestore(ctx, r.keys, "")
	if err != nil || len(srcs) != 1 {
		t.Fatalf("sources %+v %v", srcs, err)
	}
	src, snap := srcs[0].ID, srcs[0].Snapshots[0].ID
	var blockers []string
	for _, target := range []string{"a", "b"} {
		j, err := runner.Submit(ctx, jobs.Spec{Kind: "test.block", Target: target})
		if err != nil {
			t.Fatal(err)
		}
		blockers = append(blockers, j.ID)
	}
	for _, id := range blockers {
		for {
			if j, _ := runner.Get(ctx, id); j != nil && j.Status == jobs.StatusRunning {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	id, err := r.s.StagePanelRestore(ctx, r.keys, "", src, snap, "", "admin")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * restoreStagePoll)
	if j, _ := runner.Get(ctx, id); j == nil || j.Status != jobs.StatusQueued {
		t.Fatalf("stage job %+v", j)
	}
	if left := r.credentialsLeft(t); len(left) != 2 {
		t.Fatalf("a queued stage lost its request: %v", left)
	}
	if _, err := r.s.StagePanelRestore(ctx, r.keys, "", src, snap, "", "admin"); !errors.Is(err, ErrRestoreQueued) {
		t.Fatalf("second stage: %v", err)
	}
	if err := r.s.DropPanelRestore(ctx); !errors.Is(err, ErrRestoreQueued) {
		t.Fatalf("drop: %v", err)
	}
	close(block)
	if j := waitJob(t, runner, id); j.Status != jobs.StatusSucceeded {
		t.Fatalf("stage job %+v", j)
	}
	for deadline := time.Now().Add(5 * time.Second); len(r.credentialsLeft(t)) != 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("credentials left: %v", r.credentialsLeft(t))
		}
	}
	j, err := runner.Submit(ctx, jobs.Spec{Kind: JobPanelRestoreApply, LockKey: panelRestoreLock, Params: PanelRestoreApplyParams{KeepAddress: true, Stage: "another"}})
	if err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, runner, j.ID); j.Status != jobs.StatusFailed || !strings.Contains(j.Error, ErrStageChanged.Error()) {
		t.Fatalf("apply of another stage %+v", j)
	}
	if exists(filepath.Join(r.s.deps.Data, "ingrest.db"+restoreNew)) || exists(r.etc+restoreNew) {
		t.Fatal("an apply of another stage made copies")
	}
	if _, err := r.s.PanelRestoreReport(ctx); err != nil {
		t.Fatalf("the stage went with a refused apply: %v", err)
	}
}

func TestPanelRestoreStageRefusesAnotherLayout(t *testing.T) {
	r := newPanelRestoreRig(t)
	runner := r.start(t)
	srcs, err := r.s.InspectPanelRestore(t.Context(), r.keys, "")
	if err != nil || len(srcs) != 1 {
		t.Fatalf("sources %+v %v", srcs, err)
	}
	r.s.deps.Panel = []string{r.etc}
	id, err := r.s.StagePanelRestore(t.Context(), r.keys, "", srcs[0].ID, srcs[0].Snapshots[0].ID, "", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, runner, id); j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "ingrest restore") {
		t.Fatalf("job %+v", j)
	}
	if exists(r.s.panelRestoreDir()) {
		t.Fatal("a refused stage left its folder")
	}
	if left := r.credentialsLeft(t); len(left) != 0 {
		t.Fatalf("credentials left: %v", left)
	}
}

func TestPanelRestoreStageForImport(t *testing.T) {
	r := newPanelRestoreRig(t)
	runner := r.start(t)
	ctx := t.Context()
	srcs, err := r.s.InspectPanelRestore(ctx, r.keys, "")
	if err != nil || len(srcs) != 1 {
		t.Fatalf("sources %+v %v", srcs, err)
	}
	if _, err := r.s.StagePanelRestore(ctx, r.keys, "", srcs[0].ID, srcs[0].Snapshots[0].ID, "other", "admin"); fieldOf(err) != "purpose" {
		t.Fatalf("unknown purpose: %v", err)
	}
	if _, err := r.s.ImportStage(); !errors.Is(err, ErrNoStage) {
		t.Fatalf("no stage: %v", err)
	}
	r.s.deps.Panel = []string{r.etc}
	id, err := r.s.StagePanelRestore(ctx, r.keys, "", srcs[0].ID, srcs[0].Snapshots[0].ID, PurposeImport, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, runner, id); j.Status != jobs.StatusSucceeded {
		t.Fatalf("import stage on another layout %+v", j)
	}
	rep, err := r.s.PanelRestoreReport(ctx)
	if err != nil || rep.Purpose != PurposeImport || len(rep.Notes) == 0 || len(rep.Lockouts) != 0 || rep.OldCopies != nil {
		t.Fatalf("report %+v %v", rep, err)
	}
	if _, err := r.s.ApplyPanelRestore(ctx, rep.Stage, true, true, "admin"); !errors.Is(err, ErrStageImport) {
		t.Fatalf("apply of an import stage: %v", err)
	}
	st, err := r.s.ImportStage()
	if err != nil || st.ID != rep.Stage || len(st.Key) == 0 || st.Config == nil {
		t.Fatalf("import stage %+v %v", st, err)
	}
	fst, err := st.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var admins int
	if err := fst.DB.QueryRowContext(ctx, "SELECT count(*) FROM admin").Scan(&admins); err != nil {
		t.Fatal(err)
	}
	_ = fst.Close()
	if b, err := st.ReadFile(r.s.deps.ConfigPath, 1<<20); err != nil || len(b) == 0 {
		t.Fatalf("config read %d %v", len(b), err)
	}
	if _, err := st.ReadFile(r.s.deps.ConfigPath, 3); err == nil {
		t.Fatal("a file over the limit was read")
	}
	if _, err := st.ReadFile("relative", 10); err == nil {
		t.Fatal("a relative path was read")
	}
	tree := r.s.panelRestoreDir("tree")
	link := filepath.Join(tree, filepath.Dir(r.s.deps.ConfigPath), "link.pem")
	if err := os.Symlink("/etc/hostname", link); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReadFile(filepath.Join(filepath.Dir(r.s.deps.ConfigPath), "link.pem"), 1<<20); err == nil {
		t.Fatal("a link in the stage was followed")
	}

	if _, err := r.s.SubmitStaged(ctx, uuid.Must(uuid.NewV7()).String(), jobs.Spec{Kind: JobMigrateImport}); !errors.Is(err, ErrStageChanged) {
		t.Fatalf("submit for another stage: %v", err)
	}
	other, err := r.s.ImportStage()
	if err != nil {
		t.Fatalf("second reader: %v", err)
	}
	other.Close()
	if err := r.s.DropPanelRestore(ctx); !errors.Is(err, ErrStageBusy) {
		t.Fatalf("drop while the stage is read: %v", err)
	}
	old := time.Now().Add(-restoreStageTTL - time.Hour)
	if err := os.Chtimes(r.s.panelRestoreDir(stageFile), old, old); err != nil {
		t.Fatal(err)
	}
	r.s.sweepStage(ctx)
	if _, err := os.Stat(r.s.panelRestoreDir(stageFile)); err != nil {
		t.Fatalf("stage swept while read: %v", err)
	}
	if again, err := r.s.ImportStage(); err != nil {
		t.Fatalf("read after a refused drop: %v", err)
	} else {
		again.Close()
	}
	st.Close()
	st.Close()
	r.s.sweepStage(ctx)
	if exists(r.s.panelRestoreDir()) {
		t.Fatal("an old stage stayed after the sweep")
	}
	r.s.panelRestore.tree.Lock()
	_, err = r.s.ImportStage()
	_, repErr := r.s.PanelRestoreReport(ctx)
	_, applyErr := r.s.ApplyPanelRestore(ctx, "any", true, true, "admin")
	r.s.panelRestore.tree.Unlock()
	if !errors.Is(err, ErrRestoreQueued) || !errors.Is(repErr, ErrNoStage) || !errors.Is(applyErr, ErrRestoreQueued) {
		t.Fatalf("read while the stage changes: %v, report %v, apply %v", err, repErr, applyErr)
	}
	id, err = r.s.StagePanelRestore(ctx, r.keys, "", srcs[0].ID, srcs[0].Snapshots[0].ID, "", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, runner, id); j.Status != jobs.StatusFailed {
		t.Fatalf("replace stage on another layout %+v", j)
	}
	r.s.deps.Panel = []string{r.etc, r.certs}
	id, err = r.s.StagePanelRestore(ctx, r.keys, "", srcs[0].ID, srcs[0].Snapshots[0].ID, "", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, runner, id); j.Status != jobs.StatusSucceeded {
		t.Fatalf("replace stage %+v", j)
	}
	rep, err = r.s.PanelRestoreReport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.ImportStage(); !errors.Is(err, ErrStageReplace) {
		t.Fatalf("import from a replace stage: %v", err)
	}
	if _, err := r.s.SubmitStaged(ctx, rep.Stage, jobs.Spec{Kind: JobMigrateImport}); !errors.Is(err, ErrStageReplace) {
		t.Fatalf("submit on a replace stage: %v", err)
	}
}

func TestPanelRestoreStageRefusesLinks(t *testing.T) {
	r := newPanelRestoreRig(t, func(s *Service) {
		cfg := s.deps.ConfigPath
		if err := os.Rename(cfg, cfg+".real"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(cfg+".real", cfg); err != nil {
			t.Fatal(err)
		}
	})
	runner := r.start(t)
	srcs, err := r.s.InspectPanelRestore(t.Context(), r.keys, "")
	if err != nil || len(srcs) != 1 {
		t.Fatalf("sources %+v %v", srcs, err)
	}
	id, err := r.s.StagePanelRestore(t.Context(), r.keys, "", srcs[0].ID, srcs[0].Snapshots[0].ID, "", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, runner, id); j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "link") {
		t.Fatalf("job %+v", j)
	}
	if exists(r.s.panelRestoreDir()) {
		t.Fatal("a refused stage left its folder")
	}
}

func TestStagedPlain(t *testing.T) {
	tree := t.TempDir()
	writeTree(t, tree, map[string]string{"a/b/db": "x", "a/real/f": "y", "a/dir/f": "z"})
	if err := os.Symlink(filepath.Join(tree, "a/real"), filepath.Join(tree, "a/link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("db", filepath.Join(tree, "a/b/dblink")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(tree, "a/b/fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"/a/b/db": "", "/a/dir": "", "/a/link/f": "link", "/a/link": "link", "/a/b/dblink": "link", "/a/b/fifo": "link", "/a/b/db/x": "link", "/a/none": "no such file",
	} {
		err := stagedPlain(tree, path, path == "/a/dir" || path == "/a/link")
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", path, err, want)
		}
	}
	if err := stagedPlain(tree, "/a/dir", false); err == nil {
		t.Error("a folder where a file is needed")
	}
}

func TestPanelRestoreStagesAnOlderDatabase(t *testing.T) {
	known := store.Migrations()
	older := known[len(known)-2]
	r := newPanelRestoreRig(t, func(s *Service) {
		s.dbCopy = func(ctx context.Context, dst string) error {
			if err := s.deps.Store.Backup(ctx, dst); err != nil {
				return err
			}
			st, err := store.Open(ctx, dst)
			if err != nil {
				return err
			}
			defer st.Close()
			p, err := goose.NewProvider(goose.DialectSQLite3, st.DB, os.DirFS("../store/migrations"))
			if err != nil {
				return err
			}
			_, err = p.DownTo(ctx, older)
			return err
		}
	})
	ctx := t.Context()
	runner := r.start(t)
	srcs, err := r.s.InspectPanelRestore(ctx, r.keys, "")
	if err != nil || len(srcs) != 1 {
		t.Fatalf("sources %+v %v", srcs, err)
	}
	id, err := r.s.StagePanelRestore(ctx, r.keys, "", srcs[0].ID, srcs[0].Snapshots[0].ID, "", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, runner, id); j.Status != jobs.StatusSucceeded {
		t.Fatalf("stage job %+v", j)
	}
	st, err := r.s.loadStage()
	if err != nil {
		t.Fatal(err)
	}
	staged, err := store.Open(ctx, r.s.panelRestoreDir("tree", st.Database))
	if err != nil {
		t.Fatal(err)
	}
	v, err := staged.SchemaVersion(ctx)
	_ = staged.Close()
	if err != nil || v != store.NewestMigration() {
		t.Fatalf("staged schema %d %v, want %d", v, err, store.NewestMigration())
	}
	if _, err := r.s.PanelRestoreReport(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPanelRestoreFromOwnSet(t *testing.T) {
	r := newPanelRestoreRig(t)
	ctx := t.Context()
	runner := r.start(t)
	writeTree(t, filepath.Dir(r.etc), map[string]string{"etc/config.yaml": "listen: 127.0.0.1:2\nentry_path: /currententry\ntls:\n  cert: /c/cert.pem\n  key: /c/key.pem\n", "etc/master.key": "live key", "edge/certs/b.pem": "b"})
	live := r.liveFiles(t)
	started := 0
	r.s.deps.StartSwap = func(context.Context) error { started++; return nil }
	r.s.deps.Lockouts = func(context.Context, string, []string, []int, bool, *BackupListen) ([]PanelRestoreLockout, error) {
		return nil, nil
	}
	row, err := r.s.setRow(ctx, r.set)
	if err != nil {
		t.Fatal(err)
	}
	sp, _ := setSpec(row)
	storage := sp.Storages[0]
	srcs, err := r.s.InspectPanelRestore(ctx, r.keys, "")
	if err != nil || len(srcs) != 1 || len(srcs[0].Snapshots) != 1 {
		t.Fatalf("sources %+v %v", srcs, err)
	}
	snap := srcs[0].Snapshots[0].ID
	data := filepath.Join(t.TempDir(), "data")
	writeTree(t, data, map[string]string{"a.txt": "a"})
	other, err := r.s.CreateSet(ctx, BackupSetInput{Name: "data", Spec: BackupSetSpec{Sources: []BackupSource{{Kind: SourcePath, Path: data}}, Storages: []string{storage}, Keep: BackupKeep{Daily: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	run := uuid.Must(uuid.NewV7()).String()
	if err := r.s.deps.Store.Q.InsertBackupRun(ctx, db.InsertBackupRunParams{ID: run, SetID: other.ID, Kind: "backup", Trigger: "manual", Status: "running", StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := r.s.Handle(ctx, &testLog{t: t}, RunParams{Run: run, Set: other.ID}); err != nil {
		t.Fatal(err)
	}
	dataSnaps, err := r.s.Snapshots(ctx, other.ID, storage, time.Time{})
	if err != nil || len(dataSnaps) != 1 {
		t.Fatalf("data snapshots %+v %v", dataSnaps, err)
	}
	archive, err := r.s.CreateSet(ctx, BackupSetInput{Name: "arch", Spec: BackupSetSpec{Format: FormatArchive, Sources: []BackupSource{{Kind: SourcePanel}}, Storages: []string{storage}, Keep: BackupKeep{Daily: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	for name, c := range map[string]struct {
		set, storage, snapshot, field string
		at                            *time.Time
	}{
		"latest":           {r.set, storage, "latest", "snapshot", nil},
		"bad id":           {r.set, storage, "../x", "snapshot", nil},
		"other storage":    {r.set, uuid.Must(uuid.NewV7()).String(), snap, "storage", nil},
		"archive set":      {archive.ID, storage, snap, "set", nil},
		"time, no history": {r.set, storage, snap, "at", &past},
	} {
		if _, err := r.s.StageOwnPanelRestore(ctx, c.set, c.storage, c.snapshot, c.at, "admin"); fieldOf(err) != c.field {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, _, _, err := r.s.ownStageRequest(ctx, &testLog{t: t}, PanelRestoreStageParams{SetID: r.set, Storage: uuid.Must(uuid.NewV7()).String(), Snapshot: snap}); fieldOf(err) != "storage" {
		t.Fatalf("a storage that left the set: %v", err)
	}
	if _, _, _, err := r.s.ownStageRequest(ctx, &testLog{t: t}, PanelRestoreStageParams{SetID: r.set, Storage: storage, Snapshot: snap, At: &past}); fieldOf(err) != "at" {
		t.Fatalf("a time on a storage without history: %v", err)
	}
	if _, err := r.s.StageOwnPanelRestore(ctx, uuid.Must(uuid.NewV7()).String(), storage, snap, nil, "admin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown set: %v", err)
	}
	id, err := r.s.StageOwnPanelRestore(ctx, other.ID, storage, dataSnaps[0].ID, nil, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, runner, id); j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "has no panel") {
		t.Fatalf("stage of a snapshot without the panel %+v", j)
	}
	if _, err := r.s.PanelRestoreReport(ctx); !errors.Is(err, ErrNoStage) {
		t.Fatalf("a failed stage left a report: %v", err)
	}
	id, err = r.s.StageOwnPanelRestore(ctx, r.set, storage, snap, nil, "admin")
	if err != nil {
		t.Fatal(err)
	}
	j := waitJob(t, runner, id)
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("stage job %+v", j)
	}
	if strings.Contains(string(j.Params), r.password) || j.Target != "panel" {
		t.Fatalf("job %s params %s", j.Target, j.Params)
	}
	if left := r.credentialsLeft(t); len(left) != 0 {
		t.Fatalf("credentials left: %v", left)
	}
	if got := r.liveFiles(t); !maps.Equal(got, live) {
		t.Fatalf("the stage changed the live panel: %v", got)
	}
	rep, err := r.s.PanelRestoreReport(ctx)
	if err != nil || rep.SetID != r.set || rep.Set != "panel" || !strings.HasPrefix(rep.Snapshot, snap) {
		t.Fatalf("report %+v %v", rep, err)
	}
	res, err := r.s.ApplyPanelRestore(ctx, rep.Stage, true, false, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, runner, res.Job); j.Status != jobs.StatusSucceeded || started != 1 {
		t.Fatalf("apply %+v, helper started %d", j, started)
	}
	sw, err := newSwapper(r.s.deps.Data).load()
	if err != nil || sw == nil || sw.State != swapPrepared || sw.SetID != r.set {
		t.Fatalf("journal %+v %v", sw, err)
	}
	if b, _ := os.ReadFile(filepath.Join(r.etc+restoreNew, "master.key")); string(b) != "backup key" {
		t.Fatalf("restored key %q", b)
	}
}

func TestBackupPorts(t *testing.T) {
	for _, c := range []struct {
		name string
		cfg  config.Config
		want []int
		edge bool
	}{
		{"listen", config.Config{Listen: ":24817"}, []int{24817}, false},
		{"public too", config.Config{Listen: "0.0.0.0:24817", PublicListen: "[::]:8443"}, []int{24817, 8443}, false},
		{"loopback", config.Config{Listen: "127.0.0.1:24817", PublicListen: ":8443"}, []int{8443}, false},
		{"loopback only", config.Config{Listen: "127.0.0.1:24817"}, []int{}, false},
		{"edge only", config.Config{Listen: "127.0.0.1:24817", ListenEdgeOnly: true}, []int{}, true},
		{"edge and public", config.Config{Listen: "127.0.0.1:24817", ListenEdgeOnly: true, PublicListen: ":8443"}, []int{8443}, true},
	} {
		got, edge := backupPorts(&c.cfg)
		if !slices.Equal(got, c.want) || edge != c.edge {
			t.Errorf("%s: %v %v, want %v %v", c.name, got, edge, c.want, c.edge)
		}
	}
}

func TestStageRequestOutlivesAFailedLookup(t *testing.T) {
	r := newPanelRestoreRig(t)
	r.start(t)
	prev := restoreStagePoll
	restoreStagePoll = 2 * time.Millisecond
	t.Cleanup(func() { restoreStagePoll = prev })
	in, err := r.s.restoreInputs(r.keys, "")
	if err != nil {
		t.Fatal(err)
	}
	r.s.panelRestore.mu.Lock()
	r.s.panelRestore.reqs = map[string]*stageRequest{"a": {in: in}, "b": {in: in}}
	r.s.panelRestore.mu.Unlock()
	broken, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan struct{})
	go func() {
		r.s.dropStageRequest(broken, "a", "0190a6d4-0000-7000-8000-000000000000", restoreStagePoll)
		close(done)
	}()
	r.s.dropStageRequest(t.Context(), "b", "0190a6d4-0000-7000-8000-000000000000", restoreStagePoll)
	time.Sleep(50 * restoreStagePoll)
	r.s.panelRestore.mu.Lock()
	_, kept := r.s.panelRestore.reqs["a"]
	_, gone := r.s.panelRestore.reqs["b"]
	r.s.panelRestore.mu.Unlock()
	if !kept || gone {
		t.Fatalf("kept a %v, kept b %v", kept, !gone)
	}
	r.s.takeStageRequest("a")
	<-done
}

func TestBackupAddressLockouts(t *testing.T) {
	s := newTestService(t)
	type call struct {
		ports  []int
		edge   bool
		listen *BackupListen
	}
	var calls []call
	s.deps.Lockouts = func(_ context.Context, _ string, _ []string, ports []int, edge bool, listen *BackupListen) ([]PanelRestoreLockout, error) {
		calls = append(calls, call{ports, edge, listen})
		out := []PanelRestoreLockout{{Field: "allow_ips"}}
		for _, p := range ports {
			out = append(out, PanelRestoreLockout{Field: "rules[0]", Port: p})
		}
		return out, nil
	}
	fields := func(st stageState) []string {
		t.Helper()
		calls = nil
		locks, err := s.backupAddressLockouts(t.Context(), "db", &st)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range locks {
			out = append(out, fmt.Sprintf("%s:%d", l.Field, l.Port))
		}
		return out
	}
	if got := fields(stageState{Report: PanelRestoreReport{Listen: "127.0.0.1:24817"}}); !slices.Equal(got, []string{"listen:0"}) || len(calls) != 0 {
		t.Fatalf("loopback only: %v %v", got, calls)
	}
	listen := backupListen(&config.Config{Listen: ":8443", PublicListen: ":9443", ListenInterfaces: []string{"eth1"}})
	if got := fields(stageState{Ports: []int{8443}, Edge: true, Listen: listen}); !slices.Equal(got, []string{"allow_ips:0", "rules[0]:8443", "rules[0]:443"}) {
		t.Fatalf("edge and public: %v", got)
	}
	if listen.PanelPort != 8443 || listen.PublicPort != 9443 || !slices.Equal(listen.Interfaces, []string{"eth1"}) {
		t.Fatalf("backup listeners %+v", listen)
	}
	if len(calls) != 2 || calls[0].listen != listen || calls[1].listen != listen {
		t.Fatalf("lockouts without the backup listeners %+v", calls)
	}
	if len(calls) != 2 || !slices.Equal(calls[0].ports, []int{8443}) || calls[0].edge || !slices.Equal(calls[1].ports, []int{443}) || !calls[1].edge {
		t.Fatalf("calls %+v", calls)
	}
	if got := fields(stageState{Edge: true}); !slices.Equal(got, []string{"allow_ips:0", "rules[0]:443"}) || calls[0].ports == nil {
		t.Fatalf("edge only: %v %+v", got, calls)
	}
}

func TestRestoredEntryIsBestEffort(t *testing.T) {
	s := newTestService(t)
	s.deps.MasterKey = "/opt/ingrest/etc/master.key"
	key := s.panelRestoreDir("tree", s.deps.MasterKey)
	etc := filepath.Dir(key)
	if err := os.MkdirAll(filepath.Dir(etc), 0o700); err != nil {
		t.Fatal(err)
	}
	host := t.TempDir()
	writeTree(t, host, map[string]string{"master.key": "host file"})
	var read []string
	s.deps.EntryNext = func(k []byte, path string) (*http.Cookie, error) {
		read = append(read, string(k))
		if string(k) == "bad" {
			return nil, errors.New("bad key")
		}
		return &http.Cookie{Name: "next", Value: path}, nil
	}
	st := &stageState{Report: PanelRestoreReport{EntryPath: "/backupentry"}}
	if c := s.restoredEntry(st, false); c != nil {
		t.Fatalf("cookie without a staged key: %+v", c)
	}
	if err := os.Symlink(host, etc); err != nil {
		t.Fatal(err)
	}
	if c := s.restoredEntry(st, false); c != nil || len(read) != 0 {
		t.Fatalf("cookie through a linked folder: %+v, read %q", c, read)
	}
	if err := os.Remove(etc); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(etc, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(host, "master.key"), key); err != nil {
		t.Fatal(err)
	}
	if c := s.restoredEntry(st, false); c != nil || len(read) != 0 {
		t.Fatalf("cookie from a linked key: %+v, read %q", c, read)
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(key, 0o600); err != nil {
		t.Fatal(err)
	}
	if c := s.restoredEntry(st, false); c != nil || len(read) != 0 {
		t.Fatalf("cookie from a pipe: %+v, read %q", c, read)
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	writeTree(t, filepath.Dir(etc), map[string]string{"etc/inside.key": "inside"})
	if err := os.Symlink("inside.key", key); err != nil {
		t.Fatal(err)
	}
	if c := s.restoredEntry(st, false); c != nil || len(read) != 0 {
		t.Fatalf("cookie from a key linked inside the stage: %+v, read %q", c, read)
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	writeTree(t, etc, map[string]string{"master.key": "bad"})
	if c := s.restoredEntry(st, false); c != nil {
		t.Fatalf("cookie from a bad key: %+v", c)
	}
	writeTree(t, etc, map[string]string{"master.key": "good"})
	if c := s.restoredEntry(st, false); c == nil || c.Value != "/backupentry" || read[len(read)-1] != "good" {
		t.Fatalf("cookie of the restored panel: %+v, read %q", c, read)
	}
}

func TestSweepStageChecksAgeUnderItsLocks(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	file := s.panelRestoreDir(stageFile)
	write := func(age time.Duration) {
		t.Helper()
		if err := os.MkdirAll(s.panelRestoreDir("tree"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(`{"id":"x"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(file, at, at); err != nil {
			t.Fatal(err)
		}
	}
	write(restoreStageTTL + time.Hour)
	asked := make(chan struct{}, 1)
	s.now = func() time.Time {
		select {
		case asked <- struct{}{}:
		default:
		}
		return time.Now()
	}
	s.panelRestore.gate.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.sweepStage(ctx)
	}()
	select {
	case <-asked:
	case <-time.After(200 * time.Millisecond):
	}
	write(0)
	s.panelRestore.gate.Unlock()
	<-done
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("a stage prepared while the sweep waited was removed: %v", err)
	}
	write(restoreStageTTL + time.Hour)
	s.sweepStage(ctx)
	if exists(s.panelRestoreDir()) {
		t.Fatal("an old stage stayed")
	}
	if err := os.MkdirAll(s.panelRestoreDir("tree"), 0o700); err != nil {
		t.Fatal(err)
	}
	s.sweepStage(ctx)
	if exists(s.panelRestoreDir()) {
		t.Fatal("a stage folder without its record stayed")
	}
	write(0)
	readable := false
	s.now = func() time.Time {
		if s.panelRestore.tree.TryRLock() {
			readable = true
			s.panelRestore.tree.RUnlock()
		}
		return time.Now()
	}
	s.sweepStage(ctx)
	if _, err := os.Stat(file); err != nil || !readable {
		t.Fatalf("a fresh stage: %v, readable while the sweep checked it %v", err, readable)
	}
}
