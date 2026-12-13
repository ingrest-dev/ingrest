package alerts

import (
	"testing"
	"time"
)

func TestEvalIntervalSetting(t *testing.T) {
	s := &Service{}
	s.SetEvalInterval(0)
	if s.evalEvery() != evalInterval {
		t.Fatalf("production interval %s", s.evalEvery())
	}
	s.SetEvalInterval(5 * time.Second)
	if s.evalEvery() != 5*time.Second {
		t.Fatalf("dev interval %s", s.evalEvery())
	}
}
