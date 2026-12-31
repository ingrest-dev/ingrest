package containers

import (
	"net/netip"
	"testing"
)

func loopback(ports ...int) []SitePort {
	out := make([]SitePort, 0, len(ports))
	for _, p := range ports {
		out = append(out, SitePort{IP: netip.MustParseAddr("127.0.0.1"), Port: p, Protocol: "tcp"})
	}
	return out
}

func TestSiteLinkNeedsAddressAndProtocol(t *testing.T) {
	local := loopback(3000)[0]
	named := SitePort{Port: 3000, Protocol: "tcp"}
	stream := SitePort{IP: netip.MustParseAddr("127.0.0.1"), Port: 3000, Protocol: "udp"}
	for _, c := range []struct {
		site     SitePort
		ip, prot string
		port     int
		want     bool
	}{
		{local, "127.0.0.1", "tcp", 3000, true},
		{local, "0.0.0.0", "tcp", 3000, true},
		{local, "::", "tcp", 3000, true},
		{local, "", "tcp", 3000, true},
		{local, "127.0.0.2", "tcp", 3000, false},
		{local, "192.168.1.5", "tcp", 3000, false},
		{local, "127.0.0.1", "udp", 3000, false},
		{local, "127.0.0.1", "tcp", 3001, false},
		{named, "127.0.0.1", "tcp", 3000, true},
		{named, "::1", "tcp", 3000, true},
		{named, "127.0.0.2", "tcp", 3000, false},
		{stream, "127.0.0.1", "udp", 3000, true},
		{stream, "127.0.0.1", "tcp", 3000, false},
	} {
		got := linkSites(nil, []ContainerPortItem{{Private: 80, Public: c.port, IP: c.ip, Protocol: c.prot}}, []SiteInfo{{ID: "s", Ports: []SitePort{c.site}}})
		if (len(got) == 1) != c.want {
			t.Errorf("%+v by %s %s:%d: %v", c.site, c.prot, c.ip, c.port, got)
		}
	}
	if got := linkSites(nil, []ContainerPortItem{{Private: 80, Protocol: "tcp"}}, []SiteInfo{{ID: "s", Ports: []SitePort{{Protocol: "tcp"}}}}); len(got) != 0 {
		t.Error("an unpublished port serves no site")
	}
}

func TestDiscoveryLinksOnlyTheServerDocker(t *testing.T) {
	s := NewService(nil, nil, Deps{})
	sites := []SiteInfo{{ID: "s1", Name: "shop", Discovery: []string{"shop_app"}}}
	if c := s.summary("docker", inspect(), sites); len(c.Sites) != 1 {
		t.Fatalf("%+v", c.Sites)
	}
	if c := s.summary("docker@app", inspect(), sites); len(c.Sites) != 0 {
		t.Fatalf("the web server does not read labels of a rootless Docker: %+v", c.Sites)
	}
}
