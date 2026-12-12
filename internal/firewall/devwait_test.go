package firewall

import (
	"testing"
	"time"
)

func TestTickSetting(t *testing.T) {
	s := &Service{}
	s.SetTick(0)
	if s.every(guardEvery) != guardEvery || s.every(dropLogFlush) != dropLogFlush {
		t.Fatalf("production ticks changed: %s %s", s.every(guardEvery), s.every(dropLogFlush))
	}
	s.SetTick(3 * time.Second)
	if s.every(guardEvery) != 3*time.Second || s.every(dropLogFlush) != 3*time.Second {
		t.Fatalf("dev ticks: %s %s", s.every(guardEvery), s.every(dropLogFlush))
	}
}
