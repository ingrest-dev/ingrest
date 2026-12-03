package edge

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

func TestHostResolvers(t *testing.T) {
	got := HostResolvers([]byte("# x\nsearch lan\nnameserver 127.0.0.53\nnameserver fe80::1%eth0\nnameserver 2001:db8::1\nnameserver bad\noptions edns0\n"))
	if !slices.Equal(got, []string{"127.0.0.53", "2001:db8::1"}) {
		t.Fatal(got)
	}
}

func TestNormalizeResolver(t *testing.T) {
	for in, want := range map[string]string{"1.1.1.1": "1.1.1.1", "1.1.1.1:53": "1.1.1.1", "10.0.0.1:5353": "10.0.0.1:5353", "[2001:db8::1]:53": "2001:db8::1", "2001:db8::1": "2001:db8::1"} {
		if got, err := normalizeResolver(in); err != nil || got != want {
			t.Fatalf("%s: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "dns.google", "1.1.1.1:0", "fe80::1%eth0"} {
		if _, err := normalizeResolver(bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted %q", bad)
		}
	}
	if ResolverAddr("1.1.1.1") != "1.1.1.1:53" || ResolverAddr("2001:db8::1") != "[2001:db8::1]:53" || ResolverAddr("10.0.0.1:5353") != "10.0.0.1:5353" {
		t.Fatal("resolver addr")
	}
}

func TestResolverConfig(t *testing.T) {
	m, host := newTestManager(t, newFakeRuntime(engine.Docker))
	host.files[ResolvConf] = []byte("nameserver 127.0.0.53\n")
	files, _, err := m.render(t.Context(), Settings{}, Bundle{})
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(files[ConfFile]), "resolver 127.0.0.53 valid=30s;"); n != 2 {
		t.Fatalf("host resolver rendered %d times:\n%s", n, files[ConfFile])
	}
	if _, err := m.SetResolver(t.Context(), []string{"bad"}, Meta{}, false); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	diff, err := m.SetResolver(t.Context(), []string{MagicDNS, "2001:db8::1"}, Meta{}, true)
	if err != nil || !strings.Contains(diff, "+    resolver 100.100.100.100 [2001:db8::1] valid=30s;") {
		t.Fatalf("%v\n%s", err, diff)
	}
	if res, _ := m.Resolver(t.Context()); res.Custom {
		t.Fatal("dry run saved the resolver")
	}
	if _, err := m.SetResolver(t.Context(), []string{MagicDNS}, Meta{}, false); err != nil {
		t.Fatal(err)
	}
	res, err := m.Resolver(t.Context())
	if err != nil || !res.Custom || !slices.Equal(res.Servers, []string{MagicDNS}) || !slices.Equal(res.Host, []string{"127.0.0.53"}) {
		t.Fatalf("%+v %v", res, err)
	}
	if err := m.SaveSettings(t.Context(), Settings{Modules: []string{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetResolver(t.Context(), nil, Meta{}, false); err != nil {
		t.Fatal(err)
	}
	if res, _ := m.Resolver(t.Context()); res.Custom || !slices.Equal(res.Servers, []string{"127.0.0.53"}) {
		t.Fatalf("%+v", res)
	}
}
