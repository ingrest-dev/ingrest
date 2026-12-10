package app

import "sync"

type background struct {
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

func (b *background) Go(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.closed {
		b.wg.Go(f)
	}
}

func (b *background) stop() *sync.WaitGroup {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	return &b.wg
}
