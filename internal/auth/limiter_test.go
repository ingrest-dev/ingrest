package auth

import (
	"strconv"
	"testing"
	"time"
)

func TestLimiter(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewLimiter()
	l.now = func() time.Time { return now }
	for range limiterFreeFailures - 1 {
		l.Fail("ip")
	}
	if l.Blocked("ip") != 0 {
		t.Fatal("blocked too early")
	}
	l.Fail("ip")
	if d := l.Blocked("ip"); d != limiterBaseLock {
		t.Fatalf("lock = %v", d)
	}
	l.Fail("ip")
	if d := l.Blocked("ip"); d != 2*limiterBaseLock {
		t.Fatalf("lock = %v", d)
	}
	now = now.Add(3 * time.Minute)
	if l.Blocked("ip") != 0 {
		t.Fatal("lock did not expire")
	}
	l.Reset("ip")
	if l.Blocked("ip") != 0 {
		t.Fatal("reset failed")
	}
}

func TestLimiterIPv6Prefix(t *testing.T) {
	l := NewLimiter()
	for i := range limiterFreeFailures {
		l.Fail("2001:db8:1:2::" + strconv.Itoa(i+1))
	}
	if l.Blocked("2001:db8:1:2:ffff::9") == 0 {
		t.Fatal("addresses in one /64 must share a lock")
	}
	if l.Blocked("2001:db8:1:3::1") != 0 {
		t.Fatal("another /64 must not be locked")
	}
	l.Fail("token|2001:db8:9:9::1")
	if l.state["token|2001:db8:9:9::"] == nil {
		t.Fatal("prefixed key not normalized")
	}
}

func TestLimiterForgetsOldFailures(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewLimiter()
	l.now = func() time.Time { return now }
	for range limiterFreeFailures - 1 {
		l.Fail("ip")
	}
	now = now.Add(limiterForget + time.Minute)
	l.Fail("ip")
	if l.Blocked("ip") != 0 {
		t.Fatal("old failures must not count")
	}
}

func TestLimiterBounded(t *testing.T) {
	l := NewLimiter()
	for i := range limiterMaxEntries + 10 {
		l.Fail("10." + strconv.Itoa(i>>16&255) + "." + strconv.Itoa(i>>8&255) + "." + strconv.Itoa(i&255))
	}
	if len(l.state) > limiterMaxEntries {
		t.Fatalf("state grew to %d", len(l.state))
	}
}

func TestLimiterGCKeepsLiveCounters(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewLimiter()
	l.now = func() time.Time { return now }
	for range limiterFreeFailures - 1 {
		l.Fail("victim")
	}
	for i := range limiterGCAt {
		l.Fail("key" + strconv.Itoa(i))
	}
	l.Fail("victim")
	if l.Blocked("victim") == 0 {
		t.Fatal("a sweep below the cap dropped a live failure counter")
	}
}

func TestLimiterGCDropsForgottenKeys(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewLimiter()
	l.now = func() time.Time { return now }
	for i := range limiterGCAt {
		l.Fail("key" + strconv.Itoa(i))
	}
	now = now.Add(limiterForget + time.Minute)
	l.Fail("fresh")
	if len(l.state) != 1 {
		t.Fatalf("%d entries left after the sweep", len(l.state))
	}
}

func TestLimiterAtTheCapKeepsLocksAndCounts(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewLimiter()
	l.now = func() time.Time { return now }
	for range limiterFreeFailures {
		l.Fail("victim")
	}
	flood := func(i int) string { return "flood" + strconv.Itoa(i) }
	shrinks, prev := 0, len(l.state)
	steps := 3 * limiterMaxEntries
	for i := range steps {
		l.Fail(flood(i))
		n := len(l.state)
		if n > limiterMaxEntries {
			t.Fatalf("step %d: %d entries over the cap", i, n)
		}
		if n < prev {
			shrinks++
		}
		prev = n
		if l.Blocked("victim") == 0 {
			t.Fatalf("step %d: fresh keys evicted a locked one", i)
		}
		if i == 2*limiterMaxEntries {
			for range limiterFreeFailures {
				l.Fail("attacker")
			}
			if l.Blocked("attacker") == 0 {
				t.Fatal("a key at the cap never locks")
			}
		}
		now = now.Add(time.Millisecond)
	}
	if limit := steps/(limiterMaxEntries/8) + 2; shrinks > limit {
		t.Fatalf("%d sweeps in %d calls, want at most %d", shrinks, steps, limit)
	}
}

func TestLimiterAtTheCapStaysCheap(t *testing.T) {
	l := NewLimiter()
	for i := range limiterMaxEntries {
		for range limiterFreeFailures {
			l.Fail("locked" + strconv.Itoa(i))
		}
	}
	start := time.Now()
	for i := range 20000 {
		l.Fail("new" + strconv.Itoa(i))
		if done, err := l.Begin("owner"); err == nil {
			done(false)
		}
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("40000 calls at the cap took %s", took)
	}
	if len(l.state) > limiterMaxEntries {
		t.Fatalf("%d entries over the cap", len(l.state))
	}
}

func TestLimiterFullOfLocksStillLocks(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewLimiter()
	l.now = func() time.Time { return now }
	for i := range limiterMaxEntries - 1 {
		for range limiterFreeFailures {
			l.Fail("locked" + strconv.Itoa(i))
		}
	}
	for i := range 3 {
		key := "attacker" + strconv.Itoa(i)
		for j := range 2 * limiterFreeFailures {
			l.Fail(key)
			l.Fail("noise" + strconv.Itoa(i) + "-" + strconv.Itoa(j))
		}
		if l.Blocked(key) == 0 {
			t.Fatalf("round %d: a key never locks while the table is full of locks", i)
		}
		if len(l.state) > limiterMaxEntries {
			t.Fatalf("round %d: %d entries over the cap", i, len(l.state))
		}
		now = now.Add(time.Second)
	}
}
