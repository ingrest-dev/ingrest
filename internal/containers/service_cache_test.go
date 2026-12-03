package containers

import (
	"context"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

func TestCachedInvalidates(t *testing.T) {
	s := &Service{now: time.Now, dies: map[string][]time.Time{}, engines: noRuntimes{}}
	ctx := context.Background()
	if _, err := s.Cached(ctx, time.Minute); err != nil {
		t.Fatal(err)
	}
	if s.cacheList == nil {
		t.Fatal("not cached")
	}
	s.invalidate()
	if s.cacheList != nil || s.cacheGen != 1 {
		t.Fatal("not invalidated")
	}
}

type noRuntimes struct{}

func (noRuntimes) All(context.Context) ([]engine.Runtime, []engine.Probe) { return nil, nil }
