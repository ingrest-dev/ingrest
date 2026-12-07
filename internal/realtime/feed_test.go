package realtime

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

func TestFeedRunsWhileSubscribed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var starts atomic.Int32
		values := make(chan int)
		f := NewFeed(func(ctx context.Context, publish func(int)) {
			starts.Add(1)
			for {
				select {
				case <-ctx.Done():
					return
				case v := <-values:
					publish(v)
				}
			}
		})
		recv := func(step string, ch <-chan int, want int) {
			t.Helper()
			synctest.Wait()
			select {
			case v := <-ch:
				if v != want {
					t.Fatalf("%s: got %d, want %d", step, v, want)
				}
			default:
				t.Fatalf("%s: nothing arrived", step)
			}
		}
		if f.Running() {
			t.Fatal("running before a subscriber")
		}
		ctx1, cancel1 := context.WithCancel(t.Context())
		a := f.Subscribe(ctx1)
		ctx2, cancel2 := context.WithCancel(t.Context())
		b := f.Subscribe(ctx2)
		if !f.Running() {
			t.Fatal("not running with subscribers")
		}
		values <- 1
		recv("first subscriber", a, 1)
		recv("second subscriber", b, 1)
		late, cancelLate := context.WithCancel(t.Context())
		recv("late subscriber gets the last value", f.Subscribe(late), 1)
		cancel1()
		cancelLate()
		synctest.Wait()
		values <- 2
		recv("remaining subscriber", b, 2)
		synctest.Wait()
		select {
		case _, open := <-a:
			if open {
				t.Fatal("a cancelled subscription got a value")
			}
		default:
			t.Fatal("a cancelled subscription stays open")
		}
		cancel2()
		synctest.Wait()
		if f.Running() {
			t.Fatal("the feed did not stop after the last subscriber")
		}
		ctx3, cancel3 := context.WithCancel(t.Context())
		defer cancel3()
		c := f.Subscribe(ctx3)
		synctest.Wait()
		select {
		case v := <-c:
			t.Fatalf("a value from the stopped run leaked: %d", v)
		default:
		}
		values <- 3
		recv("restarted feed", c, 3)
		if n := starts.Load(); n != 2 {
			t.Fatalf("run started %d times, want 2", n)
		}
	})
}
