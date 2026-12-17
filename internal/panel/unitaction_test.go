package panel

import (
	"errors"
	"os/exec"
	"testing"
)

func TestStoppedWithUnit(t *testing.T) {
	for _, c := range []struct {
		script string
		want   bool
	}{
		{"kill -TERM $$", true},
		{"kill -KILL $$", false},
		{"kill -INT $$", false},
		{"exit 1", false},
		{"exit 143", false},
	} {
		err := exec.CommandContext(t.Context(), "sh", "-c", c.script).Run()
		if got := stoppedWithUnit(err); got != c.want {
			t.Errorf("%q: %v, want %v (err %v)", c.script, got, c.want, err)
		}
	}
	for _, err := range []error{nil, errors.New("signal: terminated"), exec.ErrNotFound} {
		if stoppedWithUnit(err) {
			t.Errorf("%v counts as a unit stop", err)
		}
	}
}
