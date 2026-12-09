package oauth

import (
	"fmt"
	"net/http"
	"net/netip"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

const exemptIP = "fd00::5"

func exemptAuth(t *testing.T) *auth.Service {
	t.Helper()
	cfg := config.Default()
	cfg.Origins = nil
	cfg.Dev.RateLimitExempt = []string{exemptIP, "fd00::7"}
	as, err := auth.NewService(cfg, storetest.Open(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	return as
}

func TestRateLimitExemptRegistrationsUseTheirOwnPool(t *testing.T) {
	s := New(Deps{Store: storetest.Open(t), Auth: exemptAuth(t), EntryPath: entry})
	mux := http.NewServeMux()
	for p, h := range s.Routes(entry) {
		mux.Handle(p, h)
	}
	register := func(step, ip string, want int) string {
		t.Helper()
		w := callFrom(t, mux, ip, http.MethodPost, entry+"/oauth/register", "application/json", `{"client_name":"x","redirect_uris":["https://claude.test/cb"]}`)
		if w.Code != want {
			t.Fatalf("%s: %d %s, want %d", step, w.Code, w.Body, want)
		}
		id, _ := decode(t, w)["client_id"].(string)
		return id
	}
	ctx := t.Context()
	granted := register("exempt client that gets a grant", exemptIP, http.StatusCreated)
	now := time.Now()
	if err := s.d.Store.Q.CreateOAuthGrant(ctx, db.CreateOAuthGrantParams{ID: "g1", ClientID: granted, Actor: "admin", Scopes: "mcp", RefreshHash: "h", CreatedAt: now, RefreshedAt: now, ExpiresAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	for i := range maxClients - 1 {
		register(fmt.Sprintf("other %d", i), fmt.Sprintf("2001:db8:%x::1", i/maxPerIP), http.StatusCreated)
	}
	for i := range maxExempt + 5 {
		register(fmt.Sprintf("exempt %d", i), exemptIP, http.StatusCreated)
	}
	register("the /64 neighbour keeps its share", "fd00::6", http.StatusCreated)
	register("the shared cap counts only others", "2001:db8:ffff::1", http.StatusServiceUnavailable)
	if _, err := s.d.Store.Q.GetOAuthClient(ctx, granted); err != nil {
		t.Fatalf("the trim dropped a scanner client with a grant: %v", err)
	}
	shared, err := s.d.Store.Q.CountOAuthClients(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var all int64
	if err := s.d.Store.DB.QueryRowContext(ctx, "SELECT count(*) FROM oauth_clients").Scan(&all); err != nil {
		t.Fatal(err)
	}
	if shared != maxClients || all-shared != maxExempt+1 {
		t.Fatalf("%d shared and %d scanner clients stored, want %d and %d (one with a grant)", shared, all-shared, maxClients, maxExempt+1)
	}
}

func TestRateLimitExemptSignInsUseTheirOwnPool(t *testing.T) {
	f := newFlow(t)
	f.s.d.Auth = exemptAuth(t)
	authorize := func(ip string) int {
		return callFrom(t, f.h, ip, http.MethodGet, entry+"/oauth/authorize?"+f.query(nil).Encode(), "", "").Code
	}
	for i := range maxPerIP {
		if code := authorize("fd00::6"); code != http.StatusFound {
			t.Fatalf("neighbour sign-in %d: %d", i, code)
		}
	}
	if code := authorize("fd00::7"); code != http.StatusFound {
		t.Fatalf("second exempt address: %d", code)
	}
	for i := range maxExempt + 5 {
		if code := authorize(exemptIP); code != http.StatusFound {
			t.Fatalf("exempt sign-in %d: %d", i, code)
		}
	}
	f.s.mu.Lock()
	held, mine, second := 0, 0, 0
	for _, p := range f.s.requests {
		switch {
		case p.exempt && p.IP == "fd00::7":
			second++
		case p.exempt:
			held++
		case p.IP == clientKeyOf("fd00::6"):
			mine++
		}
	}
	f.s.mu.Unlock()
	if held != maxExempt || mine != maxPerIP || second != 1 {
		t.Fatalf("exempt holds %d (want %d), the neighbour %d (want %d), the second exempt address %d (want 1)", held, maxExempt, mine, maxPerIP, second)
	}
	if code := authorize("fd00::6"); code == http.StatusFound {
		t.Fatal("the neighbour went over its share")
	}
	others := 0
	for i := 0; authorize(fmt.Sprintf("198.51.100.%d", 1+i/maxPerIP)) == http.StatusFound; i++ {
		others++
	}
	if want := maxPending - maxPerIP; others != want {
		t.Fatalf("others got %d sign-ins next to the exempt pool, want %d", others, want)
	}
}

func clientKeyOf(ip string) string {
	return httpx.LimitAddr(netip.MustParseAddr(ip)).String()
}
