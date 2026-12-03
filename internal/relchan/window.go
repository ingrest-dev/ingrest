package relchan

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	WindowLen     = time.Hour
	DefaultWindow = "04:00"

	DeltaPatch   = "patch"
	DeltaMinor   = "minor"
	DeltaMajor   = "major"
	DeltaUnknown = "unknown"

	WhatSecurity = "security"
	WhatPatch    = "patch"
	WhatMinor    = "minor"
	WhatAll      = "all"
)

var clock = regexp.MustCompile(`^([01][0-9]|2[0-3]):([0-5][0-9])$`)

type Window struct {
	Start time.Duration
	Len   time.Duration
}

func ParseWindow(s string) (Window, error) {
	m := clock.FindStringSubmatch(s)
	if m == nil {
		return Window{}, fmt.Errorf("window start %q must look like 04:00", s)
	}
	h, _ := strconv.Atoi(m[1])
	mm, _ := strconv.Atoi(m[2])
	return Window{Start: time.Duration(h)*time.Hour + time.Duration(mm)*time.Minute, Len: WindowLen}, nil
}

func MustWindow(s string) Window {
	w, err := ParseWindow(s)
	if err != nil {
		w, _ = ParseWindow(DefaultWindow)
	}
	return w
}

func (w Window) startOn(day time.Time) time.Time {
	y, m, d := day.Date()
	return time.Date(y, m, d, int(w.Start/time.Hour), int(w.Start%time.Hour/time.Minute), 0, 0, day.Location())
}

func (w Window) Current(t time.Time) (time.Time, bool) {
	for _, day := range []time.Time{t, t.AddDate(0, 0, -1)} {
		s := w.startOn(day)
		if !t.Before(s) && t.Before(s.Add(w.Len)) {
			return s, true
		}
	}
	return time.Time{}, false
}

func (w Window) Contains(t time.Time) bool {
	_, ok := w.Current(t)
	return ok
}

func (w Window) Next(t time.Time) time.Time {
	s := w.startOn(t)
	if !s.After(t) {
		s = w.startOn(t.AddDate(0, 0, 1))
	}
	return s
}

func (w Window) End() string { return FormatClock(w.Start + w.Len) }

func FormatClock(d time.Duration) string {
	d %= 24 * time.Hour
	return fmt.Sprintf("%02d:%02d", int(d.Hours()), int(d.Minutes())%60)
}

func numbers(v string) []int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	v, _, _ = strings.Cut(v, "+")
	v, _, _ = strings.Cut(v, "-")
	var out []int
	for _, p := range strings.Split(v, ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil
		}
		out = append(out, n)
	}
	return out
}

func Older(candidate, current string) bool {
	a, b := numbers(candidate), numbers(current)
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	return slices.Compare(a, b) < 0
}

func Delta(current, candidate string) string {
	a, b := numbers(current), numbers(candidate)
	if len(a) == 0 || len(b) == 0 {
		return DeltaUnknown
	}
	for i := range min(len(a), len(b)) {
		if a[i] == b[i] {
			continue
		}
		switch i {
		case 0:
			return DeltaMajor
		case 1:
			return DeltaMinor
		}
		return DeltaPatch
	}
	return DeltaPatch
}

func Allows(what string, security bool, delta string) bool {
	switch what {
	case WhatAll:
		return true
	case WhatMinor:
		return delta == DeltaPatch || delta == DeltaMinor || security && delta == DeltaUnknown
	case WhatPatch:
		return delta == DeltaPatch || security && (delta == DeltaMinor || delta == DeltaUnknown)
	case WhatSecurity:
		return security && delta != DeltaMajor
	}
	return false
}
