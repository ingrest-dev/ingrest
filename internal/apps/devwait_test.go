package apps

import (
	"testing"
	"time"
)

func TestRefsTimeoutSetting(t *testing.T) {
	keep := refsTimeout
	t.Cleanup(func() { refsTimeout = keep })
	SetRefsTimeout(0)
	if refsTimeout != 30*time.Second {
		t.Fatalf("production timeout %s", refsTimeout)
	}
	SetRefsTimeout(10 * time.Second)
	if refsTimeout != 10*time.Second {
		t.Fatalf("dev timeout %s", refsTimeout)
	}
}
