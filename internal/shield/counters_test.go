package shield

import (
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestSlowAttackerSurvivesKeyFlood(t *testing.T) {
	r := newEdgeRig(t.TempDir(), storetest.Open(t))
	r.m.counters = newCounterSet(8)
	slow := func() { r.hit(proxied("intranet", "203.0.113.77", "10.0.0.1", 403, "r2:block")) }
	slow()
	slow()
	for j := range 200 {
		r.now = r.now.Add(time.Second)
		r.hit(proxied("intranet", fmt.Sprintf("198.18.%d.%d", j/100, j%100), "10.0.0.1", 403, "r2:block"))
	}
	slow()
	if _, ok := r.snapshot(t).Bans["lan|cb00714d"]; !ok {
		t.Fatalf("a flood of one-off addresses wiped the count of a repeat offender: %v", r.snapshot(t).Bans)
	}
	if len(r.m.counters.m) > 8 {
		t.Fatalf("counters over the cap: %d", len(r.m.counters.m))
	}
}

func TestCounterSetInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := newCounterSet(rapid.IntRange(1, 6).Draw(t, "max"))
		now := time.Unix(0, 0)
		keys := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
		t.Repeat(map[string]func(*rapid.T){
			"touch": func(t *rapid.T) {
				now = now.Add(time.Second)
				key := rapid.SampledFrom(keys).Draw(t, "key")
				before := s.m[key]
				var warm []string
				for e := s.warm.Front(); e != nil; e = e.Next() {
					warm = append(warm, e.Value.(string))
				}
				c := s.touch(key, now)
				if s.m[key] != c || !c.seen.Equal(now) {
					t.Fatalf("touched %s is not stored", key)
				}
				if before == nil && s.fresh.Len() == 0 && len(warm) > 0 && s.m[warm[0]] != nil && len(s.m) == s.max {
					t.Fatalf("eviction skipped the oldest repeat counter %s", warm[0])
				}
			},
			"drop": func(t *rapid.T) {
				s.drop(rapid.SampledFrom(keys).Draw(t, "key"))
			},
			"idle": func(t *rapid.T) {
				before := now.Add(-time.Duration(rapid.IntRange(0, 5).Draw(t, "age")) * time.Second)
				s.idle(before)
				for k, c := range s.m {
					if c.seen.Before(before) {
						t.Fatalf("idle counter %s kept", k)
					}
				}
			},
			"": func(t *rapid.T) {
				if len(s.m) > s.max || len(s.m) != s.fresh.Len()+s.warm.Len() {
					t.Fatalf("counters %d, cap %d, lists %d+%d", len(s.m), s.max, s.fresh.Len(), s.warm.Len())
				}
				for _, l := range []struct {
					name string
					warm bool
				}{{"fresh", false}, {"warm", true}} {
					list := s.fresh
					if l.warm {
						list = s.warm
					}
					var prev time.Time
					for e := list.Front(); e != nil; e = e.Next() {
						c := s.m[e.Value.(string)]
						if c == nil || c.el != e || (c.hits > 1) != l.warm || c.seen.Before(prev) {
							t.Fatalf("%s list out of order or class at %v", l.name, e.Value)
						}
						prev = c.seen
					}
				}
			},
		})
	})
}
