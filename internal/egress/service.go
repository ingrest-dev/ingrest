package egress

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/geoip"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/resolver"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	dnsDrainEvery  = 30 * time.Second
	flushEvery     = time.Minute
	lastFlushWait  = 5 * time.Second
	pruneEvery     = time.Hour
	passthroughChk = 5 * time.Minute
	mapDebounce    = 200 * time.Millisecond
	loadRetry      = time.Minute
)

type RootlessUser struct {
	Name string
	UID  int
}

type Deps struct {
	Store      *store.Store
	Runner     *jobs.Runner
	Broker     *events.Broker
	Drift      *drift.Board
	Data       string
	Binary     func() (string, error)
	Helper     func(dir string) (string, error)
	Containers func(ctx context.Context) (containers.Inventory, error)
	Bridges    func(ctx context.Context) ([]string, error)
	Servers    func(ctx context.Context, c containers.ContainerSummary) ([]string, error)
	DockerDNS  func(ctx context.Context) (dns []string, liveRestore bool, err error)
	SetDocker  func(ctx context.Context, dns []string, restart bool, log func(string)) error
	Users      func(ctx context.Context) ([]RootlessUser, error)
	Restart    func(ctx context.Context, runtime, id string) error
	UserDNS    func(ctx context.Context, user string) ([]string, error)
	SetUserDNS func(ctx context.Context, user string, dns []string, restart bool) error
	DaemonMark func(ctx context.Context, runtime string) (string, error)
	Firewall   func(ctx context.Context) error
	Tailnet    func(ctx context.Context) string
	Agent      func() string
	GeoIP      func(ip netip.Addr) geoip.Info
	OnChange   func(op string)
	Host       Host
}

type Host interface {
	ReadFile(path string) ([]byte, error)
	WriteFile(path string, data []byte, perm os.FileMode) error
	RemoveFile(path string) error
	ListDir(path string) ([]string, error)
	Systemctl(ctx context.Context, args ...string) error
	UnitActive(ctx context.Context, unit string) bool
	Run(ctx context.Context, name string, args ...string) error
	Nft(ctx context.Context, script string) error
	NftOutput(ctx context.Context, args ...string) ([]byte, error)
}

type Service struct {
	d        Deps
	ctl      *resolver.Client
	mu       sync.Mutex
	flushMu  sync.Mutex
	cfgMu    sync.Mutex
	lastCfg  []byte
	started  time.Time
	wake     chan struct{}
	enabling atomic.Value
	version  atomic.Uint64
	skipMu   sync.Mutex
	skip     ignoredDests
	tables   *tables
	stats    connStats
	hostNet  func(extra ...string) ([]netip.Addr, []netip.Prefix)
	drainGap time.Duration
	flushGap time.Duration
	buf      *buffer
	newNames newNames
	now      func() time.Time
	findMu   sync.Mutex
	findings []Finding
	nxBase   map[string]int64
	drained  drainMark
	probe    func(ctx context.Context, addr string) error
}

func NewService(d Deps) *Service {
	s := &Service{d: d, ctl: resolver.NewClient(Control), wake: make(chan struct{}, 1), tables: newTables(), buf: newBuffer(), now: time.Now, started: time.Now(), probe: probeResolver, hostNet: resolver.CachedHostNets}
	s.SetFlushInterval(0)
	d.Runner.Register(jobs.Kind{Name: JobDNS, Handler: s.runDNSJob})
	d.Runner.Register(jobs.Kind{Name: JobConn, Handler: s.runConnJob})
	d.Runner.Register(jobs.Kind{Name: JobRestart, Handler: s.runRestartJob})
	return s
}

func (s *Service) SetFlushInterval(d time.Duration) {
	s.drainGap, s.flushGap = dnsDrainEvery, flushEvery
	if d > 0 {
		s.drainGap, s.flushGap = d, d
	}
}

func (s *Service) configPath() string { return s.d.Data + "/dns/config.json" }

func (s *Service) load(ctx context.Context) (stored, error) {
	st := defaults()
	_, err := store.LoadJSON(ctx, s.d.Store.Q, settingsKey, &st)
	return st, err
}

func (s *Service) save(ctx context.Context, st stored) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	defer s.version.Add(1)
	return s.d.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: settingsKey, Value: string(raw), UpdatedAt: store.Now()})
}

func (s *Service) ConnEnabled(ctx context.Context) bool {
	return s.ignored(ctx).conn
}

func (s *Service) ResolverSubnet(ctx context.Context) string {
	if v, ok := s.enabling.Load().(string); ok && v != "" {
		return v
	}
	st, err := s.load(ctx)
	if err != nil {
		return ""
	}
	if st.DNS.Enabling != nil {
		return st.DNS.Enabling.Subnet
	}
	if !st.DNS.Enabled && !st.DNS.Passthrough {
		return ""
	}
	return st.DNS.Subnet
}

func (s *Service) refreshFirewall(ctx context.Context) error {
	if s.d.Firewall == nil {
		return nil
	}
	return s.d.Firewall(ctx)
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) changed() {
	if s.d.OnChange != nil {
		s.d.OnChange("update")
	}
}

func (s *Service) Init(ctx context.Context) error {
	if err := s.recoverEnabling(ctx); err != nil {
		slog.Error("finish interrupted dns enable", "err", err)
	}
	if err := s.dropConntrack(ctx); err != nil {
		slog.Error("remove conntrack accounting", "err", err)
	}
	st, err := s.load(ctx)
	if err != nil {
		return err
	}
	if st.DNS.Enabled || st.DNS.Passthrough || st.Conn.Enabled {
		if err := s.loadContainers(ctx); err != nil {
			slog.Warn("egress workloads", "err", err)
		}
	}
	if st.DNS.Enabled || st.DNS.Passthrough {
		if err := s.ensureUnit(ctx, st); err != nil {
			slog.Error("dns resolver unit", "err", err)
		}
		if err := s.syncHostDNS(ctx, st); err != nil {
			slog.Error("host dns", "err", err)
		}
	}
	if st.Conn.Enabled {
		if err := s.startConn(ctx); err != nil {
			slog.Error("enable connection tracking", "err", err)
		}
	}
	return nil
}

func (s *Service) Run(ctx context.Context) {
	for {
		st, err := s.load(ctx)
		if err == nil && st.DNS.Enabling != nil {
			if rerr := s.recoverEnabling(ctx); rerr != nil {
				slog.Error("finish interrupted dns enable", "err", rerr)
			}
			st, err = s.load(ctx)
		}
		if err == nil && (st.DNS.Enabled || st.DNS.Passthrough || st.Conn.Enabled) {
			s.active(ctx, st)
			if ctx.Err() != nil {
				return
			}
			continue
		}
		var retry <-chan time.Time
		if err != nil {
			slog.Error("egress settings", "err", err)
		}
		if err != nil || st.DNS.Enabling != nil {
			retry = time.After(loadRetry)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-retry:
		}
	}
}

func (s *Service) active(parent context.Context, st stored) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if st.DNS.Passthrough && s.finishPassthrough(ctx) {
		return
	}
	var sub <-chan events.Event
	if st.DNS.Enabled || st.Conn.Enabled {
		sub = s.d.Broker.Subscribe(ctx, containers.TopicEvents)
		s.refreshTables(ctx, st)
	}
	drain := time.NewTicker(s.drainGap)
	defer drain.Stop()
	flush := time.NewTicker(s.flushGap)
	defer flush.Stop()
	prune := time.NewTicker(pruneEvery)
	defer prune.Stop()
	pass := time.NewTicker(passthroughChk)
	defer pass.Stop()
	debounce := time.NewTimer(time.Hour)
	debounce.Stop()
	defer debounce.Stop()
	armed := false
	for {
		select {
		case <-ctx.Done():
			last, stop := context.WithTimeout(context.WithoutCancel(parent), lastFlushWait)
			s.flush(last, st)
			stop()
			return
		case <-s.wake:
			s.flush(parent, st)
			return
		case <-sub:
			if !armed {
				armed = true
				debounce.Reset(mapDebounce)
			}
		case <-debounce.C:
			armed = false
			s.refreshTables(ctx, st)
		case <-drain.C:
			if st.DNS.Enabled {
				s.drainDNS(ctx)
			}
		case <-flush.C:
			if st.DNS.Enabled {
				s.drainDNS(ctx)
			}
			s.flush(ctx, st)
			if !s.tables.ready() || s.enforcing(ctx) {
				s.refreshTables(ctx, st)
			}
			if st.Conn.Enabled {
				s.checkTable(ctx)
				s.checkDenied(ctx)
			}
		case <-prune.C:
			s.prune(ctx, st)
		case <-pass.C:
			if err := s.recoverEnabling(ctx); err != nil {
				slog.Error("finish interrupted dns enable", "err", err)
			}
			if st.DNS.Enabled {
				s.settle(ctx)
			}
			if st.DNS.Passthrough && s.finishPassthrough(ctx) {
				return
			}
			if st.DNS.Enabled || st.DNS.Passthrough {
				s.reviveUnit(ctx)
			}
			if st.DNS.Enabled {
				s.checkDrift(ctx, st)
			}
		}
	}
}

func (s *Service) prune(ctx context.Context, st stored) {
	q := s.d.Store.Q
	now := s.now()
	days := max(st.DNSConfig.Retention, st.ConnCfg.Retention)
	err := errors.Join(
		q.PruneDNSNames(ctx, db.PruneDNSNamesParams{NodeID: store.LocalNode, LastSeen: now.AddDate(0, 0, -st.DNSConfig.Retention)}),
		q.PruneEgressDestinations(ctx, db.PruneEgressDestinationsParams{NodeID: store.LocalNode, LastSeen: now.AddDate(0, 0, -st.ConnCfg.Retention)}),
		q.PruneEgressStats(ctx, db.PruneEgressStatsParams{NodeID: store.LocalNode, Hour: now.AddDate(0, 0, -days)}),
	)
	if err = errors.Join(err, s.trimNames(ctx)); err != nil {
		slog.Error("prune egress data", "err", err)
	}
}

func (s *Service) ClearData(ctx context.Context) error {
	st, err := s.load(ctx)
	if err != nil {
		return err
	}
	s.flushMu.Lock()
	err = s.d.Store.Tx(ctx, func(q *db.Queries) error {
		return errors.Join(q.ClearDNSNames(ctx, store.LocalNode), q.ClearEgressDestinations(ctx, store.LocalNode), q.ClearEgressStats(ctx, store.LocalNode))
	})
	if err == nil {
		s.buf.take()
		s.newNames = newNames{}
	}
	s.flushMu.Unlock()
	if err != nil {
		return err
	}
	s.tables.forgetAnswers()
	s.findMu.Lock()
	s.findings, s.nxBase = nil, nil
	s.findMu.Unlock()
	if st.DNS.Enabled {
		return s.ctl.Clear(ctx)
	}
	return nil
}

func (s *Service) Status(ctx context.Context) (*OutboundStatus, error) {
	st, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	out := &OutboundStatus{Prereq: s.prereq(ctx)}
	out.DNS = OutboundDNSStatus{Enabled: st.DNS.Enabled, Passthrough: st.DNS.Passthrough, Subnet: st.DNS.Subnet, Host: st.DNS.Host, Users: st.DNS.Users, Settings: st.DNSConfig, Upstreams: []resolver.UpstreamStatus{}, Pending: []OutboundContainer{}, Stale: []string{}}
	if out.DNS.Users == nil {
		out.DNS.Users = map[string]string{}
	}
	out.DNS.Tailnet = s.tailnet(ctx)
	if st.DNS.Subnet != "" {
		if addr, err := st.DNS.resolverAddr(); err == nil {
			out.DNS.Address = addr.String()
		}
	}
	if st.DNS.Enabled || st.DNS.Passthrough {
		if res, err := s.ctl.Status(ctx); err == nil {
			out.DNS.Running = res.Running
			out.DNS.Since = &res.Since
			out.DNS.Totals, out.DNS.CacheSize, out.DNS.Upstreams = res.Totals, res.CacheSize, res.Upstreams
		}
		if pending, _ := s.pending(ctx, st); pending != nil {
			out.DNS.Pending = pending
		}
		out.DNS.Stale = s.staleDaemons(ctx, st)
	}
	out.Connections = s.connStatus(st)
	return out, nil
}

func parseWorkload(w string) (kind, name string) {
	for _, p := range []string{prefixRootless, prefixContainer, prefixStack} {
		if rest, ok := strings.CutPrefix(w, p); ok {
			return strings.TrimSuffix(p, ":"), rest
		}
	}
	return w, ""
}

func validWorkload(w string) bool {
	if len(w) == 0 || len(w) > maxWorkloadLength {
		return false
	}
	kind, name := parseWorkload(w)
	if name != "" {
		return utf8.ValidString(name) && !strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsGraphic(r) || strings.ContainsRune("\"'\\", r) })
	}
	return kind == WorkloadHost || kind == WorkloadUnknown
}

func (s *Service) tailnet(ctx context.Context) string {
	if s.d.Tailnet == nil {
		return ""
	}
	return s.d.Tailnet(ctx)
}

func dnsRoutes(in []OutboundDNSRoute) []resolver.Route {
	out := make([]resolver.Route, len(in))
	for i, r := range in {
		out[i] = resolver.Route{Domain: r.Domain, Upstreams: r.Upstreams}
	}
	return out
}
