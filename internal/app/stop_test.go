package app

import (
	"context"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/shield"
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

func TestStopKeepsTheLastVisits(t *testing.T) {
	a, _ := newTestApp(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a.watchTraffic(ctx)
	const site = "01a2bce5-ffb5-7cdc-aa0b-285ee699e4a9"
	for range 3 {
		a.Analytics.Record(shield.AccessEntry{Site: site, Status: 200, URI: "/", Remote: "192.0.2.1", At: time.Now()})
	}
	cancel()
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.Context(), a.Config.DatabasePath())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var n int64
	if err := st.DB.QueryRowContext(t.Context(), "SELECT COALESCE(SUM(requests), 0) FROM site_stats WHERE site = ?", site).Scan(&n); err != nil || n != 3 {
		t.Fatalf("saved %d of 3 visits: %v", n, err)
	}
}
