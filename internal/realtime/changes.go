package realtime

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

const TopicChanges = "changes"

func ReadScope(scope string) string {
	if area, ok := strings.CutSuffix(scope, ":write"); ok {
		return area + ":read"
	}
	return scope
}

func ChangeAllowed(p *auth.Principal, c api.Change) bool {
	if c.Scope == "" {
		return p.IsSession()
	}
	return p.Allows(ReadScope(c.Scope))
}

func (h *Hub) Publish(c api.Change) { h.broker.Publish(TopicChanges, "change", c) }

func (h *Hub) changes(ctx context.Context, p *auth.Principal, _ string, _ int64, emit Emit) error {
	for e := range h.broker.Subscribe(ctx, TopicChanges) {
		c, ok := e.Data.(api.Change)
		if !ok || !ChangeAllowed(p, c) {
			continue
		}
		if err := emit("change", c); err != nil {
			return err
		}
	}
	return nil
}

type Coalesced struct {
	mu    sync.Mutex
	every time.Duration
	fn    func()
	timer *time.Timer
}

func NewCoalesced(every time.Duration, fn func()) *Coalesced {
	return &Coalesced{every: every, fn: fn}
}

func (c *Coalesced) Publish() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil {
		return
	}
	c.timer = time.AfterFunc(c.every, func() {
		c.mu.Lock()
		c.timer = nil
		c.mu.Unlock()
		c.fn()
	})
}
