package edge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/updlog"
	"github.com/ingrest-dev/ingrest/internal/updpolicy"
)

type memHistory struct {
	mu      sync.Mutex
	entries []updlog.UpdateEntry
}

func (h *memHistory) Record(_ context.Context, e updlog.UpdateEntry) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.entries = append(h.entries, e)
}

func (h *memHistory) last() (updlog.UpdateEntry, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.entries) == 0 {
		return updlog.UpdateEntry{}, 0
	}
	return h.entries[len(h.entries)-1], len(h.entries)
}

func TestImageUpdateFailures(t *testing.T) {
	r := newImageRig(t)
	ctx := t.Context()
	m, rt := r.m, r.rt
	hist := &memHistory{}
	m.SetHistory(hist)
	runner := jobs.NewRunner(m.st, events.NewBroker(), 1)
	runner.Register(jobs.Kind{Name: JobImageUpdate, Handler: m.runImageUpdate})
	runner.Register(jobs.Kind{Name: JobImageRollback, Handler: m.runImageRollback})
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	run := func(kind string) *jobs.Job {
		t.Helper()
		return runSpec(t, runner, jobs.Spec{Kind: kind, Target: ContainerName, LockKey: "edge", Actor: "test"})
	}
	label := func(image string) string {
		s, err := m.imageState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return ImageLabel(s.Images, image)
	}

	if _, err := m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	r.ch.publish(ImageEntry{Version: "99.0.0.1", Image: ref('a'), MinPanel: "1.0.0", PublishedAt: time.Now()})
	if _, err := m.CheckImage(ctx); err != nil {
		t.Fatal(err)
	}
	r.expect("a announced", Floor.Ref, "", nil, true)

	rt.pullErr = errors.New("network is unreachable")
	if j := run(JobImageUpdate); j.Error == "" {
		t.Fatal("an update with a failing pull succeeded")
	}
	r.expect("a failed pull does not mark the image bad", Floor.Ref, "", nil, true)
	if e, n := hist.last(); n != 1 || e.Result != updlog.ResultFail || e.To != label(ref('a')) || e.From != label(Floor.Ref) {
		t.Fatalf("history after the failed pull: %d %+v", n, e)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := m.UpdateImage(cancelled, io.Discard, "test"); err == nil {
		t.Fatal("an update with a cancelled context succeeded")
	}
	r.expect("a cancelled update does not mark the image bad", Floor.Ref, "", nil, true)
	rt.pullErr = nil

	rt.failImages = map[string]bool{ref('a'): true}
	if j := run(JobImageUpdate); j.Error == "" {
		t.Fatal("an update to a broken image succeeded")
	}
	r.expect("a broken image is marked bad", Floor.Ref, "", []string{ref('a')}, false)
	if e, n := hist.last(); n != 2 || e.Result != updlog.ResultFail || e.To != label(ref('a')) {
		t.Fatalf("history names the image that failed, not the next candidate: %d %+v", n, e)
	}

	rt.failImages = nil
	r.ch.publish(ImageEntry{Version: "99.0.1.1", Image: ref('b'), MinPanel: "1.0.0", PublishedAt: time.Now()})
	if _, err := m.CheckImage(ctx); err != nil {
		t.Fatal(err)
	}
	if j := run(JobImageUpdate); j.Error != "" {
		t.Fatalf("update to b: %s", j.Error)
	}
	r.expect("updated to b", ref('b'), Floor.Ref, []string{ref('a')}, false)
	if e, n := hist.last(); n != 3 || e.Result != updlog.ResultOK || e.To != label(ref('b')) {
		t.Fatalf("history after the update: %d %+v", n, e)
	}

	rt.failImages = map[string]bool{Floor.Ref: true}
	if j := run(JobImageRollback); j.Error == "" {
		t.Fatal("a rollback to a broken image succeeded")
	}
	rt.failImages = nil
	r.expect("a failed rollback blames nothing", ref('b'), Floor.Ref, []string{ref('a')}, false)

	if j := run(JobImageRollback); j.Error != "" {
		t.Fatalf("rollback: %s", j.Error)
	}
	r.expect("rolled back", Floor.Ref, "", []string{ref('a'), ref('b')}, false)
	if e, n := hist.last(); n != 5 || e.Result != updlog.ResultRollback || e.To != label(Floor.Ref) || e.From != label(ref('b')) {
		t.Fatalf("history after the rollback: %d %+v", n, e)
	}

	r.ch.publish(ImageEntry{Version: "99.0.2.1", Image: ref('c'), MinPanel: "1.0.0", PublishedAt: time.Now()})
	if _, err := m.CheckImage(ctx); err != nil {
		t.Fatal(err)
	}
	if j := runSpec(t, runner, UpdateSpec("test", ref('b'))); !strings.Contains(j.Error, ErrNotApproved.Error()) {
		t.Fatalf("a job approved for an image that failed since: %q", j.Error)
	}
	r.expect("nothing installed for a stale approval", Floor.Ref, "", []string{ref('a'), ref('b')}, true)
	r.ch.publish(ImageEntry{Version: "99.0.3.1", Image: ref('d'), MinPanel: "1.0.0", PublishedAt: time.Now()})
	if _, err := m.CheckImage(ctx); err != nil {
		t.Fatal(err)
	}
	if j := runSpec(t, runner, UpdateSpec("test", ref('c'))); j.Error != "" {
		t.Fatalf("update to the approved c: %s", j.Error)
	}
	if st, _ := m.State(ctx); st == nil || st.Image != ref('c') {
		t.Fatalf("a job approved for c installs %+v", st)
	}
	if _, err := m.SetImagePin(ctx, ref('d')); err != nil {
		t.Fatal(err)
	}
	if j := runSpec(t, runner, UpdateSpec("test", ref('a'))); j.Error != "" {
		t.Fatalf("a queued job after a pin: %s", j.Error)
	}
	if st, _ := m.State(ctx); st == nil || st.Image != ref('d') {
		t.Fatalf("a job approved before the pin overrides it: %+v", st)
	}
}

func runSpec(t *testing.T, runner *jobs.Runner, spec jobs.Spec) *jobs.Job {
	t.Helper()
	j, err := runner.Submit(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	for range 500 {
		if got, _ := runner.Get(t.Context(), j.ID); got != nil && got.Done() {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s did not finish", spec.Kind)
	return nil
}

func TestUnpullableImageIsSkipped(t *testing.T) {
	r := newImageRig(t)
	ctx := t.Context()
	if _, err := r.m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	r.ch.publish(ImageEntry{Version: "99.0.0.1", Image: ref('a'), MinPanel: "1.0.0", PublishedAt: time.Now()})
	if _, err := r.m.CheckImage(ctx); err != nil {
		t.Fatal(err)
	}
	r.rt.mu.Lock()
	r.rt.pullErr = fmt.Errorf("manifest unknown: %w", cerrdefs.ErrNotFound)
	r.rt.mu.Unlock()
	if _, err := r.m.UpdateImage(ctx, io.Discard, "test"); err == nil {
		t.Fatal("an update with a missing manifest succeeded")
	}
	r.expect("a digest the registry does not have is skipped", Floor.Ref, "", []string{ref('a')}, false)
	r.rt.mu.Lock()
	r.rt.pullErr = context.DeadlineExceeded
	r.rt.mu.Unlock()
	r.ch.publish(ImageEntry{Version: "99.0.1.1", Image: ref('b'), MinPanel: "1.0.0", PublishedAt: time.Now()})
	if _, err := r.m.CheckImage(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.UpdateImage(ctx, io.Discard, "test"); err == nil {
		t.Fatal("an update with a timed out pull succeeded")
	}
	r.expect("a timed out pull is not the image's fault", Floor.Ref, "", []string{ref('a')}, true)
	r.rt.mu.Lock()
	r.rt.pullErr = fmt.Errorf("token expired: %w", cerrdefs.ErrUnauthenticated)
	r.rt.mu.Unlock()
	if _, err := r.m.UpdateImage(ctx, io.Discard, "test"); err == nil {
		t.Fatal("an update with an unauthorized pull succeeded")
	}
	r.expect("an unauthorized pull is not the image's fault", Floor.Ref, "", []string{ref('a')}, true)
}

func TestHungStartDuringAnImageSwitch(t *testing.T) {
	r := newImageRig(t)
	ctx := t.Context()
	if _, err := r.m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	r.ch.publish(ImageEntry{Version: "99.0.0.1", Image: ref('a'), MinPanel: "1.0.0", PublishedAt: time.Now()})
	if _, err := r.m.CheckImage(ctx); err != nil {
		t.Fatal(err)
	}
	old := swapWait
	t.Cleanup(func() { swapWait = old })
	swapWait = 50 * time.Millisecond
	r.rt.mu.Lock()
	r.rt.startHang = make(chan struct{})
	r.rt.mu.Unlock()
	updated := make(chan error, 1)
	go func() {
		_, err := r.m.UpdateImage(ctx, io.Discard, "test")
		updated <- err
	}()
	select {
	case err := <-updated:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a hung start: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("an image switch waits for a hung start forever")
	}
	if c, _ := r.rt.Container(ctx, ContainerName); c == nil || c.Image != Floor.Ref {
		t.Fatalf("the old container is not back: %+v", c)
	}
}

func TestCancelAfterAHealthySwapKeepsTheState(t *testing.T) {
	r := newImageRig(t)
	ctx := t.Context()
	if _, err := r.m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	r.ch.publish(ImageEntry{Version: "99.0.0.1", Image: ref('a'), MinPanel: "1.0.0", PublishedAt: time.Now()})
	if _, err := r.m.CheckImage(ctx); err != nil {
		t.Fatal(err)
	}
	jctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r.rt.mu.Lock()
	r.rt.onRemove = cancel
	r.rt.mu.Unlock()
	if _, err := r.m.UpdateImage(jctx, io.Discard, "test"); err != nil {
		t.Fatalf("a cancel after the swap fails the update: %v", err)
	}
	if st, _ := r.m.State(ctx); st == nil || st.Image != ref('a') {
		t.Fatalf("the state names %+v after a swap to a", st)
	}
	if r.m.Outdated(ctx) {
		t.Fatal("the next start would redeploy the old image")
	}
}

func TestSiteAppliesDoNotWaitForImagePulls(t *testing.T) {
	r := newImageRig(t)
	ctx := t.Context()
	if _, err := r.m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	r.ch.publish(ImageEntry{Version: "99.0.0.1", Image: ref('a'), MinPanel: "1.0.0", PublishedAt: time.Now()})
	if _, err := r.m.CheckImage(ctx); err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	r.rt.pullGate = gate
	updated := make(chan error, 1)
	go func() {
		_, err := r.m.UpdateImage(ctx, io.Discard, "test")
		updated <- err
	}()
	time.Sleep(50 * time.Millisecond)
	applied := make(chan error, 1)
	go func() {
		_, err := r.m.Apply(ctx, bundleOf("server {\n    a;\n}\n"), Meta{Actor: "test"}, nil)
		applied <- err
	}()
	select {
	case err := <-applied:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		close(gate)
		t.Fatal("a site apply waited for the image pull")
	}
	close(gate)
	if err := <-updated; err != nil {
		t.Fatal(err)
	}
	r.expect("updated after the apply", ref('a'), Floor.Ref, nil, false)
}

func TestFloorRaiseDeploysTheFloorUnderNotify(t *testing.T) {
	r := newImageRig(t)
	ctx := t.Context()
	m := r.m
	runner := jobs.NewRunner(m.st, events.NewBroker(), 1)
	runner.Register(jobs.Kind{Name: JobImageUpdate, Handler: m.runImageUpdate})
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	old := Floor
	t.Cleanup(func() { Floor = old })
	r.ch.publish(ImageEntry{Version: "99.0.0.1", Image: ref('n'), MinPanel: "1.0.0", PublishedAt: time.Now()})
	if _, err := m.CheckImage(ctx); err != nil {
		t.Fatal(err)
	}
	Floor = Image{Version: "50.0.0.1", Ref: ref('f'), Directives: old.Directives}
	if !m.RaiseToFloor(ctx, runner) {
		t.Fatal("not raised")
	}
	waitImageJobs(t, runner, 1)
	r.expect("raised to the floor, not the newest entry", ref('f'), old.Ref, nil, true)
	if st, err := m.imageState(ctx); err != nil || st.Floor != ref('f') {
		t.Fatalf("floor not recorded: %q %v", st.Floor, err)
	}
}

func waitImageJobs(t *testing.T, runner *jobs.Runner, want int) {
	t.Helper()
	for range 1000 {
		list, err := runner.List(t.Context(), jobs.ListFilter{Kind: JobImageUpdate, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, j := range list {
			if j.Status != jobs.StatusQueued && j.Status != jobs.StatusRunning {
				n++
			}
		}
		if n == want && !runner.Held("edge") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%d image update jobs did not finish", want)
}

func TestFloorRaiseRetriesAfterTheNewestImageBreaks(t *testing.T) {
	r := newImageRig(t)
	ctx := t.Context()
	m := r.m
	runner := jobs.NewRunner(m.st, events.NewBroker(), 1)
	runner.Register(jobs.Kind{Name: JobImageUpdate, Handler: m.runImageUpdate})
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	old := Floor
	t.Cleanup(func() { Floor = old })
	r.ch.publish(ImageEntry{Version: "99.0.0.1", Image: ref('n'), MinPanel: "1.0.0", PublishedAt: time.Now()})
	if _, err := m.CheckImage(ctx); err != nil {
		t.Fatal(err)
	}
	m.channel.Policy = func(context.Context) (updpolicy.KindPolicy, error) {
		return updpolicy.KindPolicy{What: "all", When: updpolicy.WhenNow}, nil
	}
	Floor = Image{Version: "50.0.0.1", Ref: ref('f'), Directives: old.Directives}
	r.rt.failImages = map[string]bool{ref('n'): true}
	if !m.RaiseToFloor(ctx, runner) {
		t.Fatal("not raised")
	}
	waitImageJobs(t, runner, 1)
	r.expect("the newest image broke", old.Ref, "", []string{ref('n')}, true)
	if !m.RaiseToFloor(ctx, runner) {
		t.Fatal("a raise whose newest image broke is not retried")
	}
	waitImageJobs(t, runner, 2)
	r.expect("raised to the floor", ref('f'), old.Ref, []string{ref('n')}, false)
	if m.RaiseToFloor(ctx, runner) {
		t.Fatal("raised again after the floor runs")
	}
}
