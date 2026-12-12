package backups

import (
	"slices"
	"testing"
	"time"
)

func TestDevWaits(t *testing.T) {
	s := NewService(Deps{})
	s.SetWaits(0, 0, 0)
	if got := s.walStageAt(storageView{id: "s"}, "pg").settle; got != walSettle {
		t.Fatalf("production WAL settle %s", got)
	}
	if want := []time.Duration{15 * time.Second, time.Minute}; !slices.Equal(s.delay, want) {
		t.Fatalf("production retry delays %v, want %v", s.delay, want)
	}
	if got := s.sshTimeouts(); got != "-o ConnectTimeout=20 -o ServerAliveInterval=30" {
		t.Fatalf("production ssh options %q", got)
	}
	s.SetWaits(3*time.Second, 5*time.Second, 4*time.Second)
	if got := s.walStageAt(storageView{id: "s"}, "pg").settle; got != 4*time.Second {
		t.Fatalf("dev WAL settle %s", got)
	}
	if want := []time.Duration{3 * time.Second, 3 * time.Second}; !slices.Equal(s.delay, want) {
		t.Fatalf("dev retry delays %v, want %v", s.delay, want)
	}
	if got := s.sshTimeouts(); got != "-o ConnectTimeout=5 -o ServerAliveInterval=5" {
		t.Fatalf("dev ssh options %q", got)
	}
}
