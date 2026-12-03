package containers

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func TestHistoryRange(t *testing.T) {
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	s := NewService(engine.NewDiscovery(nil), events.NewBroker(), Deps{})
	s.now = func() time.Time { return now }

	if _, _, _, err := s.History(context.Background(), EventsQuery{Since: now.Add(-eventsMaxRange - 2*time.Second)}); err != nil {
		t.Fatalf("a full 7 day range sent a moment ago: %v", err)
	}
	_, _, _, err := s.History(context.Background(), EventsQuery{Since: now.Add(-8 * 24 * time.Hour)})
	var fe *fielderr.Error
	if !errors.As(err, &fe) {
		t.Fatalf("8 days: %v", err)
	}
}
