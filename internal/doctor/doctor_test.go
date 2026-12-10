package doctor

import (
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/config"
)

func TestCheckDev(t *testing.T) {
	if c := checkDev(config.Dev{}); c.Status != StatusOK {
		t.Fatalf("no test settings: %+v", c)
	}
	c := checkDev(config.Dev{InsecureSkip2FA: true, RateLimitExempt: []string{"10.0.0.2"}})
	if c.Status != StatusWarn || !strings.Contains(c.Detail, "dev.insecure_skip_2fa, dev.rate_limit_exempt") {
		t.Fatalf("test settings on: %+v", c)
	}
}
