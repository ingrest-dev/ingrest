package containers

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/crash"
	"github.com/moby/moby/api/types/events"
	"github.com/moby/moby/client"
)

var runningActions = map[string]bool{
	"start": true, "die": true, "destroy": true, "pause": true, "unpause": true,
}

var publishedActions = map[string]map[string]bool{
	"container": {
		"create": true, "start": true, "die": true, "destroy": true, "pause": true, "unpause": true,
		"rename": true, "oom": true, "health_status": true, "restart": true, "update": true,
	},
	"image":   {"pull": true, "delete": true, "tag": true, "untag": true, "import": true, "load": true, "remove": true, "build": true},
	"network": {"create": true, "destroy": true, "remove": true, "connect": true, "disconnect": true},
	"volume":  {"create": true, "destroy": true, "remove": true},
}

func (s *Service) Run(ctx context.Context) {
	var mu sync.Mutex
	watched := map[string]bool{}
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		for _, h := range s.runtimes(ctx) {
			key := h.rt.Socket()
			mu.Lock()
			if watched[key] {
				mu.Unlock()
				continue
			}
			watched[key] = true
			mu.Unlock()
			go func() {
				defer func() {
					mu.Lock()
					delete(watched, key)
					mu.Unlock()
				}()
				defer crash.Recover("containers.events", nil)
				s.watch(ctx, h)
			}()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Service) watch(ctx context.Context, h handle) {
	res := h.cli.Events(ctx, client.EventsListOptions{Filters: client.Filters{}.Add("type", "container", "image", "network", "volume")})
	s.runGen.Add(1)
	for {
		select {
		case <-ctx.Done():
			return
		case err := <-res.Err:
			s.invalidate()
			s.runGen.Add(1)
			if ctx.Err() == nil {
				slog.Warn("container events stream ended", "runtime", h.rt.Name(), "err", err)
			}
			return
		case m := <-res.Messages:
			action, _, _ := strings.Cut(string(m.Action), ":")
			typ := string(m.Type)
			if typ == "container" {
				s.containerEvent(action, m.Actor.ID)
			}
			if !publishedActions[typ][action] || s.broker == nil {
				continue
			}
			s.broker.Publish(TopicEvents, "event", eventOf(h, m))
		}
	}
}

func (s *Service) containerEvent(action, id string) {
	if publishedActions["container"][action] {
		s.invalidate()
	}
	if runningActions[action] {
		s.runGen.Add(1)
	}
	switch action {
	case "die":
		s.noteDie(id)
	case "destroy":
		s.forget(id)
	}
}

func eventOf(h handle, m events.Message) ContainerEvent {
	at := time.Unix(0, m.TimeNano)
	if m.TimeNano == 0 {
		at = time.Unix(m.Time, 0)
	}
	e := ContainerEvent{
		Type:    string(m.Type),
		ID:      m.Actor.ID,
		Name:    m.Actor.Attributes["name"],
		Runtime: h.rt.Name(),
		Action:  string(m.Action),
		At:      at.UTC(),
	}
	if e.Type == "container" {
		e.Image = m.Actor.Attributes["image"]
		if v, err := strconv.Atoi(m.Actor.Attributes["exitCode"]); err == nil {
			e.ExitCode = &v
		}
	}
	return e
}

const (
	eventsMaxRange   = 7 * 24 * time.Hour
	eventsRangeSlack = time.Minute
	eventsLimit      = 2000
	eventsTimeout    = 20 * time.Second
)

var skippedActions = map[string]bool{"exec_create": true, "exec_start": true, "exec_die": true, "attach": true, "resize": true, "top": true}

type EventsQuery struct {
	Since time.Time
	Until time.Time
	Type  string
}

func (s *Service) History(ctx context.Context, q EventsQuery) ([]ContainerEvent, bool, []string, error) {
	now := s.now()
	if q.Until.IsZero() || q.Until.After(now) {
		q.Until = now
	}
	if q.Since.IsZero() {
		q.Since = q.Until.Add(-24 * time.Hour)
	}
	if !q.Since.Before(q.Until) {
		return nil, false, nil, invalid("since", "must be before until")
	}
	if q.Until.Sub(q.Since) > eventsMaxRange+eventsRangeSlack {
		return nil, false, nil, invalid("since", "the range is limited to 7 days")
	}
	types := []string{"container", "image", "network", "volume"}
	if q.Type != "" {
		types = []string{q.Type}
	}
	ctx, cancel := context.WithTimeout(ctx, eventsTimeout)
	defer cancel()
	out := []ContainerEvent{}
	truncated := false
	handles := s.runtimes(ctx)
	lists := make([][]ContainerEvent, len(handles))
	failed := make([]string, len(handles))
	var wg sync.WaitGroup
	for i, h := range handles {
		wg.Go(func() {
			defer crash.Recover("containers.events", nil)
			list, err := readEvents(ctx, h, q, types)
			if err != nil {
				slog.Warn("container events history", "runtime", h.rt.Name(), "err", err)
				failed[i] = h.rt.Name() + ": " + err.Error()
			}
			lists[i] = list
		})
	}
	wg.Wait()
	warnings := slices.DeleteFunc(failed, func(w string) bool { return w == "" })
	for _, list := range lists {
		if len(list) > eventsLimit {
			list, truncated = list[len(list)-eventsLimit:], true
		}
		out = append(out, list...)
	}
	slices.SortStableFunc(out, func(a, b ContainerEvent) int { return b.At.Compare(a.At) })
	if len(out) > eventsLimit {
		out, truncated = out[:eventsLimit], true
	}
	return out, truncated, warnings, nil
}

func readEvents(ctx context.Context, h handle, q EventsQuery, types []string) ([]ContainerEvent, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	opts := client.EventsListOptions{Since: strconv.FormatInt(q.Since.Unix(), 10), Until: strconv.FormatInt(q.Until.Unix()+1, 10), Filters: client.Filters{}.Add("type", types...)}
	res := h.cli.Events(ctx, opts)
	var list []ContainerEvent
	for {
		select {
		case err := <-res.Err:
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, runtimeErr(err)
			}
			return list, nil
		case m := <-res.Messages:
			e := eventOf(h, m)
			if e.At.After(q.Until) {
				continue
			}
			action, _, _ := strings.Cut(e.Action, ":")
			if skippedActions[action] {
				continue
			}
			list = append(list, e)
			if len(list) > 2*eventsLimit {
				list = append(list[:0], list[len(list)-eventsLimit-1:]...)
			}
		}
	}
}
