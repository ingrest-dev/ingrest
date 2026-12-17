package logs

import (
	"container/heap"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	SourceWeb       = "web"
	SourceWebError  = "web_err"
	SourceContainer = "container"
	SourceSystem    = "system"
	SourcePanel     = "panel"
	SourceSecurity  = "security"

	LevelError = "error"
	LevelWarn  = "warn"
	LevelInfo  = "info"
	LevelDebug = "debug"

	maxScanLines     = 300_000
	maxEntryText     = 16 << 10
	maxFieldText     = 4 << 10
	maxScanBytes     = 512 << 20
	maxJournalLines  = 20_000
	maxJournalRead   = 100_000
	maxContainerTail = 2_000
	maxDBRows        = 20_000
	histogramBuckets = 60
	maxSearches      = 4
	maxDownloads     = 2
	searchTimeout    = 30 * time.Second
	searchWait       = 10 * time.Second
	pastWindow       = time.Minute
)

var (
	errSearchTimeout = errors.New("the search took too long, results are partial")

	Sources = []string{SourceWeb, SourceWebError, SourceContainer, SourceSystem, SourcePanel, SourceSecurity}
	Levels  = []string{LevelError, LevelWarn, LevelInfo, LevelDebug}
)

type LogEntry struct {
	ID      string            `json:"id"`
	Time    time.Time         `json:"t"`
	Source  string            `json:"source" enum:"web,web_err,container,system,panel,security"`
	Who     string            `json:"who"`
	Level   string            `json:"level" enum:"error,warn,info,debug"`
	Message string            `json:"msg"`
	Fields  map[string]string `json:"fields,omitempty"`
}

type LogBucket struct {
	Time  time.Time `json:"t"`
	Error int       `json:"error"`
	Warn  int       `json:"warn"`
	Info  int       `json:"info"`
}

type LogSourceCount struct {
	Source    string `json:"source" enum:"web,web_err,container,system,panel,security"`
	Count     int    `json:"count" doc:"Lines matching the level filter and query, ignoring the source filter"`
	Truncated bool   `json:"truncated,omitempty" doc:"The scan limit was reached before the start of the window"`
	Error     string `json:"error,omitempty"`
}

type Params struct {
	From    time.Time
	To      time.Time
	Sources []string
	Levels  []string
	Query   string
	Limit   int
	Only    bool

	NoAudit    bool
	NoSecurity bool
}

type Result struct {
	Lines     []LogEntry
	Matched   int
	Sources   []LogSourceCount
	Histogram []LogBucket
	Busy      bool
}

type Deps struct {
	Store        *store.Store
	Containers   ContainerSource
	Broker       *events.Broker
	AccessLog    string
	StreamLog    string
	ErrorLog     string
	PanelUnit    string
	Node         func() string
	ProbeUA      string
	Box          *secrets.Box
	LibraryURL   func(ctx context.Context, installID string) (string, error)
	LibraryParam func(ctx context.Context, installID, key string) (string, error)
	Now          func() time.Time
}

type ContainerSource interface {
	List(ctx context.Context) ([]containers.ContainerSummary, error)
	ReadLines(ctx context.Context, id string, since, until time.Time, tail int, emit func(containers.ContainerLogLine)) error
	Follow(ctx context.Context, id string, fo containers.FollowOptions, emit func([]containers.ContainerLogLine) error) error
}

type Service struct {
	d         Deps
	journal   string
	auditWake chan struct{}
	searches  chan struct{}
	downloads chan struct{}
	scanBytes int64
	runFor    time.Duration

	storageMu sync.Mutex
	shipMu    sync.Mutex
	runCtx    context.Context
	ship      *shipper
	shipErr   error

	vlMu    sync.Mutex
	vlErr   string
	vlUntil time.Time

	f2b *f2bTarget
}

func NewService(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Node == nil {
		d.Node = func() string { return store.LocalNode }
	}
	if d.PanelUnit == "" {
		d.PanelUnit = "ingrest.service"
	}
	s := &Service{
		d: d, auditWake: make(chan struct{}, 1), searches: make(chan struct{}, maxSearches), downloads: make(chan struct{}, maxDownloads), scanBytes: maxScanBytes, runFor: searchTimeout,
		f2b: &f2bTarget{read: fail2banLogTarget},
	}
	if p, err := exec.LookPath("journalctl"); err == nil {
		s.journal = p
	}
	return s
}

func (s *Service) AuditRecorded() {
	select {
	case s.auditWake <- struct{}{}:
	default:
	}
}

type agg struct {
	mu      sync.Mutex
	p       Params
	q       Query
	sources map[string]bool
	levels  map[string]bool
	counts  map[string]*LogSourceCount
	hist    []LogBucket
	step    time.Duration
	matched int
	newest  lineHeap
}

func (a *agg) add(l LogEntry) bool {
	if l.Time.Before(a.p.From) || l.Time.After(a.p.To) || a.p.hidden(&l) {
		return false
	}
	if len(a.levels) > 0 && !a.levels[l.Level] {
		return false
	}
	if !a.q.Match(&l) {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.counts[l.Source].Count++
	if len(a.sources) > 0 && !a.sources[l.Source] {
		return false
	}
	a.matched++
	if a.step > 0 {
		i := min(int(l.Time.Sub(a.p.From)/a.step), len(a.hist)-1)
		switch l.Level {
		case LevelError:
			a.hist[i].Error++
		case LevelWarn:
			a.hist[i].Warn++
		default:
			a.hist[i].Info++
		}
	}
	if a.newest.Len() < a.p.Limit {
		heap.Push(&a.newest, l.clipped())
	} else if a.newest[0].Time.Before(l.Time) {
		a.newest[0] = l.clipped()
		heap.Fix(&a.newest, 0)
	}
	return true
}

func (l LogEntry) clipped() LogEntry {
	if len(l.Message) > maxEntryText {
		l.Message = textx.Clip(l.Message, maxEntryText)
	}
	for k, v := range l.Fields {
		if len(v) > maxFieldText {
			l.Fields[k] = textx.Clip(v, maxFieldText)
		}
	}
	return l
}

func (p Params) hidden(l *LogEntry) bool {
	return p.NoSecurity && l.Source == SourceSecurity || p.NoAudit && l.Source == SourcePanel && l.Who == "audit"
}

func (a *agg) fail(src string, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.counts[src].Error = err.Error()
}

func (a *agg) truncate(src string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.counts[src].Truncated = true
}

type lineHeap []LogEntry

func (h lineHeap) Len() int           { return len(h) }
func (h lineHeap) Less(i, j int) bool { return h[i].Time.Before(h[j].Time) }
func (h lineHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *lineHeap) Push(x any)        { *h = append(*h, x.(LogEntry)) }
func (h *lineHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

func (s *Service) acquire(ctx context.Context) bool {
	wait, cancel := context.WithTimeout(ctx, searchWait)
	defer cancel()
	select {
	case s.searches <- struct{}{}:
		return true
	case <-wait.Done():
		return false
	}
}

func (s *Service) Search(ctx context.Context, p Params) Result {
	if !s.acquire(ctx) {
		return Result{Busy: true}
	}
	defer func() { <-s.searches }()
	run, cancel := context.WithTimeout(ctx, s.runFor)
	defer cancel()
	if p.To.IsZero() {
		p.To = s.d.Now()
	}
	p.From, p.To = p.From.UTC(), p.To.UTC()
	a := &agg{p: p, q: ParseQuery(p.Query), sources: set(p.Sources), levels: set(p.Levels), counts: map[string]*LogSourceCount{}}
	for _, src := range Sources {
		a.counts[src] = &LogSourceCount{Source: src}
	}
	if span := p.To.Sub(p.From); span > 0 {
		a.step = span / histogramBuckets
		if a.step <= 0 {
			a.step = time.Nanosecond
		}
		a.hist = make([]LogBucket, histogramBuckets)
		for i := range a.hist {
			a.hist[i].Time = p.From.Add(time.Duration(i) * a.step)
		}
	}
	readers := map[string]func(context.Context, *agg) error{
		SourceWeb:       s.readAccess,
		SourceWebError:  s.readError,
		SourceContainer: s.readContainers,
		SourceSystem:    s.readSystem,
		SourcePanel:     s.readPanel,
		SourceSecurity:  s.readSecurity,
	}
	var wg sync.WaitGroup
	for src, read := range readers {
		if p.Only && a.sources != nil && !a.sources[src] {
			continue
		}
		wg.Go(func() {
			err := read(run, a)
			switch {
			case err == nil || ctx.Err() != nil:
			case run.Err() != nil:
				a.fail(src, errSearchTimeout)
				a.truncate(src)
			default:
				a.fail(src, err)
			}
		})
	}
	wg.Wait()
	lines := []LogEntry(a.newest)
	slices.SortStableFunc(lines, func(x, y LogEntry) int { return x.Time.Compare(y.Time) })
	assignIDs(lines)
	res := Result{Lines: lines, Matched: a.matched, Histogram: a.hist}
	for _, src := range Sources {
		res.Sources = append(res.Sources, *a.counts[src])
	}
	return res
}

func assignIDs(lines []LogEntry) {
	ids := make(map[string]int, len(lines))
	for i := range lines {
		id := lineID(&lines[i])
		if n := ids[id]; n > 0 {
			lines[i].ID = id + "-" + strconv.Itoa(n)
		} else {
			lines[i].ID = id
		}
		ids[id]++
	}
}

func set(xs []string) map[string]bool {
	if len(xs) == 0 {
		return nil
	}
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

func lineID(l *LogEntry) string {
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%s\x00%d\x00%s\x00%s", l.Source, l.Time.UnixNano(), l.Who, l.Message)
	return strconv.FormatUint(h.Sum64(), 36)
}

func (s *Service) scanFile(ctx context.Context, a *agg, src, path string, parse func([]byte) (LogEntry, bool)) error {
	if path == "" {
		return nil
	}
	n := 0
	budget := s.scanBytes
	err := scanFiles(ctx, path, &budget, func(raw []byte) bool {
		n++
		if n > maxScanLines {
			a.truncate(src)
			return false
		}
		l, ok := parse(raw)
		if !ok {
			return true
		}
		if l.Time.Before(a.p.From.Add(-time.Minute)) {
			return false
		}
		a.add(l)
		return true
	})
	if errors.Is(err, errScanBudget) || errors.Is(err, errOlderFiles) {
		a.truncate(src)
		return nil
	}
	return err
}

func (s *Service) readAccess(ctx context.Context, a *agg) error {
	if err := s.scanFile(ctx, a, SourceWeb, s.d.AccessLog, parseAccess); err != nil {
		return err
	}
	return s.scanFile(ctx, a, SourceWeb, s.d.StreamLog, parseAccess)
}

func (s *Service) readError(ctx context.Context, a *agg) error {
	return s.scanFile(ctx, a, SourceWebError, s.d.ErrorLog, func(raw []byte) (LogEntry, bool) { return parseError(raw, time.UTC) })
}

func (s *Service) readJournal(ctx context.Context, a *agg, src string, matches []string, limit int, conv func(journalEntry) (LogEntry, bool)) error {
	if s.journal == "" {
		return fmt.Errorf("journalctl is not available")
	}
	read, kept := 0, 0
	return readJournal(ctx, s.journal, a.p.From, a.p.To, limit, matches, func(e journalEntry) bool {
		read++
		if l, ok := conv(e); ok {
			kept++
			a.add(l)
		}
		if read >= limit || kept >= maxJournalLines {
			a.truncate(src)
			return false
		}
		return true
	})
}

func (s *Service) readSystem(ctx context.Context, a *agg) error {
	return s.readJournal(ctx, a, SourceSystem, nil, maxJournalRead, func(e journalEntry) (LogEntry, bool) {
		if e.str("_SYSTEMD_UNIT") == s.d.PanelUnit {
			return LogEntry{}, false
		}
		return systemLine(e), true
	})
}

func (s *Service) readPanel(ctx context.Context, a *agg) error {
	var jerr error
	if s.journal != "" {
		jerr = s.readJournal(ctx, a, SourcePanel, []string{"_SYSTEMD_UNIT=" + s.d.PanelUnit}, maxJournalLines, func(e journalEntry) (LogEntry, bool) { return panelLine(e), true })
	}
	if s.d.Store == nil || a.p.NoAudit {
		return jerr
	}
	rows, err := s.d.Store.Q.ListAuditBetween(ctx, db.ListAuditBetweenParams{FromAt: a.p.From, ToAt: a.p.To, Lim: maxDBRows})
	if err != nil {
		return errors.Join(jerr, err)
	}
	if len(rows) == maxDBRows {
		a.truncate(SourcePanel)
	}
	for _, r := range rows {
		a.add(auditLine(r))
	}
	return jerr
}

func auditLine(r db.AuditLog) LogEntry {
	l := LogEntry{Time: r.CreatedAt.UTC(), Source: SourcePanel, Who: "audit", Level: statusLevel(int(r.Status)), Fields: map[string]string{
		"operation": r.Operation, "actor": r.Actor, "via": r.Source, "status": strconv.FormatInt(r.Status, 10),
	}}
	if r.Target != "" {
		l.Fields["target"] = r.Target
	}
	if r.IP != "" {
		l.Fields["ip"] = r.IP
	}
	l.Message = strings.TrimSpace(fmt.Sprintf("%s %s by %s via %s · %d", r.Operation, r.Target, r.Actor, r.Source, r.Status))
	return l
}

func (s *Service) readSecurity(ctx context.Context, a *agg) error {
	if a.p.NoSecurity {
		return nil
	}
	authErr := s.readAuth(ctx, a)
	if s.d.Store == nil {
		return authErr
	}
	rows, shieldErr := s.d.Store.Q.ListShieldEventsBetween(ctx, db.ListShieldEventsBetweenParams{NodeID: store.LocalNode, FromAt: a.p.From, ToAt: a.p.To, Lim: maxDBRows})
	if len(rows) == maxDBRows {
		a.truncate(SourceSecurity)
	}
	for _, r := range rows {
		a.add(shieldLine(r))
	}
	drops, dropErr := s.d.Store.Q.ListFirewallDropsBetween(ctx, db.ListFirewallDropsBetweenParams{NodeID: store.LocalNode, FromAt: a.p.From, ToAt: a.p.To, Lim: maxDBRows})
	if len(drops) == maxDBRows {
		a.truncate(SourceSecurity)
	}
	for _, r := range drops {
		a.add(dropLine(r))
	}
	return errors.Join(authErr, shieldErr, dropErr)
}

func dropLine(r db.FirewallDrop) LogEntry {
	l := LogEntry{Time: r.At.UTC(), Source: SourceSecurity, Who: "firewall", Level: LevelInfo, Fields: map[string]string{
		"ip": r.IP, "action": r.Action, "rule": r.RuleKey, "packets": strconv.FormatInt(r.Packets, 10),
	}}
	target := r.Protocol
	if r.Protocol != "" {
		l.Fields["protocol"] = r.Protocol
	}
	if r.Port > 0 {
		l.Fields["port"] = strconv.FormatInt(r.Port, 10)
		target += "/" + l.Fields["port"]
	}
	l.Message = strings.TrimSpace(fmt.Sprintf("%s %s %s · rule=%s · %d packets", r.Action, r.IP, target, r.RuleKey, r.Packets))
	return l
}

func shieldLine(e db.ShieldEvent) LogEntry {
	l := LogEntry{Time: e.At.UTC(), Source: SourceSecurity, Who: e.Source, Level: LevelWarn, Fields: map[string]string{"ip": e.IP, "action": e.Action}}
	if e.LogOnly {
		l.Level = LevelInfo
		l.Fields["log_only"] = "true"
	}
	add := func(k, v string) {
		if v != "" {
			l.Fields[k] = v
		}
	}
	add("rule", e.RuleID)
	add("site", e.Site)
	add("host", e.Host)
	add("country", e.Country)
	add("method", e.Method)
	add("path", e.Uri)
	add("ua", e.UserAgent)
	add("detail", e.Detail)
	add("ja4", e.Ja4)
	if e.Asn > 0 {
		l.Fields["asn"] = strconv.FormatInt(e.Asn, 10)
	}
	if e.Status > 0 {
		l.Fields["status"] = strconv.FormatInt(e.Status, 10)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s", e.Action, e.IP)
	if e.RuleID != "" {
		fmt.Fprintf(&b, " · rule=%s", e.RuleID)
	}
	if e.Uri != "" {
		fmt.Fprintf(&b, " %s %s", e.Method, e.Uri)
	}
	if e.Detail != "" {
		fmt.Fprintf(&b, " · %s", e.Detail)
	}
	l.Message = strings.TrimSpace(b.String())
	return l
}

func (s *Service) readContainers(ctx context.Context, a *agg) error {
	if s.d.Containers == nil {
		return nil
	}
	list, err := s.d.Containers.List(ctx)
	if err != nil {
		return err
	}
	past := s.d.Now().Sub(a.p.To) > pastWindow
	since, until := a.p.From, a.p.To
	if past {
		since, until = time.Time{}, time.Time{}
	}
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	for _, c := range list {
		if c.State != "running" && c.State != "restarting" && (c.FinishedAt == nil || c.FinishedAt.Before(a.p.From)) {
			continue
		}
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			if err := s.readContainer(ctx, a, c, since, until, past); err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("%s: %w", c.Name, err)
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return firstErr
}

func (s *Service) readContainer(ctx context.Context, a *agg, c containers.ContainerSummary, since, until time.Time, past bool) error {
	n := 0
	var oldest time.Time
	err := s.d.Containers.ReadLines(ctx, c.ID, since, until, maxContainerTail, func(cl containers.ContainerLogLine) {
		n++
		if oldest.IsZero() || cl.Time.Before(oldest) {
			oldest = cl.Time
		}
		if !cl.Time.Before(a.p.From) && !cl.Time.After(a.p.To) {
			a.add(containerLine(c, cl))
		}
	})
	if errors.Is(err, containers.ErrLogsCut) {
		a.truncate(SourceContainer)
		err = nil
	}
	if n >= maxContainerTail && (!past || oldest.After(a.p.From)) {
		a.truncate(SourceContainer)
	}
	return err
}

var (
	errorWordRe = regexp.MustCompile(`(?i)\b(fatal|panic|error|err|crit|critical|exception|emerg)\b`)
	warnWordRe  = regexp.MustCompile(`(?i)\b(warn|warning)\b`)
	debugWordRe = regexp.MustCompile(`(?i)^\W*(debug|trace)\b`)
)

func containerLine(c containers.ContainerSummary, cl containers.ContainerLogLine) LogEntry {
	l := LogEntry{Time: cl.Time, Source: SourceContainer, Who: c.Name, Message: cl.Text, Fields: map[string]string{"container": c.Name, "stream": cl.Stream, "runtime": c.Runtime, "image": c.Image}}
	if c.Stack != "" {
		l.Fields["stack"] = c.Stack
	}
	if strings.HasPrefix(cl.Text, "{") {
		var rec map[string]any
		if json.Unmarshal([]byte(cl.Text), &rec) == nil {
			for _, k := range []string{"level", "lvl", "severity"} {
				if v, ok := rec[k].(string); ok {
					l.Level = wordLevel(v)
					break
				}
			}
			for _, k := range []string{"msg", "message"} {
				if v, ok := rec[k].(string); ok && v != "" {
					l.Message = v
					break
				}
			}
		}
	}
	if l.Level == "" {
		l.Level = textLevel(l.Message)
	}
	return l
}

func wordLevel(v string) string {
	v = strings.ToLower(v)
	switch {
	case strings.HasPrefix(v, "err"), strings.HasPrefix(v, "fatal"), strings.HasPrefix(v, "crit"), strings.HasPrefix(v, "panic"), strings.HasPrefix(v, "emerg"), strings.HasPrefix(v, "alert"):
		return LevelError
	case strings.HasPrefix(v, "warn"):
		return LevelWarn
	case strings.HasPrefix(v, "debug"), strings.HasPrefix(v, "trace"):
		return LevelDebug
	}
	return LevelInfo
}

func textLevel(msg string) string {
	head := msg
	if len(head) > 200 {
		head = head[:200]
	}
	switch {
	case errorWordRe.MatchString(head):
		return LevelError
	case warnWordRe.MatchString(head):
		return LevelWarn
	case debugWordRe.MatchString(head):
		return LevelDebug
	}
	return LevelInfo
}
