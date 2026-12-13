package panel

import (
	"slices"
	"testing"
	"time"
)

func TestGuardWaitSetting(t *testing.T) {
	after, retry := guardAfter, guardRetryAfter
	t.Cleanup(func() { guardAfter, guardRetryAfter = after, retry })
	SetGuardWait(0)
	if _, service := guardRetry(); guardAfter != 30*time.Second || !slices.Contains(service, "RestartSec=60s") {
		t.Fatalf("production: confirm after %s, guard %v", guardAfter, service)
	}
	SetGuardWait(5 * time.Second)
	if _, service := guardRetry(); guardAfter != 5*time.Second || !slices.Contains(service, "RestartSec=5s") {
		t.Fatalf("dev: confirm after %s, guard %v", guardAfter, service)
	}
}
