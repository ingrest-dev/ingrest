package firewall

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func TestPeerPortsRender(t *testing.T) {
	cfg := Config{Enabled: true, Policy: "accept", Containers: true}
	peers := []PeerPort{
		{Name: "pg main", Port: 6432, Sources: []netip.Addr{netip.MustParseAddr("192.0.2.7"), netip.MustParseAddr("::ffff:192.0.2.8"), netip.MustParseAddr("2001:db8::7")}},
		{Name: "pg other", Port: 6433},
	}
	out := render(renderInput{Config: cfg, Peers: peers})
	fwd := out[strings.Index(out, "chain forward"):]
	want := []string{
		"ip saddr { 192.0.2.7, 192.0.2.8 } meta l4proto tcp ct original proto-dst 6432 accept",
		"ip6 saddr { 2001:db8::7 } meta l4proto tcp ct original proto-dst 6432 accept",
		"meta l4proto tcp ct original proto-dst 6432 drop",
		"meta l4proto tcp ct original proto-dst 6433 drop",
	}
	last := strings.Index(fwd, "ct status & dnat == 0 accept")
	for _, w := range want {
		at := strings.Index(fwd, w)
		if at < last {
			t.Fatalf("%q missing or out of order in\n%s", w, fwd)
		}
		last = at
	}
	if strings.Contains(fwd, "ip saddr { } ") || strings.Contains(fwd, "6433 accept") {
		t.Fatalf("empty source set rendered:\n%s", fwd)
	}
	if strings.Contains(render(renderInput{Config: Config{Enabled: true, Policy: "accept"}, Peers: peers}), "6432") {
		t.Fatal("peer lines without container filtering")
	}
}

func TestPeerPortsGuardConfig(t *testing.T) {
	s := newService(t, &fakeNFT{})
	peers := []PeerPort{{Name: "PostgreSQL main", Port: 6432, Sources: []netip.Addr{netip.MustParseAddr("192.0.2.7")}}}
	s.env.PeerPorts = func(context.Context) []PeerPort { return peers }
	ctx := t.Context()
	on := DefaultConfig()
	on.Enabled = true
	if _, err := s.Apply(ctx, on, false); err != nil {
		t.Fatal(err)
	}
	for field, cfg := range map[string]Config{
		"enabled":    {Policy: "accept", Containers: true},
		"containers": {Enabled: true, Policy: "accept"},
	} {
		var fe *fielderr.Error
		if _, err := s.Apply(ctx, cfg, true); !errors.As(err, &fe) || fe.Field != field {
			t.Fatalf("%s: %v", field, err)
		}
	}
	peers = nil
	if _, err := s.Apply(ctx, Config{Policy: "accept"}, true); err != nil {
		t.Fatal(err)
	}
}

func TestPeerPortsExceptBans(t *testing.T) {
	s := newService(t, &fakeNFT{})
	s.env.PeerPorts = func(context.Context) []PeerPort {
		return []PeerPort{{Name: "pg", Port: 6432, Sources: []netip.Addr{netip.MustParseAddr("192.0.2.7")}}}
	}
	res, err := s.Ban(t.Context(), BanInput{IP: "::ffff:192.0.2.7", Source: "shield"})
	if err != nil || !res.Excepted {
		t.Fatalf("%+v %v", res, err)
	}
	if got := s.PeerAddrs(t.Context()); len(got) != 1 || got[0] != netip.MustParseAddr("192.0.2.7") {
		t.Fatalf("%v", got)
	}
}

func TestPeerExposure(t *testing.T) {
	cfg := Config{Enabled: true, Policy: "accept", Containers: true}
	list := []Exposure{
		{Protocol: "tcp", Port: 6432, Container: "ingrest-pg-main", Status: StatusPublic, Via: "policy", Families: []FamilyExposure{{Family: FamilyIPv4, Status: StatusPublic, Via: "policy"}}},
		{Protocol: "tcp", Port: 6433, Container: "ingrest-pg-b", Status: StatusPublic, Via: "policy", Families: []FamilyExposure{{Family: FamilyIPv4, Status: StatusPublic}}},
		{Protocol: "tcp", Port: 8080, Container: "web", Status: StatusPublic, Via: "policy"},
	}
	peerExposure(list, cfg, []PeerPort{{Port: 6432, Sources: []netip.Addr{netip.MustParseAddr("192.0.2.7")}}, {Port: 6433}})
	if list[0].Status != StatusRestricted || list[0].Families[0].Via != "replication" || list[1].Status != StatusBlocked || list[2].Status != StatusPublic {
		t.Fatalf("%+v", list)
	}
}
