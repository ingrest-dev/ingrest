package realtime

import (
	"context"
	"sync"
)

type Feed[T any] struct {
	run  func(ctx context.Context, publish func(T))
	mu   sync.Mutex
	subs map[chan T]struct{}
	stop context.CancelFunc
	last T
	has  bool
}

func NewFeed[T any](run func(ctx context.Context, publish func(T))) *Feed[T] {
	return &Feed[T]{run: run, subs: map[chan T]struct{}{}}
}

func (f *Feed[T]) Running() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stop != nil
}

func (f *Feed[T]) Subscribe(ctx context.Context) <-chan T {
	ch := make(chan T, 1)
	f.mu.Lock()
	f.subs[ch] = struct{}{}
	if f.has {
		ch <- f.last
	}
	if f.stop == nil {
		cctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		f.stop = cancel
		go f.run(cctx, func(v T) { f.publish(cctx, v) })
	}
	f.mu.Unlock()
	go func() {
		<-ctx.Done()
		f.mu.Lock()
		delete(f.subs, ch)
		close(ch)
		if len(f.subs) == 0 && f.stop != nil {
			f.stop()
			f.stop = nil
			var zero T
			f.last, f.has = zero, false
		}
		f.mu.Unlock()
	}()
	return ch
}

func (f *Feed[T]) publish(ctx context.Context, v T) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	f.last, f.has = v, true
	for ch := range f.subs {
		select {
		case ch <- v:
		default:
		}
	}
}
