package containers

import (
	"errors"
	"testing"

	"github.com/moby/moby/api/types/container"
)

func TestComposeAppIsNotAStack(t *testing.T) {
	for project, want := range map[string]string{"shop": "shop", "ingrest-app-shop": "", "": ""} {
		if got := stackOf(project); got != want {
			t.Fatalf("stackOf(%q) = %q, want %q", project, got, want)
		}
	}
	app := container.InspectResponse{Config: &container.Config{Labels: map[string]string{LabelProject: "ingrest-app-shop", LabelApp: "a1"}}}
	if err := replaceable(app); !errors.Is(err, ErrAppContainer) {
		t.Fatalf("compose app container: %v", err)
	}
	stack := container.InspectResponse{Config: &container.Config{Labels: map[string]string{LabelProject: "shop"}}}
	if err := replaceable(stack); !errors.Is(err, ErrCompose) {
		t.Fatalf("stack container: %v", err)
	}
}
