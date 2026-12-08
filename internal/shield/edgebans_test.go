package shield

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/ingrest-dev/ingrest/internal/events"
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
}

type edgeTB interface {
	Fatal(args ...any)
	Fatalf(format string, args ...any)
}

func newEdgeRig(dir string, st *store.Store) *edgeRig {
	r := &edgeRig{now: time.Date(2026, 12, 8, 1, 30, 0, 0, time.UTC)}
	r.file = filepath.Join(dir, "bans", "bans.json")
	scopes := func(context.Context) (map[string]string, error) {
		return map[string]string{"landing": "cf", "docs": "cf", "intranet": "lan"}, nil
	}
	r.e = NewEdgeBans(st, r.file, nil, scopes)
	r.e.now = func() time.Time { return r.now }
	r.m = NewMonitor(st, events.NewBroker(), MonitorDeps{
		Scopes: scopes,
		Edge:   r.e,
		Ban: func(_ context.Context, ip string, ttl time.Duration, _ string, _ bool) (time.Duration, int, error) {
			r.fwBans = append(r.fwBans, ip)
			return ttl, 1, nil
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
	for _, k := range snap.Clear {
		if _, ok := want[k]; ok {
			t.Fatalf("%s: %s is both banned and cleared", step, k)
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
		if _, ok := want[k]; !ok {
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
		r.hit(proxied("intranet", "10.1.2.3", "10.0.0.1", 403, "r2:block"))
	}
	if _, ok := r.snapshot(t).Bans["lan|0a010203"]; !ok || len(r.fwBans) != 0 {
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
	for range 5 {
		r.hit(proxied("landing", "34.38.127.224", "162.158.1.2", 444, "edge:ban"))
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

	if err := r.m.SetAutoban(ctx, Autoban{BanTTL: 3600, Window: 600, Blocks: 3, Limited: 2, Errors: 4}); err != nil {
		t.Fatal(err)
	}
	if r.snapshot(t).On {
		t.Fatal("autoban off must stop instant holds in the edge")
	}
	r.check(t, "autoban off")
}

func TestEdgeBanWAFAndLimit(t *testing.T) {
	r := newEdgeRig(t.TempDir(), storetest.Open(t))
	audit := func(site, ip string) []byte {
		return fmt.Appendf(nil, `{"transaction":{"client_ip":"%s","time_stamp":"Tue Dec  8 01:30:00 2026","unique_id":"%s:1","request":{"method":"GET","uri":"/x","headers":{}},"response":{"http_code":403},"messages":[{"message":"m","details":{"ruleId":"930100"}}]}}`, ip, site)
	}
	for range 3 {
		r.m.handleWAF(audit("landing", "34.38.127.224"))
		r.drain()
	}
	if _, ok := r.snapshot(t).Bans["cf|22267fe0"]; !ok || len(r.fwBans) != 0 {
		t.Fatalf("WAF blocks on a proxied site must ban in the edge: %v fw %v", r.snapshot(t).Bans, r.fwBans)
	}
	r.check(t, "waf")

	r.e.max = 1
	r.hit(proxied("landing", "34.38.127.225", "162.158.1.2", 444, "r1:ban"))
	if len(r.active(t)) != 1 || len(r.m.pending) == 0 || !strings.Contains(r.m.pending[len(r.m.pending)-1].Detail, ErrEdgeBansFull.Error()) {
		t.Fatalf("a full edge list must refuse and report: %v", r.m.pending)
	}
	if _, held := r.m.banned["cf|34.38.127.225"]; held {
		t.Fatal("a refused edge ban must be retried later")
	}
	r.check(t, "full")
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
	} {
		got, err := edgeKey(tc.scope, tc.ip)
		if err != nil || got != tc.want {
			t.Errorf("edgeKey(%s, %s) = %s, %v; want %s", tc.scope, tc.ip, got, err, tc.want)
		}
	}
	if _, err := edgeKey("cf", "2001:db8::/48"); err == nil {
		t.Error("only IPv6 /64 prefixes are ban targets")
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
				r.hit(proxied(site, ip, peer, 444, rapid.SampledFrom([]string{"r1:ban", "edge:ban"}).Draw(t, "decision")))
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
			"autoban": func(t *rapid.T) {
				a := r.m.settings
				a.Enabled = rapid.Bool().Draw(t, "on")
				if err := r.m.SetAutoban(context.Background(), a); err != nil {
					t.Fatal(err)
				}
			},
			"": func(t *rapid.T) { r.check(t, "step") },
		})
	})
}
