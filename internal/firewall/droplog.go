package firewall

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/florianl/go-nflog/v2"
	"github.com/google/uuid"
	"github.com/mdlayher/netlink"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	dropLogGroup         = 4711
	dropLogSnap          = 80
	dropLogPerMinute     = 10
	dropLogPerSecond     = 200
	dropLogGatePerSecond = 2000
	dropLogMeterSize     = 16384
	dropLogMaxKeys       = 5000
	dropLogQueue         = 1024
	dropLogFlush         = 10 * time.Second
	dropLogRetry         = time.Minute
	dropLogKeep          = 14 * 24 * time.Hour
	dropLogMax           = 200000

	chainDropLog = "drop_log_"
	dropLogRate  = "drop_log_rate"
	dropLogGate  = "drop_log_gate"
	dropLogMeter = "drop_log_meter"
)

type dropTargets struct {
	chains map[string]string
	order  []dropTarget
}

type dropTarget struct{ chain, action, prefix string }

func (w *writer) verdict(action, key string) string {
	if w.drops == nil || action != "drop" && action != "reject" {
		return action
	}
	prefix := key + " " + action
	name, ok := w.drops.chains[prefix]
	if !ok {
		if w.drops.chains == nil {
			w.drops.chains = map[string]string{}
		}
		name = fmt.Sprintf("%s%d", chainDropLog, len(w.drops.order))
		w.drops.chains[prefix] = name
		w.drops.order = append(w.drops.order, dropTarget{chain: name, action: action, prefix: prefix})
	}
	return "goto " + name
}

func dropChains(w *writer, d *dropTargets) {
	if d == nil || len(d.order) == 0 {
		return
	}
	w.open("limit %s", dropLogGate)
	w.line("rate %d/second burst %d packets", dropLogGatePerSecond, 2*dropLogGatePerSecond)
	w.close()
	w.open("limit %s", dropLogRate)
	w.line("rate %d/second burst %d packets", dropLogPerSecond, 2*dropLogPerSecond)
	w.close()
	for _, fam := range []string{"4", "6"} {
		w.open("set %s%s", dropLogMeter, fam)
		w.line("type ipv%s_addr", fam)
		w.line("flags dynamic, timeout")
		w.line("timeout 1m")
		w.line("size %d", dropLogMeterSize)
		w.close()
	}
	for _, t := range d.order {
		w.open("chain %s", t.chain)
		for _, fam := range []struct{ set, match string }{{"4", "ip saddr"}, {"6", "ip6 saddr"}} {
			w.line("limit name %q add @%s%s { %s limit rate %d/minute burst %d packets } limit name %q log prefix %q group %d snaplen %d",
				dropLogGate, dropLogMeter, fam.set, fam.match, dropLogPerMinute, dropLogPerMinute, dropLogRate, t.prefix, dropLogGroup, dropLogSnap)
		}
		w.line("%s", t.action)
		w.close()
	}
}

func wantsDropLog(script string) bool {
	return strings.Contains(script, "chain "+chainDropLog)
}

type dropPacket struct {
	Key      string
	Action   string
	IP       netip.Addr
	Protocol string
	Port     uint16
}

var protocols = map[uint8]string{1: "icmp", 6: "tcp", 17: "udp", 58: "icmpv6", 132: "sctp"}

func parseDrop(prefix string, payload []byte) (dropPacket, bool) {
	key, action, ok := strings.Cut(strings.TrimRight(prefix, "\x00"), " ")
	if !ok || key == "" || action != "drop" && action != "reject" {
		return dropPacket{}, false
	}
	p := dropPacket{Key: key, Action: action}
	if len(payload) < 1 {
		return dropPacket{}, false
	}
	var proto uint8
	var l4 []byte
	switch payload[0] >> 4 {
	case 4:
		if len(payload) < 20 {
			return dropPacket{}, false
		}
		hl := int(payload[0]&0x0f) * 4
		p.IP = netip.AddrFrom4([4]byte(payload[12:16]))
		proto = payload[9]
		if hl >= 20 && len(payload) >= hl && binary.BigEndian.Uint16(payload[6:8])&0x1fff == 0 {
			l4 = payload[hl:]
		}
	case 6:
		if len(payload) < 40 {
			return dropPacket{}, false
		}
		p.IP = netip.AddrFrom16([16]byte(payload[8:24]))
		proto, l4 = ipv6Upper(payload[6], payload[40:])
	default:
		return dropPacket{}, false
	}
	p.Protocol = protocols[proto]
	if p.Protocol == "" {
		p.Protocol = fmt.Sprintf("%d", proto)
	}
	if (proto == 6 || proto == 17 || proto == 132) && len(l4) >= 4 {
		p.Port = binary.BigEndian.Uint16(l4[2:4])
	}
	return p, true
}

func ipv6Upper(next uint8, rest []byte) (uint8, []byte) {
	for range 8 {
		switch next {
		case 0, 43, 60:
			if len(rest) < 2 {
				return next, nil
			}
			n := (int(rest[1]) + 1) * 8
			if len(rest) < n {
				return rest[0], nil
			}
			next, rest = rest[0], rest[n:]
		case 44:
			if len(rest) < 8 {
				return next, nil
			}
			if binary.BigEndian.Uint16(rest[2:4])&0xfff8 != 0 {
				return rest[0], nil
			}
			next, rest = rest[0], rest[8:]
		default:
			return next, rest
		}
	}
	return next, nil
}

type dropKey struct {
	At       time.Time
	IP       netip.Addr
	Key      string
	Action   string
	Protocol string
	Port     uint16
}

type dropAgg struct {
	counts  map[dropKey]int64
	minutes map[time.Time]int
	skipped int64
}

func newDropAgg() *dropAgg {
	return &dropAgg{counts: map[dropKey]int64{}, minutes: map[time.Time]int{}}
}

func (a *dropAgg) add(at time.Time, p dropPacket) {
	k := dropKey{At: at.UTC().Truncate(time.Minute), IP: p.IP.Unmap(), Key: p.Key, Action: p.Action, Protocol: p.Protocol, Port: p.Port}
	if _, ok := a.counts[k]; !ok {
		if a.minutes[k.At] >= dropLogMaxKeys {
			a.skipped++
			return
		}
		a.minutes[k.At]++
	}
	a.counts[k]++
}

func (a *dropAgg) take(now time.Time, all bool) ([]db.InsertFirewallDropParams, int64) {
	open := now.UTC().Truncate(time.Minute)
	var out []db.InsertFirewallDropParams
	for k, n := range a.counts {
		if !all && !k.At.Before(open) {
			continue
		}
		out = append(out, db.InsertFirewallDropParams{
			NodeID: store.LocalNode, At: k.At, IP: k.IP.String(), RuleKey: k.Key, Action: k.Action,
			Protocol: k.Protocol, Port: int64(k.Port), Packets: n,
		})
		delete(a.counts, k)
	}
	for at := range a.minutes {
		if all || at.Before(open) {
			delete(a.minutes, at)
		}
	}
	slices.SortFunc(out, func(x, y db.InsertFirewallDropParams) int {
		return cmp.Or(x.At.Compare(y.At), strings.Compare(x.IP, y.IP), strings.Compare(x.RuleKey, y.RuleKey), cmp.Compare(x.Port, y.Port))
	})
	skipped := a.skipped
	a.skipped = 0
	return out, skipped
}

type dropListen func(ctx context.Context, ready func(), fn func(prefix string, payload []byte)) error

func listenNflog(ctx context.Context, ready func(), fn func(prefix string, payload []byte)) error {
	nf, err := nflog.Open(&nflog.Config{Group: dropLogGroup, Copymode: nflog.CopyPacket, Bufsize: dropLogSnap})
	if err != nil {
		return err
	}
	defer func() { _ = nf.Close() }()
	if err := nf.SetOption(netlink.NoENOBUFS, true); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	fail := make(chan error, 1)
	err = nf.RegisterWithErrorFunc(ctx, func(a nflog.Attribute) int {
		if a.Prefix != nil && a.Payload != nil {
			fn(*a.Prefix, *a.Payload)
		}
		return 0
	}, func(e error) int {
		if ctx.Err() != nil {
			return 1
		}
		if op, ok := errors.AsType[*netlink.OpError](e); ok && op.Timeout() {
			return 0
		}
		select {
		case fail <- e:
		default:
		}
		return 1
	})
	if err != nil {
		return err
	}
	ready()
	select {
	case <-ctx.Done():
		return nil
	case err := <-fail:
		return err
	}
}

func (s *Service) setDropLog(on bool) {
	if s.dropWant.Swap(on) != on {
		select {
		case s.dropWake <- struct{}{}:
		default:
		}
	}
}

func (s *Service) DropLogError() string {
	if p := s.dropErr.Load(); p != nil {
		return *p
	}
	return ""
}

func (s *Service) setDropErr(err error) {
	if err == nil {
		s.dropErr.Store(nil)
		return
	}
	msg := err.Error()
	s.dropErr.Store(&msg)
}

func (s *Service) syncDropLog(ctx context.Context) {
	want := s.dropWant.Load()
	if want == (s.dropStop != nil) {
		return
	}
	if !want {
		s.dropStop()
		s.dropStop = nil
		return
	}
	c, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.runDropLog(c)
	}()
	s.dropStop = func() {
		cancel()
		<-done
	}
}

func (s *Service) runDropLog(ctx context.Context) {
	agg := newDropAgg()
	packets := make(chan dropPacket, dropLogQueue)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.listenDrops(ctx, packets)
	}()
	flush := time.NewTicker(s.every(dropLogFlush))
	defer flush.Stop()
	for {
		select {
		case p := <-packets:
			agg.add(s.now(), p)
		case <-flush.C:
			s.saveDrops(ctx, agg, false)
		case <-ctx.Done():
			<-done
			for len(packets) > 0 {
				agg.add(s.now(), <-packets)
			}
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dropLogFlush)
			s.saveDrops(sctx, agg, true)
			cancel()
			s.setDropErr(nil)
			return
		}
	}
}

func (s *Service) listenDrops(ctx context.Context, packets chan<- dropPacket) {
	for {
		err := s.listen(ctx, func() { s.setDropErr(nil) }, func(prefix string, payload []byte) {
			if p, ok := parseDrop(prefix, payload); ok {
				select {
				case packets <- p:
				default:
				}
			}
		})
		if ctx.Err() != nil {
			return
		}
		err = cmp.Or(err, errors.New("the drop log listener stopped"))
		slog.Warn("firewall drop log", "err", err)
		s.setDropErr(err)
		t := time.NewTimer(dropLogRetry)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func (s *Service) saveDrops(ctx context.Context, agg *dropAgg, all bool) {
	rows, skipped := agg.take(s.now(), all)
	if skipped > 0 {
		slog.Warn("firewall drop log is full for this minute", "skipped", skipped)
	}
	if len(rows) == 0 {
		return
	}
	err := s.st.Tx(ctx, func(q *db.Queries) error {
		for _, r := range rows {
			r.ID = uuid.Must(uuid.NewV7()).String()
			if err := q.InsertFirewallDrop(ctx, r); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil && !errors.Is(ctx.Err(), context.Canceled) {
		slog.Error("save firewall drops", "err", err)
	}
}

func (s *Service) purgeDrops(ctx context.Context) {
	_, err := s.st.Q.PurgeFirewallDrops(ctx, s.now().Add(-dropLogKeep))
	if err == nil {
		_, err = s.st.Q.TrimFirewallDrops(ctx, dropLogMax)
	}
	if err != nil && ctx.Err() == nil {
		slog.Error("purge firewall drops", "err", err)
	}
}
