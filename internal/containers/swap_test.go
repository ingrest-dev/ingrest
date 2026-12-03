package containers

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type ctx = context.Context

func errorsAs(err error, target any) bool { return errors.As(err, target) }

func errorsIs(err, target error) bool { return errors.Is(err, target) }

func (r *rig) managed(name string, restart string) *container.InspectResponse {
	r.t.Helper()
	r.docker.image("app:1", fakeImage{})
	r.create(ContainerForm{Runtime: "docker", Name: name, Image: "app:1", Restart: restart, Env: []CtrFormEnv{{Key: "A", Value: "1"}}})
	return r.docker.get(name)
}

func (r *rig) editEnv(name, value string) ContainerForm {
	r.t.Helper()
	f := r.form(name)
	f.Env[0].Value = value
	return f
}

func (r *rig) swaps() []db.ContainerSwap {
	r.t.Helper()
	rows, err := r.st.Q.ListContainerSwaps(r.t.Context(), store.LocalNode)
	if err != nil {
		r.t.Fatal(err)
	}
	return rows
}

func (r *rig) assertOne(step, name string, running bool) *container.InspectResponse {
	r.t.Helper()
	if got := r.docker.names(); !slices.Equal(got, []string{name}) {
		r.t.Fatalf("%s: containers %v", step, got)
	}
	c := r.docker.get(name)
	if c.State.Running != running {
		r.t.Fatalf("%s: running %v", step, c.State.Running)
	}
	return c
}

func TestSecretEditSequence(t *testing.T) {
	r := newRig(t)
	r.docker.image("app:1", fakeImage{})
	r.create(ContainerForm{Runtime: "docker", Name: "web", Image: "app:1", Restart: "no", Env: []CtrFormEnv{{Key: "S", Value: "s3cret", Secret: true}}})
	old := r.docker.get("web")
	f := r.form("web")
	if f.Env[0].Value != "" || !f.Env[0].Secret {
		t.Fatalf("%+v", f.Env)
	}
	f.Env[0].Secret = false
	if _, err := r.s.Save(t.Context(), f, old.ID); err == nil {
		t.Fatal("secret turned plain without a new value")
	}
	f.Env[0].Secret = true
	params, err := r.s.Save(t.Context(), f, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, values, err := r.s.pendingSpec(params); err != nil || values["S"] != "s3cret" {
		t.Fatalf("%v %v", values, err)
	}
}

func TestStopIsNotCanceledHalfway(t *testing.T) {
	r := newRig(t)
	old := r.managed("web", "no")
	f := r.editEnv("web", "2")
	jobCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.docker.before = func(op string, _ *container.InspectResponse) int {
		if op == "stop" {
			cancel()
		}
		return 0
	}
	params, err := r.s.Save(t.Context(), f, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	runErr := make(chan error, 1)
	r.runner.Register(jobs.Kind{Name: "test.cancel", Handler: func(_ context.Context, run *jobs.Run) (any, error) {
		_, err := r.s.RunCreate(jobCtx, run, params)
		runErr <- err
		return nil, err
	}})
	j, err := r.runner.Submit(t.Context(), jobs.Spec{Kind: "test.cancel", Target: "web"})
	if err != nil {
		t.Fatal(err)
	}
	r.wait(j)
	if err := <-runErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("run: %v", err)
	}
	r.docker.mu.Lock()
	r.docker.before = nil
	r.docker.mu.Unlock()
	c := r.assertOne("canceled", "web", true)
	if c.ID != old.ID || len(r.swaps()) != 0 {
		t.Fatalf("id %s swaps %v", c.ID, r.swaps())
	}
}

func TestRenameComesBeforeStop(t *testing.T) {
	r := newRig(t)
	r.managed("web", "no")
	r.mustRecreate(r.editEnv("web", "2"), "web")
	var order []string
	for _, c := range r.docker.calls {
		if c.op == "rename" || c.op == "stop" {
			order = append(order, c.op)
		}
	}
	if !slices.Equal(order[:2], []string{"rename", "stop"}) {
		t.Fatalf("order %v", order)
	}
}

func TestCrashAtEveryStepRecovers(t *testing.T) {
	for _, tc := range []struct {
		op      string
		nth     int
		newWins bool
	}{
		{"rename", 1, false},
		{"stop", 1, false},
		{"create", 1, false},
		{"start", 1, false},
		{"verify", 1, false},
		{"delete", 1, true},
	} {
		t.Run(tc.op, func(t *testing.T) {
			r := newRig(t)
			old := r.managed("web", "no")
			f := r.editEnv("web", "2")
			seen := 0
			dead := false
			r.docker.mu.Lock()
			started := false
			r.docker.before = func(op string, _ *container.InspectResponse) int {
				if tc.op == "verify" {
					started = started || op == "start"
					if started && op == "inspect" {
						dead = true
					}
				}
				if op == "inspect" || op == "list" {
					if dead {
						return http.StatusServiceUnavailable
					}
					return 0
				}
				if op == tc.op {
					seen++
				}
				if seen >= tc.nth && (dead || op == tc.op) {
					dead = true
					return http.StatusServiceUnavailable
				}
				return 0
			}
			r.docker.mu.Unlock()
			j := r.recreate(f, "web")
			r.docker.mu.Lock()
			r.docker.before = nil
			r.docker.mu.Unlock()
			if tc.op == "delete" && j.Status != jobs.StatusSucceeded {
				t.Fatalf("job %s %s", j.Status, j.Error)
			}
			left := r.s.recoverPass(t.Context(), r.runner, time.Now().Add(time.Minute))
			if left != 0 {
				t.Fatalf("left %d", left)
			}
			c := r.assertOne("recovered", "web", true)
			if tc.newWins == (c.ID == old.ID) {
				t.Fatalf("survivor %s, old %s", c.ID, old.ID)
			}
			if len(r.swaps()) != 0 {
				t.Fatalf("swaps %+v", r.swaps())
			}
			wantA := "1"
			if tc.newWins {
				wantA = "2"
			}
			if got := r.form("web"); got.Env[0].Value != wantA {
				t.Fatalf("form %+v", got.Env)
			}
		})
	}
}

func TestInterruptedSwapIsGuarded(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	old := r.managed("web", "no")
	f := r.editEnv("web", "2")
	r.docker.mu.Lock()
	dead := false
	r.docker.before = func(op string, _ *container.InspectResponse) int {
		if dead = dead || op == "create"; dead {
			return http.StatusServiceUnavailable
		}
		return 0
	}
	r.docker.mu.Unlock()
	r.recreate(f, "web")
	r.docker.mu.Lock()
	r.docker.before = nil
	r.docker.mu.Unlock()
	if len(r.swaps()) != 1 {
		t.Fatalf("swaps %+v", r.swaps())
	}
	for name, call := range map[string]func() error{
		"update": func() error { _, err := r.s.CheckUpdate(ctx, old.ID); return err },
		"remove": func() error { _, err := r.s.Remove(ctx, old.ID, false); return err },
		"recreate": func() error {
			_, err := r.s.Plan(ctx, &f, old.ID)
			return err
		},
	} {
		if err := call(); !errors.Is(err, ErrSwapOpen) {
			t.Fatalf("%s of a container in an open swap: %v", name, err)
		}
	}
	release, ok := r.runner.TryHold(containerLock("docker", "web"))
	if !ok {
		t.Fatal("lock taken")
	}
	if left := r.s.recoverPass(ctx, r.runner, time.Now().Add(time.Minute)); left != 0 || len(r.swaps()) != 1 {
		t.Fatalf("recovery under a held container lock: left %d, swaps %+v", left, r.swaps())
	}
	release()
	if left := r.s.recoverPass(ctx, r.runner, time.Now().Add(time.Minute)); left != 0 {
		t.Fatalf("left %d", left)
	}
	if c := r.assertOne("recovered", "web", true); c.ID != old.ID {
		t.Fatalf("survivor %s, old %s", c.ID, old.ID)
	}
	if _, err := r.s.CheckUpdate(ctx, old.ID); errors.Is(err, ErrSwapOpen) {
		t.Fatal("the guard outlives the swap")
	}
}

func swapRow(r *rig, old *container.InspectResponse, name, phase string, running bool) db.ContainerSwap {
	r.t.Helper()
	row, err := r.s.beginSwap(r.t.Context(), "docker", *old, name, running, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	row.Name = name
	if err := r.st.Q.DeleteContainerSwap(r.t.Context(), row.ID); err != nil {
		r.t.Fatal(err)
	}
	row.Phase = phase
	row.CreatedAt = row.CreatedAt.Add(-time.Hour)
	if err := r.st.Q.InsertContainerSwap(r.t.Context(), db.InsertContainerSwapParams(row)); err != nil {
		r.t.Fatal(err)
	}
	return row
}

func TestRecoveryActsOnlyOnTheRecord(t *testing.T) {
	r0 := func(t *testing.T) (*rig, *container.InspectResponse) {
		r := newRig(t)
		img := r.docker.image("app:1", fakeImage{})
		backup := "web" + backupMarker + "100"
		return r, r.docker.add(container.InspectResponse{
			Name: backup, Image: img.id, Config: &container.Config{Image: "app:1"},
			State:      &container.State{Status: container.StateExited},
			HostConfig: &container.HostConfig{RestartPolicy: container.RestartPolicy{Name: "unless-stopped"}},
		})
	}
	newer := func(r *rig, img, id string, running bool) *container.InspectResponse {
		st := &container.State{Status: container.StateExited}
		if running {
			st = &container.State{Status: container.StateRunning, Running: true}
		}
		return r.docker.add(container.InspectResponse{Name: "web", Image: img, State: st, Config: &container.Config{Image: "app:1", Labels: map[string]string{labelSwap: id}}})
	}
	pass := func(t *testing.T, r *rig) {
		t.Helper()
		if left := r.s.recoverPass(t.Context(), r.runner, time.Now().Add(time.Minute)); left != 0 {
			t.Fatalf("left %d", left)
		}
		if len(r.swaps()) != 0 {
			t.Fatalf("swaps %+v", r.swaps())
		}
	}
	t.Run("finished swap keeps a stopped new container", func(t *testing.T) {
		r, old := r0(t)
		row := swapRow(r, old, "web", swapDone, true)
		next := newer(r, old.Image, row.ID, false)
		pass(t, r)
		if c := r.assertOne("done", "web", false); c.ID != next.ID {
			t.Fatal("the newer container was replaced")
		}
	})
	t.Run("a crash looping new container is not taken", func(t *testing.T) {
		r, old := r0(t)
		row := swapRow(r, old, "web", swapPending, true)
		next := newer(r, old.Image, row.ID, true)
		r.docker.mu.Lock()
		r.docker.ctrs[next.ID].State = &container.State{Status: container.StateRestarting, Running: true, Restarting: true}
		r.docker.mu.Unlock()
		pass(t, r)
		if c := r.assertOne("restarting", "web", true); c.ID != old.ID {
			t.Fatal("a restarting container counted as a good swap")
		}
	})
	t.Run("a running new container that never passed verify is not taken", func(t *testing.T) {
		r, old := r0(t)
		row := swapRow(r, old, "web", swapPending, true)
		newer(r, old.Image, row.ID, true)
		pass(t, r)
		if c := r.assertOne("unverified", "web", true); c.ID != old.ID {
			t.Fatal("an unverified container replaced the old one")
		}
	})
	t.Run("a verified new container is kept", func(t *testing.T) {
		r, old := r0(t)
		row := swapRow(r, old, "web", swapVerified, true)
		next := newer(r, old.Image, row.ID, true)
		pass(t, r)
		if c := r.assertOne("verified", "web", true); c.ID != next.ID {
			t.Fatal("a verified container was rolled back")
		}
		if r.docker.get(old.ID) != nil {
			t.Fatal("the old container of a verified swap stays")
		}
	})
	t.Run("a verified swap whose new container is gone restores the old one", func(t *testing.T) {
		r, old := r0(t)
		swapRow(r, old, "web", swapVerified, true)
		pass(t, r)
		if c := r.assertOne("verified, gone", "web", true); c.ID != old.ID {
			t.Fatal("old container not restored")
		}
	})
	t.Run("a pending swap with both containers gone commits nothing", func(t *testing.T) {
		r, old := r0(t)
		row := swapRow(r, old, "web", swapPending, false)
		if err := r.st.Q.DeleteContainerSwap(t.Context(), row.ID); err != nil {
			t.Fatal(err)
		}
		row.NewName = "renamed"
		if err := r.st.Q.InsertContainerSwap(t.Context(), db.InsertContainerSwapParams(row)); err != nil {
			t.Fatal(err)
		}
		if err := r.st.Q.UpsertUpdatePolicy(t.Context(), db.UpsertUpdatePolicyParams{NodeID: store.LocalNode, Runtime: "docker", Name: "web", Policy: "notify", Follow: "digest", UpdatedAt: store.Now()}); err != nil {
			t.Fatal(err)
		}
		r.docker.mu.Lock()
		delete(r.docker.ctrs, old.ID)
		r.docker.mu.Unlock()
		pass(t, r)
		pols, err := r.st.Q.ListUpdatePolicies(t.Context(), store.LocalNode)
		if err != nil || len(pols) != 1 || pols[0].Name != "web" {
			t.Fatalf("the policy moved to a container that was never made: %+v %v", pols, err)
		}
	})
	t.Run("stopped container stays stopped", func(t *testing.T) {
		r, old := r0(t)
		row := swapRow(r, old, "web", swapPending, false)
		newer(r, old.Image, row.ID, false)
		pass(t, r)
		if c := r.assertOne("was stopped", "web", false); c.ID != old.ID {
			t.Fatal("old container not restored")
		}
	})
	t.Run("running container without restart policy comes back", func(t *testing.T) {
		r, old := r0(t)
		r.docker.get(old.ID)
		r.docker.mu.Lock()
		r.docker.ctrs[old.ID].HostConfig.RestartPolicy.Name = "no"
		r.docker.mu.Unlock()
		swapRow(r, old, "web", swapPending, true)
		pass(t, r)
		if c := r.assertOne("was running", "web", true); c.ID != old.ID {
			t.Fatal("old container not restored")
		}
	})
	t.Run("backup that runs under the marker name gets its name back", func(t *testing.T) {
		r, old := r0(t)
		r.docker.mu.Lock()
		r.docker.ctrs[old.ID].State = &container.State{Status: container.StateRunning, Running: true}
		r.docker.mu.Unlock()
		swapRow(r, old, "web", swapPending, true)
		pass(t, r)
		r.assertOne("marker", "web", true)
	})
	t.Run("an unrelated container is never removed", func(t *testing.T) {
		r, old := r0(t)
		swapRow(r, old, "web", swapPending, false)
		other := r.docker.add(container.InspectResponse{Name: "web", Image: old.Image, State: &container.State{Status: container.StateExited}})
		if left := r.s.recoverPass(t.Context(), r.runner, time.Now().Add(time.Minute)); left != 0 {
			t.Logf("left %d", left)
		}
		if r.docker.get(other.ID) == nil {
			t.Fatal("a container that is not the recorded one was removed")
		}
	})
	t.Run("legacy backup never deletes a stopped container", func(t *testing.T) {
		r, old := r0(t)
		other := r.docker.add(container.InspectResponse{Name: "web", Image: old.Image, State: &container.State{Status: container.StateExited}})
		pass(t, r)
		if r.docker.get(other.ID) == nil || r.docker.get(old.ID) == nil {
			t.Fatal("legacy recovery removed a container")
		}
	})
	t.Run("legacy backup with a free name is restored", func(t *testing.T) {
		r, _ := r0(t)
		pass(t, r)
		r.assertOne("legacy", "web", true)
	})
}

func TestRecoveryWaitsForLateRuntime(t *testing.T) {
	r := newRig(t)
	late := newFakeDocker(t)
	img := late.image("app:1", fakeImage{})
	old := late.add(container.InspectResponse{Name: "web" + backupMarker + "100", Image: img.id, Config: &container.Config{Image: "app:1"}, State: &container.State{Status: container.StateExited}})
	row, err := r.s.beginSwap(t.Context(), "docker@rl1", *old, "web", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if row.Name != "web"+backupMarker+"100" {
		t.Fatal(row.Name)
	}
	if err := r.st.DB.QueryRowContext(t.Context(), "UPDATE container_swaps SET name = 'web' RETURNING id").Scan(&row.ID); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Minute)
	if left := r.s.recoverPass(t.Context(), r.runner, future); left == 0 {
		t.Fatal("recovery must keep polling for the rootless runtime")
	}
	r.eng.set(fakeRuntime{name: "docker", cli: r.docker.cli}, fakeRuntime{name: "docker@rl1", cli: late.cli})
	if left := r.s.recoverPass(t.Context(), r.runner, future); left != 0 {
		t.Fatalf("left %d", left)
	}
	if c := late.get("web"); c == nil || !c.State.Running {
		t.Fatalf("container %+v", c)
	}
}

func TestAutoRemoveIsRefused(t *testing.T) {
	r := newRig(t)
	img := r.docker.image("app:1", fakeImage{})
	r.docker.add(container.InspectResponse{Name: "x", Image: img.id, Config: &container.Config{Image: "app:1"}, HostConfig: &container.HostConfig{AutoRemove: true}})
	if _, err := r.s.CheckUpdate(t.Context(), "x"); !errors.Is(err, ErrAutoRemove) && (err == nil || !strings.Contains(err.Error(), "--rm")) {
		t.Fatalf("update: %v", err)
	}
	if _, err := r.s.Form(t.Context(), "x"); !errors.Is(err, ErrAutoRemove) {
		t.Fatalf("form: %v", err)
	}
	r.assertOne("refused", "x", true)
	if len(r.docker.called("stop")) != 0 {
		t.Fatal("stopped")
	}
}

func TestContainerStopTimeoutIsHonoured(t *testing.T) {
	r := newRig(t)
	r.managed("db", "no")
	r.mustRecreate(r.editEnv("db", "2"), "db")
	for _, c := range r.docker.called("stop") {
		if strings.Contains(c.query, "t=") {
			t.Fatalf("stop query %q", c.query)
		}
	}
}

func TestRollbackFailureIsReported(t *testing.T) {
	r := newRig(t)
	r.managed("web", "no")
	f := r.editEnv("web", "2")
	renames := 0
	r.docker.mu.Lock()
	r.docker.before = func(op string, _ *container.InspectResponse) int {
		switch op {
		case "start":
			return http.StatusInternalServerError
		case "rename":
			renames++
			if renames > 1 {
				return http.StatusInternalServerError
			}
		}
		return 0
	}
	r.docker.mu.Unlock()
	j := r.recreate(f, "web")
	if j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "rename the old container back") {
		t.Fatalf("%s %q", j.Status, j.Error)
	}
	r.docker.mu.Lock()
	r.docker.before = nil
	r.docker.mu.Unlock()
	if len(r.swaps()) != 1 {
		t.Fatalf("a failed rollback must leave its record: %+v", r.swaps())
	}
	rm := r.docker.called("delete")
	if len(rm) == 0 || !strings.Contains(rm[len(rm)-1].query, "v=1") {
		t.Fatalf("remove %+v", rm)
	}
	if left := r.s.recoverPass(t.Context(), r.runner, time.Now().Add(-time.Hour)); left != 0 {
		t.Fatalf("left %d", left)
	}
	r.assertOne("recovered without a restart", "web", true)
}

func TestUpdateRechecksStateBeforeSwap(t *testing.T) {
	r := newRig(t)
	img := r.docker.image("app:1", fakeImage{})
	c := r.docker.add(container.InspectResponse{Name: "app", Image: img.id, Config: &container.Config{Image: "app:1"}})
	r.docker.mu.Lock()
	r.docker.pulled = &fakeImage{id: "sha256:" + hexID("new"), digests: []string{"x@sha256:aa"}}
	r.docker.before = func(string, *container.InspectResponse) int { return 0 }
	r.docker.mu.Unlock()
	r.s.deps.CheckImage = func(context.Context, func(string, ...any), string, string, string) error {
		r.docker.mu.Lock()
		defer r.docker.mu.Unlock()
		r.docker.ctrs[c.ID].State = &container.State{Status: container.StateExited}
		return nil
	}
	if j := r.update("app"); j.Status != jobs.StatusSucceeded {
		t.Fatalf("%s", j.Error)
	}
	if got := r.docker.get("app"); got.State.Running || got.ID == c.ID {
		t.Fatalf("state %+v", got.State)
	}
}

func TestSpecFollowsTheLiveContainer(t *testing.T) {
	r := newRig(t)
	cur := r.managed("web", "no")
	spec := cur.Config.Labels[LabelSpec]
	backup := r.docker.add(container.InspectResponse{Name: "web" + backupMarker + "5", Image: cur.Image, Config: &container.Config{Image: "app:1", Labels: map[string]string{LabelSpec: spec}}})
	if _, err := r.s.Remove(t.Context(), backup.ID, false); err != nil {
		t.Fatal(err)
	}
	if out, err := r.s.Form(t.Context(), "web"); err != nil || !out.Managed {
		t.Fatalf("form %+v %v", out, err)
	}
	if _, err := r.s.Remove(t.Context(), "web", false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.Q.GetContainerSpec(t.Context(), spec); err == nil {
		t.Fatal("spec of the removed container kept")
	}
}

func TestPolicyFollowsTheContainer(t *testing.T) {
	r := newRig(t)
	r.managed("web", "no")
	policy := func(name string) string {
		rows, err := r.st.Q.ListUpdatePolicies(t.Context(), store.LocalNode)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Name == name {
				return row.Policy + "/" + row.Follow
			}
		}
		return "notify"
	}
	if _, err := r.s.SetPolicy(t.Context(), "web", "window", FollowPatch); err != nil {
		t.Fatal(err)
	}
	f := r.form("web")
	f.Name = "site"
	r.mustRecreate(f, "web")
	if policy("web") != "notify" || policy("site") != "window/patch" {
		t.Fatalf("after rename: %s %s", policy("web"), policy("site"))
	}
	if _, err := r.s.Remove(t.Context(), "site", false); err != nil {
		t.Fatal(err)
	}
	r.create(ContainerForm{Runtime: "docker", Name: "site", Image: "app:1"})
	if policy("site") != "notify" {
		t.Fatalf("a new container inherited the policy: %s", policy("site"))
	}
}

func TestRecreateWithNewNameTakesTheOldLock(t *testing.T) {
	r := newRig(t)
	r.managed("web", "no")
	release := make(chan struct{})
	r.docker.mu.Lock()
	r.docker.before = func(op string, _ *container.InspectResponse) int {
		if op == "create" {
			r.docker.mu.Unlock()
			<-release
			r.docker.mu.Lock()
		}
		return 0
	}
	r.docker.mu.Unlock()
	f := r.form("web")
	f.Name = "renamed"
	_, first, err := r.s.submitCreate(t.Context(), r.runner, f, "web")
	if err != nil {
		t.Fatal(err)
	}
	second, err := r.runner.Submit(t.Context(), jobs.Spec{Kind: JobUpdate, Target: "web", LockKey: containerLock("docker", "web"), Params: UpdateParams{ID: "gone", Runtime: "docker"}})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	cur, err := r.runner.Get(t.Context(), second.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != jobs.StatusQueued {
		t.Fatalf("the update ran alongside the recreate: %s", cur.Status)
	}
	close(release)
	if j := r.wait(first); j.Status != jobs.StatusSucceeded {
		t.Fatal(j.Error)
	}
	r.wait(cur)
}

func TestAppContainersAreRefused(t *testing.T) {
	r := newRig(t)
	img := r.docker.image("app:1", fakeImage{})
	r.docker.add(container.InspectResponse{Name: "demo", Image: img.id, Config: &container.Config{Image: "app:1", Labels: map[string]string{LabelApp: "a1"}}})
	if _, err := r.s.Form(t.Context(), "demo"); !errors.Is(err, ErrAppContainer) {
		t.Fatalf("form: %v", err)
	}
	if _, err := r.s.CheckUpdate(t.Context(), "demo"); err == nil || !strings.Contains(err.Error(), "git app") {
		t.Fatalf("update: %v", err)
	}
}

func TestLocalImageIsNotUpdated(t *testing.T) {
	r := newRig(t)
	img := r.docker.image("acme/app:latest", fakeImage{digests: []string{}})
	r.docker.add(container.InspectResponse{Name: "app", Image: img.id, Config: &container.Config{Image: "acme/app:latest"}})
	var re *RuntimeError
	if _, err := r.s.CheckUpdate(t.Context(), "app"); !errors.As(err, &re) {
		t.Fatalf("check: %v", err)
	}
	if len(r.docker.called("imagePOST")) != 0 {
		t.Fatal("pulled")
	}
	ov, err := r.s.Updates(t.Context())
	if err != nil || len(ov.Items) != 1 || ov.Items[0].Updatable || ov.Items[0].Status != "local" {
		t.Fatalf("updates %+v %v", ov, err)
	}
}

func TestRefusedImageDoesNotKeepTheTag(t *testing.T) {
	blocked := errors.New("blocked by the image check")
	for _, tc := range []struct {
		name string
		deps func(*Deps)
	}{
		{"gate", func(d *Deps) {
			d.CheckImage = func(context.Context, func(string, ...any), string, string, string) error { return blocked }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, tc.deps)
			good := r.docker.image("app:1", fakeImage{})
			r.docker.add(container.InspectResponse{Name: "app", Image: good.id, Config: &container.Config{Image: "app:1"}})
			bad := &fakeImage{id: "sha256:" + hexID("bad"), digests: []string{"x@sha256:bb"}}
			r.docker.mu.Lock()
			r.docker.pulled = bad
			r.docker.mu.Unlock()
			j := r.update("app")
			if j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "blocked") {
				t.Fatalf("%s %s", j.Status, j.Error)
			}
			r.docker.mu.Lock()
			r.docker.pulled = nil
			r.docker.mu.Unlock()
			r.mustRecreate(r.form("app"), "app")
			if got := r.docker.get("app"); got.Image != good.id {
				t.Fatalf("recreated from %s", got.Image)
			}
		})
	}
}

var _ engine.Runtime = fakeRuntime{}

func TestEditSequenceKeepsInvariants(t *testing.T) {
	r := newRig(t)
	r.docker.image("app:1", fakeImage{volumes: map[string]struct{}{"/data": {}}})
	r.create(ContainerForm{Runtime: "docker", Name: "web", Image: "app:1", Restart: "no", Env: []CtrFormEnv{{Key: "A", Value: "1"}, {Key: "SECRET", Value: "s3cret"}}})
	volume := volumeAt(r.docker.get("web"), "/data")
	name := "web"
	want := "1"
	check := func(step string) {
		t.Helper()
		c := r.assertOne(step, name, true)
		if got := volumeAt(c, "/data"); got != volume {
			t.Fatalf("%s: volume %s, want %s", step, got, volume)
		}
		if !slices.Contains(c.Config.Env, "A="+want) || !slices.Contains(c.Config.Env, "SECRET=s3cret") {
			t.Fatalf("%s: env %v", step, c.Config.Env)
		}
		if len(r.swaps()) != 0 {
			t.Fatalf("%s: swaps %+v", step, r.swaps())
		}
		out, err := r.s.Form(t.Context(), name)
		if err != nil || !out.Managed {
			t.Fatalf("%s: form %+v %v", step, out, err)
		}
		var rows int
		if err := r.st.DB.QueryRowContext(t.Context(), "SELECT count(*) FROM container_specs").Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows != 1 {
			t.Fatalf("%s: %d spec rows", step, rows)
		}
	}
	check("created")
	edit := func(step, value string) {
		t.Helper()
		f := r.form(name)
		f.Env[0].Value = value
		r.mustRecreate(f, name)
		want = value
		check(step)
	}
	fail := func(step, op, value string) {
		t.Helper()
		f := r.form(name)
		f.Env[0].Value = value
		r.docker.mu.Lock()
		failed := false
		r.docker.before = func(o string, _ *container.InspectResponse) int {
			if o == op && !failed {
				failed = true
				return http.StatusInternalServerError
			}
			return 0
		}
		r.docker.mu.Unlock()
		j := r.recreate(f, name)
		r.docker.mu.Lock()
		r.docker.before = nil
		r.docker.mu.Unlock()
		if j.Status != jobs.StatusFailed {
			t.Fatalf("%s: %s", step, j.Status)
		}
		check(step)
	}
	edit("edit", "2")
	fail("create fails", "create", "3")
	fail("start fails", "start", "4")
	edit("edit after failures", "5")
	f := r.form(name)
	f.Name = "site"
	r.mustRecreate(f, name)
	name = "site"
	check("rename")
	fail("rename target fails", "rename", "6")
	edit("edit after rename", "7")
	r.docker.mu.Lock()
	r.docker.pulled = &fakeImage{id: "sha256:" + hexID("next"), digests: []string{"x@sha256:cc"}, volumes: map[string]struct{}{"/data": {}}}
	r.docker.mu.Unlock()
	if j := r.update(name); j.Status != jobs.StatusSucceeded {
		t.Fatal(j.Error)
	}
	check("update")
	edit("edit after update", "8")
}

func TestRecoverySkipsASwapThatEnded(t *testing.T) {
	r := newRig(t)
	old := r.managed("web", "no")
	row, err := r.s.beginSwap(t.Context(), "docker", *old, "web", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.s.endSwap(t.Context(), row.ID); err != nil {
		t.Fatal(err)
	}
	r.docker.mu.Lock()
	r.docker.calls = nil
	r.docker.mu.Unlock()
	if err := r.s.recoverOpenSwap(t.Context(), r.s.runtimes(t.Context())[0], row.ID); err != nil {
		t.Fatal(err)
	}
	r.docker.mu.Lock()
	defer r.docker.mu.Unlock()
	if len(r.docker.calls) != 0 {
		t.Fatalf("recovery acted on an ended swap: %+v", r.docker.calls)
	}
}

func TestLateRenameIsUndone(t *testing.T) {
	r := newRig(t)
	old := r.managed("web", "no")
	f := r.editEnv("web", "2")
	r.docker.mu.Lock()
	r.docker.slowMv = true
	r.docker.mu.Unlock()
	if j := r.recreate(f, "web"); j.Status != jobs.StatusFailed {
		t.Fatalf("job %s", j.Status)
	}
	if c := r.assertOne("after a late rename", "web", true); c.ID != old.ID {
		t.Fatalf("survivor %s, old %s", c.ID, old.ID)
	}
	if len(r.swaps()) != 0 {
		t.Fatalf("swaps %+v", r.swaps())
	}
}

func TestVerifiedSwapSurvivesAFailedCommit(t *testing.T) {
	r := newRig(t)
	old := r.managed("web", "no")
	f := r.editEnv("web", "2")
	ctx := t.Context()
	if _, err := r.st.DB.ExecContext(ctx, "CREATE TRIGGER no_specs BEFORE INSERT ON container_specs BEGIN SELECT RAISE(FAIL, 'disk full'); END"); err != nil {
		t.Fatal(err)
	}
	if j := r.recreate(f, "web"); j.Status == jobs.StatusSucceeded {
		t.Fatal("a failed commit reported success")
	}
	if rows := r.swaps(); len(rows) != 1 || rows[0].Phase != swapVerified {
		t.Fatalf("swap after a failed commit %+v", rows)
	}
	if _, err := r.st.DB.ExecContext(ctx, "DROP TRIGGER no_specs"); err != nil {
		t.Fatal(err)
	}
	if left := r.s.recoverPass(ctx, r.runner, time.Now().Add(time.Minute)); left != 0 {
		t.Fatalf("left %d", left)
	}
	if c := r.assertOne("recovered", "web", true); c.ID == old.ID {
		t.Fatal("a verified container was rolled back")
	}
	if got := r.form("web"); got.Env[0].Value != "2" {
		t.Fatalf("form %+v", got.Env)
	}
	if len(r.swaps()) != 0 {
		t.Fatalf("swaps %+v", r.swaps())
	}
}

func TestRecoverReplacedSkipsClaimedBackups(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	exited := func() *container.State { return &container.State{Status: container.StateExited} }
	free := r.docker.add(container.InspectResponse{Name: "a" + backupMarker + "100", Config: &container.Config{Image: "app:1"}, State: exited()})
	claimed := r.docker.add(container.InspectResponse{Name: "b" + backupMarker + "100", Config: &container.Config{Image: "app:1"}, State: exited()})
	row := *claimed
	row.Name = "/b"
	if _, err := r.s.beginSwap(ctx, "docker", row, "b", false, nil); err != nil {
		t.Fatal(err)
	}
	left, err := r.s.recoverReplaced(ctx, r.runner, r.s.runtimes(ctx)[0], time.Now())
	if err != nil || left != 0 {
		t.Fatalf("left %d: %v", left, err)
	}
	if got := r.docker.get(free.ID); got == nil || got.Name != "/a" {
		t.Fatalf("free backup not restored: %v", r.docker.names())
	}
	if got := r.docker.get(claimed.ID); got == nil || got.Name != "/b"+backupMarker+"100" {
		t.Fatalf("claimed backup touched: %v", r.docker.names())
	}
}
