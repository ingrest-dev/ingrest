package auth

import (
	"net/netip"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/config"
)

func TestTokenUseReportedOncePerRunAndOnEveryMove(t *testing.T) {
	a := newTestService(t)
	raw, _, err := a.CreateToken(t.Context(), TokenSpec{Name: "ci", Scopes: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	home, away := netip.MustParseAddr("198.51.100.1"), netip.MustParseAddr("203.0.113.9")
	use := func(s *Service, name string, ip netip.Addr, want bool) {
		t.Helper()
		p, err := s.TokenPrincipal(t.Context(), raw, ip)
		if err != nil {
			t.Fatal(err)
		}
		if p.NewAddr != want {
			t.Fatalf("%s: reported %v, want %v", name, p.NewAddr, want)
		}
	}
	use(a, "first use", home, true)
	use(a, "same address", home, false)
	use(a, "a move", away, true)
	use(a, "back home", home, true)
	use(a, "home again", home, false)
	b, err := NewService(config.Default(), a.st, a.box)
	if err != nil {
		t.Fatal(err)
	}
	use(b, "the usual address after a restart or an upgrade", home, true)
	use(b, "then quiet", home, false)
}
