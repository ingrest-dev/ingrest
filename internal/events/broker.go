package events

import (
	"context"
	"sync"
	"time"
)

type Event struct {
	Topic string    `json:"topic"`
	Type  string    `json:"type"`
	At    time.Time `json:"at"`
	Data  any       `json:"data"`
}

type subscriber struct {
	ch     chan Event
	topics map[string]bool
}

type Broker struct {
	mu   sync.RWMutex
	subs map[*subscriber]struct{}
}

func NewBroker() *Broker {
	return &Broker{subs: map[*subscriber]struct{}{}}
}

func (b *Broker) Publish(topic, typ string, data any) {
	e := Event{Topic: topic, Type: typ, At: time.Now().UTC(), Data: data}
	b.mu.RLock()
	defer b.mu.RUnlock()
	for s := range b.subs {
		if len(s.topics) > 0 && !s.topics[topic] {
			continue
		}
		select {
		case s.ch <- e:
		default:
		}
	}
}

func (b *Broker) Subscribe(ctx context.Context, topics ...string) <-chan Event {
	s := &subscriber{ch: make(chan Event, 256), topics: map[string]bool{}}
	for _, t := range topics {
		s.topics[t] = true
	}
	b.mu.Lock()
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	go func() {
		<-ctx.Done()
		b.mu.Lock()
		delete(b.subs, s)
		b.mu.Unlock()
		close(s.ch)
	}()
	return s.ch
}
