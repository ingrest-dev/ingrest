package apps

import (
	"testing"

	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/jobs"
)

func TestRootlessDeploySequence(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, nil)
	rl := newFakeDocker(t)
	r.svc.deps.Engines = apiEngines{cli: r.docker.cli, rootless: map[string]*client.Client{"rl1": rl.cli}}
	ctx := t.Context()
	setRuntime := func(name string) error {
		a, err := r.svc.Get(ctx, r.app.ID)
		if err != nil {
			t.Fatal(err)
		}
		sp := a.Spec
		sp.Run.Runtime = name
		_, err = r.svc.Update(ctx, r.app.ID, AppInput{Name: a.Name, Spec: sp})
		return err
	}
	where := func(step string, rootful, rootless int) {
		t.Helper()
		if got := len(r.docker.running(r.app.ID)); got != rootful {
			t.Fatalf("%s: %d running in the system Docker, want %d", step, got, rootful)
		}
		if got := len(rl.running(r.app.ID)); got != rootless {
			t.Fatalf("%s: %d running in docker@rl1, want %d", step, got, rootless)
		}
	}

	if err := setRuntime("docker@nobody"); err == nil {
		t.Fatal("an unknown runtime was accepted")
	}
	if err := setRuntime("docker@rl1"); err != nil {
		t.Fatal(err)
	}
	if _, j := r.deploy(t); j.Status != jobs.StatusSucceeded {
		t.Fatalf("rootless deploy: %s %s", j.Status, j.Error)
	}
	where("rootless deploy", 0, 1)
	if _, j := r.deploy(t); j.Status != jobs.StatusSucceeded {
		t.Fatalf("second rootless deploy: %s %s", j.Status, j.Error)
	}
	where("second rootless deploy", 0, 1)

	a, _ := r.svc.Get(ctx, r.app.ID)
	sp := a.Spec
	sp.Run.Runtime = "docker"
	if _, err := r.svc.Update(ctx, r.app.ID, AppInput{Name: a.Name, Spec: sp}); err == nil {
		t.Fatal("the runtime of a deployed app changed")
	}
}
