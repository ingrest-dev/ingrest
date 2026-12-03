package app

import (
	"context"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestCloseWaitsForLastSaves(t *testing.T) {
	st := storetest.Open(t)
	ctx, cancel := context.WithCancel(t.Context())
	a := &App{Store: st}
	saved := make(chan error, 1)
	a.flushers.Go(func() {
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		saved <- st.Q.SetSetting(context.WithoutCancel(ctx), db.SetSettingParams{Key: "last", Value: "{}", UpdatedAt: store.Now()})
	})
	cancel()
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-saved; err != nil {
		t.Fatalf("last save after stop: %v", err)
	}
}

func TestCloseDoesNotWaitForever(t *testing.T) {
	var a App
	release := make(chan struct{})
	a.flushers.Go(func() { <-release })
	defer close(release)
	start := time.Now()
	if waitGroup(&a.flushers, 20*time.Millisecond) || time.Since(start) > time.Second {
		t.Fatal("wait did not give up")
	}
}
