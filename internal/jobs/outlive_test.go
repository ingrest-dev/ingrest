package jobs

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestOutlive(t *testing.T) {
	const limit, stopping = 5 * time.Minute, 12 * time.Second
	for name, tc := range map[string]struct {
		cancelJob bool
		stopAfter time.Duration
		want      time.Duration
	}{
		"job canceled":                    {cancelJob: true, want: limit},
		"job canceled, then a panel stop": {cancelJob: true, stopAfter: 10 * time.Second, want: 22 * time.Second},
		"panel stop":                      {stopAfter: time.Second, want: 13 * time.Second},
		"panel stop near the end":         {stopAfter: limit - time.Second, want: limit},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				st, _, b := setup(t)
				r := NewRunner(st, b, 1)
				started, release, lived := make(chan struct{}), make(chan struct{}), make(chan time.Duration, 1)
				r.Register(Kind{Name: "tool", Handler: func(ctx context.Context, _ *Run) (any, error) {
					close(started)
					<-release
					began := time.Now()
					out, cancel := Outlive(ctx, limit, stopping)
					defer cancel()
					<-out.Done()
					lived <- time.Since(began)
					return nil, ctx.Err()
				}})
				panel, stop := context.WithCancel(t.Context())
				if err := r.Start(panel); err != nil {
					t.Fatal(err)
				}
				defer r.Wait()
				defer stop()
				j, err := r.Submit(t.Context(), Spec{Kind: "tool"})
				if err != nil {
					t.Fatal(err)
				}
				<-started
				if tc.cancelJob {
					if err := r.Cancel(t.Context(), j.ID); err != nil {
						t.Fatal(err)
					}
				}
				close(release)
				if tc.stopAfter > 0 {
					time.Sleep(tc.stopAfter)
					stop()
				}
				if got := <-lived; got.Round(time.Second) != tc.want {
					t.Fatalf("lived %s, want %s", got, tc.want)
				}
			})
		})
	}
}

func TestOutliveOutsideAJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		began := time.Now()
		out, stop := Outlive(ctx, time.Hour, time.Minute)
		defer stop()
		<-out.Done()
		if got := time.Since(began); got != time.Minute {
			t.Fatalf("lived %s", got)
		}
	})
}

func TestOutliveAfterAnOwnLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		stop bool
		want time.Duration
	}{
		"the work ran out of time": {want: time.Hour},
		"the panel stops":          {stop: true, want: time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				panel, stop := context.WithCancel(t.Context())
				defer stop()
				ctx, cancel := context.WithTimeout(WithPanelStop(panel), time.Second)
				defer cancel()
				<-ctx.Done()
				if tc.stop {
					stop()
				}
				began := time.Now()
				out, end := Outlive(ctx, time.Hour, time.Minute)
				defer end()
				<-out.Done()
				if got := time.Since(began); got != tc.want {
					t.Fatalf("lived %s, want %s", got, tc.want)
				}
			})
		})
	}
}
