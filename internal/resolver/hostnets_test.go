package resolver

import (
	"errors"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"
)

func ipnet(t *testing.T, cidr string) *net.IPNet {
	t.Helper()
	ip, n, err := net.ParseCIDR(cidr)
	if err != nil {
		t.Fatal(err)
	}
	n.IP = ip
	return n
}

func TestHostNetCacheFollowsChanges(t *testing.T) {
	now := time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC)
	host := []ifaceNets{
		{name: "lo", nets: []*net.IPNet{ipnet(t, "127.0.0.1/8")}},
		{name: "eth0", nets: []*net.IPNet{ipnet(t, "203.0.113.5/24")}},
		{name: "docker0", nets: []*net.IPNet{ipnet(t, "172.17.0.1/16")}},
	}
	var loads int
	var loadErr error
	var changed, failed func()
	c := &hostNetCache{
		load: func() ([]ifaceNets, error) {
			loads++
			if loadErr != nil {
				return nil, loadErr
			}
			return slices.Clone(host), nil
		},
		watch: func(ch, fl func()) error {
			changed, failed = ch, fl
			return nil
		},
		now: func() time.Time { return now },
	}
	check := func(step string, extra []string, wantLoads int) {
		t.Helper()
		local, bridges := c.get(extra)
		want, wantBridges := netsOf(host, extra)
		if !slices.Equal(local, want) || !slices.Equal(bridges, wantBridges) {
			t.Fatalf("%s: got %v %v, host has %v %v", step, local, bridges, want, wantBridges)
		}
		if loads != wantLoads {
			t.Fatalf("%s: %d loads, want %d", step, loads, wantLoads)
		}
	}
	check("first read", nil, 1)
	check("cached", nil, 1)
	check("extra bridge from the cache", []string{"eth0"}, 1)
	host = append(host, ifaceNets{name: "br-1a2b", nets: []*net.IPNet{ipnet(t, "172.18.0.1/16")}})
	changed()
	check("new bridge after a link event", nil, 2)
	check("cached again", nil, 2)
	host = host[:2]
	changed()
	check("removed bridges", nil, 3)
	now = now.Add(hostNetsWatchTTL - time.Second)
	check("inside the ttl", nil, 3)
	now = now.Add(time.Second)
	check("ttl expired", nil, 4)
	now = now.Add(-time.Hour)
	check("clock moved back", nil, 5)
	loadErr = errors.New("netlink busy")
	changed()
	host = append(host, ifaceNets{name: "docker0", nets: []*net.IPNet{ipnet(t, "172.17.0.1/16")}})
	if local, _ := c.get(nil); len(local) != 2 || loads != 6 {
		t.Fatalf("failed load must keep the last snapshot: %v, %d loads", local, loads)
	}
	loadErr = nil
	check("retry after a failed load", nil, 7)
	failed()
	check("watcher stopped", nil, 8)
	now = now.Add(hostNetsTTL)
	check("short ttl without a watcher", nil, 9)
}

func TestHostNetCacheWithoutWatcher(t *testing.T) {
	now := time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC)
	var loads int
	c := &hostNetCache{
		load:  func() ([]ifaceNets, error) { loads++; return nil, nil },
		watch: func(_, _ func()) error { return errors.New("no netlink") },
		now:   func() time.Time { return now },
	}
	c.get(nil)
	now = now.Add(hostNetsTTL - time.Second)
	c.get(nil)
	if loads != 1 {
		t.Fatalf("%d loads inside the ttl", loads)
	}
	now = now.Add(time.Second)
	c.get(nil)
	if loads != 2 {
		t.Fatalf("%d loads after the ttl", loads)
	}
}

func TestCachedHostNetsMatchesHost(t *testing.T) {
	if err := watchLinks(func() {}, func() {}); err != nil {
		t.Fatalf("netlink subscription: %v", err)
	}
	local, bridges := CachedHostNets("lo")
	want, wantBridges := HostNets("lo")
	if !slices.Equal(local, want) || !slices.Equal(bridges, wantBridges) {
		t.Fatalf("cached %v %v, host %v %v", local, bridges, want, wantBridges)
	}
	if !slices.Contains(local, netip.MustParseAddr("127.0.0.1")) {
		t.Fatalf("loopback missing: %v", local)
	}
}

func TestOverlappingInterface(t *testing.T) {
	v4 := ipnet(t, "10.10.0.1/16")
	v4.IP = v4.IP.To16()
	ifs := []ifaceNets{
		{name: "lo", nets: []*net.IPNet{ipnet(t, "127.0.0.1/8")}},
		{name: "eth0", nets: []*net.IPNet{v4, ipnet(t, "2001:db8::5/64")}},
		{name: "br0", nets: []*net.IPNet{ipnet(t, "172.30.5.1/24")}},
	}
	for subnet, want := range map[string]string{
		"10.10.200.0/24": "eth0",
		"10.0.0.0/8":     "eth0",
		"10.11.0.0/16":   "",
		"172.30.0.0/16":  "br0",
		"172.30.6.0/24":  "",
		"2001:db8::/48":  "eth0",
		"127.0.0.0/30":   "lo",
	} {
		if got := overlapping(ifs, netip.MustParsePrefix(subnet)); got != want {
			t.Errorf("%s: got %q, want %q", subnet, got, want)
		}
	}
}
