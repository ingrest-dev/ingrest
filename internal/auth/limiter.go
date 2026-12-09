package auth

import (
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/httpx"
)

const (
	limiterFreeFailures = 5
	limiterBaseLock     = time.Minute
	limiterMaxLock      = time.Hour
	limiterForget       = 24 * time.Hour
	limiterGCAt         = 1024
	limiterMaxEntries   = 16384

	accountFreeFailures = 20
	accountMaxLock      = 15 * time.Minute
	accountKey          = "account"
)

type failureState struct {
	failures    int
	inflight    int
	lockedUntil time.Time
	lastFailure time.Time
}

type Limiter struct {
	mu      sync.Mutex
	state   map[string]*failureState
	now     func() time.Time
	free    int
	maxLock time.Duration
	lastGC  time.Time
	exempt  func(netip.Addr) bool
}

func NewLimiter() *Limiter {
	return newLimiter(limiterFreeFailures, limiterMaxLock)
}

func newLimiter(free int, maxLock time.Duration) *Limiter {
	return &Limiter{state: map[string]*failureState{}, now: time.Now, free: free, maxLock: maxLock}
}

func (l *Limiter) skip(key string) bool {
	if l.exempt == nil {
		return false
	}
	if i := strings.LastIndexByte(key, '|'); i >= 0 {
		key = key[i+1:]
	}
	a, err := netip.ParseAddr(key)
	return err == nil && l.exempt(a)
}

func (l *Limiter) Blocked(key string) time.Duration {
	if l.skip(key) {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	s, ok := l.state[httpx.LimitKey(key)]
	if !ok {
		return 0
	}
	if d := s.lockedUntil.Sub(l.now()); d > 0 {
		return d
	}
	return 0
}

func (l *Limiter) Begin(key string) (func(failed bool), *LockedError) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.gc(now)
	key = httpx.LimitKey(key)
	s, ok := l.state[key]
	if !ok {
		s = &failureState{}
		l.state[key] = s
	}
	if d := s.lockedUntil.Sub(now); d > 0 {
		return nil, &LockedError{RetryAfter: d}
	}
	failures := s.failures
	if now.Sub(s.lastFailure) > limiterForget {
		failures = 0
	}
	if s.inflight >= max(l.free-failures, 1) {
		return nil, &LockedError{RetryAfter: time.Second, Busy: true}
	}
	s.inflight++
	var once sync.Once
	return func(failed bool) {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			s.inflight--
			if failed {
				l.failLocked(key)
			} else if s.inflight == 0 && s.failures == 0 && l.state[key] == s {
				delete(l.state, key)
			}
		})
	}, nil
}

func (l *Limiter) Fail(key string) int {
	if l.skip(key) {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.failLocked(httpx.LimitKey(key))
}

func (l *Limiter) failLocked(key string) int {
	now := l.now()
	l.gc(now)
	s, ok := l.state[key]
	if !ok {
		s = &failureState{}
		l.state[key] = s
	}
	if now.Sub(s.lastFailure) > limiterForget {
		s.failures = 0
	}
	s.failures++
	s.lastFailure = now
	if s.failures >= l.free {
		lock := limiterBaseLock << min(s.failures-l.free, 6)
		s.lockedUntil = now.Add(min(lock, l.maxLock))
	}
	return s.failures
}

func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key = httpx.LimitKey(key)
	if s, ok := l.state[key]; ok && s.inflight > 0 {
		s.failures, s.lockedUntil, s.lastFailure = 0, time.Time{}, time.Time{}
		return
	}
	delete(l.state, key)
}

func (l *Limiter) gc(now time.Time) {
	if len(l.state) < limiterGCAt || len(l.state) < limiterMaxEntries && now.Sub(l.lastGC) < time.Minute {
		return
	}
	l.lastGC = now
	for k, s := range l.state {
		if s.inflight == 0 && now.Sub(s.lastFailure) > limiterForget {
			delete(l.state, k)
		}
	}
	if len(l.state) < limiterMaxEntries {
		return
	}
	keep := limiterMaxEntries - limiterMaxEntries/8
	for _, locked := range []bool{false, true} {
		for k, s := range l.state {
			if len(l.state) < keep {
				return
			}
			if s.inflight == 0 && (locked || !now.Before(s.lockedUntil)) {
				delete(l.state, k)
			}
		}
	}
}
