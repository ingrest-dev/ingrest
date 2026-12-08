package shield

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	edgeRule      = "edge"
)

var ErrEdgeBansFull = errors.New("the edge ban list is full")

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

type EdgeBans struct {
	st     *store.Store
	file   string
	gid    func() int
	scopes func(ctx context.Context) (map[string]string, error)
	now    func() time.Time
	max    int
	forget func(key string)

	mu      sync.Mutex
	on      bool
	keep    []netip.Prefix
	cleared map[string]time.Time
}

func NewEdgeBans(st *store.Store, file string, gid func() int, scopes func(ctx context.Context) (map[string]string, error)) *EdgeBans {
	return &EdgeBans{
		st: st, file: file, gid: gid, scopes: scopes, max: edgeBansMax,
		now:     func() time.Time { return time.Now().UTC() },
		cleared: map[string]time.Time{},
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
	return scope + "|" + hex.EncodeToString(b[:8]), nil
}

func parseBanTarget(s string) (netip.Prefix, error) {
	if a, err := netip.ParseAddr(s); err == nil {
		return banTarget(a), nil
	}
	p, err := netip.ParsePrefix(s)
	if err != nil || !p.Addr().Is6() || p.Addr().Is4In6() || p.Bits() != 64 {
		return netip.Prefix{}, fmt.Errorf("%q: IP address or IPv6 /64 expected", s)
	}
	return p.Masked(), nil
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
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	repeat := 1
	row, err := e.st.Q.GetEdgeBan(ctx, db.GetEdgeBanParams{NodeID: store.LocalNode, Scope: scope, Cidr: cidr})
	switch {
	case err == nil && row.ExpiresAt.After(now):
		return 0, 0, nil
	case err == nil:
		if now.Sub(row.LastAt) < firewall.BanMemory {
			repeat = int(row.Count) + 1
		}
	case !errors.Is(err, sql.ErrNoRows):
		return 0, 0, err
	default:
		row = db.EdgeBan{ID: NewID(), CreatedAt: now}
	}
	n, err := e.st.Q.CountActiveEdgeBans(ctx, db.CountActiveEdgeBansParams{NodeID: store.LocalNode, ExpiresAt: now})
	if err != nil {
		return 0, 0, err
	}
	if int(n) >= e.max {
		return 0, 0, ErrEdgeBansFull
	}
	if escalate && repeat > 1 {
		ttl = firewall.Escalated(ttl, repeat)
	}
	err = e.st.Q.SaveEdgeBan(ctx, db.SaveEdgeBanParams{
		ID: row.ID, NodeID: store.LocalNode, Scope: scope, Cidr: cidr, Reason: reason, Count: int64(repeat),
		LastAt: now, ExpiresAt: now.Add(ttl).Truncate(time.Second), CreatedAt: row.CreatedAt,
	})
	if err != nil {
		return 0, 0, err
	}
	if key, err := edgeKey(scope, cidr); err == nil {
		delete(e.cleared, key)
	}
	return ttl, repeat, e.writeLocked(ctx)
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
	if e.scopes != nil {
		m, err := e.scopes(ctx)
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
	e.mu.Lock()
	e.on = on
	e.keep = edgeProtected(protected)
	lifted, err := e.liftProtectedLocked(ctx)
	err = errors.Join(err, e.writeLocked(ctx))
	forget := e.forget
	e.mu.Unlock()
	if forget != nil {
		for _, key := range lifted {
			forget(key)
		}
	}
	return err
}

func (e *EdgeBans) liftProtectedLocked(ctx context.Context) ([]string, error) {
	if len(e.keep) == 0 {
		return nil, nil
	}
	now := e.now()
	rows, err := e.st.Q.ListActiveEdgeBans(ctx, db.ListActiveEdgeBansParams{NodeID: store.LocalNode, ExpiresAt: now})
	if err != nil {
		return nil, err
	}
	var lifted []string
	for _, r := range rows {
		p, err := parseBanTarget(r.Cidr)
		if err != nil || !slices.ContainsFunc(e.keep, p.Overlaps) {
			continue
		}
		if _, err := e.st.Q.ExpireEdgeBan(ctx, db.ExpireEdgeBanParams{ExpiresAt: now, NodeID: store.LocalNode, ID: r.ID, ExpiresAt_2: now}); err != nil {
			return lifted, err
		}
		if key, err := edgeKey(r.Scope, r.Cidr); err == nil {
			e.cleared[key] = now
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
	On    bool             `json:"on"`
	Bans  map[string]int64 `json:"bans"`
	Clear []string         `json:"clear"`
	Keep  []edgeKeep       `json:"keep"`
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
	snap := edgeSnapshot{On: e.on, Bans: map[string]int64{}, Clear: []string{}, Keep: edgeKeepList(e.keep)}
	rows, err := e.st.Q.ListActiveEdgeBans(ctx, db.ListActiveEdgeBansParams{NodeID: store.LocalNode, ExpiresAt: now})
	if err != nil {
		return snap, err
	}
	for _, r := range rows {
		if key, err := edgeKey(r.Scope, r.Cidr); err == nil {
			snap.Bans[key] = r.ExpiresAt.Unix()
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

func (e *EdgeBans) writeLocked(ctx context.Context) error {
	if e.file == "" {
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
	dir := filepath.Dir(e.file)
	gid := -1
	if e.gid != nil && os.Geteuid() == 0 {
		gid = e.gid()
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o750); err != nil { //nolint:gosec
		return err
	}
	if gid >= 0 {
		if err := os.Lchown(dir, 0, gid); err != nil {
			return err
		}
	}
	_, err = fsutil.WriteIfChanged(e.file, data, 0o644)
	return err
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
