package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

type pinned map[string]string

func (p pinned) Image(name string) (string, bool)    { r, ok := p[name]; return r, ok }
func (p pinned) Tool(string) (components.Tool, bool) { return components.Tool{}, false }

func TestComponentImagesNeverGoBack(t *testing.T) {
	r := newSwapRig(t, 18)
	t.Cleanup(func() { components.Use(nil) })
	const newer = "docker.io/library/postgres:18.8-alpine3.24@sha256:feed"
	const older = "docker.io/library/postgres:18.6-alpine3.24@sha256:dead"
	steps := []struct {
		name     string
		resolver components.Resolver
		offer    string
		image    string
	}{
		{"floor only", nil, ImageVersion(Images[18]), Images[18]},
		{"newer component", pinned{"postgres-18": newer}, "18.8", newer},
		{"resolver gone after a DB rollback", nil, "", newer},
		{"older component", pinned{"postgres-18": older}, "", newer},
		{"same newer component", pinned{"postgres-18": newer}, "", newer},
	}
	for _, s := range steps {
		components.Use(s.resolver)
		v, err := r.svc.Get(t.Context(), "pg1")
		if err != nil {
			t.Fatal(err)
		}
		if v.Upgrade != s.offer {
			t.Fatalf("%s: offered %q, want %q", s.name, v.Upgrade, s.offer)
		}
		if err := r.svc.RunUpgrade(t.Context(), nopLog{}, "pg1"); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		r.assertHealthy(s.name)
		if r.row.Image != s.image {
			t.Fatalf("%s: runs %s, want %s", s.name, r.row.Image, s.image)
		}
		if got, _ := CurrentImage(18); components.Outdated(r.row.Image, got) {
			t.Fatalf("%s: running image older than the current one", s.name)
		}
	}
}

func TestPoolerImageNeverGoesBack(t *testing.T) {
	r := newSwapRig(t, 18)
	ctx := t.Context()
	t.Cleanup(func() { components.Use(nil) })
	const newer = "ghcr.io/cloudnative-pg/pgbouncer:1.26.1-202612010000-trixie@sha256:feed"
	const newest = "ghcr.io/cloudnative-pg/pgbouncer:1.26.2-202612150000-trixie@sha256:beef"
	if _, err := r.svc.storePooler(ctx, "pg1", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		name     string
		resolver components.Resolver
		image    string
	}{
		{"created on the floor", nil, PoolerImage},
		{"newer component", pinned{"pgbouncer": newer}, newer},
		{"resolver gone", nil, newer},
		{"older component", pinned{"pgbouncer": PoolerImage}, newer},
		{"newest component", pinned{"pgbouncer": newest}, newest},
	}
	for _, s := range steps {
		components.Use(s.resolver)
		if _, err := r.svc.storePooler(ctx, "pg1", []byte("{}")); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		p, err := r.svc.poolerRow(ctx, "pg1")
		if err != nil {
			t.Fatal(err)
		}
		if p.Image != s.image {
			t.Fatalf("%s: pooler %s, want %s", s.name, p.Image, s.image)
		}
		if components.Outdated(p.Image, CurrentPooler()) {
			t.Fatalf("%s: stored pooler older than the current one", s.name)
		}
	}
}

func TestFailedStopDuringAnUpgradeKeepsTheServerUp(t *testing.T) {
	r := newSwapRig(t, 18)
	t.Cleanup(func() { components.Use(nil) })
	components.Use(pinned{"postgres-18": "docker.io/library/postgres:18.8-alpine3.24@sha256:feed"})
	old := r.row.Image
	for _, inject := range []string{"container_remove", "container_stop"} {
		r.docker.fail[inject] = true
		if err := r.svc.RunUpgrade(t.Context(), nopLog{}, "pg1"); err == nil {
			t.Fatalf("%s: upgrade reported success", inject)
		}
		delete(r.docker.fail, inject)
		r.reload()
		if got := r.running(); got == "" || r.row.Image != old {
			t.Fatalf("%s: server running %q, row %s", inject, got, r.row.Image)
		}
	}
}

func TestUpgradeIsRefusedWhileTheInstanceIsBusy(t *testing.T) {
	r := newSwapRig(t, 18)
	r.svc.runner = jobs.NewRunner(r.st, events.NewBroker(), 1)
	r.svc.runner.Register(jobs.Kind{Name: JobUpgrade, Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
	release, ok := r.svc.runner.TryHold("pg:pg1")
	if !ok {
		t.Fatal("hold")
	}
	if id, err := r.svc.SubmitUpgrade(t.Context(), "pg1", "system"); !errors.Is(err, ErrJobActive) || id != "" {
		t.Fatalf("queued behind another job: %q %v", id, err)
	}
	release()
	if id, err := r.svc.SubmitUpgrade(t.Context(), "pg1", "system"); err != nil || id == "" {
		t.Fatalf("free instance: %q %v", id, err)
	}
}
