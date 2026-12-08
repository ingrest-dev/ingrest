package firewall

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"slices"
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
		p = p.Masked()
		if slices.ContainsFunc(s.PeerAddrs(ctx), p.Contains) {
			return BanResult{Excepted: true}, nil
		}
		ip, key = p.Addr(), p.String()
	}
	s.mu.Lock()
	confirmed, pending, err := s.load(ctx)
	s.mu.Unlock()
	if err != nil {
		return BanResult{}, err
	}
	cfg := effective(confirmed, pending)
	if s.isPeer(ctx, ip) || s.excepted(ctx, cfg, []netip.Addr{ip.Unmap()})[ip.Unmap()] || key != ip.Unmap().String() && s.exceptedNet(ctx, cfg, prefixOf(key)) {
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

func (s *Service) exceptedNet(ctx context.Context, cfg Config, p netip.Prefix) bool {
	return exceptedIn(cfg, s.exceptionLists(ctx, cfg), p)
}

func (s *Service) exceptionLists(ctx context.Context, cfg Config) map[string][]netip.Prefix {
	if cfg.trustedNeeded() || slices.ContainsFunc(cfg.Exceptions, func(e string) bool { return strings.HasPrefix(e, listPrefix) }) {
		return s.listPrefixes(ctx, cfg)
	}
	return nil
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

func (s *Service) excepted(ctx context.Context, cfg Config, list []netip.Addr) map[netip.Addr]bool {
	if len(cfg.Exceptions) == 0 && !cfg.trustedNeeded() {
		return map[netip.Addr]bool{}
	}
	return s.exceptedAddrs(cfg, s.exceptionLists(ctx, cfg), list)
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
