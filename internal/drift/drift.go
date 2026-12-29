package drift

import (
	"slices"
	"strings"
	"sync"
	"time"
)

type Item struct {
	Key  string    `json:"key" doc:"Stable id of the drifted object"`
	Code string    `json:"code" doc:"Message code, e.g. firewall_restored"`
	Args []string  `json:"args" doc:"Message arguments"`
	Link string    `json:"link,omitempty" doc:"Panel page to fix it"`
	At   time.Time `json:"at"`
}

type Board struct {
	mu    sync.Mutex
	items map[string]Item
	until map[string]time.Time
	now   func() time.Time
}

func New() *Board {
	return &Board{items: map[string]Item{}, until: map[string]time.Time{}, now: time.Now}
}

func (b *Board) Set(it Item) {
	b.put(it, time.Time{})
}

func (b *Board) Note(it Item, ttl time.Duration) {
	if b == nil {
		return
	}
	b.put(it, b.now().Add(ttl))
}

func (b *Board) put(it Item, until time.Time) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if old, ok := b.items[it.Key]; ok && old.Code == it.Code && slices.Equal(old.Args, it.Args) {
		it.At = old.At
	}
	if it.At.IsZero() {
		it.At = b.now().UTC()
	}
	b.items[it.Key] = it
	if until.IsZero() {
		delete(b.until, it.Key)
	} else {
		b.until[it.Key] = until
	}
}

func (b *Board) Clear(key string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.items, key)
	delete(b.until, key)
}

func (b *Board) ClearPrefix(prefix string, keep func(key string) bool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for k := range b.items {
		if strings.HasPrefix(k, prefix) && (keep == nil || !keep(k)) {
			delete(b.items, k)
			delete(b.until, k)
		}
	}
}

func (b *Board) Get(key string) (Item, bool) {
	if b == nil {
		return Item{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	it, ok := b.items[key]
	if u, timed := b.until[key]; ok && timed && b.now().After(u) {
		return Item{}, false
	}
	return it, ok
}

func (b *Board) List() []Item {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	out := make([]Item, 0, len(b.items))
	for k, it := range b.items {
		if u, ok := b.until[k]; ok && now.After(u) {
			delete(b.items, k)
			delete(b.until, k)
			continue
		}
		out = append(out, it)
	}
	slices.SortFunc(out, func(a, b Item) int { return strings.Compare(a.Key, b.Key) })
	return out
}
