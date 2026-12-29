package resolver

import "sync"

type slots struct {
	mu        sync.Mutex
	each, all int
	used      int
	bySource  map[string]int
}

func newSlots(each, all int) *slots {
	return &slots{each: each, all: all, bySource: map[string]int{}}
}

func (s *slots) take(source string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.used >= s.all || s.bySource[source] >= s.each {
		return false
	}
	s.used++
	s.bySource[source]++
	return true
}

func (s *slots) free(source string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.used--
	if s.bySource[source]--; s.bySource[source] <= 0 {
		delete(s.bySource, source)
	}
}
