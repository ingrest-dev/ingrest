package app

import (
	"slices"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/containers"
)

func TestRebootNamesSkipOnDemandSystemContainers(t *testing.T) {
	list := []containers.ContainerSummary{
		{Name: "web", Runtime: "docker", State: "running", RestartPolicy: "no"},
		{Name: "ingrest-edge", Runtime: "docker", State: "running", System: true, RestartPolicy: "unless-stopped"},
		{Name: "ingrest-buildkit", Runtime: "docker", State: "running", System: true, RestartPolicy: "no"},
		{Name: "db", Runtime: "rl1", State: "running", RestartPolicy: "always"},
		{Name: "old", Runtime: "docker", State: "exited"},
	}
	got := rebootNames(list)
	if want := []string{"web", "ingrest-edge", "rl1/db"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
