package egress

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestNewDestinationIsJudgedByNameOrNetwork(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	old := time.Now().Add(-30 * 24 * time.Hour)
	st := stored{ConnCfg: OutboundConnSettings{LearnDays: 7}}
	st.DNS.Enabled = true
	seed := func(binary, host, ip string, asn int64, at time.Time) time.Time {
		t.Helper()
		var first time.Time
		err := w.st.Tx(ctx, func(q *db.Queries) error {
			var err error
			first, err = q.AddEgressDestination(ctx, db.AddEgressDestinationParams{ID: ip + binary, NodeID: store.LocalNode, Workload: "host", Binary: binary, Host: host, IP: ip, Port: 443, Proto: "tcp", Asn: asn, Conns: 1, FirstSeen: at, LastSeen: at})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return first
	}
	clock := store.Now()
	judge := func(binary, host, ip string, asn int64) []string {
		t.Helper()
		clock = clock.Add(time.Second)
		now := clock
		if first := seed(binary, host, ip, asn, now); !first.Equal(now) {
			return nil
		}
		var kinds []string
		err := w.st.Tx(ctx, func(q *db.Queries) error {
			k := destKey{workload: "host", binary: binary, ip: netip.MustParseAddr(ip), port: 443, proto: "tcp"}
			for _, f := range w.s.judge(ctx, q, k, host, false, asn, st, now) {
				kinds = append(kinds, f.Kind)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return kinds
	}
	apt, panel := "/usr/lib/apt/methods/https", "/opt/ingrest/bin/ingrest"
	seed(apt, "", "2600:9000:2094:aa00::1", 16509, old)
	seed(panel, "registry-1.docker.io", "3.94.224.37", 14618, old)

	steps := []struct {
		name, binary, host, ip string
		asn                    int64
		want                   []string
	}{
		{"another CDN address of a known network keeps no_dns", apt, "", "2600:9000:28f7:fe00::1", 16509, []string{FindingNoDNS}},
		{"same network, other program", panel, "", "2600:9000:2447:3c00::1", 16509, []string{FindingNew, FindingNoDNS}},
		{"new network", apt, "", "2a04:4e42::644", 54113, []string{FindingNew, FindingNoDNS}},
		{"known name on a new address", panel, "registry-1.docker.io", "44.208.254.194", 14618, nil},
		{"known name from another program", "/tmp/x", "registry-1.docker.io", "44.208.254.196", 14618, []string{FindingNew}},
		{"new name in a known network", panel, "auth.docker.io", "44.208.254.195", 14618, []string{FindingNew}},
		{"address without network data", apt, "", "203.0.113.9", 0, []string{FindingNew, FindingNoDNS}},
		{"the same address again", apt, "", "2600:9000:28f7:fe00::1", 16509, nil},
	}
	for _, s := range steps {
		if got := judge(s.binary, s.host, s.ip, s.asn); !slices.Equal(got, s.want) {
			t.Fatalf("%s: findings %v, want %v", s.name, got, s.want)
		}
	}
}

func TestNXSpikeIsOneFindingPerWorkload(t *testing.T) {
	s := &Service{now: time.Now}
	search := searchDomains([]byte("nameserver 127.0.0.53\nsearch upstream.ts. corp.test\n"), "upstream.ts")
	if !slices.Equal(search, []string{"upstream.ts", "corp.test"}) {
		t.Fatalf("search %v", search)
	}
	batch := func(n map[string]int64) map[nameKey]*nameVal {
		out := map[nameKey]*nameVal{}
		for k, v := range n {
			w, name, _ := strings.Cut(k, " ")
			out[nameKey{workload: w, name: name}] = &nameVal{nxdomain: v}
		}
		return out
	}
	steps := []struct {
		names  map[string]int64
		target map[string]string
	}{
		{map[string]int64{"stack:a/api meilisearch.upstream.ts": 900, "stack:a/api x.corp.test": 400}, map[string]string{}},
		{map[string]int64{"stack:a/api bad.example": 162}, map[string]string{"stack:a/api": "162"}},
		{map[string]int64{"stack:a/api bad.example": 900, "stack:a/api meilisearch.upstream.ts": 5000}, map[string]string{"stack:a/api": "900"}},
		{map[string]int64{"stack:a/api bad.example": 6000, "stack:b/web typo.example": 300}, map[string]string{"stack:a/api": "6000", "stack:b/web": "300"}},
	}
	for i, st := range steps {
		s.nxSpikes(batch(st.names), search, time.Now())
		got := map[string]string{}
		for _, f := range s.Recent(FindingNX) {
			if _, dup := got[f.Workload]; dup {
				t.Fatalf("step %d: two findings for %s: %+v", i, f.Workload, s.findings)
			}
			got[f.Workload] = f.Target
		}
		for w, want := range st.target {
			if got[w] != want {
				t.Fatalf("step %d: %s = %q, want %q (%v)", i, w, got[w], want, got)
			}
		}
		if len(got) != len(st.target) && i < 2 {
			t.Fatalf("step %d: findings %v, want %v", i, got, st.target)
		}
	}
}

func TestHostResolverDropinWinsAndReportsOverrides(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	const ours = "10.253.0.1"
	owner := ResolvedDir + "/99-dns.conf"
	w.h.files[ResolvedOld] = resolvedConf(ours)
	w.h.files[owner] = "[Resolve]\nDNS=\nDNS=1.1.1.1 1.0.0.1\nDomains=~.\n"
	w.h.files["/etc/systemd/resolved.conf"] = "[Resolve]\nDNS=188.93.16.19\n"

	check := func(step string, wantCode string) {
		t.Helper()
		w.s.checkHostDrift(ours)
		it, ok := w.s.d.Drift.Get("egress.host")
		switch {
		case wantCode == "" && ok:
			t.Fatalf("%s: unexpected drift %+v", step, it)
		case wantCode != "" && (!ok || it.Code != wantCode):
			t.Fatalf("%s: drift %+v %v, want %s", step, it, ok, wantCode)
		}
		if on, err := w.s.hostPointsAt(ours); err != nil || !on {
			t.Fatalf("%s: panel file lost: %v %v", step, on, err)
		}
	}

	eff, err := w.s.resolvedDNS()
	if err != nil || !slices.Equal(eff.servers, []string{"1.1.1.1", "1.0.0.1"}) || eff.from != owner {
		t.Fatalf("old name loses to the owner file: %+v %v", eff, err)
	}
	check("old drop-in", "dns_host")

	if err := w.s.hostDNS(ctx, ours); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.h.files[ResolvedOld]; ok {
		t.Fatal("old drop-in kept")
	}
	if !slices.Contains(w.h.calls, "systemctl restart systemd-resolved.service") {
		t.Fatal(w.h.calls)
	}
	check("renamed drop-in", "")

	w.h.calls = nil
	if err := w.s.hostDNS(ctx, ours); err != nil || len(w.h.calls) != 0 {
		t.Fatalf("second apply restarts resolved: %v %v", w.h.calls, err)
	}

	later := "/run/systemd/resolved.conf.d/zzz-vpn.conf"
	w.h.files[later] = "[Resolve]\nDNS=9.9.9.9\n"
	check("server added after ours", "dns_host_override")
	if it, _ := w.s.d.Drift.Get("egress.host"); it.Args[0] != later {
		t.Fatalf("override names %v", it.Args)
	}

	w.h.files[ResolvedDir+"/zzz-vpn.conf"] = "# masked\n"
	check("masked by the same name in /etc", "")

	dot := ResolvedDir + "/dot.conf"
	w.h.files[dot] = "[Resolve]\nDNS=1.1.1.1#cloudflare-dns.com\nDNSOverTLS=yes\nDomains=~.\n"
	check("DNS over TLS set before ours", "")
	w.h.files["/run/systemd/resolved.conf.d/zzzz-dot.conf"] = "[Resolve]\nDNSOverTLS=yes\n"
	check("DNS over TLS forced after ours", "dns_host_override")
	if it, _ := w.s.d.Drift.Get("egress.host"); it.Args[0] != "/run/systemd/resolved.conf.d/zzzz-dot.conf" {
		t.Fatalf("TLS override names %v", it.Args)
	}
	w.h.files["/run/systemd/resolved.conf.d/zzzz-dot.conf"] = "[Resolve]\nDNSOverTLS=opportunistic\n"
	check("opportunistic falls back to plain DNS", "")

	if err := w.s.hostDNSOff(ctx); err != nil {
		t.Fatal(err)
	}
	if on, _ := w.s.hostPointsAt(ours); on {
		t.Fatal("drop-in left after turning host capture off")
	}
}

func TestHostResolverBeatsAppendedDoT(t *testing.T) {
	w := newWorld(t)
	const ours = "10.253.0.1"
	w.h.files[ResolvedOld] = resolvedConf(ours)
	w.h.files[ResolvedDir+"/docker.conf"] = "[Resolve]\nDNSStubListenerExtra=172.17.0.1\n"
	w.h.files[ResolvedDir+"/dot.conf"] = "[Resolve]\nDNS=1.1.1.1#cloudflare-dns.com 1.0.0.1#cloudflare-dns.com\nDNSOverTLS=yes\nDomains=~.\n"
	eff, err := w.s.resolvedDNS()
	if err != nil || len(eff.servers) != 3 || eff.servers[0] != ours || eff.tls != "yes" {
		t.Fatalf("hel before the fix: %+v %v", eff, err)
	}
	w.s.checkHostDrift(ours)
	if it, ok := w.s.d.Drift.Get("egress.host"); !ok || it.Code != "dns_host" {
		t.Fatalf("old drop-in not reported: %+v %v", it, ok)
	}
	if err := w.s.hostDNS(t.Context(), ours); err != nil {
		t.Fatal(err)
	}
	eff, err = w.s.resolvedDNS()
	if err != nil || !slices.Equal(eff.servers, []string{ours}) || eff.tls != "no" || eff.tlsFrom != ResolvedCfg {
		t.Fatalf("after the fix: %+v %v", eff, err)
	}
	w.s.checkHostDrift(ours)
	if it, ok := w.s.d.Drift.Get("egress.host"); ok {
		t.Fatalf("drift left: %+v", it)
	}
}
