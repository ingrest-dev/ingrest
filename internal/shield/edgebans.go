package shield

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/firewall"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	edgeBansMax   = 50000
	edgeClearKeep = 2 * time.Minute
	edgeWriteGap  = time.Second
	edgeNetBits   = 48
	edgeNetAt     = 16
	edgeRule      = "edge"
)

var errEdgeExempt = errors.New("the address is excepted from bans")

type ShieldEdgeBan struct {
	ID        string    `json:"id"`
	Scope     string    `json:"scope" doc:"Trust source the address came through; the ban applies on every site with the same real IP settings"`
	CIDR      string    `json:"cidr"`
	Reason    string    `json:"reason,omitempty"`
	Count     int64     `json:"count" doc:"Bans of this address within 30 days"`
	Sites     []string  `json:"sites" doc:"Sites that trust this source and refuse the address"`
	ExpiresAt time.Time `json:"expires_at"`
	BannedAt  time.Time `json:"banned_at"`
}

type EdgeDeps struct {
	Store      *store.Store
	File       string
	GID        func() int
	Scopes     func(ctx context.Context) (map[string]string, error)
	Exempt     func(ctx context.Context, targets []netip.Prefix) ([]bool, error)
	Exceptions func(ctx context.Context) (firewall.BanExceptions, error)
}

type EdgeBans struct {
	d      EdgeDeps
	st     *store.Store
	now    func() time.Time
	max    int
	gap    time.Duration
	forget func(key string)

	mu      sync.Mutex
	on      bool
	keep    []netip.Prefix
	skip    firewall.BanExceptions
	cleared map[string]time.Time
	dirty   bool
	wrote   time.Time
	timer   *time.Timer
	nets    map[string]int
}

func NewEdgeBans(d EdgeDeps) *EdgeBans {
	return &EdgeBans{
		d: d, st: d.Store, max: edgeBansMax, gap: edgeWriteGap,
		now:     func() time.Time { return time.Now().UTC() },
		cleared: map[string]time.Time{},
		nets:    map[string]int{},
	}
}

func edgeKey(scope, cidr string) (string, error) {
	p, err := parseBanTarget(cidr)
	if err != nil {
		return "", err
	}
	a := p.Addr()
	if a.Is4() {
		b := a.As4()
		return scope + "|" + hex.EncodeToString(b[:]), nil
	}
	b := a.As16()
	return scope + "|" + hex.EncodeToString(b[:p.Bits()/8]), nil
}

func edgeNet(p netip.Prefix) (netip.Prefix, bool) {
	if !p.Addr().Is6() || p.Bits() != 64 {
		return netip.Prefix{}, false
	}
	return netip.PrefixFrom(p.Addr(), edgeNetBits).Masked(), true
}

func parseBanTarget(s string) (netip.Prefix, error) {
	if a, err := netip.ParseAddr(s); err == nil {
		return banTarget(a), nil
	}
	p, err := netip.ParsePrefix(s)
	if err != nil || !p.Addr().Is6() || p.Addr().Is4In6() || p.Bits() != 64 && p.Bits() != edgeNetBits {
		return netip.Prefix{}, fmt.Errorf("%q: IP address, IPv6 /64 or /48 expected", s)
	}
	return p.Masked(), nil
}

func (e *EdgeBans) exempt(ctx context.Context, targets []netip.Prefix) ([]bool, error) {
	if e.d.Exempt == nil || len(targets) == 0 {
		return make([]bool, len(targets)), nil
	}
	return e.d.Exempt(ctx, targets)
}

func (e *EdgeBans) Ban(ctx context.Context, scope, ip string, ttl time.Duration, reason string, escalate bool) (time.Duration, int, error) {
	if scope == "" {
		return 0, 0, errors.New("edge ban without a trust scope")
	}
	p, err := parseBanTarget(ip)
	if err != nil {
		return 0, 0, err
	}
	cidr := banKey(p)
	key, err := edgeKey(scope, cidr)
	if err != nil {
		return 0, 0, err
	}
	targets := []netip.Prefix{p}
	net, wide := edgeNet(p)
	if wide {
		targets = append(targets, net)
	}
	exempt, err := e.exempt(ctx, targets)
	if err != nil {
		return 0, 0, err
	}
	e.mu.Lock()
	if exempt[0] || slices.ContainsFunc(e.keep, p.Overlaps) {
		e.cleared[key] = e.now()
		if err := e.scheduleLocked(ctx); err != nil {
			slog.Error("write edge bans", "err", err)
		}
		e.mu.Unlock()
		return 0, 0, errEdgeExempt
	}
	if wide && !exempt[1] && !slices.ContainsFunc(e.keep, net.Overlaps) {
		ttl, repeat, evicted, done, err := e.netBanLocked(ctx, scope, net, ttl, reason, escalate)
		if done || err != nil {
			forget := e.forget
			e.mu.Unlock()
			e.forgetAll(forget, []string{evicted})
			return ttl, repeat, err
		}
	}
	ttl, repeat, evicted, err := e.banLocked(ctx, scope, cidr, key, ttl, reason, escalate)
	forget := e.forget
	e.mu.Unlock()
	e.forgetAll(forget, []string{evicted})
	return ttl, repeat, err
}

func (e *EdgeBans) netBanLocked(ctx context.Context, scope string, net netip.Prefix, ttl time.Duration, reason string, escalate bool) (time.Duration, int, string, bool, error) {
	cidr := net.String()
	row, err := e.st.Q.GetEdgeBan(ctx, db.GetEdgeBanParams{NodeID: store.LocalNode, Scope: scope, Cidr: cidr})
	switch {
	case err == nil && row.ExpiresAt.After(e.now()):
		return 0, 0, "", true, nil
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return 0, 0, "", true, err
	}
	if e.nets[scope+"|"+cidr]+1 < edgeNetAt {
		return 0, 0, "", false, nil
	}
	key, _ := edgeKey(scope, cidr)
	ttl, repeat, evicted, err := e.banLocked(ctx, scope, cidr, key, ttl, reason+fmt.Sprintf(" · %d networks in /%d", edgeNetAt, edgeNetBits), escalate)
	return ttl, repeat, evicted, true, err
}

func (e *EdgeBans) banLocked(ctx context.Context, scope, cidr, key string, ttl time.Duration, reason string, escalate bool) (time.Duration, int, string, error) {
	now := e.now()
	repeat := 1
	row, err := e.st.Q.GetEdgeBan(ctx, db.GetEdgeBanParams{NodeID: store.LocalNode, Scope: scope, Cidr: cidr})
	switch {
	case err == nil && row.ExpiresAt.After(now):
		return 0, 0, "", nil
	case err == nil:
		if now.Sub(row.LastAt) < firewall.BanMemory {
			repeat = int(row.Count) + 1
		}
	case !errors.Is(err, sql.ErrNoRows):
		return 0, 0, "", err
	default:
		row = db.EdgeBan{ID: NewID(), CreatedAt: now}
	}
	n, err := e.st.Q.CountActiveEdgeBans(ctx, db.CountActiveEdgeBansParams{NodeID: store.LocalNode, ExpiresAt: now})
	if err != nil {
		return 0, 0, "", err
	}
	evicted := ""
	if int(n) >= e.max {
		old, err := e.st.Q.FirstExpiringEdgeBan(ctx, db.FirstExpiringEdgeBanParams{NodeID: store.LocalNode, ExpiresAt: now})
		if err != nil {
			return 0, 0, "", err
		}
		if err := e.expireLocked(ctx, old, now); err != nil {
			return 0, 0, "", err
		}
		evicted = old.Scope + "|" + old.Cidr
	}
	if escalate && repeat > 1 {
		ttl = firewall.Escalated(ttl, repeat)
	}
	err = e.st.Q.SaveEdgeBan(ctx, db.SaveEdgeBanParams{
		ID: row.ID, NodeID: store.LocalNode, Scope: scope, Cidr: cidr, Reason: reason, Count: int64(repeat),
		LastAt: now, ExpiresAt: now.Add(ttl).Truncate(time.Second), CreatedAt: row.CreatedAt,
	})
	if err != nil {
		return 0, 0, evicted, errors.Join(err, e.writeLocked(ctx))
	}
	delete(e.cleared, key)
	if p, err := parseBanTarget(cidr); err == nil {
		if net, ok := edgeNet(p); ok {
			e.nets[scope+"|"+net.String()]++
		}
	}
	return ttl, repeat, evicted, e.scheduleLocked(ctx)
}

func (e *EdgeBans) expireLocked(ctx context.Context, r db.EdgeBan, now time.Time) error {
	if _, err := e.st.Q.ExpireEdgeBan(ctx, db.ExpireEdgeBanParams{ExpiresAt: now, NodeID: store.LocalNode, ID: r.ID, ExpiresAt_2: now}); err != nil {
		return err
	}
	if key, err := edgeKey(r.Scope, r.Cidr); err == nil {
		e.cleared[key] = now
	}
	return nil
}

func (e *EdgeBans) Unban(ctx context.Context, id string) error {
	e.mu.Lock()
	row, err := e.st.Q.GetEdgeBanByID(ctx, db.GetEdgeBanByIDParams{NodeID: store.LocalNode, ID: id})
	if errors.Is(err, sql.ErrNoRows) {
		e.mu.Unlock()
		return ErrNotFound
	}
	if err != nil {
		e.mu.Unlock()
		return err
	}
	now := e.now()
	n, err := e.st.Q.ExpireEdgeBan(ctx, db.ExpireEdgeBanParams{ExpiresAt: now, NodeID: store.LocalNode, ID: id, ExpiresAt_2: now})
	if err == nil && n == 0 {
		err = ErrNotFound
	}
	if err != nil {
		e.mu.Unlock()
		return err
	}
	if key, kerr := edgeKey(row.Scope, row.Cidr); kerr == nil {
		e.cleared[key] = now
	}
	err = e.writeLocked(ctx)
	forget := e.forget
	e.mu.Unlock()
	if forget != nil {
		forget(row.Scope + "|" + row.Cidr)
	}
	return err
}

func (e *EdgeBans) List(ctx context.Context) ([]ShieldEdgeBan, error) {
	rows, err := e.st.Q.ListActiveEdgeBans(ctx, db.ListActiveEdgeBansParams{NodeID: store.LocalNode, ExpiresAt: e.now()})
	if err != nil {
		return nil, err
	}
	sites := map[string][]string{}
	if e.d.Scopes != nil {
		m, err := e.d.Scopes(ctx)
		if err != nil {
			return nil, err
		}
		for site, scope := range m {
			sites[scope] = append(sites[scope], site)
		}
		for _, l := range sites {
			slices.Sort(l)
		}
	}
	out := make([]ShieldEdgeBan, 0, len(rows))
	for _, r := range rows {
		out = append(out, ShieldEdgeBan{
			ID: r.ID, Scope: r.Scope, CIDR: r.Cidr, Reason: r.Reason, Count: r.Count,
			Sites: cmpSites(sites[r.Scope]), ExpiresAt: r.ExpiresAt, BannedAt: r.LastAt,
		})
	}
	return out, nil
}

func cmpSites(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

func (e *EdgeBans) Sync(ctx context.Context, on bool, protected []netip.Prefix) error {
	var errs []error
	skip, skipErr := e.exceptions(ctx)
	scopes, scopeErr := e.liveScopes(ctx)
	errs = append(errs, skipErr, scopeErr)
	e.mu.Lock()
	e.on = on
	e.keep = edgeProtected(protected)
	if skipErr == nil {
		e.skip = skip
	}
	lifted, err := e.liftLocked(ctx, func(r db.EdgeBan, p netip.Prefix) bool {
		return slices.ContainsFunc(e.keep, p.Overlaps) || scopes != nil && !scopes[r.Scope]
	})
	errs = append(errs, err, e.writeLocked(ctx))
	forget := e.forget
	e.mu.Unlock()
	e.forgetAll(forget, lifted)
	return errors.Join(errs...)
}

func (e *EdgeBans) LiftExempt(ctx context.Context) error {
	rows, err := e.st.Q.ListActiveEdgeBans(ctx, db.ListActiveEdgeBansParams{NodeID: store.LocalNode, ExpiresAt: e.now()})
	if err != nil {
		return err
	}
	targets := make([]netip.Prefix, 0, len(rows))
	for _, r := range rows {
		p, _ := parseBanTarget(r.Cidr)
		targets = append(targets, p)
	}
	exempt, err := e.exempt(ctx, targets)
	if err != nil {
		return err
	}
	lift := map[string]bool{}
	for i, r := range rows {
		if exempt[i] {
			lift[r.ID] = true
		}
	}
	if len(lift) == 0 {
		return nil
	}
	e.mu.Lock()
	lifted, err := e.liftLocked(ctx, func(r db.EdgeBan, _ netip.Prefix) bool { return lift[r.ID] })
	err = errors.Join(err, e.writeLocked(ctx))
	forget := e.forget
	e.mu.Unlock()
	e.forgetAll(forget, lifted)
	return err
}

func (e *EdgeBans) forgetAll(forget func(string), keys []string) {
	if forget == nil {
		return
	}
	for _, key := range keys {
		if key != "" {
			forget(key)
		}
	}
}

func (e *EdgeBans) exceptions(ctx context.Context) (firewall.BanExceptions, error) {
	if e.d.Exceptions == nil {
		return firewall.BanExceptions{}, nil
	}
	skip, err := e.d.Exceptions(ctx)
	if err != nil {
		return skip, err
	}
	skip.Nets = edgeProtected(skip.Nets)
	return skip, nil
}

func (e *EdgeBans) liveScopes(ctx context.Context) (map[string]bool, error) {
	if e.d.Scopes == nil {
		return nil, nil
	}
	m, err := e.d.Scopes(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, scope := range m {
		out[scope] = true
	}
	return out, nil
}

func (e *EdgeBans) liftLocked(ctx context.Context, lift func(db.EdgeBan, netip.Prefix) bool) ([]string, error) {
	now := e.now()
	rows, err := e.st.Q.ListActiveEdgeBans(ctx, db.ListActiveEdgeBansParams{NodeID: store.LocalNode, ExpiresAt: now})
	if err != nil {
		return nil, err
	}
	var lifted []string
	for _, r := range rows {
		p, err := parseBanTarget(r.Cidr)
		if err != nil || !lift(r, p) {
			continue
		}
		if err := e.expireLocked(ctx, r, now); err != nil {
			return lifted, err
		}
		lifted = append(lifted, r.Scope+"|"+r.Cidr)
	}
	return lifted, nil
}

func (e *EdgeBans) Purge(ctx context.Context) error {
	now := e.now()
	return e.st.Q.PurgeEdgeBans(ctx, db.PurgeEdgeBansParams{LastAt: now.Add(-firewall.BanMemory), ExpiresAt: now})
}

type edgeSnapshot struct {
	On        bool             `json:"on"`
	Bans      map[string]int64 `json:"bans"`
	Clear     []string         `json:"clear"`
	Keep      []edgeKeep       `json:"keep"`
	Countries []string         `json:"cc"`
	ASNs      []uint32         `json:"asn"`
}

type edgeKeep struct {
	Addr string `json:"a"`
	Bits int    `json:"b"`
}

var edgeAlwaysKeep = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128"), netip.MustParsePrefix("::/128"), netip.MustParsePrefix("0.0.0.0/32")}

func edgeProtected(list []netip.Prefix) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(list))
	for _, p := range list {
		if !p.IsValid() {
			continue
		}
		bits := p.Bits()
		if p.Addr().Is4In6() {
			if bits -= 96; bits < 0 {
				continue
			}
			p = netip.PrefixFrom(p.Addr().Unmap(), bits)
		}
		out = append(out, p.Masked())
	}
	return out
}

func edgeKeepList(protected []netip.Prefix) []edgeKeep {
	seen := map[netip.Prefix]bool{}
	out := []edgeKeep{}
	for _, p := range edgeProtected(slices.Concat(edgeAlwaysKeep, protected)) {
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, edgeKeep{Addr: hex.EncodeToString(p.Addr().AsSlice()), Bits: p.Bits()})
	}
	slices.SortFunc(out, func(a, b edgeKeep) int {
		if c := strings.Compare(a.Addr, b.Addr); c != 0 {
			return c
		}
		return a.Bits - b.Bits
	})
	return out
}

func (e *EdgeBans) snapshot(ctx context.Context) (edgeSnapshot, error) {
	now := e.now()
	snap := edgeSnapshot{
		On: e.on, Bans: map[string]int64{}, Clear: []string{}, Keep: edgeKeepList(slices.Concat(e.keep, e.skip.Nets)),
		Countries: slices.Sorted(slices.Values(e.skip.Countries)), ASNs: slices.Sorted(slices.Values(e.skip.ASNs)),
	}
	rows, err := e.st.Q.ListActiveEdgeBans(ctx, db.ListActiveEdgeBansParams{NodeID: store.LocalNode, ExpiresAt: now})
	if err != nil {
		return snap, err
	}
	e.nets = map[string]int{}
	for _, r := range rows {
		p, err := parseBanTarget(r.Cidr)
		if err != nil {
			continue
		}
		if key, err := edgeKey(r.Scope, r.Cidr); err == nil {
			snap.Bans[key] = r.ExpiresAt.Unix()
		}
		if net, ok := edgeNet(p); ok {
			e.nets[r.Scope+"|"+net.String()]++
		}
	}
	for key, at := range e.cleared {
		if now.Sub(at) > edgeClearKeep {
			delete(e.cleared, key)
		} else if _, banned := snap.Bans[key]; !banned {
			snap.Clear = append(snap.Clear, key)
		}
	}
	slices.Sort(snap.Clear)
	return snap, nil
}

func (e *EdgeBans) scheduleLocked(ctx context.Context) error {
	wait := e.gap - time.Since(e.wrote)
	if wait <= 0 {
		return e.writeLocked(ctx)
	}
	e.dirty = true
	if e.timer == nil {
		e.timer = time.AfterFunc(wait, e.flush)
	}
	return nil
}

func (e *EdgeBans) flush() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.timer = nil
	if !e.dirty {
		return
	}
	if err := e.writeLocked(context.Background()); err != nil {
		slog.Error("write edge bans", "err", err)
	}
}

func (e *EdgeBans) writeLocked(ctx context.Context) error {
	if e.d.File == "" {
		return nil
	}
	snap, err := e.snapshot(ctx)
	if err != nil {
		return err
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	gid := -1
	if e.d.GID != nil && os.Geteuid() == 0 {
		gid = e.d.GID()
	}
	dir := filepath.Dir(e.d.File)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	name := filepath.Base(dir)
	if err := fsutil.EnsureDirIn(root, name, 0o750, gid); err != nil {
		return err
	}
	if _, err := fsutil.WriteIfChangedIn(root, filepath.Join(name, filepath.Base(e.d.File)), data, 0o644); err != nil {
		return err
	}
	e.dirty, e.wrote = false, time.Now()
	return nil
}

func (e *EdgeBans) For(ctx context.Context, ip netip.Addr) ([]ShieldEdgeBan, error) {
	list, err := e.List(ctx)
	if err != nil {
		return nil, err
	}
	out := []ShieldEdgeBan{}
	for _, b := range list {
		if p, err := parseBanTarget(b.CIDR); err == nil && p.Contains(ip) {
			out = append(out, b)
		}
	}
	return out, nil
}
