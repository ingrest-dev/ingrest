package shield

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/firewall"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type edgeRig struct {
	m      *Monitor
	e      *EdgeBans
	file   string
	now    time.Time
	fwBans []string
	scopes map[string]string
	exempt []netip.Prefix
	skip   firewall.BanExceptions
}

type edgeTB interface {
	Fatal(args ...any)
	Fatalf(format string, args ...any)
}

func newEdgeRig(dir string, st *store.Store) *edgeRig {
	r := &edgeRig{now: time.Date(2026, 12, 8, 1, 30, 0, 0, time.UTC)}
	r.file = filepath.Join(dir, "bans", "bans.json")
	r.scopes = map[string]string{"landing": "cf", "docs": "cf", "intranet": "lan"}
	scopes := func(context.Context) (map[string]string, error) { return maps.Clone(r.scopes), nil }
	r.e = NewEdgeBans(EdgeDeps{
		Store: st, File: r.file, Scopes: scopes,
		Exempt: func(_ context.Context, targets []netip.Prefix) ([]bool, error) {
			out := make([]bool, len(targets))
			for i, p := range targets {
				out[i] = slices.ContainsFunc(r.exempt, p.Overlaps)
			}
			return out, nil
		},
		Exceptions: func(context.Context) (firewall.BanExceptions, error) { return r.skip, nil },
	})
	r.e.gap = 0
	r.e.now = func() time.Time { return r.now }
	r.m = NewMonitor(st, events.NewBroker(), MonitorDeps{
		Scopes: scopes,
		Edge:   r.e,
		Ban: func(_ context.Context, list []firewall.BanInput) ([]firewall.BanResult, error) {
			var out []firewall.BanResult
			for _, b := range list {
				r.fwBans = append(r.fwBans, b.IP)
				out = append(out, firewall.BanResult{TTL: b.TTL, Repeat: 1})
			}
			return out, nil
		},
	})
	r.m.now = func() time.Time { return r.now }
	r.m.settings = Autoban{Enabled: true, BanTTL: 3600, Window: 600, Blocks: 3, Limited: 2, Errors: 4, Escalate: true}
	r.m.RefreshScopes(context.Background())
	r.m.syncEdge(context.Background())
	return r
}

func proxied(site, ip, peer string, status int, decision string) []byte {
	return fmt.Appendf(nil, `{"time":"2026-12-08T01:30:00+00:00","remote_addr":"%s","peer":"%s","host":"x","method":"GET","uri":"/.env","status":%d,"user_agent":"x","site":"%s","shield":"%s"}`, ip, peer, status, site, decision)
}

func (r *edgeRig) hit(line []byte) {
	r.m.handleAccess(line)
	r.drain()
}

func (r *edgeRig) drain() {
	for {
		select {
		case b := <-r.m.bans:
			r.m.ban(context.Background(), b)
		default:
			return
		}
	}
}

func (r *edgeRig) snapshot(t edgeTB) edgeSnapshot {
	var s edgeSnapshot
	data, err := os.ReadFile(r.file)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func (r *edgeRig) active(t edgeTB) []db.EdgeBan {
	rows, err := r.e.st.Q.ListActiveEdgeBans(context.Background(), db.ListActiveEdgeBansParams{NodeID: store.LocalNode, ExpiresAt: r.now})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func (r *edgeRig) check(t edgeTB, step string) {
	snap := r.snapshot(t)
	want := map[string]int64{}
	for _, b := range r.active(t) {
		key, err := edgeKey(b.Scope, b.Cidr)
		if err != nil {
			t.Fatalf("%s: stored ban %s: %v", step, b.Cidr, err)
		}
		want[key] = b.ExpiresAt.Unix()
		if r.m.scopes["landing"] != "cf" {
			t.Fatalf("%s: scopes %v", step, r.m.scopes)
		}
	}
	if !maps.Equal(snap.Bans, want) {
		t.Fatalf("%s: snapshot %v, active bans %v", step, snap.Bans, want)
	}
	if !slices.Equal(snap.Keep, edgeKeepList(slices.Concat(r.m.protected, r.skip.Nets))) {
		t.Fatalf("%s: protected addresses %v and exceptions %v, snapshot keeps %v", step, r.m.protected, r.skip.Nets, snap.Keep)
	}
	if !slices.Equal(snap.Countries, slices.Sorted(slices.Values(r.skip.Countries))) || !slices.Equal(snap.ASNs, slices.Sorted(slices.Values(r.skip.ASNs))) {
		t.Fatalf("%s: excepted countries %v and ASNs %v, snapshot %v %v", step, r.skip.Countries, r.skip.ASNs, snap.Countries, snap.ASNs)
	}
	live := map[string]bool{}
	for _, scope := range r.scopes {
		live[scope] = true
	}
	for _, k := range snap.Clear {
		if _, ok := want[k]; ok {
			t.Fatalf("%s: %s is both banned and cleared", step, k)
		}
	}
	for _, b := range r.active(t) {
		p, _ := parseBanTarget(b.Cidr)
		if slices.ContainsFunc(r.m.protected, p.Overlaps) {
			t.Fatalf("%s: protected %s keeps an edge ban", step, b.Cidr)
		}
		if slices.ContainsFunc(r.exempt, p.Overlaps) {
			t.Fatalf("%s: firewall exception %s keeps an edge ban", step, b.Cidr)
		}
		if !live[b.Scope] {
			t.Fatalf("%s: ban %s outlived its trust source %s", step, b.Cidr, b.Scope)
		}
	}
	if snap.On != r.m.settings.Enabled {
		t.Fatalf("%s: snapshot on=%v, autoban %v", step, snap.On, r.m.settings.Enabled)
	}
	for key, until := range r.m.banned {
		scope, cidr, edge := strings.Cut(key, "|")
		if !edge || !until.After(r.now) {
			continue
		}
		k, _ := edgeKey(scope, cidr)
		_, ok := want[k]
		if p, err := parseBanTarget(cidr); err == nil && !ok {
			if net, wide := edgeNet(p); wide {
				nk, _ := edgeKey(scope, net.String())
				_, ok = want[nk]
			}
		}
		if !ok && until.Sub(r.now) > time.Minute {
			t.Fatalf("%s: monitor holds %s as banned without an active edge ban", step, key)
		}
	}
}

func TestEdgeBanForProxiedAddresses(t *testing.T) {
	r := newEdgeRig(t.TempDir(), storetest.Open(t))
	ctx := t.Context()
	r.check(t, "start")

	r.hit(proxied("landing", "34.38.127.224", "162.158.1.2", 444, "r1:ban"))
	if len(r.fwBans) != 0 {
		t.Fatalf("a header address went to the firewall: %v", r.fwBans)
	}
	snap := r.snapshot(t)
	if _, ok := snap.Bans["cf|22267fe0"]; !ok {
		t.Fatalf("no edge ban for the proxied scanner: %v", snap.Bans)
	}
	if _, ok := snap.Bans["lan|22267fe0"]; ok {
		t.Fatalf("a ban learned behind one proxy leaked to another trust source: %v", snap.Bans)
	}
	r.check(t, "rule ban")

	r.hit(proxied("landing", "2001:db8:1:2:aaaa::1", "162.158.1.2", 444, "r1:ban"))
	if _, ok := r.snapshot(t).Bans["cf|20010db800010002"]; !ok {
		t.Fatalf("IPv6 must be banned by /64: %v", r.snapshot(t).Bans)
	}
	r.check(t, "ipv6")

	for range 3 {
		r.hit(proxied("intranet", "203.0.113.77", "10.0.0.1", 403, "r2:block"))
	}
	if _, ok := r.snapshot(t).Bans["lan|cb00714d"]; !ok || len(r.fwBans) != 0 {
		t.Fatalf("threshold ban behind a custom proxy: %v fw %v", r.snapshot(t).Bans, r.fwBans)
	}
	r.check(t, "blocks threshold")

	r.hit(proxied("shop", "198.51.100.9", "198.51.100.9", 444, "r1:ban"))
	if !slices.Equal(r.fwBans, []string{"198.51.100.9"}) {
		t.Fatalf("a direct address must go to the firewall: %v", r.fwBans)
	}
	r.hit(proxied("shop", "198.51.100.10", "203.0.113.5", 444, "r1:ban"))
	if len(r.fwBans) != 1 {
		t.Fatalf("a header address on a site without real IP settings was banned: %v", r.fwBans)
	}
	r.check(t, "direct")

	before := len(r.m.pending)
	for _, status := range []int{403, 403, 403, 444, 444} {
		r.hit(proxied("landing", "34.38.127.224", "162.158.1.2", status, "edge:ban"))
	}
	if len(r.m.pending) != before || r.m.hits[hitKey{edgeRule, r.now.Truncate(hitsBucket)}] != 0 {
		t.Fatalf("requests refused by an edge ban must not flood events or rule hits: %d -> %d", before, len(r.m.pending))
	}

	list, err := r.e.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var scanner ShieldEdgeBan
	for _, b := range list {
		if b.CIDR == "34.38.127.224" {
			scanner = b
		}
	}
	if scanner.ID == "" || !slices.Equal(scanner.Sites, []string{"docs", "landing"}) || scanner.Count != 1 {
		t.Fatalf("listed ban: %+v", scanner)
	}
	if err := r.e.Unban(ctx, scanner.ID); err != nil {
		t.Fatal(err)
	}
	snap = r.snapshot(t)
	if _, ok := snap.Bans["cf|22267fe0"]; ok || !slices.Contains(snap.Clear, "cf|22267fe0") {
		t.Fatalf("unban must leave the snapshot and clear holds: %+v", snap)
	}
	r.check(t, "unban")

	r.hit(proxied("landing", "34.38.127.224", "162.158.1.2", 444, "r1:ban"))
	list, _ = r.e.List(ctx)
	i := slices.IndexFunc(list, func(b ShieldEdgeBan) bool { return b.CIDR == "34.38.127.224" })
	if i < 0 || list[i].Count != 2 || !list[i].ExpiresAt.Equal(r.now.Add(2*time.Hour)) {
		t.Fatalf("ban right after an unban must apply at once and escalate: %+v", list)
	}
	r.check(t, "ban after unban")

	r.now = r.now.Add(3 * time.Hour)
	r.m.housekeeping(ctx)
	if snap := r.snapshot(t); len(snap.Bans) != 0 || len(snap.Clear) != 0 {
		t.Fatalf("expired bans stay in the snapshot: %+v", snap)
	}
	r.check(t, "expired")

	if err := r.m.SetAutoban(ctx, Autoban{BanTTL: 3600, Window: 600, Blocks: 3, Limited: 2, Errors: 4}, true); err != nil {
		t.Fatal(err)
	}
	if r.snapshot(t).On {
		t.Fatal("autoban off must stop instant holds in the edge")
	}
	r.check(t, "autoban off")
}

func (r *edgeRig) waf(site, ip, peer string) {
	id := site + ":1"
	if peer != "" {
		id += ":" + peer
	}
	line := fmt.Appendf(nil, `{"transaction":{"client_ip":"%s","time_stamp":"Tue Dec  8 01:30:00 2026","unique_id":"%s","request":{"method":"GET","uri":"/x","headers":{}},"response":{"http_code":403},"messages":[{"message":"m","details":{"ruleId":"930100"}}]}}`, ip, id)
	for range 3 {
		r.m.handleWAF(line)
		r.drain()
	}
}

func TestOldWAFIDsWaitForSiteScopes(t *testing.T) {
	r := newEdgeRig(t.TempDir(), storetest.Open(t))
	scopes := r.m.deps.Scopes
	r.m.deps.Scopes = func(context.Context) (map[string]string, error) { return nil, errors.New("sites unavailable") }
	r.m.scopes, r.m.scoped = nil, false
	r.m.RefreshScopes(t.Context())
	r.waf("landing", "198.51.100.1", "")
	if len(r.fwBans) != 0 || len(r.snapshot(t).Bans) != 0 {
		t.Fatalf("an old transaction id before the site scopes load must ban nothing: %v fw %v", r.snapshot(t).Bans, r.fwBans)
	}
	r.m.deps.Scopes = scopes
	r.m.RefreshScopes(t.Context())
	r.waf("shop", "203.0.113.50", "")
	if !slices.Equal(r.fwBans, []string{"203.0.113.50"}) {
		t.Fatalf("an old transaction id on a direct site bans in the firewall once the scopes load: %v", r.fwBans)
	}
	r.waf("landing", "198.51.100.1", "")
	if _, ok := r.snapshot(t).Bans["cf|c6336401"]; !ok || len(r.fwBans) != 1 {
		t.Fatalf("an old transaction id on a proxied site bans in its scope: %v fw %v", r.snapshot(t).Bans, r.fwBans)
	}
	r.check(t, "old ids")
}

func TestEdgeBanWAFAndLimit(t *testing.T) {
	r := newEdgeRig(t.TempDir(), storetest.Open(t))
	waf := func(site, ip, peer string) { r.waf(site, ip, peer) }
	waf("landing", "34.38.127.224", "162.158.1.2")
	if _, ok := r.snapshot(t).Bans["cf|22267fe0"]; !ok || len(r.fwBans) != 0 {
		t.Fatalf("WAF blocks on a proxied site must ban in the edge: %v fw %v", r.snapshot(t).Bans, r.fwBans)
	}
	r.check(t, "waf")

	waf("landing", "203.0.113.40", "203.0.113.40")
	if _, ok := r.snapshot(t).Bans["cf|cb007128"]; ok || !slices.Equal(r.fwBans, []string{"203.0.113.40"}) {
		t.Fatalf("a client that skipped the proxy must go to the firewall: %v fw %v", r.snapshot(t).Bans, r.fwBans)
	}
	waf("shop", "203.0.113.41", "198.51.100.1")
	if len(r.fwBans) != 1 {
		t.Fatalf("a header address on a site without real IP settings was banned: %v", r.fwBans)
	}
	waf("landing", "2001:db8:9::1", "2001:db8:ff::2")
	if _, ok := r.snapshot(t).Bans["cf|20010db800090000"]; !ok {
		t.Fatalf("IPv6 proxy address in the transaction id: %v", r.snapshot(t).Bans)
	}
	waf("docs", "34.38.127.230", "")
	if _, ok := r.snapshot(t).Bans["cf|22267fe6"]; !ok {
		t.Fatalf("an old transaction id without the peer keeps the site scope: %v", r.snapshot(t).Bans)
	}
	r.scopes["legacy"] = "-"
	r.m.RefreshScopes(t.Context())
	waf("legacy", "203.0.113.42", "")
	if len(r.fwBans) != 1 || len(r.snapshot(t).Bans) != 3 {
		t.Fatalf("an old transaction id on a proxied site without a ban scope must ban nothing: %v fw %v", r.snapshot(t).Bans, r.fwBans)
	}
	waf("legacy", "203.0.113.43", "203.0.113.43")
	if !slices.Equal(r.fwBans, []string{"203.0.113.40", "203.0.113.43"}) {
		t.Fatalf("a direct client of a proxied site without a ban scope goes to the firewall: %v", r.fwBans)
	}
	r.check(t, "waf direct")

	full := len(r.active(t))
	r.e.max = full
	first, err := r.e.st.Q.FirstExpiringEdgeBan(t.Context(), db.FirstExpiringEdgeBanParams{NodeID: store.LocalNode, ExpiresAt: r.now})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		r.now = r.now.Add(time.Second)
		ip := fmt.Sprintf("192.0.2.%d", 100+i)
		r.hit(proxied("landing", ip, "162.158.1.2", 444, "r1:ban"))
		rows := r.active(t)
		if len(rows) != full || !slices.ContainsFunc(rows, func(b db.EdgeBan) bool { return b.Cidr == ip }) {
			t.Fatalf("flood %d: a full edge list must take the new ban in place of the first expiring one: %v", i, rows)
		}
		r.check(t, "flood")
	}
	key, _ := edgeKey(first.Scope, first.Cidr)
	if !slices.Contains(r.snapshot(t).Clear, key) {
		t.Fatalf("the evicted ban %s must be cleared in the edge: %v", key, r.snapshot(t).Clear)
	}
	if _, ok := r.m.banned[first.Scope+"|"+first.Cidr]; ok {
		t.Fatal("an evicted ban must be forgotten by the monitor")
	}
}

func TestEdgeBanSnapshotFile(t *testing.T) {
	r := newEdgeRig(t.TempDir(), storetest.Open(t))
	if err := os.Remove(r.file); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Dir(r.file)); err != nil {
		t.Fatal(err)
	}
	r.m.housekeeping(t.Context())
	fi, err := os.Stat(filepath.Dir(r.file))
	if err != nil || fi.Mode().Perm() != 0o750 {
		t.Fatalf("bans dir after a reboot: %v %v", fi, err)
	}
	data, err := os.ReadFile(r.file)
	if err != nil || !bytes.Contains(data, []byte(`"on":true`)) {
		t.Fatalf("snapshot after a reboot: %s %v", data, err)
	}
}

func TestEdgeKeyMatchesLua(t *testing.T) {
	for _, tc := range []struct{ scope, ip, want string }{
		{"cf", "34.38.127.224", "cf|22267fe0"},
		{"cf", "2001:db8:1:2::/64", "cf|20010db800010002"},
		{"cf", "2001:db8:1:2:ffff::9", "cf|20010db800010002"},
		{"cf", "2001:db8:1::/48", "cf|20010db80001"},
	} {
		got, err := edgeKey(tc.scope, tc.ip)
		if err != nil || got != tc.want {
			t.Errorf("edgeKey(%s, %s) = %s, %v; want %s", tc.scope, tc.ip, got, err, tc.want)
		}
	}
	if _, err := edgeKey("cf", "2001:db8::/56"); err == nil {
		t.Error("only IPv6 /64 and /48 prefixes are ban targets")
	}
}

func TestEdgeBanRandomEdits(t *testing.T) {
	st := storetest.Open(t)
	dir, run := t.TempDir(), 0
	rapid.Check(t, func(rt *rapid.T) {
		if _, err := st.DB.ExecContext(context.Background(), "DELETE FROM edge_bans"); err != nil {
			rt.Fatal(err)
		}
		run++
		r := newEdgeRig(filepath.Join(dir, fmt.Sprint(run)), st)
		sites := []string{"landing", "docs", "intranet", "shop"}
		ips := []string{"34.38.127.224", "34.38.127.225", "2001:db8:1:2::7", "2001:db8:1:2::8", "10.1.2.3"}
		rt.Repeat(map[string]func(*rapid.T){
			"ban": func(t *rapid.T) {
				site := rapid.SampledFrom(sites).Draw(t, "site")
				ip := rapid.SampledFrom(ips).Draw(t, "ip")
				peer := rapid.SampledFrom([]string{"162.158.1.2", ip, "unix:"}).Draw(t, "peer")
				r.hit(proxied(site, ip, peer, rapid.SampledFrom([]int{403, 444}).Draw(t, "status"), rapid.SampledFrom([]string{"r1:ban", "edge:ban"}).Draw(t, "decision")))
			},
			"unban": func(t *rapid.T) {
				rows := r.active(t)
				if len(rows) == 0 {
					t.Skip("nothing banned")
				}
				b := rapid.SampledFrom(rows).Draw(t, "ban")
				if err := r.e.Unban(context.Background(), b.ID); err != nil {
					t.Fatal(err)
				}
			},
			"time": func(t *rapid.T) {
				r.now = r.now.Add(time.Duration(rapid.IntRange(1, 180).Draw(t, "minutes")) * time.Minute)
				r.m.housekeeping(context.Background())
			},
			"allow": func(t *rapid.T) {
				nets := rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"34.38.127.224/32", "34.38.0.0/16", "::ffff:34.38.127.225/128", "2001:db8:1:2::8/128", "10.0.0.0/8"}), 0, 2, rapid.ID).Draw(t, "nets")
				var p []netip.Prefix
				for _, n := range nets {
					p = append(p, netip.MustParsePrefix(n))
				}
				r.m.deps.Protected = func(context.Context) ([]netip.Prefix, error) { return p, nil }
				r.m.RefreshProtected(context.Background())
			},
			"except": func(t *rapid.T) {
				nets := rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"34.38.127.225/32", "2001:db8:1::/48", "10.1.0.0/16"}), 0, 2, rapid.ID).Draw(t, "nets")
				r.exempt = nil
				for _, n := range nets {
					r.exempt = append(r.exempt, netip.MustParsePrefix(n))
				}
				r.skip = firewall.BanExceptions{Nets: r.exempt, Countries: rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"XA", "XB"}), 0, 2, rapid.ID).Draw(t, "cc")}
				if err := r.m.LiftExempt(context.Background()); err != nil {
					t.Fatal(err)
				}
				r.m.RefreshProtected(context.Background())
			},
			"trust": func(t *rapid.T) {
				r.scopes = map[string]string{"landing": "cf", "docs": rapid.SampledFrom([]string{"cf", "cf2"}).Draw(t, "docs")}
				if rapid.Bool().Draw(t, "lan") {
					r.scopes["intranet"] = "lan"
				}
				r.m.housekeeping(context.Background())
			},
			"autoban": func(t *rapid.T) {
				a := r.m.settings
				a.Enabled = rapid.Bool().Draw(t, "on")
				if err := r.m.SetAutoban(context.Background(), a, true); err != nil {
					t.Fatal(err)
				}
			},
			"": func(t *rapid.T) { r.check(t, "step") },
		})
	})
}

func TestEdgeKeepList(t *testing.T) {
	got := edgeKeepList([]netip.Prefix{
		netip.MustParsePrefix("10.1.0.0/16"),
		netip.MustParsePrefix("::ffff:192.0.2.1/128"),
		netip.MustParsePrefix("2001:db8:1::5/48"),
		netip.MustParsePrefix("10.1.9.9/16"),
		{},
	})
	want := []edgeKeep{
		{"00000000", 32},
		{"00000000000000000000000000000000", 128},
		{"00000000000000000000000000000001", 128},
		{"0a010000", 16},
		{"20010db8000100000000000000000000", 48},
		{"7f000000", 8},
		{"c0000201", 32},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("keep list %v", got)
	}
}

func TestEdgeSnapshotKeepsProtected(t *testing.T) {
	r := newEdgeRig(t.TempDir(), storetest.Open(t))
	r.hit(proxied("landing", "198.51.100.9", "162.158.1.2", 444, "r1:ban"))
	r.hit(proxied("landing", "203.0.113.9", "162.158.1.2", 444, "r1:ban"))
	if len(r.active(t)) != 2 {
		t.Fatalf("bans before the allowlist: %v", r.active(t))
	}
	r.m.deps.Protected = func(context.Context) ([]netip.Prefix, error) {
		return []netip.Prefix{netip.MustParsePrefix("::ffff:198.51.100.0/120")}, nil
	}
	r.m.housekeeping(t.Context())
	snap := r.snapshot(t)
	if !slices.Contains(snap.Keep, edgeKeep{"c6336400", 24}) {
		t.Fatalf("an allowlisted network must reach the edge before its next hold: %v", snap.Keep)
	}
	if _, ok := snap.Bans["cf|c6336409"]; ok || !slices.Contains(snap.Clear, "cf|c6336409") || len(snap.Bans) != 1 {
		t.Fatalf("allowlisting must lift the edge ban and its hold: %+v", snap)
	}
	r.check(t, "allowlisted")
	r.m.Forget("cf|198.51.100.7")
	r.hit(proxied("landing", "198.51.100.7", "162.158.1.2", 444, "r1:ban"))
	if len(r.active(t)) != 1 {
		t.Fatal("a protected address got an edge ban")
	}
	r.check(t, "protected")
}

func TestEdgeBanSkipsFirewallExceptions(t *testing.T) {
	r := newEdgeRig(t.TempDir(), storetest.Open(t))
	r.hit(proxied("landing", "34.38.127.230", "162.158.1.2", 444, "r1:ban"))
	r.exempt = []netip.Prefix{netip.MustParsePrefix("34.38.127.224/29")}
	r.skip = firewall.BanExceptions{Nets: r.exempt, Countries: []string{"XB", "XA"}, ASNs: []uint32{64500}}
	if err := r.m.LiftExempt(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.m.RefreshProtected(t.Context())
	snap := r.snapshot(t)
	if len(snap.Bans) != 0 || !slices.Contains(snap.Clear, "cf|22267fe6") {
		t.Fatalf("a new firewall exception must lift the edge ban: %+v", snap)
	}
	if !slices.Contains(snap.Keep, edgeKeep{"22267fe0", 29}) || !slices.Equal(snap.Countries, []string{"XA", "XB"}) || !slices.Equal(snap.ASNs, []uint32{64500}) {
		t.Fatalf("the edge must skip holds for excepted sources: %+v", snap)
	}
	r.check(t, "lifted")

	r.hit(proxied("landing", "34.38.127.225", "162.158.1.2", 444, "r1:ban"))
	if len(r.active(t)) != 0 || !slices.Contains(r.snapshot(t).Clear, "cf|22267fe1") {
		t.Fatalf("an excepted address got an edge ban or kept its hold: %v %v", r.active(t), r.snapshot(t).Clear)
	}
	r.check(t, "excepted")

	r.exempt, r.skip = nil, firewall.BanExceptions{}
	r.m.RefreshProtected(t.Context())
	r.now = r.now.Add(time.Minute + time.Second)
	r.hit(proxied("landing", "34.38.127.225", "162.158.1.2", 444, "r1:ban"))
	if len(r.active(t)) != 1 {
		t.Fatal("a removed exception must let the address be banned again")
	}
	r.check(t, "exception removed")
}

func TestEdgeBanDropsChangedTrust(t *testing.T) {
	r := newEdgeRig(t.TempDir(), storetest.Open(t))
	for range 3 {
		r.hit(proxied("intranet", "203.0.113.77", "10.0.0.1", 403, "r2:block"))
	}
	r.hit(proxied("landing", "34.38.127.224", "162.158.1.2", 444, "r1:ban"))
	if len(r.active(t)) != 2 {
		t.Fatalf("bans: %v", r.active(t))
	}
	delete(r.scopes, "intranet")
	r.m.housekeeping(t.Context())
	snap := r.snapshot(t)
	if _, ok := snap.Bans["lan|cb00714d"]; ok || !slices.Contains(snap.Clear, "lan|cb00714d") || len(snap.Bans) != 1 {
		t.Fatalf("bans of a trust source no site uses must go: %+v", snap)
	}
	r.check(t, "trust changed")
}

func TestEdgeBanWaitsForProtected(t *testing.T) {
	r := newEdgeRig(t.TempDir(), storetest.Open(t))
	before := r.snapshot(t)
	r.m.guarded = false
	r.m.deps.Protected = func(context.Context) ([]netip.Prefix, error) { return nil, errors.New("sessions unavailable") }
	r.m.housekeeping(t.Context())
	r.hit(proxied("landing", "34.38.127.224", "162.158.1.2", 444, "r1:ban"))
	if len(r.active(t)) != 0 || len(r.fwBans) != 0 {
		t.Fatal("autoban must wait until the protected addresses are known")
	}
	if !reflect.DeepEqual(r.snapshot(t), before) {
		t.Fatal("the edge snapshot must keep its last protected addresses")
	}
	r.m.deps.Protected = func(context.Context) ([]netip.Prefix, error) { return nil, nil }
	r.m.housekeeping(t.Context())
	r.hit(proxied("landing", "34.38.127.224", "162.158.1.2", 444, "r1:ban"))
	if len(r.active(t)) != 1 {
		t.Fatal("autoban must start once the protected addresses are known")
	}
	r.check(t, "guarded")
}

func TestEdgeBanWriteGap(t *testing.T) {
	r := newEdgeRig(t.TempDir(), storetest.Open(t))
	r.e.gap = 300 * time.Millisecond
	r.m.housekeeping(t.Context())
	r.hit(proxied("landing", "34.38.127.224", "162.158.1.2", 444, "r1:ban"))
	r.hit(proxied("landing", "34.38.127.225", "162.158.1.2", 444, "r1:ban"))
	if len(r.snapshot(t).Bans) == 2 {
		t.Fatal("bans right after a write must wait for the write gap")
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(r.snapshot(t).Bans) != 2 {
		if time.Now().After(deadline) {
			t.Fatalf("delayed bans never reached the edge: %v", r.snapshot(t).Bans)
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.e.mu.Lock()
	r.check(t, "flushed")
	r.e.mu.Unlock()
}

func TestEdgeBanSnapshotSymlink(t *testing.T) {
	r := newEdgeRig(t.TempDir(), storetest.Open(t))
	outside := t.TempDir()
	if err := os.Chmod(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(r.file)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	r.hit(proxied("landing", "34.38.127.224", "162.158.1.2", 444, "r1:ban"))
	fi, err := os.Stat(outside)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the snapshot writer changed a directory outside the edge run dir: %v %v", fi, err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("the snapshot writer followed a planted symlink: %v", entries)
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() || len(r.snapshot(t).Bans) != 1 {
		t.Fatalf("the snapshot must land in a real bans dir: %v %v", fi, err)
	}
}

func TestEdgeBanFoldsWideIPv6(t *testing.T) {
	r := newEdgeRig(t.TempDir(), storetest.Open(t))
	addr := func(net, i int) string { return fmt.Sprintf("2001:db8:%x:%x::1", net, i) }
	for i := range edgeNetAt - 1 {
		r.hit(proxied("landing", addr(1, i), "162.158.1.2", 444, "r1:ban"))
	}
	if n := len(r.active(t)); n != edgeNetAt-1 {
		t.Fatalf("bans before the fold: %d", n)
	}
	r.hit(proxied("landing", addr(1, 100), "162.158.1.2", 444, "r1:ban"))
	snap := r.snapshot(t)
	if _, ok := snap.Bans["cf|20010db80001"]; !ok || len(snap.Bans) != edgeNetAt {
		t.Fatalf("network %d of one /48 must ban the /48: %v", edgeNetAt, snap.Bans)
	}
	r.check(t, "folded")
	r.hit(proxied("landing", addr(1, 200), "162.158.1.2", 444, "r1:ban"))
	r.hit(proxied("landing", addr(2, 0), "162.158.1.2", 444, "r1:ban"))
	snap = r.snapshot(t)
	if _, ok := snap.Bans["cf|20010db80002"]; ok || len(snap.Bans) != edgeNetAt+1 {
		t.Fatalf("a banned /48 takes no more rows, another /48 gets a /64: %v", snap.Bans)
	}
	r.check(t, "covered")

	var wide db.EdgeBan
	for _, b := range r.active(t) {
		if b.Cidr == "2001:db8:1::/48" {
			wide = b
		}
	}
	if err := r.e.Unban(t.Context(), wide.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.snapshot(t).Bans["cf|20010db80001"]; ok {
		t.Fatal("the lifted /48 is still in the edge")
	}
	r.hit(proxied("landing", addr(1, 200), "162.158.1.2", 444, "r1:ban"))
	again, err := r.e.st.Q.GetEdgeBan(t.Context(), db.GetEdgeBanParams{NodeID: store.LocalNode, Scope: "cf", Cidr: "2001:db8:1::/48"})
	if err != nil || !again.ExpiresAt.After(r.now) || again.Count != 2 {
		t.Fatalf("lifting a /48 must let the monitor ban its networks again, escalated: %+v %v", again, err)
	}
	r.check(t, "folded again")

	r.m.deps.Protected = func(context.Context) ([]netip.Prefix, error) {
		return []netip.Prefix{netip.MustParsePrefix("2001:db8:3:ff::5/128")}, nil
	}
	r.m.RefreshProtected(t.Context())
	for i := range edgeNetAt + 2 {
		r.hit(proxied("landing", addr(3, i), "162.158.1.2", 444, "r1:ban"))
	}
	for k := range r.snapshot(t).Bans {
		if k == "cf|20010db80003" {
			t.Fatal("a /48 with a protected address must stay banned by /64")
		}
	}
	r.check(t, "protected /48")
}

func TestLocalNetworksAreNeverBanned(t *testing.T) {
	r := newEdgeRig(t.TempDir(), storetest.Open(t))
	hosts := func(p netip.Prefix) []netip.Addr {
		last := p.Addr().AsSlice()
		for i := range last {
			if n := p.Bits() - i*8; n <= 0 {
				last[i] = 0xff
			} else if n < 8 {
				last[i] |= 0xff >> n
			}
		}
		end, _ := netip.AddrFromSlice(last)
		return []netip.Addr{p.Addr().Next(), end}
	}
	flood := func(ip string) {
		for range 5 {
			r.hit(proxied("shop", ip, ip, 404, ""))
			r.hit(proxied("shop", ip, ip, 403, "r2:block"))
			r.hit(proxied("shop", ip, ip, 429, "r3:limit"))
			r.hit(proxied("shop", ip, ip, 444, "r1:ban"))
			r.hit(proxied("intranet", ip, "10.0.0.1", 444, "r1:ban"))
		}
	}
	for step, protected := range [][]netip.Prefix{nil, {netip.MustParsePrefix("192.0.2.0/24")}, nil} {
		for _, p := range localNets {
			for _, ip := range hosts(p) {
				flood(ip.String())
			}
		}
		if len(r.fwBans) != 0 || len(r.active(t)) != 0 {
			t.Fatalf("step %d: local addresses banned: firewall %v, web server %v", step, r.fwBans, r.active(t))
		}
		r.m.deps.Protected = func(context.Context) ([]netip.Prefix, error) { return protected, nil }
		r.m.RefreshProtected(t.Context())
		r.check(t, fmt.Sprintf("step %d", step))
	}
	for _, ip := range []string{"9.255.255.255", "11.0.0.1", "172.15.255.255", "172.32.0.1", "192.167.255.255", "192.169.0.1", "2001:db8::1"} {
		before := len(r.fwBans)
		flood(ip)
		if len(r.fwBans) == before {
			t.Fatalf("%s is not local and must be banned", ip)
		}
	}
}

func TestOldBansOfLocalNetworksAreLifted(t *testing.T) {
	r := newEdgeRig(t.TempDir(), storetest.Open(t))
	r.m.protected = nil
	r.m.syncEdge(t.Context())
	r.hit(proxied("intranet", "172.18.0.5", "10.0.0.1", 444, "r1:ban"))
	if len(r.active(t)) != 1 {
		t.Fatalf("bans: %v", r.active(t))
	}
	r.m.deps.Protected = func(context.Context) ([]netip.Prefix, error) { return nil, nil }
	r.m.housekeeping(t.Context())
	if len(r.active(t)) != 0 {
		t.Fatalf("a ban of a container address stays: %v", r.active(t))
	}
	r.check(t, "lifted")
}
