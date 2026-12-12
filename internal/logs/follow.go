package logs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var errContainerRead = errors.New("read container logs")

const (
	shipFlush          = time.Second
	shipSave           = 10 * time.Second
	containerResync    = 5 * time.Minute
	containerRetry     = 10 * time.Minute
	containerRetryMin  = 5 * time.Second
	containerForget    = 7 * 24 * time.Hour
	containerReadTries = 3
	shieldSettle       = 3 * time.Second
	wakeFallback       = time.Minute
)

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (sh *shipper) followJournal(ctx context.Context) {
	delay := 2 * time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := sh.journalSession(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Debug("log shipping", "step", "journal", "err", err)
		}
		if time.Since(start) > time.Minute {
			delay = 2 * time.Second
		} else {
			delay = min(delay*2, shipMaxDelay)
		}
		if !sleepCtx(ctx, delay) {
			return
		}
	}
}

func (sh *shipper) journalSession(ctx context.Context) error {
	sh.mu.Lock()
	cursor, since := sh.st.Journal, sh.st.Since
	sh.mu.Unlock()
	args := []string{"--follow", "--lines=all", "--output=json", "--no-pager"}
	if cursor != "" {
		args = append(args, "--after-cursor="+cursor)
	} else {
		args = append(args, "--since=@"+strconv.FormatInt(since.Unix(), 10))
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	entries := make(chan journalEntry, 256)
	errc := make(chan error, 1)
	go func() {
		errc <- runJournal(ctx, sh.s.journal, args, func(e journalEntry) bool {
			select {
			case entries <- e:
				return true
			case <-ctx.Done():
				return false
			}
		})
		close(entries)
	}()
	var lines []LogEntry
	last, pending := cursor, false
	timer := time.NewTimer(shipFlush)
	timer.Stop()
	defer timer.Stop()
	flush := func() error {
		if !pending {
			return nil
		}
		batch, cur := lines, last
		lines, pending = nil, false
		return sh.send(ctx, batch, func(st *shipState) { st.Journal = cur })
	}
	for {
		select {
		case e, ok := <-entries:
			if !ok {
				return errors.Join(flush(), <-errc)
			}
			if !pending {
				timer.Reset(shipFlush)
			}
			last, pending = e.str("__CURSOR"), true
			lines = append(lines, sh.journalLines(e)...)
			if len(lines) >= shipBatch {
				timer.Stop()
				if err := flush(); err != nil {
					return err
				}
			}
		case <-timer.C:
			if err := flush(); err != nil {
				return err
			}
		}
	}
}

func (sh *shipper) journalLines(e journalEntry) []LogEntry {
	var out []LogEntry
	unit := e.str("_SYSTEMD_UNIT")
	if !sh.skip[unit] {
		l := systemLine(e)
		if unit == sh.s.d.PanelUnit {
			l = panelLine(e)
		}
		if sh.sources[l.Source] {
			out = append(out, l)
		}
	}
	if !sh.sources[SourceSecurity] {
		return out
	}
	var sec LogEntry
	var ok bool
	switch {
	case isSSHD(e):
		sec, ok = trustedSSHDLine(e)
	case unit == "fail2ban.service":
		sec, ok = fail2banJournalLine(e)
	}
	if ok {
		out = append(out, sec)
	}
	return out
}

type followEnd struct {
	id    string
	err   error
	quick bool
}

func (sh *shipper) watchContainers(ctx context.Context) {
	every := 5 * time.Second
	var evs <-chan events.Event
	if b := sh.s.d.Broker; b != nil {
		evs = b.Subscribe(ctx, containers.TopicEvents)
		every = containerResync
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	following := map[string]bool{}
	backoff := retries{}
	ended := make(chan followEnd)
	resync := time.NewTimer(0)
	defer resync.Stop()
	start := func(c containers.ContainerSummary, from time.Time) {
		following[c.ID] = true
		wg.Go(func() {
			began := time.Now()
			err := sh.followContainer(ctx, c, from)
			select {
			case ended <- followEnd{id: c.ID, err: err, quick: time.Since(began) < 30*time.Second}:
			case <-ctx.Done():
			}
		})
	}
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-evs:
			if !ok {
				evs = nil
				continue
			}
			ce, ok := e.Data.(containers.ContainerEvent)
			if !ok || ce.Type != "container" {
				continue
			}
			if wakesShipper(ce.Action) {
				delete(backoff, ce.ID)
				resync.Reset(500 * time.Millisecond)
			}
		case end := <-ended:
			delete(following, end.id)
			if ctx.Err() != nil {
				continue
			}
			if end.err != nil {
				slog.Debug("log shipping", "step", "container", "id", end.id, "err", end.err)
			}
			backoff.ended(end, time.Now())
			resync.Reset(500 * time.Millisecond)
		case <-resync.C:
			backoff.prune(time.Now())
			if err := sh.syncContainers(ctx, following, backoff, start); err != nil {
				if ctx.Err() != nil {
					return
				}
				slog.Debug("log shipping", "step", "containers", "err", err)
				resync.Reset(30 * time.Second)
				continue
			}
			resync.Reset(backoff.next(time.Now(), every))
		}
	}
}

type retry struct {
	at, until time.Time
	delay     time.Duration
}

type retries map[string]retry

func (r retries) ended(end followEnd, now time.Time) {
	if end.err == nil && !end.quick {
		delete(r, end.id)
		return
	}
	d := min(max(r[end.id].delay*2, containerRetryMin), containerRetry)
	r[end.id] = retry{at: now, until: now.Add(d), delay: d}
}

func (r retries) prune(now time.Time) {
	for id, x := range r {
		if now.After(x.until.Add(containerRetry)) {
			delete(r, id)
		}
	}
}

func (r retries) blocks(c containers.ContainerSummary, now time.Time) bool {
	x, ok := r[c.ID]
	return ok && now.Before(x.until) && (c.StartedAt == nil || !c.StartedAt.After(x.at))
}

func (r retries) next(now time.Time, every time.Duration) time.Duration {
	for _, x := range r {
		if wait := x.until.Sub(now); wait > 0 && wait < every {
			every = wait
		}
	}
	return every
}

func wakesShipper(action string) bool {
	a, _, _ := strings.Cut(action, ":")
	switch a {
	case "start", "restart", "unpause", "destroy":
		return true
	}
	return false
}

func (sh *shipper) syncContainers(ctx context.Context, following map[string]bool, backoff retries, start func(containers.ContainerSummary, time.Time)) error {
	list, err := sh.s.d.Containers.List(ctx)
	if err != nil {
		return err
	}
	sh.mu.Lock()
	known := maps.Clone(sh.st.Containers)
	since := sh.st.Since
	sh.mu.Unlock()
	alive := map[string]bool{}
	for _, c := range list {
		alive[c.ID] = true
		running := c.State == "running" || c.State == "restarting"
		if following[c.ID] {
			continue
		}
		from, ok := known[c.ID]
		if !ok {
			from = since
		}
		if running && backoff.blocks(c, time.Now()) {
			continue
		}
		if running {
			delete(sh.readFails, c.ID)
			start(c, from)
			continue
		}
		if c.FinishedAt != nil && c.FinishedAt.After(from) {
			if err := sh.finishStopped(ctx, c, from); err != nil {
				return err
			}
		}
	}
	sh.forgetGone(alive, following)
	return nil
}

func (sh *shipper) forgetGone(alive, following map[string]bool) {
	for id := range sh.readFails {
		if !alive[id] {
			delete(sh.readFails, id)
		}
	}
	stale := false
	now := sh.s.d.Now()
	sh.mu.Lock()
	if sh.st.Gone == nil {
		sh.st.Gone = map[string]time.Time{}
	}
	for id := range sh.st.Containers {
		if _, ok := following[id]; alive[id] || ok {
			if _, was := sh.st.Gone[id]; was {
				delete(sh.st.Gone, id)
				stale = true
			}
			continue
		}
		since, ok := sh.st.Gone[id]
		if !ok {
			sh.st.Gone[id] = now
			stale = true
			continue
		}
		if now.Sub(since) > containerForget {
			delete(sh.st.Containers, id)
			delete(sh.st.Gone, id)
			stale = true
		}
	}
	for id := range sh.st.Gone {
		if _, ok := sh.st.Containers[id]; !ok {
			delete(sh.st.Gone, id)
			stale = true
		}
	}
	if stale {
		sh.dirty = true
	}
	sh.mu.Unlock()
}

func (sh *shipper) finishStopped(ctx context.Context, c containers.ContainerSummary, from time.Time) error {
	err := sh.catchUp(ctx, c, from)
	if err == nil {
		delete(sh.readFails, c.ID)
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	slog.Debug("log shipping", "step", "container", "id", c.ID, "err", err)
	switch {
	case !errors.Is(err, errContainerRead):
		return err
	case errors.Is(err, containers.ErrNotFound):
		sh.gap(SourceContainer)
	case cerrdefs.IsNotImplemented(err):
	case sh.readFailed(c.ID) < containerReadTries:
		return nil
	default:
		sh.gap(SourceContainer)
	}
	delete(sh.readFails, c.ID)
	return sh.send(ctx, nil, containerCommit(c.ID, *c.FinishedAt))
}

func (sh *shipper) readFailed(id string) int {
	if sh.readFails == nil {
		sh.readFails = map[string]int{}
	}
	sh.readFails[id]++
	return sh.readFails[id]
}

func (sh *shipper) catchUp(ctx context.Context, c containers.ContainerSummary, from time.Time) error {
	var lines []LogEntry
	newest := from
	read := 0
	err := sh.s.d.Containers.ReadLines(ctx, c.ID, from, time.Time{}, containerTail, func(cl containers.ContainerLogLine) {
		read++
		if !cl.Time.After(from) {
			return
		}
		lines = append(lines, containerLine(c, cl))
		if cl.Time.After(newest) {
			newest = cl.Time
		}
	})
	cut := errors.Is(err, containers.ErrLogsCut)
	if err != nil && !cut {
		return fmt.Errorf("%w: %w", errContainerRead, err)
	}
	if c.FinishedAt.After(newest) {
		newest = *c.FinishedAt
	}
	if err := sh.send(ctx, lines, containerCommit(c.ID, newest)); err != nil {
		return err
	}
	if read >= containerTail || cut {
		sh.gap(SourceContainer)
	}
	return nil
}

func (sh *shipper) followContainer(ctx context.Context, c containers.ContainerSummary, from time.Time) error {
	newest := from
	began := time.Now()
	backlog := 0
	return sh.s.d.Containers.Follow(ctx, c.ID, containers.FollowOptions{Since: from, Tail: containerTail, Flush: shipFlush}, func(batch []containers.ContainerLogLine) error {
		var lines []LogEntry
		for _, cl := range batch {
			if cl.Time.Before(began) {
				if backlog++; backlog == containerTail {
					sh.gap(SourceContainer)
				}
			}
			if !cl.Time.After(from) {
				continue
			}
			lines = append(lines, containerLine(c, cl))
			if cl.Time.After(newest) {
				newest = cl.Time
			}
		}
		if len(lines) == 0 {
			return nil
		}
		return sh.send(ctx, lines, containerCommit(c.ID, newest))
	})
}

func containerCommit(id string, at time.Time) func(*shipState) {
	return func(st *shipState) {
		if st.Containers == nil {
			st.Containers = map[string]time.Time{}
		}
		st.Containers[id] = at
	}
}

func settle(ctx context.Context, in <-chan events.Event, d time.Duration) <-chan struct{} {
	out := make(chan struct{}, 1)
	go func() {
		for range in {
			if !sleepCtx(ctx, d) {
				return
			}
			for drained := false; !drained; {
				select {
				case _, ok := <-in:
					if !ok {
						return
					}
				default:
					drained = true
				}
			}
			select {
			case out <- struct{}{}:
			default:
			}
		}
	}()
	return out
}

func (sh *shipper) save(ctx context.Context) {
	sh.mu.Lock()
	if !sh.dirty {
		sh.mu.Unlock()
		return
	}
	raw, _ := json.Marshal(sh.st)
	sh.dirty = false
	sh.mu.Unlock()
	if err := sh.s.d.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: shipKey, Value: string(raw), UpdatedAt: store.Now()}); err != nil {
		slog.Warn("save log shipping state", "err", err)
		sh.mu.Lock()
		sh.dirty = true
		sh.mu.Unlock()
	}
}

func (sh *shipper) saveLoop(ctx context.Context) {
	t := time.NewTicker(shipSave)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			sh.save(ctx)
		}
	}
}
