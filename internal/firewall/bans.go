package firewall

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	BanMemory = 30 * 24 * time.Hour
	maxBanTTL = 30 * 24 * time.Hour
)

type BanInput struct {
	IP       string
	TTL      time.Duration
	Reason   string
	Source   string
	Escalate bool
}

type BanResult struct {
	TTL      time.Duration
	Repeat   int
	Already  bool
	Excepted bool
}

func Escalated(ttl time.Duration, repeat int) time.Duration {
	limit := max(maxBanTTL, ttl)
	for i := 1; i < repeat && ttl < limit; i++ {
		ttl *= 2
	}
	return min(ttl, limit)
}

func (s *Service) Ban(ctx context.Context, in BanInput) (BanResult, error) {
	ip, err := netip.ParseAddr(in.IP)
	key := ip.Unmap().String()
	if err != nil {
		p, perr := netip.ParsePrefix(in.IP)
		if perr != nil || !p.Addr().Is6() || p.Addr().Is4In6() || p.Bits() != 64 {
			return BanResult{}, invalid("ip", "IP address or IPv6 /64 expected")
		}
		key = p.Masked().String()
	}
	exempt, err := s.Exempt(ctx, []netip.Prefix{prefixOf(key)})
	if err != nil {
		return BanResult{}, err
	}
	if exempt[0] {
		return BanResult{Excepted: true}, nil
	}
	now := s.now().UTC()
	repeat := 1
	row, err := s.st.Q.GetFirewallBan(ctx, db.GetFirewallBanParams{NodeID: store.LocalNode, IP: key})
	switch {
	case err == nil && now.Sub(row.LastAt) < BanMemory:
		repeat = int(row.Count) + 1
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return BanResult{}, err
	}
	res := BanResult{TTL: in.TTL, Repeat: repeat}
	reason, suffix := in.Reason, ""
	if in.Escalate && repeat > 1 {
		res.TTL = Escalated(in.TTL, repeat)
		suffix = fmt.Sprintf(" · repeat ×%d", repeat)
	}
	for reason != "" && utf8.RuneCountInString(reason)+utf8.RuneCountInString(suffix) > 128 {
		_, size := utf8.DecodeLastRuneInString(reason)
		reason = reason[:len(reason)-size]
	}
	comment := reason + suffix
	_, err = s.AddEntry(ctx, SetBlock, EntryInput{CIDR: key, Comment: comment, TTL: res.TTL, Source: in.Source}, netip.Addr{})
	if errors.Is(err, errListed) {
		return BanResult{Already: true}, nil
	}
	if err != nil {
		return BanResult{}, err
	}
	return res, s.st.Q.SaveFirewallBan(ctx, db.SaveFirewallBanParams{NodeID: store.LocalNode, IP: key, Count: int64(repeat), LastAt: now})
}

func (s *Service) Exempt(ctx context.Context, targets []netip.Prefix) ([]bool, error) {
	s.mu.Lock()
	confirmed, pending, err := s.load(ctx)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	cfg := effective(confirmed, pending)
	peers := s.PeerAddrs(ctx)
	var lists map[string][]netip.Prefix
	excepted := map[netip.Addr]bool{}
	if len(cfg.Exceptions) > 0 || cfg.trustedNeeded() {
		lists = s.exceptionLists(ctx, cfg)
		addrs := make([]netip.Addr, 0, len(targets))
		for _, p := range targets {
			addrs = append(addrs, p.Addr())
		}
		excepted = s.exceptedAddrs(cfg, lists, addrs)
	}
	out := make([]bool, len(targets))
	for i, p := range targets {
		p = p.Masked()
		out[i] = slices.ContainsFunc(peers, p.Contains) || excepted[p.Addr()] || p.Bits() < p.Addr().BitLen() && exceptedIn(cfg, lists, p)
	}
	return out, nil
}

type BanExceptions struct {
	Nets      []netip.Prefix
	Countries []string
	ASNs      []uint32
}

func (s *Service) BanExceptions(ctx context.Context) (BanExceptions, error) {
	s.mu.Lock()
	confirmed, pending, err := s.load(ctx)
	s.mu.Unlock()
	if err != nil {
		return BanExceptions{}, err
	}
	cfg := effective(confirmed, pending)
	lists := s.exceptionLists(ctx, cfg)
	var out BanExceptions
	if cfg.trustedNeeded() {
		out.Nets = append(out.Nets, lists[trustedID]...)
	}
	for _, e := range cfg.Exceptions {
		switch {
		case strings.HasPrefix(e, countryPrefix):
			out.Countries = append(out.Countries, strings.TrimPrefix(e, countryPrefix))
		case strings.HasPrefix(e, asnPrefix):
			if n, err := strconv.ParseUint(strings.TrimPrefix(e, asnPrefix), 10, 32); err == nil {
				out.ASNs = append(out.ASNs, uint32(n))
			}
		case strings.HasPrefix(e, listPrefix):
			out.Nets = append(out.Nets, lists[strings.TrimPrefix(e, listPrefix)]...)
		case !strings.HasPrefix(e, "@"):
			out.Nets = append(out.Nets, prefixOf(e))
		}
	}
	return out, nil
}

func (s *Service) exceptionLists(ctx context.Context, cfg Config) map[string][]netip.Prefix {
	wanted := slices.DeleteFunc(slices.Clone(s.fetchLists(cfg)), func(l IPList) bool {
		return l.ID != trustedID && !slices.Contains(cfg.Exceptions, listPrefix+l.ID)
	})
	s.parsedMu.Lock()
	defer s.parsedMu.Unlock()
	maps.DeleteFunc(s.parsed, func(id string, _ parsedList) bool {
		return !slices.ContainsFunc(wanted, func(l IPList) bool { return l.ID == id })
	})
	return s.readLists(ctx, wanted, s.parsedList)
}

func exceptedIn(cfg Config, lists map[string][]netip.Prefix, p netip.Prefix) bool {
	if cfg.trustedNeeded() && slices.ContainsFunc(lists[trustedID], p.Overlaps) {
		return true
	}
	for _, e := range cfg.Exceptions {
		switch {
		case strings.HasPrefix(e, listPrefix):
			if slices.ContainsFunc(lists[strings.TrimPrefix(e, listPrefix)], p.Overlaps) {
				return true
			}
		case !strings.HasPrefix(e, "@"):
			if prefixOf(e).Overlaps(p) {
				return true
			}
		}
	}
	return false
}

func (s *Service) exceptedAddrs(cfg Config, lists map[string][]netip.Prefix, list []netip.Addr) map[netip.Addr]bool {
	out := map[netip.Addr]bool{}
	in := accessInput{cfg: cfg, lists: lists}
	for _, ip := range list {
		in.caller.IP = ip
		s.lookup(&in)
		out[ip] = in.excepted() || cfg.trustedNeeded() && inAny(lists[trustedID], ip)
	}
	return out
}

func (s *Service) liftExcepted(ctx context.Context, cfg Config) error {
	if len(cfg.Exceptions) == 0 && !cfg.trustedNeeded() {
		return nil
	}
	bans, err := s.Entries(ctx, SetBlock)
	if err != nil {
		return err
	}
	var addrs []netip.Addr
	for _, e := range bans {
		if e.Source != "manual" {
			addrs = append(addrs, prefixOf(e.CIDR).Addr())
		}
	}
	lists := s.exceptionLists(ctx, cfg)
	lift := s.exceptedAddrs(cfg, lists, addrs)
	var errs []error
	for _, e := range bans {
		p := prefixOf(e.CIDR)
		if e.Source != "manual" && (lift[p.Addr()] || p.Bits() < p.Addr().BitLen() && exceptedIn(cfg, lists, p)) {
			errs = append(errs, s.DeleteEntry(ctx, SetBlock, e.ID, Caller{}))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) ExceptionNetworks(ctx context.Context) ([]netip.Prefix, error) {
	s.mu.Lock()
	cfg, _, err := s.load(ctx)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var out []netip.Prefix
	for _, e := range cfg.Exceptions {
		if !strings.HasPrefix(e, "@") {
			out = append(out, prefixOf(e))
		}
	}
	return out, nil
}
