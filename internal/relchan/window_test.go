package relchan

import (
	"testing"
	"time"
)

func TestWindowAcrossMidnight(t *testing.T) {
	at := func(d, h, m int) time.Time { return time.Date(2026, 11, d, h, m, 0, 0, time.UTC) }
	cases := []struct {
		start string
		now   time.Time
		in    bool
		cur   time.Time
		next  time.Time
	}{
		{"04:00", at(20, 3, 59), false, time.Time{}, at(20, 4, 0)},
		{"04:00", at(20, 4, 0), true, at(20, 4, 0), at(21, 4, 0)},
		{"04:00", at(20, 4, 59), true, at(20, 4, 0), at(21, 4, 0)},
		{"04:00", at(20, 5, 0), false, time.Time{}, at(21, 4, 0)},
		{"23:30", at(21, 0, 15), true, at(20, 23, 30), at(21, 23, 30)},
		{"23:30", at(21, 0, 30), false, time.Time{}, at(21, 23, 30)},
	}
	for _, c := range cases {
		w, err := ParseWindow(c.start)
		if err != nil {
			t.Fatal(err)
		}
		cur, in := w.Current(c.now)
		if in != c.in || !cur.Equal(c.cur) || !w.Next(c.now).Equal(c.next) || w.Contains(c.now) != c.in {
			t.Errorf("%s at %s: in %v cur %s next %s", c.start, c.now, in, cur, w.Next(c.now))
		}
	}
	if MustWindow("23:30").End() != "00:30" || MustWindow("bad").End() != "05:00" {
		t.Fatal("window end")
	}
	for _, bad := range []string{"4:00", "24:00", "04:60", ""} {
		if _, err := ParseWindow(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestPolicyLevelsNest(t *testing.T) {
	deltas := []struct{ from, to, want string }{
		{"0.1.0", "0.1.1", DeltaPatch},
		{"v0.1.0", "0.2.0", DeltaMinor},
		{"0.1.0", "1.0.0", DeltaMajor},
		{"1.31.7.4", "1.31.8.1", DeltaPatch},
		{"1.31.8.1", "1.31.8.1-security", DeltaPatch},
		{"29.1.2", "29.1.3", DeltaPatch},
		{"18.6", "18.7", DeltaMinor},
		{"", "1.0.0", DeltaUnknown},
		{"abc", "1.0.0", DeltaUnknown},
	}
	for _, d := range deltas {
		if got := Delta(d.from, d.to); got != d.want {
			t.Errorf("%s → %s: %s, want %s", d.from, d.to, got, d.want)
		}
	}
	levels := []string{WhatSecurity, WhatPatch, WhatMinor, WhatAll}
	for _, delta := range []string{DeltaPatch, DeltaMinor, DeltaMajor, DeltaUnknown} {
		for _, sec := range []bool{false, true} {
			prev := false
			for _, what := range levels {
				ok := Allows(what, sec, delta)
				if prev && !ok {
					t.Errorf("%s refuses a %s update that a narrower level allows", what, delta)
				}
				if sec && delta != DeltaMajor && !ok {
					t.Errorf("%s refuses a security %s update", what, delta)
				}
				if delta == DeltaUnknown && !sec && ok != (what == WhatAll) {
					t.Errorf("%s takes an unparsable version that is not a security release: %v", what, ok)
				}
				if delta == DeltaMajor && ok != (what == WhatAll) {
					t.Errorf("%s major update (security %v): %v, only %s takes majors", what, sec, ok, WhatAll)
				}
				prev = ok
			}
		}
	}
	if Allows(WhatPatch, false, DeltaMinor) || !Allows(WhatMinor, false, DeltaMinor) || Allows(WhatMinor, false, DeltaMajor) || Allows("", true, DeltaPatch) || Allows(WhatSecurity, false, DeltaPatch) {
		t.Fatal("levels")
	}
}

func TestWindowKeepsWallClockAcrossDST(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Helsinki")
	if err != nil {
		t.Skip(err)
	}
	w := MustWindow("04:00")
	for _, day := range []time.Time{time.Date(2026, 3, 29, 12, 0, 0, 0, loc), time.Date(2026, 10, 25, 12, 0, 0, 0, loc)} {
		s := w.startOn(day)
		if s.Hour() != 4 || s.Minute() != 0 {
			t.Errorf("%s: window starts at %s", day.Format(time.DateOnly), s.Format(time.Kitchen))
		}
		if !w.Contains(time.Date(day.Year(), day.Month(), day.Day(), 4, 30, 0, 0, loc)) {
			t.Errorf("%s: 04:30 outside the window", day.Format(time.DateOnly))
		}
	}
}
