package config

import (
	"slices"
	"testing"
)

func TestListenBinds(t *testing.T) {
	for _, c := range []struct {
		listen, family string
		ifaces         []string
		want           []string
		bad            bool
	}{
		{":24817", "", nil, []string{":24817"}, false},
		{":24817", FamilyIPv4, nil, []string{"0.0.0.0:24817"}, false},
		{":24817", FamilyIPv6, []string{"eth0", "wg0"}, []string{"[::]:24817@eth0", "[::]:24817@wg0"}, false},
		{"0.0.0.0:24817", "", []string{"eth0"}, []string{":24817@eth0"}, false},
		{"192.0.2.1:24817", "", nil, []string{"192.0.2.1:24817"}, false},
		{"192.0.2.1:24817", FamilyIPv4, nil, nil, true},
		{":24817", "ipv5", nil, nil, true},
		{":24817", "", []string{"eth0", "eth0"}, nil, true},
		{":24817", "", []string{"bad/name"}, nil, true},
	} {
		cfg := &Config{Listen: c.listen, ListenFamily: c.family, ListenInterfaces: c.ifaces}
		err := cfg.validListenScope()
		if c.bad != (err != nil) {
			t.Fatalf("%+v: %v", c, err)
		}
		if !c.bad && !slices.Equal(cfg.Binds(), c.want) {
			t.Fatalf("%+v: binds %v", c, cfg.Binds())
		}
	}
}

func TestEdgeOnlyBindsNothing(t *testing.T) {
	cfg := &Config{Listen: ":24817", ListenFamily: FamilyIPv4, ListenEdgeOnly: true}
	if b := cfg.Binds(); b == nil || len(b) != 0 {
		t.Fatalf("binds %v, want an empty set", b)
	}
	cfg.ListenEdgeOnly = false
	if b := cfg.Binds(); !slices.Equal(b, []string{"0.0.0.0:24817"}) {
		t.Fatalf("reopened binds %v", b)
	}
}
