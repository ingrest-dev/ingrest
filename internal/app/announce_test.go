package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/realtime"
	"github.com/ingrest-dev/ingrest/internal/systasks"
)

func TestBackgroundTasksAnnounceTheirArea(t *testing.T) {
	broker := events.NewBroker()
	a := &App{hub: realtime.NewHub(broker, nil)}
	got := broker.Subscribe(t.Context(), realtime.TopicChanges)
	fail := errors.New("acme down")
	task := a.announce(systasks.Task{Key: "certs.renew", Run: func(context.Context, bool) error { return fail }}, "Certificates", "certificates:read")
	if err := task.Run(t.Context(), false); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	select {
	case e := <-got:
		if c, _ := e.Data.(api.Change); c.Tag != "Certificates" || c.Op != "certs.renew" || c.Scope != "certificates:read" {
			t.Fatalf("%+v", e.Data)
		}
	case <-time.After(time.Second):
		t.Fatal("a finished renewal pass sent no Certificates change")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_ = task.Run(ctx, false)
	select {
	case e := <-got:
		t.Fatalf("stopped run announced %+v", e.Data)
	case <-time.After(50 * time.Millisecond):
	}
}
