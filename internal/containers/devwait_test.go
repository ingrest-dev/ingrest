package containers

import (
	"testing"
	"time"
)

func TestDevWaits(t *testing.T) {
	s := NewService(nil, nil, Deps{})
	s.SetWaits(0, 0)
	if s.removeWait() != removeTimeout || s.RecoverTask(nil).Every != time.Minute {
		t.Fatalf("production: remove %s, recover every %s", s.removeWait(), s.RecoverTask(nil).Every)
	}
	s.SetWaits(30*time.Second, 10*time.Second)
	if s.removeWait() != 30*time.Second || s.RecoverTask(nil).Every != 10*time.Second {
		t.Fatalf("dev: remove %s, recover every %s", s.removeWait(), s.RecoverTask(nil).Every)
	}
	if pruneWait(PruneImages) != removeTimeout {
		t.Fatal("image prune lost its own limit")
	}
}
