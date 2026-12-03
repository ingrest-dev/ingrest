package logs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ingrest-dev/ingrest/internal/shield"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	shipKey       = "logs.ship"
	backfill      = 24 * time.Hour
	shipBatch     = 2000
	shipChunk     = 4 << 20
	shipMaxDelay  = time.Minute
	containerTail = 5000
	shipRetry     = 30 * time.Second
	shipEvery     = 30 * time.Second
	maxRotated    = 64
)

type fileCursor struct {
	Inode  uint64 `json:"inode"`
	Offset int64  `json:"offset"`
}

type shipState struct {
	Target     string                `json:"target"`
	Since      time.Time             `json:"since"`
	Files      map[string]fileCursor `json:"files,omitempty"`
	Journal    string                `json:"journal,omitempty"`
	Containers map[string]time.Time  `json:"containers,omitempty"`
	Gone       map[string]time.Time  `json:"gone,omitempty"`
	Audit      string                `json:"audit,omitempty"`
	Shield     string                `json:"shield,omitempty"`
	Firewall   string                `json:"firewall,omitempty"`
}

type shipper struct {
	s       *Service
	c       *vlClient
	sources map[string]bool
	skip    map[string]bool
	cancel  context.CancelFunc
	done    chan struct{}

	queue chan *pendingSend
	every time.Duration

	mu    sync.Mutex
	st    shipState
	dirty bool
	stats map[string]*LogShipper

	readFails map[string]int
}

type pendingSend struct {
	lines  []LogEntry
	commit func(st *shipState)
	done   chan error
}

func (s *Service) Run(ctx context.Context) {
	s.shipMu.Lock()
	s.runCtx = ctx
	s.shipMu.Unlock()
	t := time.NewTicker(shipRetry)
	defer t.Stop()
	for {
		s.ensureShipper(ctx)
		select {
		case <-ctx.Done():
			_ = s.restartShipper(ctx, storedStorage{Mode: ModeOff})
			return
		case <-t.C:
		}
	}
}

func (s *Service) ensureShipper(ctx context.Context) {
	s.storageMu.Lock()
	defer s.storageMu.Unlock()
	if s.currentShipper() != nil {
		return
	}
	st, err := s.loadStorage(ctx)
	if err == nil {
		err = s.restartShipper(ctx, st)
	}
	s.setShipErr(err)
	if err != nil && ctx.Err() == nil {
		slog.Warn("log shipping is not running", "err", err)
	}
}

func (s *Service) setShipErr(err error) {
	s.shipMu.Lock()
	defer s.shipMu.Unlock()
	s.shipErr = err
}

func (s *Service) shipFailure() error {
	s.shipMu.Lock()
	defer s.shipMu.Unlock()
	return s.shipErr
}

func (s *Service) currentShipper() *shipper {
	s.shipMu.Lock()
	defer s.shipMu.Unlock()
	return s.ship
}

func (s *Service) restartShipper(ctx context.Context, st storedStorage) error {
	s.shipMu.Lock()
	defer s.shipMu.Unlock()
	if s.ship != nil {
		s.ship.cancel()
		<-s.ship.done
		s.ship = nil
	}
	if st.Mode == ModeOff || s.runCtx == nil || s.runCtx.Err() != nil {
		return nil
	}
	c, err := s.newClient(ctx, st)
	if err != nil || c == nil {
		return err
	}
	state, err := s.loadShipState(ctx, st.target())
	if err != nil {
		return err
	}
	sctx, cancel := context.WithCancel(s.runCtx)
	sh := &shipper{s: s, c: c, sources: set(st.sources()), skip: set(st.SkipUnits), cancel: cancel, done: make(chan struct{}), queue: make(chan *pendingSend), every: shipEvery, st: state, stats: map[string]*LogShipper{}}
	for src := range sh.sources {
		sh.stats[src] = &LogShipper{Source: src}
	}
	s.ship = sh
	go sh.run(sctx)
	return nil
}

func (s *Service) loadShipState(ctx context.Context, target string) (shipState, error) {
	fresh := shipState{Target: target, Since: s.d.Now().UTC().Add(-backfill)}
	var st shipState
	found, err := store.LoadJSON(ctx, s.d.Store.Q, shipKey, &st)
	if errors.Is(err, store.ErrDamaged) {
		slog.Warn("log shipping state", "err", err)
		st.Target = ""
	} else if err != nil {
		return fresh, err
	}
	if !found || st.Target != target {
		return fresh, nil
	}
	return st, nil
}

func (sh *shipper) snapshot() (time.Time, []LogShipper) {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	out := make([]LogShipper, 0, len(sh.stats))
	for _, src := range Sources {
		if st, ok := sh.stats[src]; ok {
			out = append(out, *st)
		}
	}
	return sh.st.Since, out
}

func (sh *shipper) run(ctx context.Context) {
	defer close(sh.done)
	var wg sync.WaitGroup
	if sh.queue != nil {
		wg.Go(func() { sh.flushLoop(ctx) })
	}
	loop := func(name string, every time.Duration, wake <-chan struct{}, step func(context.Context) (int, error)) {
		wg.Go(func() {
			delay := every
			for {
				n, err := step(ctx)
				if ctx.Err() != nil {
					return
				}
				switch {
				case err != nil:
					slog.Debug("log shipping", "step", name, "err", err)
					delay = min(max(delay*2, 2*time.Second), shipMaxDelay)
				case n > 0:
					delay = 0
				default:
					delay = every
				}
				if delay == 0 {
					continue
				}
				t := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					t.Stop()
					return
				case <-t.C:
				case <-wake:
					t.Stop()
				}
			}
		})
	}
	if sh.sources[SourceWeb] {
		for _, p := range []string{sh.s.d.AccessLog, sh.s.d.StreamLog} {
			if p != "" {
				loop("file:"+p, 2*time.Second, nil, func(ctx context.Context) (int, error) { return sh.fileStep(ctx, SourceWeb, p, sh.s.shipAccess) })
			}
		}
	}
	if sh.sources[SourceWebError] && sh.s.d.ErrorLog != "" {
		loop("file:error", 2*time.Second, nil, func(ctx context.Context) (int, error) {
			return sh.fileStep(ctx, SourceWebError, sh.s.d.ErrorLog, func(raw []byte) (LogEntry, bool) { return parseError(raw, time.UTC) })
		})
	}
	if sh.sources[SourceSecurity] {
		loop("file:fail2ban", 5*time.Second, nil, func(ctx context.Context) (int, error) {
			target := sh.s.f2b.get(ctx, sh.s.d.Now())
			if !strings.HasPrefix(target, "/") {
				return 0, nil
			}
			return sh.fileStep(ctx, SourceSecurity, target, parseFail2banRaw)
		})
	}
	if (sh.sources[SourceSystem] || sh.sources[SourcePanel] || sh.sources[SourceSecurity]) && sh.s.journal != "" {
		wg.Go(func() { sh.followJournal(ctx) })
	}
	if sh.sources[SourceContainer] && sh.s.d.Containers != nil {
		wg.Go(func() { sh.watchContainers(ctx) })
	}
	if sh.sources[SourcePanel] && sh.s.d.Store != nil {
		loop("audit", wakeFallback, sh.s.auditWake, sh.auditStep)
	}
	if sh.sources[SourceSecurity] && sh.s.d.Store != nil {
		var wake <-chan struct{}
		if b := sh.s.d.Broker; b != nil {
			wake = settle(ctx, b.Subscribe(ctx, shield.TopicEvents), shieldSettle)
		}
		loop("shield", wakeFallback, wake, sh.shieldStep)
		loop("firewall", wakeFallback, nil, sh.firewallStep)
	}
	wg.Go(func() { sh.saveLoop(ctx) })
	wg.Wait()
	sh.save(context.WithoutCancel(ctx))
}

func (s *Service) shipAccess(raw []byte) (LogEntry, bool) {
	l, ok := parseAccess(raw)
	if !ok || s.probe(l) {
		return LogEntry{}, false
	}
	return l, true
}

func (s *Service) probe(l LogEntry) bool {
	if s.d.ProbeUA == "" || l.Fields["ua"] != s.d.ProbeUA || l.Level != LevelInfo {
		return false
	}
	ip, err := netip.ParseAddr(l.Fields["remote_addr"])
	return err == nil && ip.IsLoopback()
}

func (sh *shipper) send(ctx context.Context, lines []LogEntry, commit func(st *shipState)) error {
	if len(lines) > 0 {
		if sh.queue != nil {
			return sh.enqueue(ctx, lines, commit)
		}
		if err := sh.insert(ctx, lines); err != nil {
			sh.fail(lines, err)
			return err
		}
	}
	sh.commitSent(lines, commit)
	return nil
}

func rejectsLines(err error) bool {
	var rejected *vlRejected
	return errors.As(err, &rejected) && rejected.badLines()
}

func (sh *shipper) insert(ctx context.Context, lines []LogEntry) error {
	return sh.rejected(ctx, lines, sh.c.insert(ctx, lines, sh.s.d.Node()))
}

func (sh *shipper) rejected(ctx context.Context, lines []LogEntry, err error) error {
	if !rejectsLines(err) {
		return err
	}
	if sh.c.insert(ctx, nil, sh.s.d.Node()) != nil {
		return err
	}
	return sh.split(ctx, lines, err)
}

func (sh *shipper) split(ctx context.Context, lines []LogEntry, rejected error) error {
	if len(lines) == 1 {
		slog.Warn("log shipping skipped a line", "source", lines[0].Source, "err", rejected)
		sh.gap(lines[0].Source)
		return nil
	}
	half := len(lines) / 2
	for _, part := range [][]LogEntry{lines[:half], lines[half:]} {
		err := sh.c.insert(ctx, part, sh.s.d.Node())
		if !rejectsLines(err) {
			if err != nil {
				return err
			}
			continue
		}
		if err := sh.split(ctx, part, err); err != nil {
			return err
		}
	}
	return nil
}

func (sh *shipper) enqueue(ctx context.Context, lines []LogEntry, commit func(st *shipState)) error {
	p := &pendingSend{lines: lines, commit: commit, done: make(chan error, 1)}
	select {
	case sh.queue <- p:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-p.done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (sh *shipper) flushLoop(ctx context.Context) {
	var (
		pending []*pendingSend
		n       int
		timer   *time.Timer
		due     <-chan time.Time
	)
	flush := func() {
		if timer != nil {
			timer.Stop()
		}
		timer, due = nil, nil
		sh.flush(ctx, pending)
		pending, n = nil, 0
	}
	for {
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			for _, p := range pending {
				p.done <- ctx.Err()
			}
			return
		case p := <-sh.queue:
			pending = append(pending, p)
			n += len(p.lines)
			if due == nil {
				timer = time.NewTimer(sh.every)
				due = timer.C
			}
			if n >= shipBatch {
				flush()
			}
		case <-due:
			flush()
		}
	}
}

func (sh *shipper) flush(ctx context.Context, pending []*pendingSend) {
	if err := ctx.Err(); err != nil {
		for _, p := range pending {
			p.done <- err
		}
		return
	}
	var all []LogEntry
	for _, p := range pending {
		all = append(all, p.lines...)
	}
	err := sh.c.insert(ctx, all, sh.s.d.Node())
	if len(pending) == 1 {
		err = sh.rejected(ctx, all, err)
	}
	if rejectsLines(err) && len(pending) > 1 {
		for i, p := range pending {
			if err := sh.flushOne(ctx, p); err != nil && ctx.Err() == nil {
				sh.failAll(pending[i+1:], err)
				return
			}
		}
		return
	}
	if err != nil {
		sh.failAll(pending, err)
		return
	}
	for _, p := range pending {
		sh.commitSent(p.lines, p.commit)
		p.done <- nil
	}
}

func (sh *shipper) flushOne(ctx context.Context, p *pendingSend) error {
	if err := ctx.Err(); err != nil {
		p.done <- err
		return err
	}
	if err := sh.insert(ctx, p.lines); err != nil {
		sh.fail(p.lines, err)
		p.done <- err
		return err
	}
	sh.commitSent(p.lines, p.commit)
	p.done <- nil
	return nil
}

func (sh *shipper) failAll(pending []*pendingSend, err error) {
	for _, p := range pending {
		sh.fail(p.lines, err)
		p.done <- err
	}
}

func (sh *shipper) commitSent(lines []LogEntry, commit func(st *shipState)) {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	commit(&sh.st)
	for _, l := range lines {
		st := sh.stats[l.Source]
		if st == nil {
			continue
		}
		st.Shipped++
		st.Error = ""
		if st.Last == nil || l.Time.After(*st.Last) {
			t := l.Time
			st.Last = &t
		}
	}
	sh.dirty = true
}

func (sh *shipper) fail(lines []LogEntry, err error) {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	seen := map[string]bool{}
	for _, l := range lines {
		if st := sh.stats[l.Source]; st != nil && !seen[l.Source] {
			seen[l.Source] = true
			st.Error = err.Error()
		}
	}
}

func (sh *shipper) gap(src string) {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if st := sh.stats[src]; st != nil {
		st.Gaps++
	}
}

func (sh *shipper) since() time.Time {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	return sh.st.Since
}

func inode(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Ino
	}
	return 0
}

type rotatedFile struct {
	path string
	info os.FileInfo
}

func rotatedFiles(path string) []rotatedFile {
	var out []rotatedFile
	for i := 1; i <= maxRotated; i++ {
		p := path + "." + strconv.Itoa(i)
		fi, err := os.Stat(p)
		if err == nil {
			out = append(out, rotatedFile{p, fi})
			continue
		}
		if _, err := os.Stat(p + ".gz"); err != nil {
			break
		}
	}
	return out
}

func locate(path string, live os.FileInfo, ino uint64) (rotatedFile, fileCursor, bool) {
	after := fileCursor{Inode: inode(live)}
	for _, f := range rotatedFiles(path) {
		if inode(f.info) == ino {
			return f, after, true
		}
		after = fileCursor{Inode: inode(f.info)}
	}
	return rotatedFile{}, after, false
}

func (sh *shipper) fileStep(ctx context.Context, src, path string, parse func([]byte) (LogEntry, bool)) (int, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	sh.mu.Lock()
	cur := sh.st.Files[path]
	sh.mu.Unlock()
	ino := inode(fi)
	read, size := path, fi.Size()
	var after fileCursor
	if cur.Inode != 0 && cur.Inode != ino {
		f, next, found := locate(path, fi, cur.Inode)
		if !found {
			sh.gap(src)
			return 1, sh.send(ctx, nil, func(st *shipState) { st.setFile(path, next) })
		}
		read, size, after = f.path, f.info.Size(), next
	}
	if cur.Inode == 0 {
		cur.Inode = ino
	}
	if read == path && fi.Size() < cur.Offset {
		cur.Offset = 0
	}
	chunk, err := readChunk(read, cur.Offset, size)
	if err != nil {
		return 0, err
	}
	if len(chunk) == 0 {
		if read != path {
			return 1, sh.send(ctx, nil, func(st *shipState) { st.setFile(path, after) })
		}
		return 0, nil
	}
	since := sh.since()
	var lines []LogEntry
	for raw := range bytes.SplitSeq(chunk, []byte{'\n'}) {
		if len(raw) == 0 {
			continue
		}
		if l, ok := parse(raw); ok && !l.Time.Before(since) {
			lines = append(lines, l)
		}
	}
	next := fileCursor{Inode: cur.Inode, Offset: cur.Offset + int64(len(chunk))}
	if err := sh.send(ctx, lines, func(st *shipState) { st.setFile(path, next) }); err != nil {
		return 0, err
	}
	return max(len(lines), 1), nil
}

func (st *shipState) setFile(path string, c fileCursor) {
	if st.Files == nil {
		st.Files = map[string]fileCursor{}
	}
	st.Files[path] = c
}

func readChunk(path string, offset, size int64) ([]byte, error) {
	if size <= offset {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, min(size-offset, shipChunk))
	n, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	buf = buf[:n]
	end := bytes.LastIndexByte(buf, '\n')
	if end < 0 {
		if n == shipChunk {
			return buf, nil
		}
		return nil, nil
	}
	return buf[:end+1], nil
}

func (sh *shipper) auditStep(ctx context.Context) (int, error) {
	sh.mu.Lock()
	after, since := sh.st.Audit, sh.st.Since
	sh.mu.Unlock()
	rows, err := sh.s.d.Store.Q.ListAuditAfter(ctx, db.ListAuditAfterParams{AfterID: after, Since: since, Lim: shipBatch})
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	lines := make([]LogEntry, 0, len(rows))
	for _, r := range rows {
		lines = append(lines, auditLine(r))
	}
	last := rows[len(rows)-1].ID
	return len(rows), sh.send(ctx, lines, func(st *shipState) { st.Audit = last })
}

func (sh *shipper) shieldStep(ctx context.Context) (int, error) {
	sh.mu.Lock()
	after, since := sh.st.Shield, sh.st.Since
	sh.mu.Unlock()
	rows, err := sh.s.d.Store.Q.ListShieldEventsAfter(ctx, db.ListShieldEventsAfterParams{NodeID: store.LocalNode, AfterID: after, Since: since, Lim: shipBatch})
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	lines := make([]LogEntry, 0, len(rows))
	for _, r := range rows {
		lines = append(lines, shieldLine(r))
	}
	last := rows[len(rows)-1].ID
	return len(rows), sh.send(ctx, lines, func(st *shipState) { st.Shield = last })
}

func (sh *shipper) firewallStep(ctx context.Context) (int, error) {
	sh.mu.Lock()
	after, since := sh.st.Firewall, sh.st.Since
	sh.mu.Unlock()
	rows, err := sh.s.d.Store.Q.ListFirewallDropsAfter(ctx, db.ListFirewallDropsAfterParams{NodeID: store.LocalNode, AfterID: after, Since: since.Truncate(time.Minute), Lim: shipBatch})
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	lines := make([]LogEntry, 0, len(rows))
	for _, r := range rows {
		lines = append(lines, dropLine(r))
	}
	last := rows[len(rows)-1].ID
	return len(rows), sh.send(ctx, lines, func(st *shipState) { st.Firewall = last })
}
