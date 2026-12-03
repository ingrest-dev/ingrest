package firewall

import (
	"context"
	"encoding/binary"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func dropLogInput(dropLog bool) renderInput {
	cfg := Config{
		Enabled: true, Policy: "drop", SSHRate: 5, Containers: true, DropLog: dropLog,
		GeoBlock: []string{"XA"},
		Lists:    []IPList{{ID: "l1", Name: "bad", URL: "https://example.com/bad.txt"}},
		Rules: []Rule{
			{ID: "a", Action: "accept", Protocol: "tcp", Ports: "5432", Sources: []string{"10.0.0.0/8"}},
			{ID: "b", Action: "reject", Protocol: "any", Ports: "8000-8100"},
			{ID: "c", Action: "drop", Protocol: "tcp", Ports: "25", Sources: []string{"@country:XA", "2001:db8::/32"}},
			{ID: "d", Action: "only", Protocol: "tcp", Ports: "3306", Sources: []string{"192.0.2.0/24"}},
		},
	}
	return renderInput{
		Config:     cfg,
		Essentials: []Port{{Protocol: "tcp", Port: 22, Service: "ssh", Sources: []string{"@country:XA", "192.0.2.0/24"}}, {Protocol: "tcp", Port: 24817, Service: ServicePanel, Sources: []string{"198.51.100.0/24"}}},
		SSHPorts:   []int{22},
		Countries:  map[string][]netip.Prefix{"XA": {netip.MustParsePrefix("1.0.1.0/24"), netip.MustParsePrefix("2001:250::/35")}},
		Lists:      map[string][]netip.Prefix{"l1": {netip.MustParsePrefix("203.0.113.0/24")}},
		Protected:  []netip.Addr{netip.MustParseAddr("192.0.2.9")},
		Now:        time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
}

var (
	gotoRe      = regexp.MustCompile(`goto (drop_log_\d+)`)
	dropChainRe = regexp.MustCompile(`(?m)^    chain (drop_log_\d+) \{\n(?:        limit name "drop_log_gate" add @drop_log_meter[46] \{[^\n]*log prefix "([^"]+)"[^\n]*\n){2}        (drop|reject)\n    \}\n`)
	dropHeadRe  = regexp.MustCompile(`(?s)    limit drop_log_gate \{.*?\n    \}\n    limit drop_log_rate \{.*?\n    \}\n    set drop_log_meter4 \{.*?\n    \}\n    set drop_log_meter6 \{.*?\n    \}\n`)
)

func TestDropLogRenderKeepsVerdicts(t *testing.T) {
	off := render(dropLogInput(false))
	if strings.Contains(off, "drop_log") || strings.Contains(off, " log ") {
		t.Fatalf("drop log rendered while off:\n%s", off)
	}
	on := render(dropLogInput(true))
	actions := map[string]string{}
	prefixes := map[string]string{}
	for _, m := range dropChainRe.FindAllStringSubmatch(on, -1) {
		actions[m[1]], prefixes[m[2]] = m[3], m[1]
		if !strings.HasSuffix(m[2], " "+m[3]) {
			t.Fatalf("prefix %q does not end with its action %s", m[2], m[3])
		}
	}
	for _, want := range []string{"blocklist drop", "geo:XA drop", "list:l1 drop", "ssh_rate drop", "rule:b reject", "rule:c drop", "rule:d drop", "access:ssh drop", "access:panel drop", "policy drop"} {
		if prefixes[want] == "" {
			t.Fatalf("no drop log chain for %q in\n%s", want, on)
		}
	}
	if len(prefixes) != len(actions) {
		t.Fatalf("one chain per prefix: %v %v", prefixes, actions)
	}
	for _, m := range gotoRe.FindAllStringSubmatchIndex(on, -1) {
		name := on[m[2]:m[3]]
		if actions[name] == "" {
			t.Fatalf("goto %s has no chain", name)
		}
		if def := strings.Index(on, "chain "+name+" {"); def < 0 || def > m[0] {
			t.Fatalf("chain %s must be declared before its first use", name)
		}
	}
	if strings.Count(on, "add @ssh_meter4") != 1 || strings.Count(on, "add @ssh_meter6") != 1 {
		t.Fatalf("the SSH meter must be updated once per packet:\n%s", on)
	}
	if strings.Contains(on, "counter drop comment") || strings.Contains(on, "counter reject comment") {
		t.Fatalf("a drop rule skips the log:\n%s", on)
	}
	back := dropChainRe.ReplaceAllString(on, "")
	back = dropHeadRe.ReplaceAllString(back, "")
	back = gotoRe.ReplaceAllStringFunc(back, func(s string) string { return actions[strings.TrimPrefix(s, "goto ")] })
	if back != off {
		t.Fatalf("drop log changed more than the verdicts:\n%s", diff(off, back))
	}
}

func TestDropLogRenderNft(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root for nft -c")
	}
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("nft not installed")
	}
	script := render(dropLogInput(true))
	if out, err := (OSNFT{}).Run(t.Context(), script, "-c", "-f", "-"); err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, script)
	}
}

func ipv4Packet(src string, proto uint8, frag uint16, dport uint16) []byte {
	p := make([]byte, 28)
	p[0] = 0x45
	binary.BigEndian.PutUint16(p[6:8], frag)
	p[9] = proto
	a := netip.MustParseAddr(src).As4()
	copy(p[12:16], a[:])
	binary.BigEndian.PutUint16(p[22:24], dport)
	return p
}

func ipv6Packet(src string, next uint8, ext []byte, dport uint16) []byte {
	p := make([]byte, 40)
	p[0] = 0x60
	p[6] = next
	a := netip.MustParseAddr(src).As16()
	copy(p[8:24], a[:])
	p = append(p, ext...)
	l4 := make([]byte, 8)
	binary.BigEndian.PutUint16(l4[2:4], dport)
	return append(p, l4...)
}

func TestParseDrop(t *testing.T) {
	hop := []byte{17, 0, 0, 0, 0, 0, 0, 0}
	cases := []struct {
		name    string
		prefix  string
		payload []byte
		want    dropPacket
		ok      bool
	}{
		{"tcp", "geo:XA drop", ipv4Packet("1.0.1.5", 6, 0, 22), dropPacket{Key: "geo:XA", Action: "drop", IP: netip.MustParseAddr("1.0.1.5"), Protocol: "tcp", Port: 22}, true},
		{"nul prefix", "panel drop\x00", ipv4Packet("1.0.1.5", 17, 0, 53), dropPacket{Key: "panel", Action: "drop", IP: netip.MustParseAddr("1.0.1.5"), Protocol: "udp", Port: 53}, true},
		{"fragment", "policy drop", ipv4Packet("1.0.1.5", 6, 100, 22), dropPacket{Key: "policy", Action: "drop", IP: netip.MustParseAddr("1.0.1.5"), Protocol: "tcp"}, true},
		{"icmp", "policy drop", ipv4Packet("1.0.1.5", 1, 0, 0), dropPacket{Key: "policy", Action: "drop", IP: netip.MustParseAddr("1.0.1.5"), Protocol: "icmp"}, true},
		{"v6 hop", "rule:b reject", ipv6Packet("2001:db8::1", 0, hop, 8080), dropPacket{Key: "rule:b", Action: "reject", IP: netip.MustParseAddr("2001:db8::1"), Protocol: "udp", Port: 8080}, true},
		{"v6 tcp", "blocklist drop", ipv6Packet("2001:db8::2", 6, nil, 443), dropPacket{Key: "blocklist", Action: "drop", IP: netip.MustParseAddr("2001:db8::2"), Protocol: "tcp", Port: 443}, true},
		{"cut", "policy drop", ipv6Packet("2001:db8::2", 0, hop, 443)[:44], dropPacket{Key: "policy", Action: "drop", IP: netip.MustParseAddr("2001:db8::2"), Protocol: "udp"}, true},
		{"foreign prefix", "something else", ipv4Packet("1.0.1.5", 6, 0, 22), dropPacket{}, false},
		{"no action", "policy", ipv4Packet("1.0.1.5", 6, 0, 22), dropPacket{}, false},
		{"short", "policy drop", []byte{0x45, 0}, dropPacket{}, false},
		{"empty", "policy drop", nil, dropPacket{}, false},
	}
	for _, c := range cases {
		got, ok := parseDrop(c.prefix, c.payload)
		if ok != c.ok || got != c.want {
			t.Errorf("%s: got %+v %v, want %+v %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestDropAgg(t *testing.T) {
	a := newDropAgg()
	t0 := time.Date(2026, 1, 1, 10, 0, 30, 0, time.UTC)
	p := dropPacket{Key: "geo:XA", Action: "drop", IP: netip.MustParseAddr("::ffff:1.0.1.5"), Protocol: "tcp", Port: 22}
	a.add(t0, p)
	a.add(t0.Add(10*time.Second), p)
	a.add(t0.Add(40*time.Second), p)
	if rows, _ := a.take(t0.Add(20*time.Second), false); len(rows) != 0 {
		t.Fatalf("an open minute was taken: %+v", rows)
	}
	rows, skipped := a.take(t0.Add(40*time.Second), false)
	if len(rows) != 1 || rows[0].Packets != 2 || rows[0].IP != "1.0.1.5" || !rows[0].At.Equal(t0.Truncate(time.Minute)) || rows[0].NodeID != store.LocalNode || skipped != 0 {
		t.Fatalf("closed minute: %+v %d", rows, skipped)
	}
	if rows, _ := a.take(t0.Add(40*time.Second), false); len(rows) != 0 {
		t.Fatalf("taken twice: %+v", rows)
	}
	if rows, _ := a.take(t0.Add(40*time.Second), true); len(rows) != 1 || rows[0].Packets != 1 {
		t.Fatalf("all: %+v", rows)
	}
	t1 := t0.Add(time.Hour)
	for i := range dropLogMaxKeys + 3 {
		q := p
		q.Port = uint16(i)
		a.add(t1, q)
	}
	a.add(t1, p)
	rows, skipped = a.take(t1.Add(time.Minute), false)
	if len(rows) != dropLogMaxKeys || skipped != 3 {
		t.Fatalf("cap: %d rows, %d skipped", len(rows), skipped)
	}
	if _, skipped := a.take(t1.Add(time.Minute), false); skipped != 0 {
		t.Fatal("skipped count kept after it was reported")
	}
}

type fakeListen struct {
	mu      sync.Mutex
	active  int
	starts  int
	fail    error
	packets [][2]any
}

func (f *fakeListen) listen(ctx context.Context, ready func(), fn func(prefix string, payload []byte)) error {
	f.mu.Lock()
	f.starts++
	if f.fail != nil {
		err := f.fail
		f.mu.Unlock()
		return err
	}
	f.active++
	pk := f.packets
	f.mu.Unlock()
	ready()
	for _, p := range pk {
		fn(p[0].(string), p[1].([]byte))
	}
	<-ctx.Done()
	f.mu.Lock()
	f.active--
	f.mu.Unlock()
	return nil
}

func (f *fakeListen) running() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for range 200 {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestDropLogFollowsLoadedRules(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	fl := &fakeListen{packets: [][2]any{
		{"geo:XA drop", ipv4Packet("1.0.1.5", 6, 0, 22)},
		{"geo:XA drop", ipv4Packet("1.0.1.5", 6, 0, 22)},
		{"rule:x reject", ipv6Packet("2001:db8::1", 17, nil, 53)},
		{"foreign", ipv4Packet("1.0.1.6", 6, 0, 22)},
	}}
	s.listen = fl.listen
	ctx := t.Context()
	t.Cleanup(func() {
		if s.dropStop != nil {
			s.dropStop()
		}
	})
	step := func(name string, want bool) {
		t.Helper()
		s.syncDropLog(ctx)
		if want {
			waitFor(t, name+": listener on", func() bool { return fl.running() == 1 })
		} else if fl.running() != 0 || s.dropStop != nil {
			t.Fatalf("%s: listener still running", name)
		}
		if got := wantsDropLog(nft.script()); got != want {
			t.Fatalf("%s: loaded rules have drop log %v", name, got)
		}
	}
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Policy = "drop"
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	step("enabled without drop log", false)

	cfg.DropLog = true
	if _, err := s.Apply(ctx, cfg, true); err != nil {
		t.Fatal(err)
	}
	step("dry run", false)

	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	step("pending drop log", true)
	if err := s.Revert(ctx); err != nil {
		t.Fatal(err)
	}
	step("reverted", false)

	rows, err := s.st.Q.ListFirewallDropsBetween(ctx, db.ListFirewallDropsBetweenParams{NodeID: store.LocalNode, FromAt: time.Time{}, ToAt: time.Now().Add(time.Hour), Lim: 10})
	if err != nil || len(rows) != 2 {
		t.Fatalf("drops saved on stop: %v %+v", err, rows)
	}
	for _, r := range rows {
		ok := r.IP == "1.0.1.5" && r.RuleKey == "geo:XA" && r.Action == "drop" && r.Protocol == "tcp" && r.Port == 22 && r.Packets == 2 ||
			r.IP == "2001:db8::1" && r.RuleKey == "rule:x" && r.Action == "reject" && r.Protocol == "udp" && r.Port == 53 && r.Packets == 1
		if !ok {
			t.Fatalf("row %+v", r)
		}
	}

	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, Caller{}); err != nil {
		t.Fatal(err)
	}
	step("confirmed", true)

	off := cfg
	off.DropLog = false
	if _, err := s.Apply(ctx, off, false); err != nil {
		t.Fatal(err)
	}
	step("pending off", false)
	s.mu.Lock()
	s.timer.Stop()
	s.mu.Unlock()
	s.now = func() time.Time { return time.Now().Add(time.Hour) }
	if err := s.expire(ctx); err != nil {
		t.Fatal(err)
	}
	s.now = time.Now
	step("expired back on", true)

	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	step("refresh keeps it", true)

	disabled := cfg
	disabled.Enabled = false
	if _, err := s.Apply(ctx, disabled, false); err != nil {
		t.Fatal(err)
	}
	step("firewall off", false)
	if err := s.Confirm(ctx, Caller{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	step("restart with the firewall off", false)
	if st, _ := s.State(ctx); st.DropLogErr != "" {
		t.Fatalf("error without a drop log: %q", st.DropLogErr)
	}
}

func TestDropLogListenError(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	fl := &fakeListen{fail: errors.New("bind group 4711: device or resource busy")}
	s.listen = fl.listen
	ctx := t.Context()
	t.Cleanup(func() {
		if s.dropStop != nil {
			s.dropStop()
		}
	})
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.DropLog = true
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	s.syncDropLog(ctx)
	waitFor(t, "the error in the state", func() bool {
		st, err := s.State(ctx)
		return err == nil && strings.Contains(st.DropLogErr, "busy")
	})
	if err := s.Revert(ctx); err != nil {
		t.Fatal(err)
	}
	s.syncDropLog(ctx)
	if st, _ := s.State(ctx); st.DropLogErr != "" {
		t.Fatalf("error kept after the drop log went off: %q", st.DropLogErr)
	}
}

func TestPurgeDrops(t *testing.T) {
	s := newService(t, &fakeNFT{})
	ctx := t.Context()
	now := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	for i, at := range []time.Time{now.Add(-dropLogKeep - time.Minute), now.Add(-time.Hour)} {
		if err := s.st.Q.InsertFirewallDrop(ctx, db.InsertFirewallDropParams{ID: string(rune('a' + i)), NodeID: store.LocalNode, At: at, IP: "1.0.1.5", RuleKey: "policy", Action: "drop", Packets: 1}); err != nil {
			t.Fatal(err)
		}
	}
	s.purgeDrops(ctx)
	rows, err := s.st.Q.ListFirewallDropsBetween(ctx, db.ListFirewallDropsBetweenParams{NodeID: store.LocalNode, FromAt: time.Time{}, ToAt: now, Lim: 10})
	if err != nil || len(rows) != 1 || rows[0].ID != "b" {
		t.Fatalf("%v %+v", err, rows)
	}
}

func TestDropLogErrorClearsOnlyWhenBound(t *testing.T) {
	s := newService(t, &fakeNFT{})
	entered := make(chan struct{})
	bind := make(chan struct{})
	bound := make(chan struct{})
	s.listen = func(ctx context.Context, ready func(), _ func(string, []byte)) error {
		close(entered)
		<-bind
		ready()
		close(bound)
		<-ctx.Done()
		return nil
	}
	s.setDropErr(errors.New("bind group 4711: busy"))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.runDropLog(ctx)
	}()
	<-entered
	if s.DropLogError() == "" {
		t.Fatal("the error was cleared before the group was bound")
	}
	close(bind)
	<-bound
	if s.DropLogError() != "" {
		t.Fatalf("error kept after binding: %q", s.DropLogError())
	}
	cancel()
	<-done
}
