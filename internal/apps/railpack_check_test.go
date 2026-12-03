package apps

import (
	"testing"

	"github.com/ingrest-dev/ingrest/internal/components"
)

func TestRailpackCheckKilledByDockerIsNotARejection(t *testing.T) {
	for _, tc := range []struct {
		code     int
		ok, held bool
	}{{0, true, false}, {1, false, true}, {137, false, false}, {143, false, false}} {
		err := railpackResult(tc.code, []byte("out"))
		if (err == nil) != tc.ok || components.IsRejected(err) != tc.held {
			t.Fatalf("exit %d: %v (rejected %v)", tc.code, err, components.IsRejected(err))
		}
	}
}
