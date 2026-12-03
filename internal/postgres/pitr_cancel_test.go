package postgres

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

func TestPitrRestoreCancelAtEveryCall(t *testing.T) {
	for _, mode := range []string{"inplace", "new"} {
		t.Run(mode, func(t *testing.T) {
			run := func(at int) int {
				r := newSwapRig(t, 17)
				r.restoreRig()
				target := "pg1"
				if mode == "new" {
					target = r.newTarget()
				}
				before := r.restoreState()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var calls atomic.Int64
				r.docker.onCall = func(string, string) {
					if int(calls.Add(1)-1) == at {
						cancel()
						time.Sleep(20 * time.Millisecond)
					}
				}
				err := r.restore(ctx, mode, target)
				r.docker.settle()
				r.docker.onCall = nil
				step := fmt.Sprintf("cancel at call %d", at)
				if err == nil {
					r.assertRestored(step, mode, target, before)
				} else if at < 0 {
					t.Fatal(err)
				} else {
					r.assertRestoreFailed(step, mode, target, before)
				}
				return int(calls.Load())
			}
			total := run(-1)
			if total < 5 {
				t.Fatalf("only %d docker calls", total)
			}
			for at := range total {
				run(at)
			}
		})
	}
}
