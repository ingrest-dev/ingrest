package apps

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

func TestVolumeNormalize(t *testing.T) {
	ok := []AppVolume{{Name: "data", Path: "/var/lib/app/"}, {Name: "up.loads_1", Path: "/uploads", ReadOnly: true}}
	if err := normalizeVolumes(ok); err != nil || ok[0].Path != "/var/lib/app" {
		t.Fatalf("%v %+v", err, ok)
	}
	for field, list := range map[string][]AppVolume{
		"spec.run.volumes[0].name": {{Name: "Data", Path: "/data"}},
		"spec.run.volumes[1].name": {{Name: "a", Path: "/a"}, {Name: "a", Path: "/b"}},
		"spec.run.volumes[0].path": {{Name: "a", Path: "data"}},
		"spec.run.volumes[1].path": {{Name: "a", Path: "/data"}, {Name: "b", Path: "/data/"}},
	} {
		var fe *fielderr.Error
		if err := normalizeVolumes(list); !errors.As(err, &fe) || fe.Field != field {
			t.Fatalf("%s: %v", field, err)
		}
	}
	for _, p := range []string{"/", "/a:b", "/a,b"} {
		if err := normalizeVolumes([]AppVolume{{Name: "a", Path: p}}); err == nil {
			t.Fatalf("path %q accepted", p)
		}
	}
	st := AppSpec{Source: AppSource{URL: "https://example.com/a/b", Auth: "none"}, Build: AppBuild{Builder: "static", Command: "npm run build"}, Run: AppRun{Volumes: []AppVolume{{Name: "a", Path: "/a"}}}}
	if err := st.normalize(); err != nil || st.Run.Volumes != nil {
		t.Fatalf("static kept volumes: %v %+v", err, st.Run.Volumes)
	}
	pv := validSpec()
	pv.Run.Volumes = []AppVolume{{Name: "a", Path: "/a"}}
	if previewSpec(pv, PreviewInfo{Ref: "x", Domain: "p.example.com"}).Run.Volumes != nil {
		t.Fatal("a preview mounts the parent volumes")
	}
}

func TestVolumeEditSequence(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, func(sp *AppSpec) {
		sp.Run.Strategy = "recreate"
		sp.Run.Volumes = []AppVolume{{Name: "data", Path: "/data"}}
	})
	ctx := t.Context()
	setVolumes := func(v []AppVolume) {
		t.Helper()
		a, err := r.svc.Get(ctx, r.app.ID)
		if err != nil {
			t.Fatal(err)
		}
		sp := a.Spec
		sp.Run.Volumes = v
		if _, err := r.svc.Update(ctx, r.app.ID, AppInput{Name: a.Name, Spec: sp}); err != nil {
			t.Fatal(err)
		}
	}
	mounts := func(step string) []string {
		t.Helper()
		run := r.docker.running(r.app.ID)
		if len(run) != 1 {
			t.Fatalf("%s: running %v", step, run)
		}
		var out []string
		for _, m := range r.docker.get(run[0]).Mounts {
			if m.Type != "volume" {
				t.Fatalf("%s: mount type %s", step, m.Type)
			}
			out = append(out, m.Source+":"+m.Target)
		}
		slices.Sort(out)
		return out
	}
	vols := func() []string {
		r.docker.mu.Lock()
		defer r.docker.mu.Unlock()
		var out []string
		for name, labels := range r.docker.vols {
			if labels[LabelApp] == r.app.ID {
				out = append(out, name)
			}
		}
		slices.Sort(out)
		return out
	}
	step := func(name string, wantMounts, wantVols []string) {
		t.Helper()
		if _, j := r.deploy(t); j.Status != jobs.StatusSucceeded {
			t.Fatalf("%s: %s %s", name, j.Status, j.Error)
		}
		r.invariants(t, name)
		if got := mounts(name); !slices.Equal(got, wantMounts) {
			t.Fatalf("%s: mounts %v, want %v", name, got, wantMounts)
		}
		if got := vols(); !slices.Equal(got, wantVols) {
			t.Fatalf("%s: volumes %v, want %v", name, got, wantVols)
		}
	}
	data, files := "ingrest-app-shop-data", "ingrest-app-shop-files"

	step("first deploy creates the volume", []string{data + ":/data"}, []string{data})
	step("redeploy reuses it", []string{data + ":/data"}, []string{data})

	setVolumes([]AppVolume{{Name: "files", Path: "/data"}})
	step("a renamed volume starts empty and the old one stays", []string{files + ":/data"}, []string{data, files})

	setVolumes(nil)
	step("removed volumes keep their data", nil, []string{data, files})

	setVolumes([]AppVolume{{Name: "data", Path: "/srv"}, {Name: "files", Path: "/files", ReadOnly: true}})
	step("volumes come back with their data", []string{data + ":/srv", files + ":/files"}, []string{data, files})

	other, err := r.svc.Create(ctx, AppInput{Name: "other", Spec: validSpec(), KeyID: mustKey(t, r.svc)})
	if err != nil {
		t.Fatal(err)
	}
	r.docker.mu.Lock()
	r.docker.vols["ingrest-app-shop-cache"] = map[string]string{LabelApp: other.ID}
	r.docker.mu.Unlock()
	setVolumes([]AppVolume{{Name: "data", Path: "/srv"}, {Name: "cache", Path: "/cache"}})
	_, j := r.deploy(t)
	if j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "belongs to another app") {
		t.Fatalf("foreign volume: %s %s", j.Status, j.Error)
	}
	r.invariants(t, "a foreign volume fails the deploy and keeps the live release")

	restore := unreadable(r.svc, "apps", other.ID)
	_, j = r.deploy(t)
	restore()
	if j.Status != jobs.StatusFailed || strings.Contains(j.Error, "deleted app") {
		t.Fatalf("unreadable owner: %s %s", j.Status, j.Error)
	}
	r.invariants(t, "an unreadable owner fails the deploy and keeps the live release")

	if err := r.svc.deps.Store.Q.DeleteApp(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	step("a volume of a deleted app with the same name is reused", []string{"ingrest-app-shop-cache:/cache", data + ":/srv"}, []string{data, files})

	jd, err := r.svc.submitDelete(ctx, DeleteParams{AppID: r.app.ID}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.wait(t, jd.ID); got.Status != jobs.StatusSucceeded {
		t.Fatalf("delete: %s %s", got.Status, got.Error)
	}
	if got := vols(); !slices.Equal(got, []string{data, files}) {
		t.Fatalf("delete without volumes removed %v", got)
	}
}

func TestDeleteWithVolumes(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, func(sp *AppSpec) { sp.Run.Volumes = []AppVolume{{Name: "data", Path: "/data"}} })
	if _, j := r.deploy(t); j.Status != jobs.StatusSucceeded {
		t.Fatalf("deploy: %s %s", j.Status, j.Error)
	}
	j, err := r.svc.submitDelete(t.Context(), DeleteParams{AppID: r.app.ID, Volumes: true}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.wait(t, j.ID); got.Status != jobs.StatusSucceeded {
		t.Fatalf("delete: %s %s", got.Status, got.Error)
	}
	r.docker.mu.Lock()
	defer r.docker.mu.Unlock()
	if len(r.docker.vols) != 0 {
		t.Fatalf("volumes left: %v", r.docker.vols)
	}
}

func TestUncoveredImageVolumes(t *testing.T) {
	got := uncovered(map[string]struct{}{"/data": {}, "/var/lib/x/": {}, "/logs": {}}, []AppVolume{{Name: "d", Path: "/data"}, {Name: "x", Path: "/var/lib/x"}})
	if !slices.Equal(got, []string{"/logs"}) {
		t.Fatalf("%v", got)
	}
}

func TestUnreadableReleaseIsNotMissing(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t, nil)
	rel, j := r.deploy(t)
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("deploy: %s %s", j.Status, j.Error)
	}
	ctx := t.Context()
	restore := unreadable(r.svc, "app_releases", rel.ID)
	defer restore()
	if _, err := r.svc.NewRelease(ctx, r.app.ID, ReleaseRequest{From: rel.ID, Restart: true, Trigger: "manual", Actor: "t"}); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("rollback to an unreadable release: %v", err)
	}
	if err := r.svc.RunDeploy(ctx, nil, DeployParams{AppID: r.app.ID, ReleaseID: rel.ID}); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("deploy of an unreadable release: %v", err)
	}
}
