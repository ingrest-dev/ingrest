package httpx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

var stallLimit = time.Minute

var ErrStalled = errors.New("no data received")

type StallGuard struct {
	limit time.Duration
	timer *time.Timer
}

func WatchDownload(ctx context.Context) (context.Context, *StallGuard, func()) {
	return WatchStall(ctx, stallLimit)
}

func WatchStall(ctx context.Context, limit time.Duration) (context.Context, *StallGuard, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	g := &StallGuard{limit: limit}
	g.timer = time.AfterFunc(limit, func() {
		cancel(fmt.Errorf("%w for %s", ErrStalled, limit))
	})
	return ctx, g, func() {
		g.timer.Stop()
		cancel(nil)
	}
}

func (g *StallGuard) Reader(r io.Reader) io.Reader {
	return stallReader{r, g}
}

type stallReader struct {
	r io.Reader
	g *StallGuard
}

func (s stallReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n > 0 {
		s.g.timer.Reset(s.g.limit)
	}
	return n, err
}

func StallError(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); err != nil && errors.Is(cause, ErrStalled) {
		return cause
	}
	return err
}
