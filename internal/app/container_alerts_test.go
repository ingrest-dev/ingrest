package app

import (
	"context"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/alerts"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/events"
)

func TestContainerUpdateAlertsFollowUpdateEvents(t *testing.T) {
	a := &App{}
	calls := 0
	get := func() {
		_, _ = a.ctrUpdates.get(t.Context(), libraryReuse, func(context.Context) ([]alerts.ContainerUpdate, error) {
			calls++
			return nil, nil
		})
	}
	ch := make(chan events.Event)
	done := make(chan struct{})
	go func() {
		a.resetContainerUpdates(ch)
		close(done)
	}()
	get()
	for _, c := range []struct {
		typ  string
		want int
		data any
	}{
		{"event", 1, containers.ContainerEvent{Type: "container", Action: "health_status"}},
		{"image", 2, containers.ContainerEvent{Type: "image", Action: "update-check"}},
		{"event", 2, containers.ContainerEvent{Type: "image", Action: "pull"}},
		{"event", 3, containers.ContainerEvent{Type: "container", Action: "destroy"}},
		{"event", 4, containers.ContainerEvent{Type: "container", Action: "create"}},
		{"event", 4, containers.ContainerEvent{Type: "container", Action: "start"}},
	} {
		ch <- events.Event{Topic: containers.TopicEvents, Type: c.typ, Data: c.data}
		ch <- events.Event{Topic: "sync"}
		get()
		if calls != c.want {
			t.Fatalf("after %s: %d loads, want %d", c.typ, calls, c.want)
		}
	}
	close(ch)
	<-done
}

func TestContainerUpdateAlertsNameFailedContainers(t *testing.T) {
	items := []containers.ContainerUpdateItem{
		{Name: "db", Runtime: "docker", Image: "postgres:17.2", Tag: "17.2", Status: "current", When: "notify", Updatable: true},
		{Name: "old-db", Runtime: "docker", Image: "postgres:16.4", Tag: "16.4", Status: "current", When: "notify", Updatable: true},
		{Name: "new-db", Runtime: "docker", Image: "postgres:17.4", Tag: "17.4", Status: "current", When: "notify", Updatable: true},
		{Name: "db-replica", Runtime: "docker", Image: "docker.io/library/postgres:17.2", Tag: "17.2", Status: "update", Kind: "tag", TargetTag: "17.4", When: "notify", Updatable: true},
		{Name: "rl-db", Runtime: "docker@rl1", Image: "postgres:17.2", Tag: "17.2", Status: "update", Kind: "digest", RemoteDigest: "sha256:abcdef0123456789", When: "window", Updatable: true},
		{Name: "web", Runtime: "docker", Image: "ghcr.io/org/web:1.0.0", Tag: "1.0.0", Status: "update", Kind: "digest", RemoteDigest: "sha256:0123456789abcdef", When: "notify", Updatable: true},
	}
	failed := []containers.FailedUpdate{
		{Runtime: "docker", Repo: "docker.io/library/postgres", Target: "17.3", Reason: "unhealthy"},
		{Runtime: "docker", Repo: "ghcr.io/org/gone", Target: "2.1.0", Reason: "exited"},
		{Runtime: "docker", Repo: "ghcr.io/org/web", Target: "1.0.0@0123456789ab", Reason: "unhealthy"},
		{Runtime: "docker", Repo: "ghcr.io/org/web", Target: "0.9.0@0123456789ab", Reason: "unhealthy"},
	}
	got := containerUpdateAlerts(items, failed)
	want := []alerts.ContainerUpdate{
		{Name: "db-replica", Runtime: "docker", Target: "17.4"},
		{Name: "web", Runtime: "docker", Target: "0123456"},
		{Name: "db", Runtime: "docker", Repo: "docker.io/library/postgres", Target: "17.3", Failed: true, Reason: "unhealthy"},
		{Name: "db-replica", Runtime: "docker", Repo: "docker.io/library/postgres", Target: "17.3", Failed: true, Reason: "unhealthy"},
		{Name: "ghcr.io/org/gone", Runtime: "docker", Repo: "ghcr.io/org/gone", Target: "2.1.0", Failed: true, Reason: "exited"},
		{Name: "web", Runtime: "docker", Repo: "ghcr.io/org/web", Target: "1.0.0@0123456789ab", Failed: true, Reason: "unhealthy"},
		{Name: "ghcr.io/org/web", Runtime: "docker", Repo: "ghcr.io/org/web", Target: "0.9.0@0123456789ab", Failed: true, Reason: "unhealthy"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%d: %+v, want %+v", i, got[i], want[i])
		}
	}
}
