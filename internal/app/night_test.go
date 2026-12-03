package app

import (
	"testing"
	"time"
)

func TestUntilNight(t *testing.T) {
	loc := time.FixedZone("EET", 2*3600)
	for _, c := range []struct {
		now  time.Time
		want time.Duration
	}{
		{time.Date(2026, 11, 8, 1, 0, 0, 0, loc), 150 * time.Minute},
		{time.Date(2026, 11, 8, 3, 30, 0, 0, loc), 24 * time.Hour},
		{time.Date(2026, 11, 8, 23, 0, 0, 0, loc), 270 * time.Minute},
	} {
		if got := untilNight(c.now); got != c.want {
			t.Fatalf("%s: %s, want %s", c.now, got, c.want)
		}
	}
}
