package updates

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/components"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/osupdates"
	"github.com/ingrest-dev/ingrest/internal/panel"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
	"github.com/ingrest-dev/ingrest/internal/updlog"
	"github.com/ingrest-dev/ingrest/internal/updpolicy"
)

type fakePanel struct {
	st      panel.PanelUpdate
	checked int
}

func (f *fakePanel) UpdateStatus(context.Context) (*panel.PanelUpdate, error) {
	st := f.st
	return &st, nil
}

func (f *fakePanel) Installable(*panel.PanelUpdate, updpolicy.KindPolicy) bool { return false }

func (f *fakePanel) SubmitUpdate(context.Context, string, string) (string, error) { return "", nil }

func (f *fakePanel) CheckUpdate(context.Context) (*panel.PanelUpdate, error) {
	f.checked++
	return f.UpdateStatus(context.Background())
}

type fakeEdge struct{ st edge.ImageStatus }

func (f *fakeEdge) ImageStatus(context.Context) (*edge.ImageStatus, error) {
	st := f.st
	return &st, nil
}

func (f *fakeEdge) ImageInstallable(context.Context, updpolicy.KindPolicy) (string, error) {
	return "", nil
}

func (f *fakeEdge) CheckImage(context.Context) (*edge.ImageStatus, error) {
	return nil, context.DeadlineExceeded
}

type fakePG struct {
	list      []postgres.PgInstance
	pooler    postgres.PgPooler
	fenced    map[string]bool
	upgrades  []string
	poolerUps []string
}

func (f *fakePG) SubmitUpgrade(_ context.Context, id, actor string) (string, error) {
	if f.fenced[id] {
		return "", postgres.ErrFenced
	}
	f.upgrades = append(f.upgrades, id+":"+actor)
	return "pgjob-" + id, nil
}

func (f *fakePG) SubmitPoolerUpgrade(_ context.Context, id, actor string) (string, error) {
	f.poolerUps = append(f.poolerUps, id+":"+actor)
	return "pooljob-" + id, nil
}

func (f *fakePG) List(context.Context) ([]postgres.PgInstance, error) { return f.list, nil }

func (f *fakePG) Pooler(context.Context, string) (*postgres.PgPooler, error) {
	p := f.pooler
	return &p, nil
}

type fakeComponents struct {
	checked    int
	candidates []components.Candidate
	submitted  []string
	secure     map[string]bool
}

func (f *fakeComponents) Candidates(context.Context) ([]components.Candidate, error) {
	return f.candidates, nil
}

func (f *fakeComponents) SubmitUpdate(_ context.Context, _ *jobs.Runner, name, _, actor string) (string, error) {
	f.submitted = append(f.submitted, name+":"+actor)
	return "cjob-" + name, nil
}

func (f *fakeComponents) Security(name, _ string) bool { return f.secure[name] }

func (f *fakeComponents) Status(context.Context) ([]components.Status, error) {
	return []components.Status{
		{Name: "trivy", Current: "0.76.2", Available: "0.77.0", Security: true, Attempt: "0.77.0 · cccccccc"},
		{Name: "restic", Current: "0.19.2", Previous: "0.19.1"},
		{Name: "railpack", Current: "0.43.0", Available: "0.44.0", Held: true, Attempt: "0.44.0 · dddddddd"},
		{Name: "buildkit", Current: "0.26.2", Available: "0.26.2", Rebuild: true},
		{Name: "postgres-18", Current: "18.7-alpine3.24", Available: "18.8-alpine3.24"},
		{Name: "wal-g"},
	}, nil
}

func (f *fakeComponents) Check(context.Context) (*components.State, error) {
	f.checked++
	return &components.State{}, nil
}

type fakeOS struct {
	st          osupdates.OSUpdates
	unsupported bool
	changed     bool
	saved       []osupdates.OSAutoSettings
}

func (f *fakeOS) SaveAuto(_ context.Context, _ io.Writer, in osupdates.OSAutoSettings) error {
	f.saved = append(f.saved, in)
	f.changed = false
	return nil
}

func (f *fakeOS) Status(context.Context) (*osupdates.OSUpdates, error) {
	st := f.st
	return &st, nil
}

func (f *fakeOS) Check(context.Context) (*osupdates.OSUpdates, error) { return nil, osupdates.ErrBusy }

func (f *fakeOS) AutoStatus(context.Context) (*osupdates.OSAutoStatus, error) {
	st := &osupdates.OSAutoStatus{Supported: !f.unsupported, Changed: f.changed}
	if n := len(f.saved); n > 0 {
		st.Settings, st.Managed, st.Active = f.saved[n-1], true, f.saved[n-1].Enabled
	}
	return st, nil
}

type fakeJobs struct{ running []*jobs.Job }

func (f *fakeJobs) Get(_ context.Context, id string) (*jobs.Job, error) {
	for _, j := range f.running {
		if j.ID == id {
			return j, nil
		}
	}
	return &jobs.Job{ID: id, Status: jobs.StatusSucceeded}, nil
}

func (f *fakeJobs) List(_ context.Context, fl jobs.ListFilter) ([]*jobs.Job, error) {
	if fl.Status != string(jobs.StatusRunning) {
		return nil, nil
	}
	return f.running, nil
}

func newStore(t *testing.T) *store.Store {
	t.Helper()
	st := storetest.Open(t)
	return st
}

func newHistory(t *testing.T) *updlog.Log {
	t.Helper()
	return updlog.New(newStore(t))
}

func item(t *testing.T, s *Service, key string) UpdateItem {
	t.Helper()
	o, err := s.Overview(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range o.Items {
		if it.Key == key {
			return it
		}
	}
	t.Fatalf("no %s row in %+v", key, o.Items)
	return UpdateItem{}
}

func TestPanelRowFollowsAnUpdateThroughFailureAndRetry(t *testing.T) {
	hist := newHistory(t)
	p := &fakePanel{st: panel.PanelUpdate{Current: "0.1.0", Configured: true}}
	j := &fakeJobs{}
	s := New(Deps{History: hist, Jobs: j, Panel: p})
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	offer := func(v string, sec bool) {
		p.st.Latest, p.st.Available = &panel.Release{Version: v, Security: sec}, true
	}
	steps := []struct {
		name   string
		act    func()
		state  string
		avail  string
		jobID  string
		stuck  string
		action string
	}{
		{"nothing new", func() {}, StateCurrent, "", "", "", ""},
		{"release published", func() { offer("0.1.1", true) }, StateAvailable, "0.1.1", "", "", "update"},
		{"an older controller holds it", func() { p.st.HeldBy = &panel.PanelUpdateHold{Controller: "main", Version: "0.1.0"} }, StateAvailable, "0.1.1", "", "", "update"},
		{"the controller is updated", func() { p.st.HeldBy = nil }, StateAvailable, "0.1.1", "", "", "update"},
		{"update running", func() { j.running = []*jobs.Job{{ID: "j1", Kind: panel.JobUpdate, Target: "panel"}} }, StateRunning, "0.1.1", "j1", "", "update"},
		{"update failed", func() {
			j.running = nil
			hist.Record(t.Context(), updlog.UpdateEntry{At: at, Kind: updlog.KindPanel, Object: "ingrest", From: "0.1.0", To: "0.1.1", Result: updlog.ResultFail, Error: "checksum mismatch", JobID: "j1"})
		}, StateStuck, "0.1.1", "", "checksum mismatch", "update"},
		{"retry running hides the failure", func() { j.running = []*jobs.Job{{ID: "j2", Kind: panel.JobUpdate}} }, StateRunning, "0.1.1", "j2", "", "update"},
		{"retry failed too", func() { j.running = nil }, StateStuck, "0.1.1", "", "checksum mismatch", "update"},
		{"a newer release replaces the stuck one", func() { offer("0.1.2", false) }, StateAvailable, "0.1.2", "", "", "update"},
		{"installed", func() {
			hist.Record(t.Context(), updlog.UpdateEntry{At: at.Add(time.Minute), Kind: updlog.KindPanel, Object: "ingrest", From: "0.1.0", To: "0.1.2", JobID: "j3"})
			p.st.Current, p.st.Available, p.st.Previous = "0.1.2", false, &panel.PreviousRelease{Version: "0.1.0"}
		}, StateCurrent, "", "", "", "rollback"},
		{"the old version is offered again after a rollback", func() {
			hist.Record(t.Context(), updlog.UpdateEntry{At: at.Add(2 * time.Minute), Kind: updlog.KindPanel, Object: "ingrest", From: "0.1.2", To: "0.1.0", Result: updlog.ResultRollback})
			p.st.Current, p.st.Previous = "0.1.0", nil
			offer("0.1.2", false)
		}, StateAvailable, "0.1.2", "", "", "update"},
		{"the guard rolled the retry back", func() {
			hist.Record(t.Context(), updlog.UpdateEntry{At: at.Add(3 * time.Minute), Kind: updlog.KindPanel, Object: "ingrest", From: "0.1.2", To: "0.1.0", Actor: "guard", Result: updlog.ResultRollback, JobID: "j1"})
		}, StateStuck, "0.1.2", "", "", "update"},
	}
	for _, st := range steps {
		st.act()
		it := item(t, s, "panel")
		if it.State != st.state || it.Available != st.avail || it.JobID != st.jobID || strings.Join(it.Actions, ",") != st.action {
			t.Fatalf("%s: %+v", st.name, it)
		}
		if (st.state == StateStuck) != (it.Stuck != nil) || (it.Stuck != nil && (it.Stuck.Error != st.stuck || it.Stuck.JobID != "j1")) {
			t.Fatalf("%s: stuck %+v", st.name, it.Stuck)
		}
		if it.Group != GroupPanel || it.Current != p.st.Current {
			t.Fatalf("%s: %+v", st.name, it)
		}
		if want := p.st.HeldBy; it.HeldBy != want || p.st.Available == (it.Available == "") {
			t.Fatalf("%s: held by %+v, want %+v", st.name, it.HeldBy, want)
		}
	}
}

func TestEveryRowHasAKnownGroupAndState(t *testing.T) {
	hist := newHistory(t)
	pg := &fakePG{
		list: []postgres.PgInstance{
			{ID: "a", Name: "main", Kind: "managed", Image: postgres.Images[17], Upgrade: "17.9", Components: &postgres.PgComponents{Pooler: "running"}},
			{ID: "b", Name: "ext", Kind: "external"},
		},
		pooler: postgres.PgPooler{Enabled: true, Image: "ghcr.io/cloudnative-pg/pgbouncer:1.25.0-1-trixie", Upgrade: true},
	}
	target := "img@sha256:" + strings.Repeat("b", 64)
	ed := &fakeEdge{st: edge.ImageStatus{Current: "img@sha256:" + strings.Repeat("a", 64), CurrentVersion: "1.31.7.4", Available: true, Target: target, TargetVersion: "1.31.8.1", Security: true, Images: []edge.ImageEntry{{Image: target, Version: "1.31.8.1"}}}}
	osu := &fakeOS{st: osupdates.OSUpdates{Manager: "apt", Total: 3, Security: 1, Packages: []osupdates.OSPackage{{Name: "openssl", Security: true}}}}
	p := &fakePanel{st: panel.PanelUpdate{Current: "0.1.0", Configured: true}}
	j := &fakeJobs{running: []*jobs.Job{{ID: "jp", Kind: postgres.JobUpgrade, Target: "main"}, {ID: "jc", Kind: JobCheck}}}
	var changes int
	comps := &fakeComponents{}
	s := New(Deps{History: hist, Jobs: j, Panel: p, Edge: ed, Postgres: pg, OS: osu, Components: comps, OnChange: func() { changes++ }})
	hist.Record(t.Context(), updlog.UpdateEntry{Kind: updlog.KindOS, Object: "packages", Result: updlog.ResultFail, Error: "dpkg lock"})
	o, err := s.Overview(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !o.Checking || o.CheckJob != "jc" {
		t.Fatalf("check job: %+v", o)
	}
	got := map[string]UpdateItem{}
	for _, it := range o.Items {
		if it.Actions == nil {
			t.Fatalf("%s: nil actions", it.Key)
		}
		got[it.Key] = it
	}
	want := map[string]string{"panel": StateCurrent, "edge": StateAvailable, "postgres:a": StateRunning, "pooler:a": StateAvailable, "os": StateStuck, "trivy": StateAvailable, "restic": StateCurrent}
	for k, st := range want {
		if got[k].State != st {
			t.Errorf("%s: state %q, want %q (%+v)", k, got[k].State, st, got[k])
		}
	}
	if _, ok := got["postgres:b"]; ok {
		t.Error("external postgres listed")
	}
	if got["edge"].Group != GroupDeps || !got["edge"].Security || got["os"].Group != GroupSystem || got["os"].OS == nil || got["os"].Available != "3" || !got["os"].Security {
		t.Errorf("rows: edge %+v os %+v", got["edge"], got["os"])
	}
	if _, ok := got["postgres-18"]; ok {
		t.Error("the postgres component is listed as a row of its own")
	}
	if _, ok := got["wal-g"]; ok {
		t.Error("a component without a version is listed")
	}
	if bk := got["buildkit"]; bk.Available != "0.26.2" || !bk.Rebuild || bk.State != StateAvailable || got["trivy"].Rebuild {
		t.Errorf("rebuild row %+v", bk)
	}
	if tr := got["trivy"]; tr.Available != "0.77.0" || !tr.Security || !slices.Equal(tr.Actions, []string{ActionUpdate}) || tr.State != StateAvailable {
		t.Errorf("trivy %+v", tr)
	}
	if rs := got["restic"]; rs.Previous != "0.19.1" || !slices.Equal(rs.Actions, []string{ActionRollback}) || rs.State != StateCurrent {
		t.Errorf("restic %+v", rs)
	}
	if rp := got["railpack"]; !rp.Held || rp.State != StateAvailable {
		t.Errorf("railpack %+v", rp)
	}
	hist.Record(t.Context(), updlog.UpdateEntry{Kind: updlog.KindComponent, Object: "railpack", From: "0.43.0 · aaaaaaaa", To: "0.44.0 · dddddddd", Result: updlog.ResultFail, Error: "railpack --version exited with 1", JobID: "jr"})
	hist.Record(t.Context(), updlog.UpdateEntry{Kind: updlog.KindComponent, Object: "trivy", From: "0.76.2 · aaaaaaaa", To: "0.77.0 · eeeeeeee", Result: updlog.ResultFail, Error: "older target", JobID: "jt"})
	if rp := item(t, s, "railpack"); rp.State != StateStuck || rp.Stuck == nil || rp.Stuck.JobID != "jr" {
		t.Errorf("failed component update not stuck: %+v", rp)
	}
	if tr := item(t, s, "trivy"); tr.State != StateAvailable {
		t.Errorf("a failure for another build makes trivy stuck: %+v", tr)
	}
	j.running = append(j.running, &jobs.Job{ID: "ju", Kind: components.JobUpdate, Target: "railpack"})
	if rp := item(t, s, "railpack"); rp.State != StateRunning || rp.JobID != "ju" {
		t.Errorf("running component update: %+v", rp)
	}
	j.running = j.running[:len(j.running)-1]
	if got["postgres:a"].JobID != "jp" || got["pooler:a"].Available == "" || got["trivy"].Group != GroupDeps || got["restic"].Group != GroupTools {
		t.Errorf("rows: %+v %+v %+v", got["postgres:a"], got["pooler:a"], got["trivy"])
	}
	hist.Record(t.Context(), updlog.UpdateEntry{Kind: updlog.KindEdge, Object: edge.ContainerName, From: "1.31.7.4 · aaaaaaaa", To: "1.31.8.1 · bbbbbbbb", Result: updlog.ResultFail, Error: "unhealthy", JobID: "je"})
	if it := item(t, s, "edge"); it.State != StateStuck || it.Stuck == nil || it.Stuck.Error != "unhealthy" {
		t.Errorf("failed edge update not stuck: %+v", it)
	}
	rebuilt := "img@sha256:" + strings.Repeat("c", 64)
	ed.st.Target, ed.st.Images = rebuilt, []edge.ImageEntry{{Image: target, Version: "1.31.8.1"}, {Image: rebuilt, Version: "1.31.8.1"}}
	if it := item(t, s, "edge"); it.State != StateAvailable || it.Stuck != nil {
		t.Errorf("a rebuild of the failed version is shown stuck: %+v", it)
	}
	ed.st.TargetVersion, ed.st.Target, ed.st.Images = "", target, nil
	hist.Record(t.Context(), updlog.UpdateEntry{Kind: updlog.KindEdge, Object: edge.ContainerName, From: "1.31.7.4 · aaaaaaaa", To: "bbbbbbbb", Result: updlog.ResultFail, Error: "unhealthy", JobID: "je2"})
	if it := item(t, s, "edge"); it.State != StateStuck || it.Stuck == nil || it.Stuck.JobID != "je2" {
		t.Errorf("failed digest-only edge update not stuck: %+v", it)
	}
	poolerWant := postgres.CurrentPooler()
	hist.Record(t.Context(), updlog.UpdateEntry{Kind: updlog.KindPooler, Object: postgres.PoolerName("main"), From: "1.25.0", To: postgres.ImageLabel(poolerWant), Result: updlog.ResultFail, Error: "pooler did not answer", JobID: "jpb"})
	if it := item(t, s, "pooler:a"); it.State != StateStuck || it.Stuck == nil || it.Stuck.JobID != "jpb" {
		t.Errorf("failed pooler build not stuck: %+v", it)
	}
	hist.Record(t.Context(), updlog.UpdateEntry{Kind: updlog.KindPooler, Object: postgres.PoolerName("main"), From: "1.25.0", To: postgres.ImageVersion(poolerWant) + " · 00000000", Result: updlog.ResultFail, Error: "older build", JobID: "jpb2"})
	if it := item(t, s, "pooler:a"); it.State != StateAvailable || it.Stuck != nil {
		t.Errorf("a failure of another pooler build makes it stuck: %+v", it)
	}
	pg.pooler.Image = "ghcr.io/cloudnative-pg/pgbouncer:1.99.0-209901010000-trixie@sha256:" + strings.Repeat("f", 64)
	if it := item(t, s, "pooler:a"); it.Available != "" || it.State != StateCurrent {
		t.Errorf("an older pooler is offered over a newer running one: %+v", it)
	}
	if err := s.Check(t.Context(), &strings.Builder{}); err != nil {
		t.Fatalf("one failed source fails the check: %v", err)
	}
	if p.checked != 1 || comps.checked != 1 || changes != 4 {
		t.Fatalf("checked %d, components %d, changes %d", p.checked, comps.checked, changes)
	}
}
