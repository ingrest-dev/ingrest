package coreapi

import (
	"context"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/realtime"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type emitted struct {
	typ  string
	data any
}

func TestRealtimeJob(t *testing.T) {
	st := storetest.Open(t)
	broker := events.NewBroker()
	runner := jobs.NewRunner(st, broker, 1)
	release := make(chan struct{})
	runner.Register(jobs.Kind{Name: "test", Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		run.Log("one")
		run.Log("two")
		<-release
		run.Log("three")
		return nil, nil
	}})
	if err := runner.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	j, err := runner.Submit(t.Context(), jobs.Spec{Kind: "test"})
	if err != nil {
		t.Fatal(err)
	}
	h := realtime.NewHub(broker, nil)
	d := Deps{Jobs: runner, Broker: broker}
	RegisterRealtime(h, d)

	deadline := time.Now().Add(2 * time.Second)
	for {
		lines, _ := runner.Logs(t.Context(), j.ID, 0, 10)
		if len(lines) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("job did not log")
		}
		time.Sleep(10 * time.Millisecond)
	}

	out := make(chan emitted, 16)
	done := make(chan error, 1)
	go func() {
		done <- followJob(t.Context(), d, j.ID, 1,
			func(l jobs.LogLine) error { out <- emitted{"log", l.Line}; return nil },
			func(it jobItem) error { out <- emitted{"status", it.Status}; return nil },
			nil)
	}()
	expect := func(typ string, data any) {
		t.Helper()
		select {
		case e := <-out:
			if e.typ != typ || (data != nil && e.data != data) {
				t.Fatalf("got %s %v, want %s %v", e.typ, e.data, typ, data)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timeout waiting for %s", typ)
		}
	}
	expect("log", "two")
	expect("status", "running")
	close(release)
	expect("log", "three")
	for {
		select {
		case e := <-out:
			if e.typ == "status" && e.data == "succeeded" {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				return
			}
		case <-time.After(2 * time.Second):
			t.Fatal("job did not finish")
		}
	}
}
