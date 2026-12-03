package logs

import (
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestShieldLineFingerprint(t *testing.T) {
	e := db.ShieldEvent{At: time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC), Source: "web", Action: "block", IP: "198.51.100.7", Ja4: "t13d3013h2_1d37bd780c83_8537cf56674e"}
	if got := shieldLine(e).Fields["ja4"]; got != e.Ja4 {
		t.Fatalf("ja4 field %q", got)
	}
	e.Ja4 = ""
	if _, ok := shieldLine(e).Fields["ja4"]; ok {
		t.Fatal("empty ja4 field")
	}
}
