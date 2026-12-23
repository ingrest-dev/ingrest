package hostaddr

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func addrs(list ...string) []netip.Addr {
	var out []netip.Addr
	for _, a := range list {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

func TestPrimaryPrefersAPublicAddress(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
		nat  bool
	}{
		{nil, "", false},
		{[]string{"2606:4700::1"}, "", false},
		{[]string{"192.168.0.130"}, "192.168.0.130", true},
		{[]string{"100.64.0.5"}, "100.64.0.5", true},
		{[]string{"10.0.0.5", "9.9.9.9"}, "9.9.9.9", false},
		{[]string{"9.9.9.9", "10.0.0.5"}, "9.9.9.9", false},
		{[]string{"10.0.0.5", "2606:4700::1", "172.16.0.2"}, "10.0.0.5", true},
	} {
		if got := Primary(addrs(c.in...)); got != c.want {
			t.Errorf("Primary(%v) = %q, want %q", c.in, got, c.want)
		}
		if got := behindNAT(addrs(c.in...)); got != c.nat {
			t.Errorf("behindNAT(%v) = %v", c.in, got)
		}
	}
}

func TestExternalAddressSequence(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	host := addrs("192.168.0.130")
	resolved := map[string][]netip.Addr{"cdn.example.com": addrs("1.1.1.1", "1.0.0.1"), "panel.example.com": addrs("8.8.8.8")}
	changes := 0
	deps := Deps{
		Store: st, Addrs: func() []netip.Addr { return host },
		Domains: func(context.Context) ([]string, error) { return []string{"cdn.example.com", "panel.example.com"}, nil },
		Lookup: func(_ context.Context, name string) ([]netip.Addr, error) {
			if v, ok := resolved[name]; ok {
				return v, nil
			}
			return nil, errors.New("no such host")
		},
		OnChange: func() { changes++ },
	}
	s := New(ctx, deps)
	set := func(in ExternalAddressInput) {
		t.Helper()
		before := changes
		if _, err := s.Set(ctx, in); err != nil {
			t.Fatal(err)
		}
		if changes != before+1 {
			t.Fatalf("%d changes", changes-before)
		}
	}
	check := func(step string, want ExternalAddress, main string, hosts ...string) {
		t.Helper()
		for name, svc := range map[string]*Service{"live": s, "restarted": New(ctx, deps)} {
			if got := svc.View(ctx); got != want {
				t.Fatalf("%s, %s: %+v, want %+v", step, name, got, want)
			}
			if got := svc.Main(); got != main {
				t.Fatalf("%s, %s: main %q, want %q", step, name, got, main)
			}
			if got := svc.Hosts([]string{host[0].String()}); !slices.Equal(got, hosts) {
				t.Fatalf("%s, %s: hosts %v, want %v", step, name, got, hosts)
			}
			if got := svc.All(); len(got) != len(host)+len(hosts)-1 {
				t.Fatalf("%s, %s: all %v", step, name, got)
			}
			if got := StoredHosts(ctx, st, []string{host[0].String()}, false); !slices.Equal(got, hosts) {
				t.Fatalf("%s, %s: stored hosts %v, want %v", step, name, got, hosts)
			}
		}
	}

	check("fresh", ExternalAddress{InterfaceAddress: "192.168.0.130", BehindNAT: true, Suggested: "8.8.8.8"}, "192.168.0.130", "192.168.0.130")

	for _, bad := range []string{"10.0.0.1", "127.0.0.1", "100.64.0.1", "203.0.113.9", "panel.example.com", "2606:4700::1", "8.8.8.8:443"} {
		_, err := s.Set(ctx, ExternalAddressInput{Address: bad})
		if fe, ok := errors.AsType[*fielderr.Error](err); !ok || fe.Field != "address" {
			t.Fatalf("%s: %v", bad, err)
		}
	}
	check("refused values change nothing", ExternalAddress{InterfaceAddress: "192.168.0.130", BehindNAT: true, Suggested: "8.8.8.8"}, "192.168.0.130", "192.168.0.130")

	set(ExternalAddressInput{Address: " 9.9.9.9 ", Dismissed: true})
	isSet := ExternalAddress{Address: "9.9.9.9", InterfaceAddress: "192.168.0.130", BehindNAT: true}
	check("set", isSet, "9.9.9.9", "9.9.9.9", "192.168.0.130")
	if got := s.Hosts([]string{"10.8.0.1"}); !slices.Equal(got, []string{"10.8.0.1"}) {
		t.Fatalf("another interface got the external address: %v", got)
	}

	host = addrs("192.168.0.130", "10.8.0.1")
	check("another interface came up", isSet, "9.9.9.9", "9.9.9.9", "192.168.0.130")

	host = addrs("192.168.7.20")
	check("moved", ExternalAddress{InterfaceAddress: "192.168.7.20", BehindNAT: true, Suggested: "8.8.8.8"}, "192.168.7.20", "192.168.7.20")
	delete(resolved, "panel.example.com")
	check("moved, the domain is silent", ExternalAddress{InterfaceAddress: "192.168.7.20", BehindNAT: true, Suggested: "9.9.9.9"}, "192.168.7.20", "192.168.7.20")

	host = addrs("8.8.4.4")
	check("restored on a server with a public address", ExternalAddress{InterfaceAddress: "8.8.4.4"}, "8.8.4.4", "8.8.4.4")

	host = addrs("192.168.0.130")
	check("back", isSet, "9.9.9.9", "9.9.9.9", "192.168.0.130")

	set(ExternalAddressInput{Dismissed: true})
	check("dismissed", ExternalAddress{InterfaceAddress: "192.168.0.130", BehindNAT: true, Dismissed: true}, "192.168.0.130", "192.168.0.130")

	host = addrs("192.168.7.20")
	check("dismissed, then moved", ExternalAddress{InterfaceAddress: "192.168.7.20", BehindNAT: true}, "192.168.7.20", "192.168.7.20")

	host = addrs("192.168.0.130")
	set(ExternalAddressInput{})
	check("cleared", ExternalAddress{InterfaceAddress: "192.168.0.130", BehindNAT: true}, "192.168.0.130", "192.168.0.130")
}

func TestStoredHostsFindTheInterfaceTheListLeavesOut(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	own := Primary(Interfaces())
	if own == "" {
		t.Skip("no IPv4 address on this host")
	}
	routed := []string{"192.0.2.77"}
	for _, step := range []struct {
		iface      string
		everywhere bool
		want       []string
	}{
		{own, true, []string{"9.9.9.9", "192.0.2.77"}},
		{own, false, routed},
		{"192.0.2.88", true, routed},
		{"192.0.2.77", false, []string{"9.9.9.9", "192.0.2.77"}},
	} {
		if err := store.SaveJSON(ctx, st.Q, SettingKey, setting{Address: "9.9.9.9", Interface: step.iface}); err != nil {
			t.Fatal(err)
		}
		if got := StoredHosts(ctx, st, routed, step.everywhere); !slices.Equal(got, step.want) {
			t.Fatalf("%+v: %v", step, got)
		}
	}
}

func TestConcurrentSavesKeepMemoryAndDatabaseEqual(t *testing.T) {
	st := storetest.Open(t)
	s := New(t.Context(), Deps{Store: st, Addrs: func() []netip.Addr { return addrs("192.168.0.130") }})
	for range 600 {
		var wg sync.WaitGroup
		for _, a := range []string{"9.9.9.9", "1.1.1.1", "8.8.8.8", ""} {
			wg.Go(func() {
				if _, err := s.Set(t.Context(), ExternalAddressInput{Address: a}); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if live, saved := s.External(), New(t.Context(), s.d).External(); live != saved {
			t.Fatalf("live %q, saved %q", live, saved)
		}
	}
}
