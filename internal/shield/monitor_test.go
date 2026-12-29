package shield

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/firewall"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestTailer(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "access.log")
	if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	collect := func(l []byte) { got = append(got, string(l)) }
	tl := &tailer{path: path}
	defer tl.close()
	if err := tl.poll(collect); err != nil || len(got) != 0 {
		t.Fatalf("start from end: %v %v", got, err)
	}
	appendTo := func(s string) {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(s)
		_ = f.Close()
	}
	appendTo("a\nb")
	if err := tl.poll(collect); err != nil {
		t.Fatal(err)
	}
	appendTo("c\n")
	if err := tl.poll(collect); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "a,bc" {
		t.Fatalf("lines: %v", got)
	}
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := tl.poll(collect); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := tl.poll(collect); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "a,bc,new,t" {
		t.Fatalf("after rotation and truncation: %v", got)
	}
}

func newMonitor(t *testing.T) *Monitor {
	t.Helper()
	st := storetest.Open(t)
	m := NewMonitor(st, events.NewBroker(), MonitorDeps{
		Geo: func(ip netip.Addr) (string, uint32, string) {
			if ip.Is4() {
				return "NL", 64500, "Example Net"
			}
			return "", 0, ""
		},
		Lists: func(context.Context) ([]ListEntry, error) {
			return []ListEntry{{ID: "a", Set: "allowlist", CIDR: "192.0.2.0/24", Source: "manual"}, {ID: "b", Set: "blocklist", CIDR: "203.0.113.9", Source: "shield"}}, nil
		},
	})
	now := time.Date(2026, 10, 22, 12, 10, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	m.settings = Autoban{Enabled: true, BanTTL: 3600, Window: 600, Blocks: 3, Limited: 2, Errors: 4}
	m.protected = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	return m
}

func access(ip, uri string, status int, shield string) []byte {
	return fmt.Appendf(nil, `{"time":"2026-10-22T12:05:00+00:00","remote_addr":"%s","host":"shop.example.com","method":"GET","uri":"%s","status":%d,"user_agent":"x","site":"shop","shield":"%s"}`, ip, uri, status, shield)
}

func drainBans(m *Monitor) []string {
	var out []string
	for {
		select {
		case b := <-m.bans:
			out = append(out, b.ip+" "+b.reason)
		default:
			return out
		}
	}
}

func TestMonitorAccess(t *testing.T) {
	m := newMonitor(t)
	m.handleAccess(access("198.51.100.1", "/", 200, ""))
	m.handleAccess(access("198.51.100.1", "/.env", 444, "r1:ban"))
	m.handleAccess(access("198.51.100.2", "/x", 403, "r2:block"))
	m.handleAccess(access("198.51.100.2", "/x", 403, "r2:block"))
	m.handleAccess(access("198.51.100.3", "/login", 200, "r3:limit"))
	m.handleAccess(access("198.51.100.3", "/login", 429, "r3:limit"))
	m.handleAccess(access("198.51.100.3", "/login", 429, "r3:limit"))
	m.handleAccess(access("198.51.100.4", "/x", 404, "r2:block:log"))
	m.handleAccess(access("192.0.2.5", "/.env", 444, "r1:ban"))
	m.handleAccess([]byte(`{"remote_addr":"198.51.100.9","status":404,"site":""}`))
	m.handleAccess([]byte(`garbage`))
	for i := range 4 {
		m.handleAccess(access(fmt.Sprintf("2001:db8::%x:5", i+1), "/missing", 404, ""))
	}

	bans := drainBans(m)
	want := []string{"198.51.100.1 rule r1", "198.51.100.3 rate limit", "2001:db8::/64 4 error responses"}
	if strings.Join(bans, "|") != strings.Join(want, "|") {
		t.Fatalf("bans: %v", bans)
	}
	m.handleAccess(access("198.51.100.2", "/x", 403, "r2:block"))
	if b := drainBans(m); len(b) != 1 || b[0] != "198.51.100.2 blocked requests" {
		t.Fatalf("block threshold: %v", b)
	}
	m.handleAccess(access("198.51.100.1", "/.env", 444, "r1:ban"))
	if b := drainBans(m); len(b) != 0 {
		t.Fatalf("banned twice: %v", b)
	}

	bucket := m.stats[time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)]
	if bucket == nil || bucket.requests != 15 || bucket.blocked != 6 || bucket.limited != 2 || bucket.logged != 1 {
		t.Fatalf("stats: %+v", bucket)
	}
	if m.hits[hitKey{"r3", time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)}] != 3 {
		t.Fatalf("hits: %v", m.hits)
	}
	if len(m.pending) != 9 || m.pending[0].Country != "NL" || m.pending[0].ASN != 64500 || m.pending[0].Action != "ban" {
		t.Fatalf("events: %d %+v", len(m.pending), m.pending[0])
	}

	ctx := t.Context()
	if err := m.flush(ctx); err != nil {
		t.Fatal(err)
	}
	m.handleAccess(access("198.51.100.20", "/", 200, ""))
	if err := m.flush(ctx); err != nil {
		t.Fatal(err)
	}
	o, err := m.Overview(ctx, 24)
	if err != nil {
		t.Fatal(err)
	}
	if o.Totals.Requests != 16 || o.Totals.Blocked != 6 || len(o.Buckets) != 1 || o.Banned != 1 || len(o.RuleHits) != 3 {
		t.Fatalf("overview: %+v", o)
	}
	evs, err := m.Events(ctx, shieldEventsIn{Limit: 100, Action: "limit"})
	if err != nil || len(evs) != 2 || evs[0].URI != "/login" {
		t.Fatalf("events: %v %+v", err, evs)
	}
	page, err := m.Events(ctx, shieldEventsIn{Limit: 1, Before: evs[0].ID, Action: "limit"})
	if err != nil || len(page) != 1 || page[0].ID != evs[1].ID {
		t.Fatalf("paging: %v %+v", err, page)
	}
	top, err := m.Top(ctx, 24, 10)
	if err != nil || len(top) != 2 || top[0].Key != "AS64500" || top[0].Name != "Example Net" || top[1].Key != "NL" {
		t.Fatalf("top: %v %+v", err, top)
	}
	info, err := m.IPInfo(ctx, "192.0.2.5")
	if err != nil || info.Allowlisted == nil || info.Banned != nil || len(info.Events) != 1 || info.Org != "Example Net" {
		t.Fatalf("ip info: %v %+v", err, info)
	}
	if _, err := m.IPInfo(ctx, "nope"); err == nil {
		t.Fatal("invalid ip accepted")
	}
}

func TestMonitorDisabled(t *testing.T) {
	m := newMonitor(t)
	m.settings.Enabled = false
	m.handleAccess(access("198.51.100.77", "/.env", 444, "r1:ban"))
	if b := drainBans(m); len(b) != 0 {
		t.Fatalf("ban while disabled: %v", b)
	}
	if err := m.SetAutoban(t.Context(), Autoban{BanTTL: 1, Window: 600}, true); err == nil {
		t.Fatal("short ttl accepted")
	}
	a := DefaultAutoban()
	a.Enabled = true
	if err := m.SetAutoban(t.Context(), a, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.Autoban(t.Context()); !got.Enabled {
		t.Fatalf("autoban: %+v", got)
	}
}

func TestMonitorRecordsNothingWithoutABan(t *testing.T) {
	m := newMonitor(t)
	m.deps.Ban = func(_ context.Context, list []firewall.BanInput) ([]firewall.BanResult, error) {
		return make([]firewall.BanResult, len(list)), nil
	}
	m.ban(t.Context(), banRequest{ip: "198.51.100.1", reason: "rule r1", ttl: time.Hour})
	if len(m.pending) != 0 {
		t.Fatalf("event without a ban: %+v", m.pending)
	}
}

func TestMonitorBanDeps(t *testing.T) {
	m := newMonitor(t)
	var calls []string
	m.deps.Ban = func(_ context.Context, list []firewall.BanInput) ([]firewall.BanResult, error) {
		for _, b := range list {
			calls = append(calls, fmt.Sprintf("%s %s %s", b.IP, b.TTL, b.Reason))
		}
		return nil, io.ErrUnexpectedEOF
	}
	m.ban(t.Context(), banRequest{ip: "198.51.100.1", reason: "rule r1", ttl: time.Hour})
	if len(calls) != 1 || calls[0] != "198.51.100.1 1h0m0s shield: rule r1" {
		t.Fatalf("ban calls: %v", calls)
	}
	if len(m.pending) != 1 || m.pending[0].Action != "autoban" || !strings.Contains(m.pending[0].Detail, "unexpected EOF") {
		t.Fatalf("autoban event: %+v", m.pending)
	}
}

func TestParseAccessResponseFields(t *testing.T) {
	line := `{"time":"2026-11-06T10:00:00+00:00","remote_addr":"203.0.113.5","protocol":"HTTP/2.0","scheme":"https","status":200,"bytes":1200,"upstream_addr":"","site":"s1","ctype":"text/css; charset=utf-8","enc":"gzip","cc":"max-age=31536000, immutable","gzip":"4.12","ja4":"t13d1516h2_8daaf6152771_d8a2da3f94cd"}`
	l, ok := ParseAccess([]byte(line))
	if !ok || l.JA4 != "t13d1516h2_8daaf6152771_d8a2da3f94cd" || l.Protocol != "HTTP/2.0" || l.Scheme != "https" || l.ContentType != "text/css; charset=utf-8" || l.Encoding != "gzip" || l.CacheControl != "max-age=31536000, immutable" || l.GzipRatio != "4.12" || l.Upstream != "" {
		t.Fatalf("%+v", l)
	}
	old := `{"time":"2026-11-06T10:00:00+00:00","remote_addr":"203.0.113.5","status":200,"site":"s1","upstream_addr":"unix:/run/x.sock"}`
	l, ok = ParseAccess([]byte(old))
	if !ok || l.Scheme != "" || l.ContentType != "" || l.GzipRatio != "" || l.JA4 != "" || l.Upstream != "unix:/run/x.sock" {
		t.Fatalf("old line %+v", l)
	}
}

func TestMonitorEventKeepsJA4(t *testing.T) {
	m := newMonitor(t)
	ctx := t.Context()
	fp := "t13d3013h2_1d37bd780c83_8537cf56674e"
	m.handleAccess([]byte(`{"time":"2026-10-22T12:00:00+00:00","remote_addr":"198.51.100.7","host":"shop.test","method":"GET","uri":"/x","status":403,"user_agent":"Mozilla/5.0 Chrome/158.0","site":"shop","shield":"r9:block","ja4":"` + fp + `"}`))
	m.handleAccess([]byte(`{"time":"2026-10-22T12:00:00+00:00","remote_addr":"198.51.100.8","host":"shop.test","method":"GET","uri":"/y","status":403,"site":"shop","shield":"r9:block"}`))
	if err := m.flush(ctx); err != nil {
		t.Fatal(err)
	}
	info, err := m.IPInfo(ctx, "198.51.100.7")
	if err != nil || len(info.Events) != 1 || info.Events[0].JA4 != fp || info.Events[0].TLS != "openssl" {
		t.Fatalf("ip info: %v %+v", err, info)
	}
	evs, err := m.Events(ctx, shieldEventsIn{Limit: 10, IP: "198.51.100.8"})
	if err != nil || len(evs) != 1 || evs[0].JA4 != "" || evs[0].TLS != "" {
		t.Fatalf("event without a fingerprint: %v %+v", err, evs)
	}
}

func TestTailerKeepsPaddedLinesAndDropsOnlyOverlongOnes(t *testing.T) {
	var got []string
	tl := &tailer{}
	fn := func(l []byte) { got = append(got, string(l)) }
	padded := `{"ua":"` + strings.Repeat(`\u0001`, 8<<10*3) + `"}`
	tl.consume([]byte(padded[:100]), fn)
	tl.consume([]byte(padded[100:]+"\n"), fn)
	tl.consume([]byte(strings.Repeat("x", maxLine)), fn)
	tl.consume([]byte(strings.Repeat("y", 10)), fn)
	tl.consume([]byte(`tail"}`+"\nnext\n"), fn)
	if len(got) != 2 || got[0] != padded || got[1] != "next" {
		t.Fatalf("lines: %d, first %d bytes, last %.20q", len(got), len(got[0]), got[len(got)-1])
	}
}

func TestTailerForgetsOverlongLineOnRotation(t *testing.T) {
	var got []string
	tl := &tailer{}
	fn := func(l []byte) { got = append(got, string(l)) }
	tl.consume([]byte(strings.Repeat("x", maxLine+1)), fn)
	tl.close()
	tl.consume([]byte("first\nsecond\n"), fn)
	if len(got) != 2 || got[0] != "first" {
		t.Fatalf("after rotation: %q", got)
	}
}

func TestAutobanSkipsHeaderAddresses(t *testing.T) {
	m := newMonitor(t)
	withPeer := func(ip, peer string) []byte {
		return bytes.Replace(access(ip, "/.env", 444, "r1:ban"), []byte(`"site"`), fmt.Appendf(nil, `"peer":"%s","site"`, peer), 1)
	}
	m.handleAccess(withPeer("192.0.2.77", "203.0.113.5"))
	if b := drainBans(m); len(b) != 0 {
		t.Fatalf("a site's real_ip header made the panel ban %v", b)
	}
	m.handleAccess(withPeer("198.51.100.20", "unix:"))
	m.handleAccess(withPeer("198.51.100.21", "198.51.100.21"))
	if b := drainBans(m); len(b) != 2 {
		t.Fatalf("PROXY protocol and direct peers must still be banned: %v", b)
	}
}

func TestFailedAutobanIsRetried(t *testing.T) {
	m := newMonitor(t)
	fail := true
	var calls int
	m.deps.Ban = func(_ context.Context, list []firewall.BanInput) ([]firewall.BanResult, error) {
		calls++
		if fail {
			return nil, errors.New("database is locked")
		}
		return []firewall.BanResult{{TTL: list[0].TTL, Repeat: 1}}, nil
	}
	hit := func() {
		m.handleAccess(access("198.51.100.7", "/.env", 444, "r1:ban"))
		for {
			select {
			case b := <-m.bans:
				m.ban(t.Context(), b)
				continue
			default:
			}
			return
		}
	}
	hit()
	if calls != 1 {
		t.Fatalf("first ban: %d calls", calls)
	}
	fail = false
	hit()
	if calls != 2 {
		t.Fatalf("a failed ban blocked the next attempt for the whole ban time: %d calls", calls)
	}
	hit()
	if calls != 2 {
		t.Fatalf("a banned address was banned again: %d calls", calls)
	}
}

func TestTailerReopensAtTheEndAfterAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.log")
	if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	collect := func(l []byte) { got = append(got, string(l)) }
	appendTo := func(s string) {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(s)
		_ = f.Close()
	}
	tl := &tailer{path: path}
	defer tl.close()
	steps := []struct {
		name string
		do   func()
		want string
	}{
		{"start", func() {}, ""},
		{"rotate", func() {
			if err := os.Rename(path, path+".1"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("n1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "n1"},
		{"append", func() { appendTo("n2\n") }, "n1,n2"},
		{"read error", func() { tl.close() }, "n1,n2"},
		{"append after the reopen", func() { appendTo("n3\n") }, "n1,n2,n3"},
		{"second read error", func() { tl.close() }, "n1,n2,n3"},
	}
	for _, st := range steps {
		st.do()
		if err := tl.poll(collect); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		if strings.Join(got, ",") != st.want {
			t.Fatalf("%s: lines %v, want %s", st.name, got, st.want)
		}
	}
}

func TestFailedFlushKeepsTheData(t *testing.T) {
	m := newMonitor(t)
	m.handleAccess(access("198.51.100.8", "/.env", 444, "r1:block"))
	m.handleAccess(access("198.51.100.9", "/", 200, ""))
	dead, cancel := context.WithCancel(t.Context())
	cancel()
	if err := m.flush(dead); err == nil {
		t.Fatal("flush on a cancelled context succeeded")
	}
	m.handleAccess(access("198.51.100.10", "/.env", 444, "r1:block"))
	if err := m.flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	evs, err := m.st.Q.ListShieldEvents(ctx, db.ListShieldEventsParams{NodeID: store.LocalNode, Before: "~", Lim: 100})
	if err != nil {
		t.Fatal(err)
	}
	stats, err := m.st.Q.ListShieldStats(ctx, db.ListShieldStatsParams{NodeID: store.LocalNode})
	if err != nil {
		t.Fatal(err)
	}
	var requests, blocked int64
	for _, s := range stats {
		requests += s.Requests
		blocked += s.Blocked
	}
	hits, err := m.st.Q.SumShieldRuleHits(ctx, db.SumShieldRuleHitsParams{NodeID: store.LocalNode})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || requests != 3 || blocked != 2 || len(hits) != 1 || hits[0].Hits != 2 {
		t.Fatalf("after a failed flush: %d events, %d requests, %d blocked, hits %+v", len(evs), requests, blocked, hits)
	}
}

func TestTailerReadsLateLinesOfTheRotatedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.log")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	collect := func(l []byte) { got = append(got, string(l)) }
	tl := &tailer{path: path}
	defer tl.close()
	write := func(p, s string) {
		f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(s)
		_ = f.Close()
	}
	poll := func(want string) {
		t.Helper()
		if err := tl.poll(collect); err != nil {
			t.Fatal(err)
		}
		if strings.Join(got, ",") != want {
			t.Fatalf("lines %v, want %s", got, want)
		}
	}
	poll("")
	write(path, "a\nb")
	poll("a")
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	write(path, "n1\n")
	poll("a,n1")
	write(path+".1", "c\nlate\n")
	write(path, "n2\n")
	poll("a,n1,bc,late,n2")
	poll("a,n1,bc,late,n2")
	write(path+".1", "too late\n")
	poll("a,n1,bc,late,n2")
}

func writePreviewLog(t *testing.T, m *Monitor, lines ...map[string]any) {
	t.Helper()
	m.deps.AccessLog = filepath.Join(t.TempDir(), "access.log")
	writePreviewFile(t, m, m.deps.AccessLog, lines...)
}

func writePreviewFile(t *testing.T, m *Monitor, path string, lines ...map[string]any) {
	t.Helper()
	var b strings.Builder
	for _, l := range lines {
		row := map[string]any{"time": m.now().Add(-time.Minute).Format(time.RFC3339), "remote_addr": "198.51.100.1", "host": "shop.test", "method": "GET", "uri": "/", "status": 200, "user_agent": "Mozilla/5.0", "site": "shop", "shield": ""}
		maps.Copy(row, l)
		raw, _ := json.Marshal(row)
		b.Write(append(raw, '\n'))
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPreviewHiddenFiles(t *testing.T) {
	m := newMonitor(t)
	writePreviewLog(t, m, map[string]any{"uri": "/.git/config", "hidden": "1"}, map[string]any{"uri": "/"}, map[string]any{"uri": "/a", "hidden": "0"})
	for op, want := range map[string]int64{"in": 1, "not_in": 2} {
		res, err := m.Preview(t.Context(), PreviewRequest{Hours: 1, Rule: ShieldRule{Conditions: []ShieldCondition{{Field: "file", Op: op, Values: []string{"hidden"}}}}})
		if err != nil {
			t.Fatal(err)
		}
		if res.Matched != want {
			t.Errorf("file %s hidden matched %d, want %d", op, res.Matched, want)
		}
	}
}

func TestPreviewSkipsTrustedAddresses(t *testing.T) {
	m := newMonitor(t)
	writePreviewLog(t, m, map[string]any{"remote_addr": "192.0.2.10"}, map[string]any{"remote_addr": "198.51.100.1"})
	s, _ := newService(t, site("s1", "shop"))
	s.deps.Preview = m.Preview
	if _, err := s.SetSiteMode(t.Context(), Options{Actor: "test"}, "s1", ModeOn); err != nil {
		t.Fatal(err)
	}
	res, err := s.PreviewRule(t.Context(), ShieldRule{Conditions: []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/"}}}}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if res.Matched != 1 || len(res.TopIPs) != 1 || res.TopIPs[0].Key != "198.51.100.1" {
		t.Fatalf("allowlisted address counted: %+v", res)
	}
}

func TestPreviewCountsOnlySitesShieldGuards(t *testing.T) {
	m := newMonitor(t)
	writePreviewLog(t, m, map[string]any{"site": "shop"}, map[string]any{"site": "blog"}, map[string]any{"site": "docs"})
	s, _ := newService(t, site("s1", "shop"), site("s2", "blog"), site("s3", "docs"))
	s.deps.Preview = m.Preview
	ctx := t.Context()
	rule := ShieldRule{Conditions: []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/"}}}}
	preview := func(step string, sites []string, want int64) {
		t.Helper()
		r := rule
		r.Sites = sites
		res, err := s.PreviewRule(ctx, r, 1)
		if err != nil {
			t.Fatal(err)
		}
		if res.Matched != want {
			t.Fatalf("%s: matched %d, want %d", step, res.Matched, want)
		}
	}
	preview("Shield off everywhere", nil, 0)
	for id, mode := range map[string]string{"s1": ModeOn, "s2": ModeLog} {
		if _, err := s.SetSiteMode(ctx, Options{Actor: "test"}, id, mode); err != nil {
			t.Fatal(err)
		}
	}
	preview("every site", nil, 2)
	preview("chosen sites", []string{"s2", "s3"}, 1)
	if _, err := s.SetAttack(ctx, Options{Actor: "test"}, 30); err != nil {
		t.Fatal(err)
	}
	preview("attack mode", nil, 3)
}

func TestPreviewReadsTheWindowBeforeOldLines(t *testing.T) {
	m := newMonitor(t)
	saved := previewMaxLines
	previewMaxLines = 5
	defer func() { previewMaxLines = saved }()
	var old []map[string]any
	for range 10 {
		old = append(old, map[string]any{"time": m.now().Add(-3 * time.Hour).Format(time.RFC3339)})
	}
	writePreviewLog(t, m, map[string]any{}, map[string]any{}, map[string]any{})
	writePreviewFile(t, m, m.deps.AccessLog+".1", old...)
	res, err := m.Preview(t.Context(), PreviewRequest{Hours: 1, Rule: ShieldRule{Conditions: []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Matched != 3 || res.Truncated {
		t.Fatalf("old lines used up the cap: matched %d, truncated %v", res.Matched, res.Truncated)
	}
}

func TestPreviewPathIsLikeNginxURI(t *testing.T) {
	for in, want := range map[string]string{"//admin": "/admin", "/x/../admin": "/admin", "/a/./b": "/a/b", "/a/b/": "/a/b/", "/a//b/?q=1": "/a/b/", "/wp%2Dlogin.php": "/wp-login.php", "/": "/"} {
		if got := requestPath(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestPreviewTrustedMappedPrefixes(t *testing.T) {
	req := PreviewRequest{Trusted: prefixesOf([]string{"::ffff:192.0.2.0/120", "::ffff:198.51.100.7", "2001:db8::/32"})}
	for ip, want := range map[string]bool{"192.0.2.9": true, "198.51.100.7": true, "198.51.100.8": false, "2001:db8::1": true} {
		if got := req.skips("", netip.MustParseAddr(ip)); got != want {
			t.Errorf("%s: skipped %v, want %v", ip, got, want)
		}
	}
}

func TestPreviewStopsInALongOldLog(t *testing.T) {
	m := newMonitor(t)
	saved := previewMaxRead
	previewMaxRead = 8
	defer func() { previewMaxRead = saved }()
	old := make([]map[string]any, 20)
	for i := range old {
		old[i] = map[string]any{"time": m.now().Add(-3 * time.Hour).Format(time.RFC3339)}
	}
	writePreviewLog(t, m, map[string]any{}, map[string]any{})
	writePreviewFile(t, m, m.deps.AccessLog+".1", old...)
	res, err := m.Preview(t.Context(), PreviewRequest{Hours: 1, Rule: ShieldRule{Conditions: []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Matched != 2 || !res.Truncated {
		t.Fatalf("read the whole old log: matched %d, truncated %v", res.Matched, res.Truncated)
	}
}

func TestFlushGivesUpOnABatchThatKeepsFailing(t *testing.T) {
	m := newMonitor(t)
	m.handleAccess(access("198.51.100.8", "/.env", 444, "r1:block"))
	dead, cancel := context.WithCancel(t.Context())
	cancel()
	for i := range flushTries {
		if err := m.flush(dead); err == nil {
			t.Fatalf("try %d succeeded", i)
		}
	}
	if len(m.pending) != 0 || len(m.stats) != 0 || len(m.hits) != 0 {
		t.Fatalf("a failing batch is kept forever: %d events, %d stats, %d hits", len(m.pending), len(m.stats), len(m.hits))
	}
	m.handleAccess(access("198.51.100.9", "/.env", 444, "r1:block"))
	if err := m.flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	evs, err := m.st.Q.ListShieldEvents(t.Context(), db.ListShieldEventsParams{NodeID: store.LocalNode, Before: "~", Lim: 100})
	if err != nil || len(evs) != 1 || evs[0].IP != "198.51.100.9" {
		t.Fatalf("events after giving up: %+v %v", evs, err)
	}
}

func TestTailerKeepsRotatedFileUntilTheNewOneAppears(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.log")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	tl := &tailer{path: path}
	defer tl.close()
	poll := func(want string) {
		t.Helper()
		if err := tl.poll(func(l []byte) { got = append(got, string(l)) }); err != nil {
			t.Fatal(err)
		}
		if strings.Join(got, ",") != want {
			t.Fatalf("lines %v, want %s", got, want)
		}
	}
	poll("")
	if err := os.WriteFile(path, []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	poll("a")
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	poll("a")
	w, err := os.OpenFile(path+".1", os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.WriteString("late\n")
	_ = w.Close()
	if err := os.WriteFile(path, []byte("n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	poll("a,late,n")
}

func TestPreviewSkipsOverlongLines(t *testing.T) {
	m := newMonitor(t)
	writePreviewLog(t, m, map[string]any{"uri": "/a"}, map[string]any{"uri": "/" + strings.Repeat("x", maxLine+10)}, map[string]any{"uri": "/b"})
	res, err := m.Preview(t.Context(), PreviewRequest{Hours: 1, Rule: ShieldRule{Conditions: []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Matched != 2 {
		t.Fatalf("matched %d, want 2 around an overlong line", res.Matched)
	}
}

func TestTailerReadsTheOldFileUntilTheServerReopens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.log")
	if err := os.WriteFile(path, []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	tl := &tailer{path: path, skip: true}
	defer tl.close()
	poll := func(want string) {
		t.Helper()
		if err := tl.poll(func(l []byte) { got = append(got, string(l)) }); err != nil {
			t.Fatal(err)
		}
		if strings.Join(got, ",") != want {
			t.Fatalf("lines %v, want %s", got, want)
		}
	}
	appendTo := func(p, line string) {
		t.Helper()
		w, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.WriteString(line + "\n")
		_ = w.Close()
	}
	poll("a")
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	poll("a")
	poll("a")
	appendTo(path+".1", "late1")
	poll("a,late1")
	appendTo(path+".1", "late2")
	appendTo(path, "n")
	poll("a,late1,late2,n")
	poll("a,late1,late2,n")
	if tl.prev != nil {
		t.Fatal("old file kept after the server reopened")
	}
}

func TestPreviewSeeksToTheWindowInALongLog(t *testing.T) {
	m := newMonitor(t)
	saved := previewMaxRead
	previewMaxRead = 1000
	defer func() { previewMaxRead = saved }()
	old := make([]map[string]any, 5000)
	for i := range old {
		old[i] = map[string]any{"time": m.now().Add(-3 * time.Hour).Format(time.RFC3339), "uri": "/old"}
	}
	writePreviewLog(t, m, append(old, map[string]any{"uri": "/new"}, map[string]any{"uri": "/new"})...)
	res, err := m.Preview(t.Context(), PreviewRequest{Hours: 1, Rule: ShieldRule{Conditions: []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Matched != 2 || res.Truncated {
		t.Fatalf("old lines of the current log used up the cap: matched %d, truncated %v", res.Matched, res.Truncated)
	}
}

func TestTailerDrainsTheOlderFileOnASecondRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "access.log")
	if err := os.WriteFile(path, []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	appendTo := func(p, line string) {
		t.Helper()
		w, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.WriteString(line + "\n")
		_ = w.Close()
	}
	rotate := func(to string) {
		t.Helper()
		if err := os.Rename(path, to); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	tl := &tailer{path: path, skip: true}
	defer tl.close()
	poll := func(want string) {
		t.Helper()
		err := tl.poll(func(l []byte) {
			got = append(got, string(l))
			if string(l) == "n1" {
				appendTo(filepath.Join(dir, "old"), "late")
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(got, ",") != want {
			t.Fatalf("lines %v, want %s", got, want)
		}
	}
	poll("a")
	rotate(filepath.Join(dir, "old"))
	poll("a")
	appendTo(path, "n1")
	rotate(filepath.Join(dir, "older"))
	poll("a,n1,late")
}

func TestPreviewReadsAllWhenTheClockStepsBack(t *testing.T) {
	m := newMonitor(t)
	var lines []map[string]any
	for range 3000 {
		lines = append(lines, map[string]any{"time": m.now().Add(-40 * time.Minute).Format(time.RFC3339), "uri": "/in"})
	}
	for range 3000 {
		lines = append(lines, map[string]any{"time": m.now().Add(-3 * time.Hour).Format(time.RFC3339), "uri": "/back"})
	}
	lines = append(lines, map[string]any{"uri": "/in"})
	writePreviewLog(t, m, lines...)
	res, err := m.Preview(t.Context(), PreviewRequest{Hours: 1, Rule: ShieldRule{Conditions: []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/in"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Matched != 3001 {
		t.Fatalf("lines before a clock step back were skipped: matched %d", res.Matched)
	}
}

func TestPreviewSeeksThroughBufferedWorkers(t *testing.T) {
	m := newMonitor(t)
	saved := previewMaxRead
	previewMaxRead = 30000
	defer func() { previewMaxRead = saved }()
	since := m.now().Add(-time.Hour)
	var lines []map[string]any
	want := int64(0)
	for i := range 40000 {
		at := m.now().Add(-time.Duration(40000-i) * 150 * time.Millisecond)
		if i/97%2 == 1 {
			at = at.Add(-time.Minute)
		}
		if !at.Before(since) {
			want++
		}
		lines = append(lines, map[string]any{"time": at.Format(time.RFC3339)})
	}
	writePreviewLog(t, m, lines...)
	res, err := m.Preview(t.Context(), PreviewRequest{Hours: 1, Rule: ShieldRule{Conditions: []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Matched != want || res.Truncated {
		t.Fatalf("worker buffers out of order made the preview read all: matched %d of %d, truncated %v", res.Matched, want, res.Truncated)
	}
}

func TestEventsStayUnderTheLimitBetweenPurges(t *testing.T) {
	m := newMonitor(t)
	const keep, flushes = 3000, 20
	m.maxEvents = keep
	last, most := "", 0
	for i := range flushes {
		for j := range maxPending {
			last = fmt.Sprintf("/%d/%d", i, j)
			m.record(ShieldEvent{At: m.now(), Source: SourceWeb, Action: ActionChallenge, IP: "198.51.100.7", Site: "shop", URI: last})
		}
		if err := m.flush(t.Context()); err != nil {
			t.Fatal(err)
		}
		var rows int
		if err := m.st.DB.QueryRowContext(t.Context(), "SELECT count(*) FROM shield_events").Scan(&rows); err != nil {
			t.Fatal(err)
		}
		most = max(most, rows)
	}
	if most > keep+eventsTrim {
		t.Fatalf("%d events kept of %d, want at most %d", most, flushes*maxPending, keep+eventsTrim)
	}
	var newest string
	if err := m.st.DB.QueryRowContext(t.Context(), "SELECT uri FROM shield_events ORDER BY id DESC LIMIT 1").Scan(&newest); err != nil {
		t.Fatal(err)
	}
	if newest != last {
		t.Fatalf("newest event %s, want %s", newest, last)
	}
}

func TestBlockDecisionOfABanRuleCountsToTheThreshold(t *testing.T) {
	m := newMonitor(t)
	m.settings, m.guarded = DefaultAutoban(), true
	m.settings.Enabled = true
	for i := range m.settings.Blocks {
		m.handleAccess(access("198.51.100.7", "/.env", 403, "r1:block"))
		if last := i == m.settings.Blocks-1; (len(m.bans) > 0) != last {
			t.Fatalf("request %d: %d bans", i+1, len(m.bans))
		}
	}
	m.handleAccess(access("198.51.100.8", "/.env", 444, "r1:ban"))
	if len(m.bans) != 2 {
		t.Fatalf("%d bans, want the ban rule to act at once", len(m.bans))
	}
}

func TestBansAreSentTogether(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const slow = 100 * time.Millisecond
		m := NewMonitor(nil, nil, MonitorDeps{})
		m.settings = Autoban{Enabled: true, BanTTL: 3600, Window: 600, Blocks: 1}
		var sizes []int
		var gaps []time.Duration
		var last time.Time
		seen := map[string]int{}
		m.deps.Ban = func(_ context.Context, list []firewall.BanInput) ([]firewall.BanResult, error) {
			if !last.IsZero() {
				gaps = append(gaps, time.Since(last))
			}
			sizes = append(sizes, len(list))
			out := make([]firewall.BanResult, len(list))
			for i, b := range list {
				seen[b.IP]++
				out[i] = firewall.BanResult{TTL: b.TTL, Repeat: 1}
			}
			time.Sleep(slow)
			last = time.Now()
			return out, nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			m.banLoop(ctx)
			close(done)
		}()
		hit := func(from, n int) {
			for i := range n {
				m.handleAccess(access(fmt.Sprintf("198.51.%d.%d", 100+(from+i)>>8, (from+i)&255), "/.env", 444, "r1:block"))
			}
		}
		hit(0, 1)
		synctest.Wait()
		if len(sizes) != 1 {
			t.Fatalf("the first ban waits: %v", sizes)
		}
		hit(1, 700)
		time.Sleep(time.Second)
		synctest.Wait()
		if !slices.Equal(sizes, []int{1, 700}) || len(seen) != 701 {
			t.Fatalf("batches %v, addresses %d", sizes, len(seen))
		}
		if gaps[0] != banRest*slow {
			t.Fatalf("rest %s after a batch of %s", gaps[0], slow)
		}
		cancel()
		<-done
	})
}

func TestABigBatchOfBansIsAllInTheJournal(t *testing.T) {
	for name, scope := range map[string]string{"direct": "", "behind a proxy": "s1"} {
		t.Run(name, func(t *testing.T) { bigBatch(t, scope) })
	}
}

func bigBatch(t *testing.T, scope string) {
	t.Helper()
	m := newMonitor(t)
	m.deps.Ban = func(_ context.Context, list []firewall.BanInput) ([]firewall.BanResult, error) {
		out := make([]firewall.BanResult, len(list))
		for i := range out {
			out[i] = firewall.BanResult{TTL: time.Hour, Repeat: 1}
		}
		return out, nil
	}
	m.deps.Edge = &EdgeBans{}
	list := make([]banRequest, banQueue)
	for i := range list {
		list[i] = banRequest{scope: scope, ip: fmt.Sprintf("198.51.%d.%d", 100+i>>8, i&255), reason: "rule r1", ttl: time.Hour}
		if scope != "" {
			list[i].ip = "refused"
		}
	}
	m.pending = make([]ShieldEvent, maxPending-1)
	for i := range m.pending {
		m.pending[i] = ShieldEvent{ID: NewID(), At: m.now(), Source: SourceWeb, Action: "block", IP: "192.0.2.1"}
	}
	for range 2 {
		m.ban(t.Context(), list...)
	}
	if m.dropped != 0 || len(m.pending) != 0 {
		t.Fatalf("%d events dropped, %d left", m.dropped, len(m.pending))
	}
	var n int
	if err := m.st.DB.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM shield_events WHERE action = 'autoban'").Scan(&n); err != nil || n != 2*banQueue {
		t.Fatalf("%d bans in the journal of %d: %v", n, 2*banQueue, err)
	}
}

func TestABanDuringShutdownIsInTheJournal(t *testing.T) {
	m := newMonitor(t)
	started := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	m.deps.Ban = func(ctx context.Context, list []firewall.BanInput) ([]firewall.BanResult, error) {
		close(started)
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		return []firewall.BanResult{{TTL: time.Hour, Repeat: 1}}, nil
	}
	m.bans <- banRequest{ip: "198.51.100.7", reason: "rule r1", ttl: time.Hour}
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.Run(ctx)
	}()
	<-started
	cancel()
	<-done
	var n int
	if err := m.st.DB.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM shield_events WHERE action = 'autoban'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d bans in the journal: %v", n, err)
	}
}
