package firewall

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/ingrest-dev/ingrest/internal/drift"

	"github.com/google/uuid"
	"github.com/pmezard/go-difflib/difflib"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	ConfirmWindow = 60 * time.Second
	rollbackRetry = 30 * time.Second
	nftTimeout    = 30 * time.Second
	loadTimeout   = 3 * time.Minute
	sshPortsKey   = "firewall.ssh_ports"
)

type NFT interface {
	Run(ctx context.Context, stdin string, args ...string) ([]byte, error)
	Available() bool
}

type OSNFT struct{}

func (OSNFT) Available() bool {
	_, err := exec.LookPath("nft")
	return err == nil
}

func (OSNFT) Run(ctx context.Context, stdin string, args ...string) ([]byte, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, nftTimeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, "nft", args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			err = fmt.Errorf("%w after %w", cerr, err)
		}
		return out, fmt.Errorf("nft %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

type Env struct {
	PanelPort        int
	PublicPort       func() int
	NodePort         func() int
	PanelAudience    func() Audience
	PublicInterfaces func() []string
	SSHPorts         func(ctx context.Context) ([]int, error)
	SitePorts        func(ctx context.Context) ([]Port, error)
	SiteNames        func(ctx context.Context) ([]string, error)
	PanelKept        func() (*httpx.PrefixSet, []string)
	Runtimes         func(ctx context.Context) []engine.Runtime
	Countries        func(codes []string) (map[string][]netip.Prefix, error)
	Country          func(ip netip.Addr) string
	ASNs             func(numbers []uint32) (map[uint32][]netip.Prefix, error)
	ASN              func(ip netip.Addr) uint32
	Fail2banJail     func(ctx context.Context, ip netip.Addr) string
	ListsDir         string
	Workloads        func(ctx context.Context) (Workloads, error)
	HostNeeds        func(ctx context.Context) []HostNeed
	Cmd              CmdFunc
	ForwardDir       string
	BootDir          string
	DaemonFile       func(ctx context.Context) string
	Root             string
	Drift            *drift.Board
	Protected        func(ctx context.Context) []netip.Addr
	Resolver         func(ctx context.Context) string
	Bridges          func(ctx context.Context) ([]string, error)
	PeerPorts        func(ctx context.Context) []PeerPort
	Uplinks          func(ctx context.Context) ([]string, error)

	RepairNetwork   func(ctx context.Context, kind string) error
	NetworkExpected func(ctx context.Context, kind string) bool
}

type PeerPort struct {
	Name    string
	Port    int
	Sources []netip.Addr
}

type Pending struct {
	Config   Config    `json:"config"`
	Deadline time.Time `json:"deadline"`
}

type State struct {
	Config      Config               `json:"config" doc:"Confirmed configuration"`
	Pending     *Pending             `json:"pending,omitempty" doc:"Applied change waiting for confirmation; reverted at the deadline"`
	Essentials  []Port               `json:"essentials" doc:"Ports always opened after user rules: panel, SSH, the web server and stream sites"`
	System      []FirewallSystemRule `json:"system" doc:"Rules the panel checks before user rules: IPv6 neighbour discovery, DHCPv6, container DNS, PostgreSQL replication ports"`
	Active      bool                 `json:"active" doc:"Whether the ingrest table is loaded"`
	Available   bool                 `json:"available" doc:"Whether the nft command is installed"`
	Held        []string             `json:"held,omitempty" doc:"Sources of only rules that lost most of their addresses in an update; the previous data stays until it is accepted"`
	KeptAllow   []string             `json:"kept_allow_ips,omitempty" doc:"allow_ips of config.yaml the firewall could not take as panel sources; they limit who reaches the panel until the panel row has sources"`
	Ruleset     string               `json:"ruleset_command" doc:"Command that prints the whole loaded ruleset on the host, service rules included"`
	TrustedBots FirewallTrustedBots  `json:"trusted_bots" doc:"Signed list of search engine, AI crawler, monitor and webhook ranges that skips country restrictions on site ports unless trusted_bots_off is set"`
	ACMEUntil   *time.Time           `json:"acme_window_until,omitempty" doc:"While set, tcp/80 skips geo_block, asn_block, block lists and web access so a certificate authority can validate an HTTP-01 order; it closes after the order and at this time at the latest"`
	DropLogErr  string               `json:"drop_log_error,omitempty" doc:"Why the drop log cannot read the kernel log group now; it retries every minute"`
}

type Change struct {
	DryRun   bool              `json:"dry_run"`
	Changed  bool              `json:"changed"`
	Diff     string            `json:"diff" doc:"Unified diff of the nftables script"`
	Deadline *time.Time        `json:"deadline,omitempty" doc:"Confirm before this time or the previous rules come back"`
	Lockouts []FirewallLockout `json:"lockouts,omitempty" doc:"Settings in this change that block your own address; the change is applied anyway"`
}

type PendingChange struct {
	DryRun bool   `json:"dry_run,omitempty" doc:"True when nothing was confirmed"`
	Change string `json:"change,omitempty" doc:"Id of the pending change, returned by dry_run"`
	Diff   string `json:"diff,omitempty" doc:"What confirming makes permanent, returned by dry_run: unified diff of the nftables script"`
}

type TestError struct {
	Output string
	Line   int
	Field  string
}

func (e *TestError) Error() string { return "nft rejected the ruleset: " + e.Output }

type Service struct {
	sockets    func() ([]socket, error)
	st         *store.Store
	nft        NFT
	env        Env
	now        func() time.Time
	window     time.Duration
	tickEvery  time.Duration
	trustedURL string

	mu               sync.Mutex
	listsMu          sync.Mutex
	srcMu            sync.Mutex
	srcLists         map[string][]netip.Prefix
	srcAt            time.Time
	parsedMu         sync.Mutex
	parsed           map[string]parsedList
	sshMu            sync.Mutex
	client           *http.Client
	installs         int
	bootSum          string
	bootUnit         bool
	bootKnown        bool
	bootRS           *ruleset
	bootDelay        time.Duration
	maxAuto          int
	bootTimer        *time.Timer
	bootRest         string
	trial            bool
	live             *ruleset
	liveAt           time.Time
	setsStale        bool
	earlyProbe       map[string]bool
	renderedUplinks  []string
	pendingUplinks   []string
	rules            int
	lastSSH          []int
	savedSSH         []int
	listsRunning     bool
	listsAgain       bool
	listsForce       bool
	acceptData       atomic.Bool
	confirmed        func(ctx context.Context)
	held             atomic.Pointer[[]string]
	renderedSSH      []int
	renderedForwards []Forward
	renderedLoads    Workloads
	workloads        chan struct{}
	netSeen          map[string]bool
	netRepaired      map[string]time.Time
	netFixed         map[string]bool
	counterGen       int
	counterPrev      map[string]counterValue
	timer            *time.Timer
	expired          func()
	entriesChanged   func(ctx context.Context, set string)
	entryLifted      func(ctx context.Context, set, cidr string)
	acmeMu           sync.Mutex
	acmeOpen         int
	acmeUntil        time.Time
	listen           dropListen
	dropWant         atomic.Bool
	dropWake         chan struct{}
	dropErr          atomic.Pointer[string]
	dropStop         func()
	panelAccess      func(*httpx.PrefixSet)
	panelLast        atomic.Pointer[httpx.PrefixSet]
}

func (s *Service) OnExpire(fn func()) { s.expired = fn }

func (s *Service) OnEntriesChange(fn func(ctx context.Context, set string)) { s.entriesChanged = fn }

func (s *Service) OnEntryLifted(fn func(ctx context.Context, set, cidr string)) { s.entryLifted = fn }

func (s *Service) SetFail2ban(fn func(ctx context.Context, ip netip.Addr) string) {
	s.env.Fail2banJail = fn
}

func (s *Service) OnConfirm(fn func(ctx context.Context)) { s.confirmed = fn }

func (s *Service) notifyLifted(ctx context.Context, set string, cidr *string, err *error) {
	if *err == nil && *cidr != "" && s.entryLifted != nil {
		s.entryLifted(ctx, set, *cidr)
	}
}

func (s *Service) notifyEntries(ctx context.Context, set string, err *error) {
	if *err == nil && s.entriesChanged != nil {
		s.entriesChanged(ctx, set)
	}
}

func (s *Service) activeEntries(ctx context.Context, now time.Time) ([]entry, error) {
	rows, err := s.st.Q.ListActiveFirewallEntries(ctx, db.ListActiveFirewallEntriesParams{NodeID: store.LocalNode, ExpiresAt: store.NullTime(now)})
	if err != nil {
		return nil, err
	}
	entries := make([]entry, 0, len(rows))
	for _, r := range rows {
		e := entry{Set: r.SetName, CIDR: r.Cidr}
		if r.ExpiresAt.Valid {
			e.Expires = r.ExpiresAt.Time
		}
		entries = append(entries, e)
	}
	return entries, nil
}

func NewService(st *store.Store, nft NFT, env Env) *Service {
	return &Service{workloads: make(chan struct{}, 1), dropWake: make(chan struct{}, 1), listen: listenNflog, sockets: hostSockets, st: st, nft: nft, env: env, now: time.Now, window: ConfirmWindow, bootDelay: bootDelay, maxAuto: maxAutoBans, trustedURL: TrustedBotsURL, netSeen: map[string]bool{}, netRepaired: map[string]time.Time{}, netFixed: map[string]bool{}}
}

func (s *Service) load(ctx context.Context) (Config, *Pending, error) {
	row, err := s.st.Q.GetFirewallState(ctx, store.LocalNode)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultConfig(), nil, nil
	}
	if err != nil {
		return Config{}, nil, err
	}
	var cfg Config
	if err := json.Unmarshal([]byte(row.Confirmed), &cfg); err != nil {
		return Config{}, nil, err
	}
	if !row.Pending.Valid {
		return cfg, nil, nil
	}
	p := &Pending{Deadline: row.Deadline.Time}
	if err := json.Unmarshal([]byte(row.Pending.String), &p.Config); err != nil {
		return Config{}, nil, err
	}
	return cfg, p, nil
}

func (s *Service) save(ctx context.Context, cfg Config, p *Pending) error {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	params := db.SaveFirewallStateParams{NodeID: store.LocalNode, Confirmed: string(raw), UpdatedAt: store.Now()}
	if p != nil {
		pr, err := json.Marshal(p.Config)
		if err != nil {
			return err
		}
		params.Pending = sql.NullString{String: string(pr), Valid: true}
		params.Deadline = store.NullTime(p.Deadline)
	}
	return s.st.Q.SaveFirewallState(ctx, params)
}

func effective(cfg Config, p *Pending) Config {
	if p != nil {
		return p.Config
	}
	return cfg
}

func (s *Service) State(ctx context.Context) (*State, error) {
	cfg, p, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	ess, err := s.essentials(ctx)
	if err != nil {
		return nil, err
	}
	st := &State{Config: cfg, Pending: p, Essentials: ess, System: s.systemRules(ctx, effective(cfg, p)), Active: s.active(ctx), Available: s.nft.Available(), Ruleset: "nft list table inet " + Table}
	st.TrustedBots, err = s.trustedStatus(ctx, effective(cfg, p))
	if err != nil {
		return nil, err
	}
	if until := s.acmeWindow(); !until.IsZero() {
		st.ACMEUntil = &until
	}
	if held := s.held.Load(); held != nil {
		st.Held = *held
	}
	if s.env.PanelKept != nil && len(effective(cfg, p).accessOf(ServicePanel)) == 0 {
		_, st.KeptAllow = s.env.PanelKept()
	}
	if effective(cfg, p).DropLog {
		st.DropLogErr = s.DropLogError()
	}
	return st, nil
}

func (s *Service) active(ctx context.Context) bool {
	if !s.nft.Available() {
		return false
	}
	_, err := s.nft.Run(ctx, "", "-t", "list", "table", "inet", Table)
	return err == nil
}

func (s *Service) deleteElement(ctx context.Context, set, elem string) error {
	s.markDirty(set)
	_, err := s.nft.Run(ctx, "", "delete", "element", "inet", Table, set, "{ "+elem+" }")
	if err != nil && strings.Contains(err.Error(), "No such file") {
		return nil
	}
	return err
}

func (s *Service) essentials(ctx context.Context) ([]Port, error) {
	return s.essentialsFor(ctx, s.sshPorts(ctx))
}

func (s *Service) essentialsFor(ctx context.Context, ssh []int) ([]Port, error) {
	var out []Port
	add := func(proto string, port int, reason, service string) {
		for i := range out {
			if out[i].Protocol == proto && out[i].Port == port {
				if !strings.Contains(out[i].Reason, reason) {
					out[i].Reason += ", " + reason
				}
				return
			}
		}
		out = append(out, Port{Protocol: proto, Port: port, Reason: reason, Service: service})
	}
	if port := s.panelPort(); port > 0 {
		add("tcp", port, "panel", ServicePanel)
		if s.env.PanelAudience != nil {
			out[len(out)-1].Interfaces = slices.Clone(s.env.PanelAudience().Interfaces)
		}
	}
	if s.env.PublicPort != nil {
		if p := s.env.PublicPort(); p > 0 {
			add("tcp", p, "panel public", ServicePublic)
			if s.env.PublicInterfaces != nil {
				out[len(out)-1].Interfaces = s.env.PublicInterfaces()
			}
		}
	}
	if s.env.NodePort != nil {
		if p := s.env.NodePort(); p > 0 {
			add("tcp", p, "nodes", "nodes")
		}
	}
	for _, p := range ssh {
		add("tcp", p, "ssh", "ssh")
	}
	add("tcp", 80, ServiceWeb, ServiceWeb)
	add("tcp", 443, ServiceWeb, ServiceWeb)
	if s.env.SitePorts != nil {
		ports, err := s.env.SitePorts(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range ports {
			add(p.Protocol, p.Port, p.Reason, p.Service)
		}
	}
	slices.SortFunc(out, func(a, b Port) int {
		if a.Port != b.Port {
			return a.Port - b.Port
		}
		return strings.Compare(a.Protocol, b.Protocol)
	})
	return out, nil
}

func withAccess(ess []Port, cfg Config) []Port {
	out := slices.Clone(ess)
	for i := range out {
		out[i].Sources = slices.Clone(cfg.accessOf(out[i].Service))
	}
	return out
}

func (s *Service) trusted() []netip.Prefix {
	if s.env.PanelAudience == nil {
		return nil
	}
	var out []netip.Prefix
	for _, p := range s.env.PanelAudience().Trusted {
		if p.Addr().Is4In6() && p.Bits() >= 96 {
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
		}
		out = append(out, p)
	}
	return out
}

func (s *Service) panelPort() int {
	if s.env.PanelAudience != nil && s.env.PanelAudience().Closed {
		return 0
	}
	return s.env.PanelPort
}

func (s *Service) sshPorts(ctx context.Context) []int {
	if s.env.SSHPorts == nil {
		return nil
	}
	ports, err := s.env.SSHPorts(ctx)
	if err == nil {
		s.rememberSSH(ctx, ports)
		return ports
	}
	known := s.knownSSH(ctx)
	if len(known) == 0 {
		known = []int{22}
	}
	slog.Warn("read SSH ports, using the last known ones", "ports", known, "err", err)
	return known
}

func (s *Service) knownSSH(ctx context.Context) []int {
	var ports []int
	if _, err := store.LoadJSON(ctx, s.st.Q, sshPortsKey, &ports); err != nil {
		return nil
	}
	return ports
}

func (s *Service) rememberSSH(ctx context.Context, ports []int) {
	s.sshMu.Lock()
	defer s.sshMu.Unlock()
	if len(ports) == 0 || slices.Equal(ports, s.savedSSH) {
		return
	}
	if err := store.SaveJSON(ctx, s.st.Q, sshPortsKey, ports); err != nil {
		slog.Warn("remember SSH ports", "err", err)
		return
	}
	s.savedSSH = slices.Clone(ports)
}

func (s *Service) script(ctx context.Context, cfg Config) (string, error) {
	return s.scriptAt(ctx, cfg, s.now())
}

func (s *Service) scriptAt(ctx context.Context, cfg Config, now time.Time) (string, error) {
	base, err := s.baseScript(ctx, cfg, now)
	if err != nil {
		return "", err
	}
	return base + s.forwardScript(ctx, cfg), nil
}

func (s *Service) baseScript(ctx context.Context, cfg Config, now time.Time) (string, error) {
	if !cfg.Enabled {
		s.pendingUplinks = nil
		return resetScript(), nil
	}
	ssh := s.sshPorts(ctx)
	ess, err := s.essentialsFor(ctx, ssh)
	if err != nil {
		return "", err
	}
	ess = withAccess(ess, cfg)
	s.renderedSSH = ssh
	entries, err := s.activeEntries(ctx, now)
	if err != nil {
		return "", err
	}
	countries, err := s.countries(cfg)
	if err != nil {
		slog.Warn("firewall country sets are empty", "err", err)
	}
	asns, err := s.asns(cfg)
	if err != nil {
		slog.Warn("firewall ASN sets are empty", "err", err)
	}
	var bridges []string
	if s.env.Bridges != nil {
		if bridges, err = s.env.Bridges(ctx); err != nil {
			slog.Warn("docker bridges", "err", err)
		}
	}
	s.renderedLoads = s.renderWorkloads(ctx, cfg)
	in := renderInput{Workloads: s.renderedLoads, Resolver: resolverOf(ctx, s.env), Bridges: bridges, Config: cfg, Essentials: ess, SSHPorts: ssh, Entries: entries, Countries: countries, ASNs: asns, Lists: s.listPrefixes(ctx, cfg), Now: now}
	if s.acmeOpen > 0 {
		in.ACMEUntil = s.acmeUntil
	}
	in.Protected = s.protected(ctx)
	in.Trusted = s.trusted()
	in.Peers = s.peerPorts(ctx)
	in.Uplinks = s.earlyUplinks(ctx)
	in.Ephemeral = s.ephemeral()
	s.pendingUplinks = in.Uplinks
	s.holdOnly(cfg, &in)
	return render(in), nil
}

var nftLineRe = regexp.MustCompile(`(?m)^[^:\n]*:(\d+):`)

func testError(script string, out []byte, err error) *TestError {
	e := &TestError{Output: strings.TrimSpace(string(out))}
	if e.Output == "" && err != nil {
		e.Output = err.Error()
	}
	m := nftLineRe.FindSubmatch(out)
	if m == nil {
		return e
	}
	e.Line, _ = strconv.Atoi(string(m[1]))
	sc := bufio.NewScanner(strings.NewReader(script))
	for n := 1; sc.Scan() && n < e.Line; n++ {
		if f, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "# field: "); ok {
			e.Field = f
		}
	}
	return e
}

func (s *Service) countries(cfg Config) (map[string][]netip.Prefix, error) {
	codes := cfg.Countries()
	if len(codes) == 0 {
		return nil, nil
	}
	if s.env.Countries == nil {
		return nil, errors.New("the GeoIP country database is not available")
	}
	return s.env.Countries(codes)
}

func (s *Service) asns(cfg Config) (map[uint32][]netip.Prefix, error) {
	numbers := slices.Concat(cfg.ASNs(), cfg.ASNBlock)
	if len(numbers) == 0 {
		return nil, nil
	}
	if s.env.ASNs == nil {
		return nil, errors.New("the GeoIP ASN database is not available")
	}
	return s.env.ASNs(numbers)
}

func (s *Service) checkASNBlock(cfg, before Config) error {
	asns, err := s.asns(cfg)
	if err != nil {
		return invalid("asn_block", "AS sources: %v", err)
	}
	for _, n := range cfg.ASNBlock {
		if len(asns[n]) == 0 && !slices.Contains(before.ASNBlock, n) {
			return invalid("asn_block", "AS%d holds no addresses: check the number", n)
		}
	}
	return nil
}

var errNoNFT = errors.New("nft is not installed; install the nftables package")

func (s *Service) install(ctx context.Context, script string) error {
	next, rest, parsed := parseScript(script)
	done := false
	if delta, ok := s.delta(next, rest, parsed); ok {
		if _, derr := s.nft.Run(ctx, delta, "-f", "-"); derr != nil {
			if ctx.Err() != nil {
				s.live = nil
				return derr
			}
			slog.Warn("firewall delta failed, loading the whole ruleset", "err", derr)
		} else {
			done = true
		}
	}
	if !done {
		s.live = nil
		lctx, cancel := context.WithTimeout(ctx, loadTimeout)
		out, err := s.nft.Run(lctx, script, "-f", "-")
		cancel()
		if err != nil {
			return testError(script, out, err)
		}
	}
	s.installs++
	s.setsStale = false
	if parsed {
		s.live, s.liveAt = next, s.now()
	}
	if n, cerr := s.ruleCount(ctx); cerr == nil {
		s.rules = n
	} else {
		s.rules = -1
	}
	s.lastSSH = s.renderedSSH
	s.renderedUplinks = s.pendingUplinks
	s.setDropLog(wantsDropLog(script))
	s.loaded(ctx, next, rest, parsed)
	if serr := s.syncForwardHost(ctx); serr != nil {
		return &hostSyncError{serr}
	}
	return nil
}

func (s *Service) delta(next *ruleset, rest string, parsed bool) (string, bool) {
	if s.live == nil || next == nil || !parsed {
		return "", false
	}
	return next.delta(s.live) + rest, true
}

func (s *Service) check(ctx context.Context, script string) error {
	next, rest, parsed := parseScript(script)
	if delta, ok := s.delta(next, rest, parsed); ok {
		if _, err := s.nft.Run(ctx, delta, "-c", "-f", "-"); err == nil {
			return nil
		}
	}
	if out, err := s.nft.Run(ctx, script, "-c", "-f", "-"); err != nil {
		return testError(script, out, err)
	}
	return nil
}

func (s *Service) uplinks(ctx context.Context) []string {
	if s.env.Uplinks == nil {
		return nil
	}
	list, err := s.env.Uplinks(ctx)
	if err != nil {
		slog.Warn("firewall uplinks", "err", err)
		return nil
	}
	return list
}

var netnsPortRange = [2]int{32768, 60999}

func (s *Service) ephemeral() [2]int {
	data, err := os.ReadFile(s.path("/proc/sys/net/ipv4/ip_local_port_range"))
	if err != nil {
		return [2]int{}
	}
	f := strings.Fields(string(data))
	if len(f) != 2 {
		return [2]int{}
	}
	lo, err1 := strconv.Atoi(f[0])
	hi, err2 := strconv.Atoi(f[1])
	if err1 != nil || err2 != nil || lo <= 0 || hi < lo {
		return [2]int{}
	}
	return [2]int{min(lo, netnsPortRange[0]), max(hi, netnsPortRange[1])}
}

func (s *Service) earlyUplinks(ctx context.Context) []string {
	var out []string
	for _, dev := range s.uplinks(ctx) {
		ok, known := s.earlyProbe[dev]
		if !known {
			script := fmt.Sprintf("table inet %s_probe {\n    chain %s {\n        type filter hook ingress devices = { %q } priority %d; policy accept;\n    }\n}\n", Table, chainEarly, dev, earlyPriority)
			out, err := s.nft.Run(ctx, script, "-c", "-f", "-")
			if err != nil && ctx.Err() != nil {
				continue
			}
			ok = err == nil
			if !ok {
				slog.Warn("firewall early drop is not available on this interface", "interface", dev, "err", err, "out", strings.TrimSpace(string(out)))
			}
			if s.earlyProbe == nil {
				s.earlyProbe = map[string]bool{}
			}
			s.earlyProbe[dev] = ok
		}
		if ok {
			out = append(out, dev)
		}
	}
	return out
}

func (s *Service) resyncSets(ctx context.Context, cfg Config) {
	state := s.renderState()
	script, err := s.script(ctx, cfg)
	if err != nil {
		s.setRenderState(state)
		return
	}
	next, _, ok := parseScript(script)
	if ok && next != nil {
		if d, same := next.resync(s.live); same {
			_, rerr := s.nft.Run(ctx, d, "-f", "-")
			if rerr == nil {
				s.live, s.liveAt, s.setsStale = next, s.now(), false
				return
			}
			if ctx.Err() != nil {
				return
			}
			slog.Warn("firewall set resync failed, loading the whole ruleset", "err", rerr)
		}
	}
	s.live = nil
	if err := s.installConfig(ctx, cfg); err != nil {
		slog.Error("resync firewall sets", "err", err)
		return
	}
	s.setsStale = false
}

func (s *Service) markDirty(set string) {
	if s.live != nil {
		s.live.dirty(set)
	}
}

type hostSyncError struct{ err error }

func (e *hostSyncError) Error() string {
	return "the rules are loaded, but syncing the host failed: " + e.err.Error()
}
func (e *hostSyncError) Unwrap() error { return e.err }

func rulesLoaded(err error) bool {
	_, ok := errors.AsType[*hostSyncError](err)
	return err == nil || ok
}

func summarize(script string) string {
	var b strings.Builder
	b.Grow(len(script) / 4)
	for line := range strings.Lines(script) {
		body := strings.TrimSuffix(line, "\n")
		indent := len(body) - len(strings.TrimLeft(body, " "))
		elems, ok := strings.CutPrefix(body[indent:], "elements = { ")
		if elems, closed := strings.CutSuffix(elems, " }"); ok && closed {
			if n := strings.Count(elems, ",") + 1; n > 20 {
				fmt.Fprintf(&b, "%selements = { … %d elements, sha256 %s … }%s", body[:indent], n, shortHash(elems), line[len(body):])
				continue
			}
		}
		b.WriteString(line)
	}
	return b.String()
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:4])
}

func sameForwards(a, b []Forward) bool {
	keys := func(list []Forward) []string {
		var out []string
		for _, f := range activeForwards(list) {
			out = append(out, fmt.Sprintf("%s|%d|%s|%s|%d", f.Protocol, f.Port, f.Interface, f.TargetAddr, f.TargetPort))
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(keys(a), keys(b))
}

func panelDiff(a, b Config) string {
	x, y := a.accessOf(ServicePanel), b.accessOf(ServicePanel)
	if slices.Equal(x, y) {
		return ""
	}
	lines := func(cfg Config, list []string) []string {
		if len(list) == 0 {
			return []string{"any\n"}
		}
		out := make([]string, len(list))
		for i, s := range list {
			out[i] = sourceName(cfg, s) + "\n"
		}
		return out
	}
	text, _ := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A: lines(a, x), B: lines(b, y), FromFile: "a/panel-sources", ToFile: "b/panel-sources", Context: 3,
	})
	return text
}

func diff(a, b string) string {
	text, _ := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A: difflib.SplitLines(summarize(a)), B: difflib.SplitLines(summarize(b)), FromFile: "a/ingrest.nft", ToFile: "b/ingrest.nft", Context: 3,
	})
	return text
}

func (s *Service) Apply(ctx context.Context, cfg Config, dryRun bool) (*Change, error) {
	if err := normalize(&cfg); err != nil {
		return nil, err
	}
	if _, err := s.countries(cfg); err != nil {
		field := "rules"
		if len(cfg.GeoBlock) > 0 {
			field = "geo_block"
		}
		return nil, invalid(field, "country sources: %v", err)
	}
	if _, err := s.asns(cfg); err != nil {
		field := "rules"
		if len(cfg.ASNBlock) > 0 {
			field = "asn_block"
		}
		return nil, invalid(field, "AS sources: %v", err)
	}
	if err := s.checkOnly(ctx, cfg); err != nil {
		return nil, err
	}
	ess, err := s.essentials(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.checkPeers(ctx, cfg); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.env.SiteNames != nil {
		if names, err := s.env.SiteNames(ctx); err != nil {
			slog.Warn("firewall: site list unreadable, access of deleted sites stays until the next refresh", "err", err)
		} else {
			cfg.Access, _ = withoutGoneSites(cfg.Access, names)
		}
	}
	confirmed, pending, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	if err := onlyOnEssential(cfg, effective(confirmed, pending), ess); err != nil {
		return nil, err
	}
	if err := s.checkASNBlock(cfg, effective(confirmed, pending)); err != nil {
		return nil, err
	}
	now := s.now()
	live := s.renderState()
	installed := false
	defer func() {
		if !installed {
			s.setRenderState(live)
		}
	}()
	oldScript, err := s.scriptAt(ctx, effective(confirmed, pending), now)
	if err != nil {
		return nil, err
	}
	if err := s.checkForwards(ctx, cfg, effective(confirmed, pending)); err != nil {
		return nil, err
	}
	if err := s.checkOutbound(ctx, cfg, effective(confirmed, pending)); err != nil {
		return nil, err
	}
	newScript, err := s.scriptAt(ctx, cfg, now)
	if err != nil {
		return nil, err
	}
	prev := effective(confirmed, pending)
	ch := &Change{DryRun: dryRun, Diff: diff(oldScript, newScript) + panelDiff(prev, cfg)}
	ch.Changed = ch.Diff != ""
	nft := s.nft.Available()
	if !nft && (cfg.Enabled || prev.Enabled || !sameForwards(cfg.Forwards, prev.Forwards)) {
		return nil, errNoNFT
	}
	if dryRun {
		if nft {
			if err := s.check(ctx, newScript); err != nil {
				return nil, err
			}
		}
		return ch, nil
	}
	ctx = context.WithoutCancel(ctx)
	if nft {
		s.trial = true
		err := s.install(ctx, newScript)
		s.trial = false
		if err != nil {
			if te := (*TestError)(nil); errors.As(err, &te) {
				return nil, err
			}
			installed = true
			return nil, errors.Join(err, s.restore(ctx, prev))
		}
	}
	installed = true
	deadline := s.now().Add(s.window).UTC().Truncate(time.Second)
	if err := s.save(ctx, confirmed, &Pending{Config: cfg, Deadline: deadline}); err != nil {
		return nil, errors.Join(err, s.restore(ctx, prev))
	}
	s.publishPanel(ctx, cfg)
	s.arm(deadline)
	ch.Deadline = &deadline
	if s.staleLists(ctx, cfg) {
		go func() {
			if err := s.UpdateLists(ctx, false); err != nil && !errors.Is(err, ErrListsBusy) {
				slog.Warn("firewall lists", "err", err)
			}
		}()
	}
	return ch, nil
}

type renderState struct {
	ssh      []int
	forwards []Forward
	loads    Workloads
	held     *[]string
}

func (s *Service) renderState() renderState {
	return renderState{ssh: s.renderedSSH, forwards: s.renderedForwards, loads: s.renderedLoads, held: s.held.Load()}
}

func (s *Service) setRenderState(r renderState) {
	s.renderedSSH, s.renderedForwards, s.renderedLoads = r.ssh, r.forwards, r.loads
	if r.held != nil {
		s.reportHeld(*r.held)
		return
	}
	s.held.Store(nil)
	if s.env.Drift != nil {
		s.env.Drift.Clear("firewall.only_shrunk")
	}
}

func (s *Service) installConfig(ctx context.Context, cfg Config) error {
	live := s.renderState()
	script, err := s.script(ctx, cfg)
	if err != nil {
		s.setRenderState(live)
		return err
	}
	if err := s.install(ctx, script); err != nil {
		if !rulesLoaded(err) {
			s.setRenderState(live)
		}
		return err
	}
	return nil
}

func (s *Service) arm(deadline time.Time) {
	if s.timer != nil {
		s.timer.Stop()
	}
	s.timer = time.AfterFunc(max(time.Until(deadline), 0)+50*time.Millisecond, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := s.expire(ctx); err != nil {
			slog.Error("firewall rollback", "err", err)
		}
	})
}

func (s *Service) disarm() {
	s.acceptData.Store(false)
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
}

func (s *Service) expire(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	confirmed, pending, err := s.load(ctx)
	if err != nil {
		s.arm(s.now().Add(rollbackRetry))
		return err
	}
	if pending == nil {
		return nil
	}
	if s.now().Before(pending.Deadline) {
		s.arm(pending.Deadline)
		return nil
	}
	if err := s.revertExpired(ctx, confirmed); err != nil {
		if _, left, lerr := s.load(ctx); lerr != nil || left != nil {
			s.arm(s.now().Add(rollbackRetry))
		}
		return err
	}
	return nil
}

func (s *Service) revertExpired(ctx context.Context, confirmed Config) error {
	slog.Warn("firewall change was not confirmed in time, restoring previous rules")
	err := s.revert(ctx, confirmed)
	if s.expired != nil {
		s.expired()
	}
	return err
}

func (s *Service) restore(ctx context.Context, cfg Config) error {
	s.acceptData.Store(false)
	s.publishPanel(ctx, cfg)
	if !s.nft.Available() {
		if cfg.Enabled {
			return errNoNFT
		}
		return nil
	}
	script, err := s.script(ctx, cfg)
	if err == nil {
		err = s.install(ctx, script)
	}
	if !rulesLoaded(err) {
		s.bootKnown, s.bootRS = false, nil
	}
	if !rulesLoaded(err) && cfg.Enabled {
		slog.Error("restore firewall rules failed, removing the ingrest table", "err", err)
		s.live = nil
		if _, rerr := s.nft.Run(ctx, resetScript(), "-f", "-"); rerr != nil {
			return errors.Join(err, rerr)
		}
		s.setDropLog(false)
	}
	return err
}

func (s *Service) revert(ctx context.Context, confirmed Config) error {
	rerr := s.restore(ctx, confirmed)
	serr := s.save(ctx, confirmed, nil)
	if serr == nil && rulesLoaded(rerr) {
		s.syncBoot(ctx)
	}
	if serr == nil && (rerr == nil || errors.Is(rerr, errNoNFT)) {
		s.disarm()
	}
	return errors.Join(rerr, serr)
}

func (c Config) changeID() string {
	raw, _ := json.Marshal(c)
	return textx.SHA256Hex(raw)
}

func (s *Service) PendingChange(ctx context.Context) (*PendingChange, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	confirmed, pending, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	if pending == nil {
		return nil, ErrNoChange
	}
	now := s.now()
	if !now.Before(pending.Deadline) {
		return nil, ErrExpired
	}
	defer s.setRenderState(s.renderState())
	before, err := s.scriptAt(ctx, confirmed, now)
	if err != nil {
		return nil, err
	}
	after, err := s.scriptAt(ctx, pending.Config, now)
	if err != nil {
		return nil, err
	}
	return &PendingChange{DryRun: true, Change: pending.Config.changeID(), Diff: diff(before, after) + panelDiff(confirmed, pending.Config)}, nil
}

func (s *Service) Confirm(ctx context.Context, change string) error {
	cfg, err := s.confirm(ctx, change)
	if cfg == nil {
		return err
	}
	if s.confirmed != nil {
		s.confirmed(ctx)
	}
	return errors.Join(err, s.liftExcepted(ctx, *cfg))
}

func (s *Service) confirm(ctx context.Context, change string) (*Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	confirmed, pending, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	if pending == nil {
		return nil, ErrNoChange
	}
	if !s.now().Before(pending.Deadline) {
		return nil, errors.Join(ErrExpired, s.revertExpired(ctx, confirmed))
	}
	if change != "" && change != pending.Config.changeID() {
		return nil, ErrOtherChange
	}
	if err := s.save(ctx, pending.Config, nil); err != nil {
		return nil, err
	}
	err = s.saveOnly(ctx, pending.Config)
	s.syncBoot(ctx)
	s.disarm()
	return &pending.Config, errors.Join(err, s.persistForwards(ctx, pending.Config))
}

func (s *Service) Revert(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	confirmed, pending, err := s.load(ctx)
	if err != nil {
		return err
	}
	if pending == nil {
		return ErrNoChange
	}
	return s.revert(ctx, confirmed)
}

func (s *Service) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	confirmed, pending, err := s.load(ctx)
	if err != nil {
		return err
	}
	moved := moveLists(&confirmed)
	if moved {
		slog.Info("firewall: list presets now load from FireHOL on GitHub")
	}
	if dropTrustedRefs(&confirmed) {
		moved = true
		slog.Info("firewall: old trusted bots list references now belong to the switch")
	}
	if pending != nil {
		slog.Warn("discarding unconfirmed firewall change from the previous run")
	}
	if pending != nil || moved {
		if err := s.save(ctx, confirmed, nil); err != nil {
			return err
		}
	}
	s.publishPanel(ctx, confirmed)
	if !s.nft.Available() {
		if confirmed.Enabled {
			return errors.New("firewall is enabled but nft is not installed")
		}
		return nil
	}
	if !confirmed.Enabled && !s.active(ctx) && len(activeForwards(confirmed.Forwards)) == 0 && !s.forwardTable(ctx) {
		return errors.Join(s.removeBoot(ctx), s.persistForwards(ctx, confirmed))
	}
	s.adoptBoot(ctx)
	return errors.Join(s.restore(ctx, confirmed), s.persistForwards(ctx, confirmed))
}

func (s *Service) Refresh(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	confirmed, pending, err := s.load(ctx)
	if err != nil {
		return err
	}
	siteErr := s.forgetSites(ctx, &confirmed, pending)
	cfg := effective(confirmed, pending)
	s.publishPanel(ctx, cfg)
	if !cfg.Enabled || !s.nft.Available() {
		return siteErr
	}
	return errors.Join(siteErr, s.installConfig(ctx, cfg))
}

func (s *Service) forgetSites(ctx context.Context, confirmed *Config, pending *Pending) error {
	if s.env.SiteNames == nil {
		return nil
	}
	names, err := s.env.SiteNames(ctx)
	if err != nil {
		return err
	}
	var dropped []string
	drop := func(c *Config) {
		var gone []string
		c.Access, gone = withoutGoneSites(c.Access, names)
		for _, g := range gone {
			if !slices.Contains(dropped, g) {
				dropped = append(dropped, g)
			}
		}
	}
	drop(confirmed)
	if pending != nil {
		drop(&pending.Config)
	}
	if len(dropped) == 0 {
		return nil
	}
	slog.Info("firewall: access of deleted sites removed", "services", dropped)
	return s.save(ctx, *confirmed, pending)
}

func withoutGoneSites(list []PortAccess, names []string) ([]PortAccess, []string) {
	var gone []string
	kept := slices.DeleteFunc(slices.Clone(list), func(a PortAccess) bool {
		site, ok := strings.CutPrefix(a.Service, siteServicePfx)
		if ok && !slices.Contains(names, site) {
			gone = append(gone, a.Service)
			return true
		}
		return false
	})
	return kept, gone
}

func Reset(ctx context.Context, st *store.Store, nft NFT, bootDir string) error {
	s := NewService(st, nft, Env{})
	s.mu.Lock()
	defer s.mu.Unlock()
	confirmed, _, err := s.load(ctx)
	if err != nil {
		return err
	}
	confirmed = withoutPanel(confirmed)
	confirmed.Enabled = false
	var nftErr error
	if nft.Available() {
		_, nftErr = nft.Run(ctx, resetScript(), "-f", "-")
	}
	return errors.Join(nftErr, removeBootFile(bootDir), s.save(ctx, confirmed, nil))
}

func (s *Service) SetConfirmWindow(d time.Duration) {
	if d > 0 {
		s.window = d
	}
}

func (s *Service) SetTick(d time.Duration) {
	if d > 0 {
		s.tickEvery = d
	}
}

func (s *Service) every(production time.Duration) time.Duration {
	return cmp.Or(s.tickEvery, production)
}

func (s *Service) Run(ctx context.Context) {
	if err := s.Start(ctx); err != nil {
		slog.Error("firewall start", "err", err)
	}
	go s.updateStale(ctx)
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	sample := time.NewTicker(5 * time.Minute)
	defer sample.Stop()
	guard := time.NewTicker(s.every(guardEvery))
	defer guard.Stop()
	settle := time.NewTimer(time.Hour)
	settle.Stop()
	defer settle.Stop()
	s.purgeHistory(ctx)
	s.purgeDrops(ctx)
	s.guard(ctx, 0)
	for tick := 1; ; {
		select {
		case <-s.workloads:
			settle.Reset(workloadDebounce)
		case <-settle.C:
			s.refreshWorkloads(ctx)
		case <-guard.C:
			s.guard(ctx, tick)
			tick++
		case <-s.dropWake:
			s.syncDropLog(ctx)
		case <-ctx.Done():
			s.mu.Lock()
			s.disarm()
			s.flushBootNow()
			s.mu.Unlock()
			if s.dropStop != nil {
				s.dropStop()
			}
			return
		case <-sample.C:
			if err := s.sampleCounters(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("firewall counters", "err", err)
			}
		case <-t.C:
			if _, err := s.st.Q.PurgeExpiredFirewallEntries(ctx, store.NullTime(s.now())); err != nil && ctx.Err() == nil {
				slog.Error("purge firewall entries", "err", err)
			}
			s.purgeHistory(ctx)
			s.purgeDrops(ctx)
		}
	}
}

type Entry struct {
	ID        string     `json:"id"`
	Set       string     `json:"set" enum:"allowlist,blocklist"`
	CIDR      string     `json:"cidr"`
	Comment   string     `json:"comment"`
	Source    string     `json:"source" doc:"manual or the subsystem that added it"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

type EntryInput struct {
	CIDR    string
	Comment string
	TTL     time.Duration
	Source  string
}

func validSet(set string) error {
	if set != SetAllow && set != SetBlock {
		return ErrNotFound
	}
	return nil
}

func entryOut(r db.FirewallEntry) Entry {
	e := Entry{ID: r.ID, Set: r.SetName, CIDR: r.Cidr, Comment: r.Comment, Source: r.Source, CreatedAt: r.CreatedAt}
	if r.ExpiresAt.Valid {
		t := r.ExpiresAt.Time
		e.ExpiresAt = &t
	}
	return e
}

func (s *Service) Entries(ctx context.Context, set string) ([]Entry, error) {
	if err := validSet(set); err != nil {
		return nil, err
	}
	rows, err := s.st.Q.ListFirewallEntries(ctx, db.ListFirewallEntriesParams{NodeID: store.LocalNode, SetName: set, ExpiresAt: store.NullTime(s.now())})
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(rows))
	for _, r := range rows {
		out = append(out, entryOut(r))
	}
	return out, nil
}

func prefixOf(cidr string) netip.Prefix {
	if p, err := netip.ParsePrefix(cidr); err == nil {
		return p
	}
	a, _ := netip.ParseAddr(cidr)
	return netip.PrefixFrom(a, a.BitLen())
}

func setName(set, cidr string) string {
	if isV6(cidr) {
		return set + "6"
	}
	return set + "4"
}

const sourceManual = "manual"

func checkEntry(in *EntryInput) error {
	cidr, err := normalizeCIDR(strings.TrimSpace(in.CIDR))
	if err != nil {
		return invalid("cidr", "%v", err)
	}
	in.CIDR = cidr
	in.Comment = cleanComment(in.Comment)
	if utf8.RuneCountInString(in.Comment) > 128 {
		return invalid("comment", "at most 128 characters")
	}
	if in.TTL < 0 || in.TTL > 365*24*time.Hour {
		return invalid("ttl", "must be between 0 and one year")
	}
	if in.Source == "" {
		in.Source = sourceManual
	}
	return nil
}

func (s *Service) AddEntry(ctx context.Context, set string, in EntryInput, caller netip.Addr) (*Entry, error) {
	if err := validSet(set); err != nil {
		return nil, err
	}
	if err := checkEntry(&in); err != nil {
		return nil, err
	}
	if set == SetBlock && caller.IsValid() && prefixOf(in.CIDR).Contains(caller.Unmap()) {
		return nil, invalid("cidr", "%s would block your own address %s", in.CIDR, caller.Unmap())
	}
	added, err := s.addEntries(ctx, set, []EntryInput{in})
	if err != nil {
		return nil, err
	}
	return added[0].entry, added[0].refused
}

type addedEntry struct {
	entry   *Entry
	refused error
}

func (s *Service) addEntries(ctx context.Context, set string, list []EntryInput) ([]addedEntry, error) {
	s.mu.Lock()
	out, evicted, err := s.addEntriesLocked(ctx, set, list)
	changed := err == nil && slices.ContainsFunc(out, func(a addedEntry) bool { return a.entry != nil })
	if changed || len(evicted) > 0 {
		s.entriesToBoot(ctx)
	}
	s.mu.Unlock()
	for _, cidr := range evicted {
		s.notifyLifted(ctx, set, &cidr, new(error))
	}
	if changed {
		s.notifyEntries(ctx, set, &err)
	}
	return out, err
}

func (s *Service) addEntriesLocked(ctx context.Context, set string, list []EntryInput) (out []addedEntry, evicted []string, err error) {
	now := s.now()
	if _, err := s.st.Q.PurgeExpiredFirewallEntries(ctx, store.NullTime(now)); err != nil {
		return nil, nil, err
	}
	used, err := s.usedPrefixes(ctx, set, now)
	if err != nil {
		return nil, nil, err
	}
	out = make([]addedEntry, len(list))
	var rows []db.InsertFirewallEntryParams
	var fresh []netip.Prefix
	auto := 0
	for i, in := range list {
		p := prefixOf(in.CIDR)
		hit, ok := overlapping(used, p)
		if !ok {
			if k := slices.IndexFunc(fresh, p.Overlaps); k >= 0 {
				hit, ok = fresh[k], true
			}
		}
		if ok {
			out[i].refused = listed("overlaps %s already in the %s", cidrOf(hit), set)
			continue
		}
		fresh = append(fresh, p)
		row := db.InsertFirewallEntryParams{
			ID: uuid.Must(uuid.NewV7()).String(), NodeID: store.LocalNode, SetName: set, Cidr: in.CIDR,
			Comment: in.Comment, Source: in.Source, CreatedAt: store.Now(),
		}
		if in.TTL > 0 {
			row.ExpiresAt = store.NullTime(now.Add(in.TTL).UTC().Truncate(time.Second))
		}
		if in.Source != sourceManual {
			auto++
		}
		rows = append(rows, row)
		e := entryOut(db.FirewallEntry(row))
		out[i].entry = &e
	}
	if len(rows) == 0 {
		return out, nil, nil
	}
	drop, err := s.overflow(ctx, set, auto, now)
	if err != nil {
		return nil, nil, err
	}
	added, dropped := make([]string, 0, len(rows)), make([]string, 0, len(drop))
	touched := make([]string, 0, len(rows)+len(drop))
	for _, r := range rows {
		added, touched = append(added, r.ID), append(touched, r.Cidr)
	}
	for _, e := range drop {
		dropped, evicted = append(dropped, e.ID), append(evicted, e.Cidr)
	}
	touched = append(touched, evicted...)
	live := s.liveLocked(context.WithoutCancel(ctx))
	err = s.st.Tx(ctx, func(q *db.Queries) error {
		if err := deleteEntries(ctx, q, dropped); err != nil {
			return err
		}
		for _, r := range rows {
			if err := q.InsertFirewallEntry(ctx, r); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if !live {
		return out, evicted, nil
	}
	if len(drop) > 0 {
		err = s.syncSets(ctx, set, touched)
	} else {
		err = s.addElements(ctx, set, rows, now)
	}
	if err == nil {
		return out, evicted, nil
	}
	derr := s.st.Tx(context.WithoutCancel(ctx), func(q *db.Queries) error {
		ctx := context.WithoutCancel(ctx)
		if err := deleteEntries(ctx, q, added); err != nil {
			return err
		}
		for _, e := range drop {
			if err := q.InsertFirewallEntry(ctx, db.InsertFirewallEntryParams(e)); err != nil {
				return err
			}
		}
		return nil
	})
	serr := s.syncSets(ctx, set, touched)
	if derr == nil {
		return nil, nil, errors.Join(err, serr)
	}
	slog.Error("firewall entries kept after a failed nft add", "set", set, "entries", len(rows), "err", errors.Join(err, derr))
	return out, evicted, nil
}

func (s *Service) usedPrefixes(ctx context.Context, set string, now time.Time) ([]netip.Prefix, error) {
	cidrs, err := s.st.Q.ListFirewallCIDRs(ctx, db.ListFirewallCIDRsParams{NodeID: store.LocalNode, SetName: set, ExpiresAt: store.NullTime(now)})
	if err != nil {
		return nil, err
	}
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		out = append(out, prefixOf(c))
	}
	slices.SortFunc(out, netip.Prefix.Compare)
	return out, nil
}

func overlapping(sorted []netip.Prefix, p netip.Prefix) (netip.Prefix, bool) {
	i, _ := slices.BinarySearchFunc(sorted, p, netip.Prefix.Compare)
	for _, k := range []int{i - 1, i} {
		if k >= 0 && k < len(sorted) && sorted[k].Overlaps(p) {
			return sorted[k], true
		}
	}
	return netip.Prefix{}, false
}

func cidrOf(p netip.Prefix) string {
	if p.IsSingleIP() {
		return p.Addr().String()
	}
	return p.String()
}

func (s *Service) overflow(ctx context.Context, set string, add int, now time.Time) ([]db.FirewallEntry, error) {
	if add == 0 {
		return nil, nil
	}
	n, err := s.st.Q.CountAutoFirewallEntries(ctx, db.CountAutoFirewallEntriesParams{NodeID: store.LocalNode, SetName: set, ExpiresAt: store.NullTime(now)})
	over := int(n) + add - s.maxAuto
	if err != nil || over <= 0 {
		return nil, err
	}
	s.env.Drift.Note(drift.Item{Key: "firewall.bans_full", Code: "bans_full", Args: []string{strconv.Itoa(s.maxAuto)}, Link: "/firewall"}, driftNote)
	return s.st.Q.FirstExpiringFirewallEntries(ctx, db.FirstExpiringFirewallEntriesParams{NodeID: store.LocalNode, SetName: set, ExpiresAt: store.NullTime(now), Limit: int64(over)})
}

func deleteEntries(ctx context.Context, q *db.Queries, ids []string) error {
	for _, id := range ids {
		if _, err := q.DeleteFirewallEntry(ctx, db.DeleteFirewallEntryParams{ID: id, NodeID: store.LocalNode}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) addElements(ctx context.Context, set string, rows []db.InsertFirewallEntryParams, now time.Time) error {
	elems := map[string][]string{}
	for _, r := range rows {
		elem := r.Cidr
		if r.ExpiresAt.Valid {
			elem += fmt.Sprintf(" timeout %ds", int(r.ExpiresAt.Time.Sub(now.Truncate(time.Second)).Seconds()))
		}
		name := setName(set, r.Cidr)
		elems[name] = append(elems[name], elem)
	}
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(elems)) {
		s.markDirty(name)
		fmt.Fprintf(&b, "add element inet %s %s { %s }\n", Table, name, strings.Join(elems[name], ", "))
	}
	_, err := s.nft.Run(ctx, b.String(), "-f", "-")
	return err
}

type EntryUpdate struct {
	Comment *string
	TTL     *time.Duration
}

func (s *Service) UpdateEntry(ctx context.Context, set, id string, in EntryUpdate, caller Caller) (_ *Entry, err error) {
	if err := validSet(set); err != nil {
		return nil, err
	}
	if in.Comment != nil {
		c := cleanComment(*in.Comment)
		if utf8.RuneCountInString(c) > 128 {
			return nil, invalid("comment", "at most 128 characters")
		}
		in.Comment = &c
	}
	if in.TTL != nil && (*in.TTL < 0 || *in.TTL > 365*24*time.Hour) {
		return nil, invalid("ttl", "must be between 0 and one year")
	}
	defer s.notifyEntries(ctx, set, &err)
	var lifted string
	defer s.notifyLifted(ctx, set, &lifted, &err)
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() {
		if err == nil {
			s.entriesToBoot(ctx)
		}
	}()
	r, err := s.entryIn(ctx, set, id)
	if err != nil {
		return nil, err
	}
	if in.TTL != nil && *in.TTL > 0 {
		if err := s.removalAllowed(ctx, r, caller); err != nil {
			return nil, err
		}
	}
	now := s.now()
	params := db.UpdateFirewallEntryParams{Comment: r.Comment, ExpiresAt: r.ExpiresAt, ID: id, NodeID: store.LocalNode, Now: store.NullTime(now.UTC())}
	if in.Comment != nil {
		params.Comment = *in.Comment
	}
	elem := r.Cidr
	if in.TTL != nil {
		params.ExpiresAt = sql.NullTime{}
		if *in.TTL > 0 {
			params.ExpiresAt = store.NullTime(now.Add(*in.TTL).UTC().Truncate(time.Second))
			elem = fmt.Sprintf("%s timeout %ds", r.Cidr, int(in.TTL.Seconds()))
		}
	}
	live := in.TTL != nil && s.liveLocked(context.WithoutCancel(ctx))
	if n, err := s.st.Q.UpdateFirewallEntry(ctx, params); err != nil || n == 0 {
		return nil, cmp.Or(err, ErrNotFound)
	}
	restore := func() error {
		ctx := context.WithoutCancel(ctx)
		n, err := s.st.Q.UpdateFirewallEntry(ctx, db.UpdateFirewallEntryParams{Comment: r.Comment, ExpiresAt: r.ExpiresAt, ID: id, NodeID: store.LocalNode, Now: store.NullTime(now.UTC())})
		if err == nil && n == 0 {
			err = ErrNotFound
		}
		return err
	}
	if live {
		name := setName(set, r.Cidr)
		err := s.deleteElement(ctx, name, r.Cidr)
		if err == nil {
			_, err = s.nft.Run(ctx, "", "add", "element", "inet", Table, name, "{ "+elem+" }")
		}
		if err != nil {
			rerr := restore()
			serr := s.syncSet(ctx, set, r.Cidr)
			if rerr == nil || errors.Is(rerr, ErrNotFound) {
				return nil, errors.Join(err, serr)
			}
			slog.Error("firewall entry change kept after a failed nft update", "set", set, "cidr", r.Cidr, "err", errors.Join(err, rerr))
		}
	}
	if in.TTL != nil && *in.TTL > 0 && (!r.ExpiresAt.Valid || params.ExpiresAt.Time.Before(r.ExpiresAt.Time)) {
		lifted = r.Cidr
	}
	r.Comment, r.ExpiresAt = params.Comment, params.ExpiresAt
	e := entryOut(r)
	return &e, nil
}

func (s *Service) entryIn(ctx context.Context, set, id string) (db.FirewallEntry, error) {
	r, err := s.st.Q.GetFirewallEntry(ctx, db.GetFirewallEntryParams{ID: id, NodeID: store.LocalNode})
	if errors.Is(err, sql.ErrNoRows) || err == nil && r.SetName != set {
		return db.FirewallEntry{}, ErrNotFound
	}
	return r, err
}

func (s *Service) liveLocked(ctx context.Context) bool {
	confirmed, pending, err := s.load(ctx)
	return err == nil && effective(confirmed, pending).Enabled && s.active(ctx)
}

func (s *Service) DeleteEntry(ctx context.Context, set, id string, caller Caller) (err error) {
	if err := validSet(set); err != nil {
		return err
	}
	defer s.notifyEntries(ctx, set, &err)
	var lifted string
	defer s.notifyLifted(ctx, set, &lifted, &err)
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() {
		if err == nil {
			s.entriesToBoot(ctx)
		}
	}()
	r, err := s.entryIn(ctx, set, id)
	if err != nil {
		return err
	}
	if err := s.removalAllowed(ctx, r, caller); err != nil {
		return err
	}
	live := s.liveLocked(context.WithoutCancel(ctx))
	if live {
		if err := s.deleteElement(ctx, setName(set, r.Cidr), r.Cidr); err != nil {
			return errors.Join(err, s.syncSet(ctx, set, r.Cidr))
		}
	}
	if _, err := s.st.Q.DeleteFirewallEntry(ctx, db.DeleteFirewallEntryParams{ID: id, NodeID: store.LocalNode}); err != nil {
		if live {
			err = errors.Join(err, s.syncSet(ctx, set, r.Cidr))
		}
		return err
	}
	lifted = r.Cidr
	return nil
}

func (s *Service) dropEntries(ctx context.Context, set string, list []Entry) error {
	if len(list) == 0 {
		return nil
	}
	ids, cidrs := make([]string, 0, len(list)), make([]string, 0, len(list))
	for _, e := range list {
		ids, cidrs = append(ids, e.ID), append(cidrs, e.CIDR)
	}
	err := s.dropRows(ctx, set, ids, cidrs)
	if err != nil {
		return err
	}
	for _, cidr := range cidrs {
		s.notifyLifted(ctx, set, &cidr, &err)
	}
	s.notifyEntries(ctx, set, &err)
	return nil
}

func (s *Service) dropRows(ctx context.Context, set string, ids, cidrs []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.st.Tx(ctx, func(q *db.Queries) error { return deleteEntries(ctx, q, ids) }); err != nil {
		return err
	}
	s.entriesToBoot(ctx)
	if !s.liveLocked(context.WithoutCancel(ctx)) {
		return nil
	}
	return s.syncSets(ctx, set, cidrs)
}

func (s *Service) syncSets(ctx context.Context, set string, cidrs []string) error {
	var errs []error
	for _, v6 := range []bool{false, true} {
		if i := slices.IndexFunc(cidrs, func(c string) bool { return isV6(c) == v6 }); i >= 0 {
			errs = append(errs, s.syncSet(ctx, set, cidrs[i]))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) syncSet(ctx context.Context, set, cidr string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), nftTimeout)
	defer cancel()
	name := setName(set, cidr)
	s.markDirty(name)
	now := s.now()
	entries, err := s.activeEntries(ctx, now)
	if err == nil {
		var b strings.Builder
		fmt.Fprintf(&b, "flush set inet %s %s\n", Table, name)
		if elems := setElements(entries, set, isV6(cidr), now); len(elems) > 0 {
			fmt.Fprintf(&b, "add element inet %s %s { %s }\n", Table, name, strings.Join(elems, ", "))
		}
		_, err = s.nft.Run(ctx, b.String(), "-f", "-")
	}
	if err != nil {
		s.setsStale = true
		slog.Error("resync firewall set after a failed change", "set", name, "err", err)
	}
	return err
}
