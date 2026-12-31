package shield

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/accesslog"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/firewall"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	TopicEvents   = "shield"
	autobanKey    = "shield.autoban"
	statsBucket   = 30 * time.Minute
	hitsBucket    = time.Hour
	flushInterval = 2 * time.Second
	pollInterval  = time.Second
	maxPending    = 2000
	flushTries    = 3
	maxCounters   = 100000
	eventsKeep    = 14 * 24 * time.Hour
	eventsMax     = 200000
	eventsTrim    = 10000
	statsKeep     = 60 * 24 * time.Hour
	banQueue      = 4096
	banRest       = 3

	SourceWeb     = "web"
	actionAutoban = "autoban"
)

type Autoban struct {
	Enabled  bool `json:"enabled" doc:"Ban addresses in the firewall blocklist when a threshold is reached"`
	BanTTL   int  `json:"ban_ttl" minimum:"60" maximum:"31536000" doc:"Ban duration in seconds"`
	Window   int  `json:"window" minimum:"10" maximum:"86400" doc:"Counting window in seconds"`
	Blocks   int  `json:"blocks" minimum:"0" maximum:"100000" doc:"Requests blocked by rules within the window; 0 disables"`
	Limited  int  `json:"limited" minimum:"0" maximum:"100000" doc:"Requests rejected by rate limits within the window; 0 disables"`
	Errors   int  `json:"errors" minimum:"0" maximum:"100000" doc:"4xx responses within the window; 0 disables"`
	Escalate bool `json:"escalate" doc:"Double the ban for an address banned again within 30 days, up to 30 days"`
}

func DefaultAutoban() Autoban {
	return Autoban{BanTTL: 86400, Window: 600, Blocks: 10, Limited: 30, Errors: 100, Escalate: true}
}

func (a Autoban) validate() error {
	switch {
	case a.BanTTL < 60 || a.BanTTL > 365*86400:
		return invalid("ban_ttl", "between one minute and one year")
	case a.Window < 10 || a.Window > 86400:
		return invalid("window", "between 10 seconds and one day")
	case a.Blocks < 0 || a.Limited < 0 || a.Errors < 0:
		return invalid("blocks", "thresholds cannot be negative")
	}
	return nil
}

func (a Autoban) bansMore(cur Autoban) bool {
	if !a.Enabled {
		return false
	}
	lower := func(next, cur int) bool { return next > 0 && (cur == 0 || next < cur) }
	return !cur.Enabled || a.BanTTL > cur.BanTTL || a.Window > cur.Window || a.Escalate && !cur.Escalate ||
		lower(a.Blocks, cur.Blocks) || lower(a.Limited, cur.Limited) || lower(a.Errors, cur.Errors)
}

type ShieldEvent struct {
	ID        string    `json:"id"`
	At        time.Time `json:"at"`
	Source    string    `json:"source" enum:"web"`
	Action    string    `json:"action" enum:"block,ban,limit,allow,autoban,ssh,waf,challenge"`
	LogOnly   bool      `json:"log_only,omitempty"`
	RuleID    string    `json:"rule_id,omitempty"`
	IP        string    `json:"ip"`
	Country   string    `json:"country,omitempty"`
	ASN       int64     `json:"asn,omitempty"`
	Site      string    `json:"site,omitempty"`
	Host      string    `json:"host,omitempty"`
	Method    string    `json:"method,omitempty"`
	URI       string    `json:"uri,omitempty"`
	UserAgent string    `json:"user_agent,omitempty"`
	Status    int       `json:"status,omitempty"`
	Detail    string    `json:"detail,omitempty"`
	JA4       string    `json:"ja4,omitempty" doc:"JA4 TLS fingerprint of the client when TLS fingerprints are on"`
	TLS       string    `json:"tls,omitempty" doc:"TLS stack family of the fingerprint: chromium, firefox, safari, openssl, python, gnutls, go, java, node, php or unknown"`
}

func eventOut(r db.ShieldEvent) ShieldEvent {
	return ShieldEvent{
		ID: r.ID, At: r.At, Source: r.Source, Action: r.Action, LogOnly: r.LogOnly, RuleID: r.RuleID, IP: r.IP,
		Country: r.Country, ASN: r.Asn, Site: r.Site, Host: r.Host, Method: r.Method, URI: r.Uri,
		UserAgent: r.UserAgent, Status: int(r.Status), Detail: r.Detail, JA4: r.Ja4, TLS: TLSFamily(r.Ja4),
	}
}

type MonitorDeps struct {
	AccessLog string
	WAFLog    string
	Geo       func(ip netip.Addr) (country string, asn uint32, org string)
	Lists     func(ctx context.Context) ([]ListEntry, error)
	Ban       func(ctx context.Context, list []firewall.BanInput) ([]firewall.BanResult, error)
	Protected func(ctx context.Context) ([]netip.Prefix, error)
	Scopes    func(ctx context.Context) (map[string]string, error)
	Edge      *EdgeBans
	OnRequest func(site string, status int, seconds float64)
	OnAccess  func(e AccessEntry)
	ProbeUA   string
}

type ListEntry struct {
	ID        string     `json:"id"`
	Set       string     `json:"set" enum:"allowlist,blocklist"`
	CIDR      string     `json:"cidr"`
	Source    string     `json:"source"`
	Comment   string     `json:"comment,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

type stats struct{ requests, blocked, limited, logged, challenged, passed int64 }

type hitKey struct {
	rule   string
	bucket time.Time
}

type counter struct {
	seen  time.Time
	kinds map[string][]time.Time
	hits  int
	el    *list.Element
}

type counterSet struct {
	max   int
	m     map[string]*counter
	fresh *list.List
	warm  *list.List
}

func newCounterSet(limit int) *counterSet {
	return &counterSet{max: limit, m: map[string]*counter{}, fresh: list.New(), warm: list.New()}
}

func (s *counterSet) touch(key string, now time.Time) *counter {
	c := s.m[key]
	switch {
	case c == nil:
		if len(s.m) >= s.max {
			oldest := s.fresh.Front()
			if oldest == nil {
				oldest = s.warm.Front()
			}
			s.drop(oldest.Value.(string))
		}
		c = &counter{kinds: map[string][]time.Time{}}
		c.el = s.fresh.PushBack(key)
		s.m[key] = c
	case c.hits == 1:
		s.fresh.Remove(c.el)
		c.el = s.warm.PushBack(key)
	default:
		s.warm.MoveToBack(c.el)
	}
	c.hits++
	c.seen = now
	return c
}

func (s *counterSet) drop(key string) {
	c := s.m[key]
	if c == nil {
		return
	}
	if c.hits > 1 {
		s.warm.Remove(c.el)
	} else {
		s.fresh.Remove(c.el)
	}
	delete(s.m, key)
}

func (s *counterSet) idle(before time.Time) {
	for _, l := range []*list.List{s.fresh, s.warm} {
		for e := l.Front(); e != nil; {
			next := e.Next()
			if key := e.Value.(string); s.m[key].seen.Before(before) {
				s.drop(key)
			}
			e = next
		}
	}
}

type Monitor struct {
	st         *store.Store
	broker     *events.Broker
	deps       MonitorDeps
	now        func() time.Time
	mu         sync.Mutex
	settings   Autoban
	protected  []netip.Prefix
	guarded    bool
	scopes     map[string]string
	scoped     bool
	stats      map[time.Time]*stats
	hits       map[hitKey]int64
	pending    []ShieldEvent
	dropped    int
	flushFails int
	untrimmed  int
	maxEvents  int64
	counters   *counterSet
	banned     map[string]time.Time
	bans       chan banRequest
}

type banRequest struct {
	key      string
	scope    string
	ip       string
	reason   string
	ttl      time.Duration
	escalate bool
}

var localNets = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("fc00::/7"), netip.MustParsePrefix("fe80::/10"),
}

func NewMonitor(st *store.Store, broker *events.Broker, deps MonitorDeps) *Monitor {
	m := &Monitor{
		st: st, broker: broker, deps: deps,
		now:      func() time.Time { return time.Now().UTC() },
		settings: DefaultAutoban(),
		stats:    map[time.Time]*stats{},
		hits:     map[hitKey]int64{},
		counters: newCounterSet(maxCounters),
		banned:   map[string]time.Time{},
		bans:     make(chan banRequest, banQueue),
		scopes:   map[string]string{},
		scoped:   deps.Scopes == nil,
		guarded:  deps.Protected == nil,

		maxEvents: eventsMax,
	}
	m.protected = localNets
	if deps.Edge != nil {
		deps.Edge.forget = m.Forget
	}
	return m
}

func (m *Monitor) Forget(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.banned, key)
	m.counters.drop(key)
	scope, cidr, found := strings.Cut(key, "|")
	if !found {
		scope, cidr = "", key
	}
	net, err := netip.ParsePrefix(cidr)
	if err != nil || net.IsSingleIP() || net.Addr().Is6() && net.Bits() >= 64 {
		return
	}
	inside := func(k string) bool {
		s, c, ok := strings.Cut(k, "|")
		if !ok {
			s, c = "", k
		}
		p, err := parseBanTarget(c)
		return s == scope && err == nil && net.Contains(p.Addr())
	}
	for k := range m.banned {
		if inside(k) {
			delete(m.banned, k)
		}
	}
	for k := range m.counters.m {
		if inside(k) {
			m.counters.drop(k)
		}
	}
}

func (m *Monitor) RefreshScopes(ctx context.Context) {
	if m.deps.Scopes == nil {
		return
	}
	scopes, err := m.deps.Scopes(ctx)
	if err != nil {
		slog.Warn("shield autoban: site trust scopes", "err", err)
		return
	}
	m.mu.Lock()
	m.scopes, m.scoped = scopes, true
	m.mu.Unlock()
}

func (m *Monitor) syncEdge(ctx context.Context) {
	if m.deps.Edge == nil {
		return
	}
	m.mu.Lock()
	on, protected, guarded := m.settings.Enabled, m.protected, m.guarded
	m.mu.Unlock()
	if !guarded {
		return
	}
	if err := m.deps.Edge.Sync(ctx, on, protected); err != nil {
		slog.Error("write edge bans", "err", err)
	}
}

func (m *Monitor) Autoban(ctx context.Context) (Autoban, error) {
	out := DefaultAutoban()
	_, err := store.LoadJSON(ctx, m.st.Q, autobanKey, &out)
	return out, err
}

func (m *Monitor) SetAutoban(ctx context.Context, a Autoban, sudo bool) error {
	if err := a.validate(); err != nil {
		return err
	}
	if err := m.st.Tx(ctx, func(q *db.Queries) error {
		cur := DefaultAutoban()
		if _, err := store.LoadJSON(ctx, q, autobanKey, &cur); err != nil {
			return err
		}
		if !sudo && a.bansMore(cur) {
			return ErrBanSudo
		}
		return store.SaveJSON(ctx, q, autobanKey, a)
	}); err != nil {
		return err
	}
	m.mu.Lock()
	m.settings = a
	m.mu.Unlock()
	m.syncEdge(ctx)
	return nil
}

type AccessEntry struct {
	Time         string     `json:"time"`
	Remote       string     `json:"remote_addr"`
	Peer         string     `json:"peer,omitempty"`
	Host         string     `json:"host"`
	Method       string     `json:"method"`
	URI          string     `json:"uri"`
	Status       int        `json:"status"`
	Bytes        int64      `json:"bytes"`
	Duration     float64    `json:"request_time"`
	UpstreamTime string     `json:"upstream_time"`
	Referer      string     `json:"referer"`
	UserAgent    string     `json:"user_agent"`
	Site         string     `json:"site"`
	Shield       string     `json:"shield"`
	Hidden       string     `json:"hidden"`
	Cache        string     `json:"cache"`
	Protocol     string     `json:"protocol"`
	Scheme       string     `json:"scheme"`
	Upstream     string     `json:"upstream_addr"`
	ContentType  string     `json:"ctype"`
	Encoding     string     `json:"enc"`
	CacheControl string     `json:"cc"`
	GzipRatio    string     `json:"gzip"`
	JA4          string     `json:"ja4"`
	At           time.Time  `json:"-"`
	IP           netip.Addr `json:"-"`
	Blocked      bool       `json:"-"`
}

func parseDecision(v string) (rule, action string, logOnly bool) {
	parts := strings.Split(v, ":")
	if len(parts) < 2 {
		return "", "", false
	}
	return parts[0], parts[1], len(parts) > 2 && parts[2] == "log"
}

func ParseAccess(line []byte) (AccessEntry, bool) {
	var l AccessEntry
	ok := accesslog.Each(line, func(k, v []byte) {
		switch string(k) {
		case "time":
			l.Time = string(v)
		case "remote_addr":
			l.Remote = string(v)
		case "peer":
			l.Peer = string(v)
		case "host":
			l.Host = string(v)
		case "method":
			l.Method = string(v)
		case "uri":
			l.URI = string(v)
		case "status":
			l.Status = int(accesslog.Int(v))
		case "bytes":
			l.Bytes = accesslog.Int(v)
		case "request_time":
			l.Duration = accesslog.Float(v)
		case "upstream_time":
			l.UpstreamTime = string(v)
		case "referer":
			l.Referer = string(v)
		case "user_agent":
			l.UserAgent = string(v)
		case "site":
			l.Site = string(v)
		case "shield":
			l.Shield = string(v)
		case "hidden":
			l.Hidden = string(v)
		case "cache":
			l.Cache = string(v)
		case "protocol":
			l.Protocol = string(v)
		case "scheme":
			l.Scheme = string(v)
		case "upstream_addr":
			l.Upstream = string(v)
		case "ctype":
			l.ContentType = string(v)
		case "enc":
			l.Encoding = string(v)
		case "cc":
			l.CacheControl = string(v)
		case "gzip":
			l.GzipRatio = string(v)
		case "ja4":
			l.JA4 = string(v)
		}
	})
	return l, ok
}

func (m *Monitor) handleAccess(line []byte) {
	l, ok := ParseAccess(line)
	if !ok || l.Site == "" {
		return
	}
	ip, err := netip.ParseAddr(l.Remote)
	probe := err == nil && ip.IsLoopback() && m.deps.ProbeUA != "" && l.UserAgent == m.deps.ProbeUA
	if m.deps.OnRequest != nil && !probe {
		m.deps.OnRequest(l.Site, l.Status, l.Duration)
	}
	at := m.now()
	if t, err := time.Parse(time.RFC3339, l.Time); err == nil {
		at = t.UTC()
	}
	rule, action, logOnly := parseDecision(l.Shield)
	challenged := (action == ActionChallenge || strings.HasSuffix(l.Shield, ":pow")) && l.Status == 403 && !logOnly && l.URI != PowPath
	if m.deps.OnAccess != nil && !probe {
		l.At, l.IP = at, ip.Unmap()
		l.Blocked = !logOnly && ((action == ActionBlock || action == "ban") && (l.Status == 403 || l.Status == 444) || action == ActionLimit && l.Status == 429 || challenged)
		m.deps.OnAccess(l)
	}
	if err != nil {
		return
	}
	ip = ip.Unmap()

	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.bucket(at)
	st.requests++
	if rule != "" && rule != edgeRule {
		m.hits[hitKey{rule, at.Truncate(hitsBucket)}]++
	}
	event := func() {
		m.record(ShieldEvent{
			At: at, Source: SourceWeb, Action: action, LogOnly: logOnly, RuleID: rule, IP: ip.String(), Site: l.Site,
			Host: textx.Cut(l.Host, 255), Method: textx.Cut(l.Method, 16), URI: textx.Cut(l.URI, 1024),
			UserAgent: textx.Cut(l.UserAgent, 512), Status: l.Status, JA4: textx.Cut(l.JA4, 64),
		})
	}
	scope := m.banScope(l.Site, l.Peer, l.Remote)
	ban := func(kind string, threshold int, reason string) {
		if scope != "-" {
			m.trigger(ip, scope, kind, threshold, reason)
		}
	}
	if rule == edgeRule && (l.Status == 403 || l.Status == 444) {
		st.blocked++
		return
	}
	if l.Status == 204 && l.Method == http.MethodPost && l.URI == PowPath {
		st.passed++
		return
	}
	switch {
	case rule != "" && logOnly:
		if action != ActionAllow {
			st.logged++
			event()
		}
	case (action == ActionBlock || action == "ban") && (l.Status == 403 || l.Status == 444):
		st.blocked++
		event()
		if action == "ban" {
			ban("", 1, "rule "+rule)
		} else {
			ban("blocks", m.settings.Blocks, "blocked requests")
		}
	case challenged:
		st.challenged++
		if action != ActionChallenge {
			rule, action = challengeID, ActionChallenge
		}
		event()
	case action == ActionLimit && l.Status == 429:
		st.limited++
		event()
		ban("limited", m.settings.Limited, "rate limit")
	case l.Status >= 400 && l.Status < 500 && l.Status != 429 && l.Status != 444:
		ban("errors", m.settings.Errors, fmt.Sprintf("%d error responses", m.settings.Errors))
	}
}

func (m *Monitor) bucket(at time.Time) *stats {
	key := at.Truncate(statsBucket)
	st := m.stats[key]
	if st == nil {
		st = &stats{}
		m.stats[key] = st
	}
	return st
}

func (m *Monitor) record(e ShieldEvent) {
	limit := maxPending
	if e.Action == actionAutoban {
		limit += banQueue
	}
	if len(m.pending) >= limit {
		m.dropped++
		return
	}
	e.ID = NewID()
	if e.Country == "" && m.deps.Geo != nil {
		if ip, err := netip.ParseAddr(e.IP); err == nil {
			var asn uint32
			e.Country, asn, _ = m.deps.Geo(ip)
			e.ASN = int64(asn)
		}
	}
	m.pending = append(m.pending, e)
	if m.broker != nil {
		m.broker.Publish(TopicEvents, "event", e)
	}
}

func banTarget(ip netip.Addr) netip.Prefix {
	ip = ip.Unmap()
	if ip.Is6() {
		return netip.PrefixFrom(ip, 64).Masked()
	}
	return netip.PrefixFrom(ip, ip.BitLen())
}

func banKey(p netip.Prefix) string {
	if p.IsSingleIP() {
		return p.Addr().String()
	}
	return p.String()
}

func (m *Monitor) banScope(site, peer, remote string) string {
	if peer == "" || peer == remote || strings.HasPrefix(peer, "unix:") {
		return ""
	}
	if scope := m.scopes[site]; scope != "" {
		return scope
	}
	return "-"
}

func (m *Monitor) isProtected(ip netip.Addr) bool {
	if ip.IsLoopback() || ip.IsUnspecified() {
		return true
	}
	target := banTarget(ip)
	for _, p := range m.protected {
		if p.Overlaps(target) {
			return true
		}
	}
	return false
}

func (m *Monitor) trigger(ip netip.Addr, scope, kind string, threshold int, reason string) {
	a := m.settings
	if !a.Enabled || threshold <= 0 || !m.guarded || m.isProtected(ip) {
		return
	}
	now := m.now()
	target := banKey(banTarget(ip))
	key := target
	if scope != "" {
		key = scope + "|" + target
	}
	if until, ok := m.banned[key]; ok && now.Before(until) {
		return
	}
	if kind != "" && threshold > 1 {
		c := m.counters.touch(key, now)
		window := now.Add(-time.Duration(a.Window) * time.Second)
		ts := c.kinds[kind]
		i := 0
		for i < len(ts) && ts[i].Before(window) {
			i++
		}
		ts = append(ts[i:], now)
		if len(ts) < threshold {
			c.kinds[kind] = ts
			return
		}
		m.counters.drop(key)
	}
	ttl := time.Duration(a.BanTTL) * time.Second
	m.banned[key] = now.Add(ttl)
	select {
	case m.bans <- banRequest{key: key, scope: scope, ip: target, reason: reason, ttl: ttl, escalate: a.Escalate}:
	default:
		delete(m.banned, key)
	}
}

func (m *Monitor) banLoop(ctx context.Context) {
	rest := time.NewTimer(0)
	defer rest.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-rest.C:
		}
		select {
		case <-ctx.Done():
			return
		case b := <-m.bans:
			start := time.Now()
			m.ban(ctx, m.queued(b)...)
			rest.Reset(banRest * time.Since(start))
		}
	}
}

func (m *Monitor) queued(first banRequest) []banRequest {
	list := []banRequest{first}
	for len(list) < banQueue {
		select {
		case b := <-m.bans:
			list = append(list, b)
		default:
			return list
		}
	}
	return list
}

func (m *Monitor) ban(ctx context.Context, list ...banRequest) {
	var direct []banRequest
	for _, b := range list {
		switch {
		case b.scope == "":
			direct = append(direct, b)
		case m.deps.Edge != nil:
			ttl, repeat, err := m.deps.Edge.Ban(ctx, b.scope, b.ip, b.ttl, b.reason, b.escalate)
			if err != nil && !errors.Is(err, errEdgeExempt) {
				slog.Warn("shield autoban", "ip", b.ip, "err", err)
			}
			m.banDone(b, firewall.BanResult{TTL: ttl, Repeat: repeat}, err)
		}
	}
	m.banDirect(ctx, direct)
	m.mu.Lock()
	full := len(m.pending) >= maxPending
	m.mu.Unlock()
	if !full {
		return
	}
	if err := m.flush(context.WithoutCancel(ctx)); err != nil {
		slog.Warn("shield events", "err", err)
	}
}

func (m *Monitor) banDirect(ctx context.Context, direct []banRequest) {
	if len(direct) == 0 || m.deps.Ban == nil {
		return
	}
	in := make([]firewall.BanInput, 0, len(direct))
	for _, b := range direct {
		in = append(in, firewall.BanInput{IP: b.ip, TTL: b.ttl, Reason: "shield: " + b.reason, Source: "shield", Escalate: b.escalate})
	}
	res, err := m.deps.Ban(ctx, in)
	if err != nil {
		slog.Warn("shield autoban", "addresses", len(direct), "first", direct[0].ip, "err", err)
		res = make([]firewall.BanResult, len(direct))
	}
	for i, b := range direct {
		m.banDone(b, res[i], err)
	}
}

func (m *Monitor) banDone(b banRequest, res firewall.BanResult, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if errors.Is(err, errEdgeExempt) {
		m.banned[b.key] = m.now().Add(time.Minute)
		return
	}
	if err == nil && res.Repeat == 0 {
		return
	}
	detail := b.reason
	if b.scope != "" {
		detail += " · edge"
	}
	if res.Repeat > 1 {
		detail += fmt.Sprintf(" · repeat ×%d, %s", res.Repeat, res.TTL)
	}
	if err != nil {
		detail += ": " + err.Error()
		delete(m.banned, b.key)
	}
	m.record(ShieldEvent{At: m.now(), Source: SourceWeb, Action: actionAutoban, IP: b.ip, Detail: textx.Cut(detail, 256)})
}

func (m *Monitor) flush(ctx context.Context) error {
	m.mu.Lock()
	evs, st, hits, dropped := m.pending, m.stats, m.hits, m.dropped
	m.pending, m.stats, m.hits, m.dropped = nil, map[time.Time]*stats{}, map[hitKey]int64{}, 0
	m.mu.Unlock()
	if dropped > 0 {
		slog.Warn("shield events dropped", "count", dropped)
	}
	if len(evs) == 0 && len(st) == 0 && len(hits) == 0 {
		return nil
	}
	err := m.save(ctx, evs, st, hits)
	if err == nil {
		m.trim(ctx, len(evs))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err == nil {
		m.flushFails = 0
		return nil
	}
	if m.flushFails++; m.flushFails >= flushTries {
		m.flushFails = 0
		m.dropped += len(evs)
		return err
	}
	m.requeue(evs, st, hits)
	return err
}

func (m *Monitor) trim(ctx context.Context, saved int) {
	m.mu.Lock()
	m.untrimmed += saved
	due := m.untrimmed >= eventsTrim
	if due {
		m.untrimmed = 0
	}
	m.mu.Unlock()
	if !due {
		return
	}
	if _, err := m.st.Q.TrimShieldEvents(ctx, m.maxEvents); err != nil {
		slog.Warn("trim shield events", "err", err)
	}
}

func (m *Monitor) requeue(evs []ShieldEvent, st map[time.Time]*stats, hits map[hitKey]int64) {
	keep := min(len(evs), max(maxPending-len(m.pending), 0))
	m.dropped += len(evs) - keep
	m.pending = append(slices.Clip(evs[len(evs)-keep:]), m.pending...)
	for bucket, s := range st {
		cur := m.stats[bucket]
		if cur == nil {
			m.stats[bucket] = s
			continue
		}
		cur.requests += s.requests
		cur.blocked += s.blocked
		cur.limited += s.limited
		cur.logged += s.logged
		cur.challenged += s.challenged
		cur.passed += s.passed
	}
	for k, n := range hits {
		m.hits[k] += n
	}
}

func (m *Monitor) save(ctx context.Context, evs []ShieldEvent, st map[time.Time]*stats, hits map[hitKey]int64) error {
	return m.st.Tx(ctx, func(q *db.Queries) error {
		for _, e := range evs {
			err := q.InsertShieldEvent(ctx, db.InsertShieldEventParams{
				ID: e.ID, NodeID: store.LocalNode, At: e.At, Source: e.Source, Action: e.Action, LogOnly: e.LogOnly, RuleID: e.RuleID,
				IP: e.IP, Country: e.Country, Asn: e.ASN, Site: e.Site, Host: e.Host, Method: e.Method, Uri: e.URI,
				UserAgent: e.UserAgent, Status: int64(e.Status), Detail: e.Detail, Ja4: e.JA4,
			})
			if err != nil {
				return err
			}
		}
		for bucket, s := range st {
			if err := q.AddShieldStats(ctx, db.AddShieldStatsParams{NodeID: store.LocalNode, Bucket: bucket, Requests: s.requests, Blocked: s.blocked, Limited: s.limited, Logged: s.logged, Challenged: s.challenged, Passed: s.passed}); err != nil {
				return err
			}
		}
		for k, n := range hits {
			if err := q.AddShieldRuleHits(ctx, db.AddShieldRuleHitsParams{NodeID: store.LocalNode, RuleID: k.rule, Bucket: k.bucket, Hits: n}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (m *Monitor) RefreshProtected(ctx context.Context) {
	if m.deps.Protected != nil {
		p, err := m.deps.Protected(ctx)
		if err != nil {
			slog.Warn("shield autoban: protected addresses", "err", err)
		} else {
			m.mu.Lock()
			m.protected, m.guarded = slices.Concat(localNets, edgeProtected(p)), true
			m.mu.Unlock()
		}
	}
	m.syncEdge(ctx)
}

func (m *Monitor) LiftExempt(ctx context.Context) error {
	if m.deps.Edge == nil {
		return nil
	}
	return m.deps.Edge.LiftExempt(ctx)
}

func (m *Monitor) housekeeping(ctx context.Context) {
	m.RefreshScopes(ctx)
	m.RefreshProtected(ctx)
	now := m.now()
	m.mu.Lock()
	for ip, until := range m.banned {
		if now.After(until) {
			delete(m.banned, ip)
		}
	}
	idle := now.Add(-time.Duration(m.settings.Window) * time.Second)
	m.counters.idle(idle)
	m.mu.Unlock()
}

func (m *Monitor) purge(ctx context.Context) {
	now := m.now()
	_, err := m.st.Q.PurgeShieldEvents(ctx, now.Add(-eventsKeep))
	if err == nil {
		_, err = m.st.Q.TrimShieldEvents(ctx, m.maxEvents)
	}
	if err == nil {
		err = m.st.Q.PurgeShieldStats(ctx, now.Add(-statsKeep))
	}
	if err == nil {
		err = m.st.Q.PurgeShieldRuleHits(ctx, now.Add(-statsKeep))
	}
	if err == nil && m.deps.Edge != nil {
		err = m.deps.Edge.Purge(ctx)
	}
	if err != nil {
		slog.Error("purge shield data", "err", err)
	}
}

func (m *Monitor) Run(ctx context.Context) {
	if a, err := m.Autoban(ctx); err == nil {
		m.mu.Lock()
		m.settings = a
		m.mu.Unlock()
	}
	m.housekeeping(ctx)
	m.purge(ctx)
	var bans sync.WaitGroup
	bans.Go(func() { m.banLoop(ctx) })
	tail := &tailer{path: m.deps.AccessLog}
	defer tail.close()
	wafTail := &tailer{path: m.deps.WAFLog}
	defer wafTail.close()
	poll := time.NewTicker(pollInterval)
	defer poll.Stop()
	lastFlush, lastHouse, lastPurge := m.now(), m.now(), m.now()
	for {
		select {
		case <-ctx.Done():
			last := context.WithoutCancel(ctx)
			err := m.flush(last)
			bans.Wait()
			if err := errors.Join(err, m.flush(last)); err != nil {
				slog.Error("flush shield events", "err", err)
			}
			return
		case <-poll.C:
		}
		if m.deps.AccessLog != "" {
			if err := tail.poll(m.handleAccess); err != nil {
				slog.Warn("tail access log", "err", err)
				tail.close()
			}
		}
		if m.deps.WAFLog != "" {
			if err := wafTail.poll(m.handleWAF); err != nil {
				slog.Warn("tail WAF audit log", "err", err)
				wafTail.close()
			}
		}
		now := m.now()
		if now.Sub(lastFlush) >= flushInterval {
			lastFlush = now
			if err := m.flush(ctx); err != nil {
				slog.Error("flush shield events", "err", err)
			}
		}
		if now.Sub(lastHouse) >= time.Minute {
			lastHouse = now
			m.housekeeping(ctx)
		}
		if now.Sub(lastPurge) >= time.Hour {
			lastPurge = now
			m.purge(ctx)
		}
	}
}
