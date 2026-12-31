package app

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/sites"
)

func TestSitePorts(t *testing.T) {
	site := sites.Site{Spec: sites.Spec{Upstreams: []sites.Upstream{{Servers: []sites.Server{
		{Address: "127.0.0.1:3000"}, {Address: "[::1]:3001"}, {Address: "localhost:3002"}, {Address: "10.0.0.5:3003"}, {Address: "app:3004"}, {Address: "unix:/run/x.sock"},
	}}}}}
	want := []containers.SitePort{
		{IP: netip.MustParseAddr("127.0.0.1"), Port: 3000, Protocol: "tcp"}, {IP: netip.IPv6Loopback(), Port: 3001, Protocol: "tcp"}, {Port: 3002, Protocol: "tcp"},
	}
	if got := sitePorts(site); !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
	site.Spec.Stream = &sites.Stream{Protocol: "udp"}
	if got := sitePorts(site); got[0].Protocol != "udp" {
		t.Fatalf("%+v", got)
	}
	site.Spec.Stream.Protocol = ""
	if got := sitePorts(site); got[0].Protocol != "tcp" {
		t.Fatalf("%+v", got)
	}
}
