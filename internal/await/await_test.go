package await

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDoReturnsResult(t *testing.T) {
	got, err := Do(t.Context(), func() (int, error) { return 7, errors.New("x") })
	if got != 7 || err == nil {
		t.Fatalf("%d %v", got, err)
	}
}

func TestDoLeavesStuckWork(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	release := make(chan struct{})
	defer close(release)
	_, err := Do(ctx, func() (struct{}, error) {
		<-release
		return struct{}{}, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}
