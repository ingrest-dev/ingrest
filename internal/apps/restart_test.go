package apps

import (
	"slices"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/jobs"
)

func TestRestartAppliesEnvSequence(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, nil)
	ctx := t.Context()
	if _, err := r.svc.Restart(ctx, r.app.ID, "t"); err == nil {
		t.Fatal("restart without a live release accepted")
	}
	first, j := r.deploy(t)
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("deploy: %s %s", j.Status, j.Error)
	}
	live := func(step string) *fakeContainer {
		t.Helper()
		run := r.docker.running(r.app.ID)
		if len(run) != 1 {
			t.Fatalf("%s: running %v", step, run)
		}
		return r.docker.get(run[0])
	}
	image := live("deploy").Image
	setEnv := func(key, value string) {
		t.Helper()
		a, err := r.svc.Get(ctx, r.app.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.svc.Update(ctx, r.app.ID, AppInput{Name: a.Name, Spec: a.Spec, Env: []AppEnvInput{{Key: key, Value: &value}}}); err != nil {
			t.Fatal(err)
		}
	}
	restart := func(step string) {
		t.Helper()
		job, err := r.svc.Restart(ctx, r.app.ID, "t")
		if err != nil {
			t.Fatal(err)
		}
		if got := r.wait(t, job); got.Status != jobs.StatusSucceeded {
			t.Fatalf("%s: %s %s", step, got.Status, got.Error)
		}
		r.invariants(t, step)
		if c := live(step); c.Image != image {
			t.Fatalf("%s: image %q, want the live image %q without a build", step, c.Image, image)
		}
	}

	setEnv("GREETING", "hello")
	if slices.Contains(live("env saved").Env, "GREETING=hello") {
		t.Fatal("env applied before restart")
	}
	restart("restart applies env")
	if !slices.Contains(live("restart").Env, "GREETING=hello") {
		t.Fatalf("env not applied: %v", live("restart").Env)
	}
	setEnv("GREETING", "bye")
	restart("second restart")
	env := live("second restart").Env
	if !slices.Contains(env, "GREETING=bye") || slices.Contains(env, "GREETING=hello") {
		t.Fatalf("env after second restart: %v", env)
	}
	if st := r.status(t, first.ID); st != "succeeded" {
		t.Fatalf("first release %s", st)
	}
}
