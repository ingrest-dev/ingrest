package oauth

import (
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/netmatch"
)

type chain struct {
	name    string
	access  string
	refresh string
}

func (f *flow) refreshFrom(ip, refresh string) (int, map[string]any) {
	f.t.Helper()
	body := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {f.client}}.Encode()
	w := callFrom(f.t, f.h, ip, http.MethodPost, entry+"/oauth/token", "application/x-www-form-urlencoded", body)
	if w.Code != http.StatusOK {
		return w.Code, nil
	}
	return w.Code, decode(f.t, w)
}

func (f *flow) works(c chain, ip string) bool {
	f.t.Helper()
	_, err := f.as.TokenPrincipal(f.t.Context(), c.access, netip.MustParseAddr(ip))
	return err == nil
}

func (f *flow) familySize() int {
	f.t.Helper()
	var n int
	if err := f.s.d.Store.DB.QueryRowContext(f.t.Context(), "SELECT count(*) FROM oauth_refresh_tokens").Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func TestRefreshFamilySurvivesClientRaces(t *testing.T) {
	f := newFlow(t)
	_, out := f.exchange(f.code(nil, ScopesFor(AccessWrite, true, true)), nil)
	shared := chain{"shared", out["access_token"].(string), out["refresh_token"].(string)}
	const ip = "127.0.0.1"
	base := f.s.now()
	clock := base
	f.s.now = func() time.Time { return clock }
	alive := map[string]*chain{}

	check := func(step string) {
		t.Helper()
		if f.grants() != 1 {
			t.Fatalf("%s: the connection is gone", step)
		}
		if n := f.familySize(); n > refreshKeep {
			t.Fatalf("%s: %d refresh tokens, cap %d", step, n, refreshKeep)
		}
		for name, c := range alive {
			code, out := f.refreshFrom(ip, c.refresh)
			if code != http.StatusOK {
				t.Fatalf("%s: chain %s cannot refresh: %d", step, name, code)
			}
			alive[name] = &chain{name, out["access_token"].(string), out["refresh_token"].(string)}
			if !f.works(*alive[name], ip) {
				t.Fatalf("%s: chain %s got a dead access token", step, name)
			}
		}
	}
	take := func(name string, c chain) chain {
		t.Helper()
		code, out := f.refreshFrom(ip, c.refresh)
		if code != http.StatusOK {
			t.Fatalf("%s refresh: %d", name, code)
		}
		next := chain{name, out["access_token"].(string), out["refresh_token"].(string)}
		alive[name] = &next
		return next
	}

	a := take("a", shared)
	b := take("b", shared)
	check("two processes refreshed one stored token")
	if !f.works(a, ip) || !f.works(b, ip) || !f.works(shared, ip) {
		t.Fatal("a refresh by one process killed another's access token")
	}

	clock = base.Add(2 * time.Hour)
	a = *alive["a"]
	take("lost", a)
	delete(alive, "lost")
	take("a", a)
	check("a reply lost on the way and the old token sent again")

	clock = base.Add(RefreshReuse + 3*time.Hour)
	for _, stale := range []chain{shared, a} {
		if code, _ := f.refreshFrom(ip, stale.refresh); code != http.StatusBadRequest {
			t.Fatalf("a token used a week ago refreshed again: %d", code)
		}
	}
	check("stale tokens refused, the connection kept")

	idle := *alive["b"]
	delete(alive, "b")
	for range refreshKeep + 2 {
		clock = clock.Add(time.Minute)
		take("a", *alive["a"])
	}
	check("one busy process")
	if code, _ := f.refreshFrom(ip, idle.refresh); code != http.StatusBadRequest {
		t.Fatalf("a token pushed out of the family still refreshed: %d", code)
	}

	g, _ := f.s.Grants(t.Context())
	if err := f.s.Revoke(t.Context(), g[0].ID); err != nil {
		t.Fatal(err)
	}
	if n := f.familySize(); n != 0 {
		t.Fatalf("%d refresh tokens outlived the connection", n)
	}
	if code, _ := f.refreshFrom(ip, alive["a"].refresh); code != http.StatusBadRequest || f.works(*alive["a"], ip) {
		t.Fatal("a revoked connection still works")
	}
}

func TestGrantSourcesApplyToLiveTokensAndRefresh(t *testing.T) {
	f := newFlow(t)
	f.as.SetSourceResolver(netmatch.Resolver{Lookup: func(a netip.Addr) (string, uint32) {
		if netip.MustParsePrefix("198.51.100.0/24").Contains(a) {
			return "XA", 64500
		}
		return "XB", 64501
	}})
	_, out := f.exchange(f.code(nil, ScopesFor(AccessWrite, false, false)), nil)
	c := chain{"c", out["access_token"].(string), out["refresh_token"].(string)}
	g, _ := f.s.Grants(t.Context())
	id := g[0].ID
	const home, away = "198.51.100.7", "203.0.113.9"

	steps := []struct {
		name             string
		sources, blocked []string
		home, away       bool
	}{
		{"open", nil, nil, true, true},
		{"by country", []string{"@country:xa"}, nil, true, false},
		{"by asn", []string{"@asn:AS64501"}, nil, false, true},
		{"blocked wins", []string{"198.51.100.0/24"}, []string{"198.51.100.7"}, false, false},
		{"block only", nil, []string{"@country:XB"}, true, false},
		{"open again", nil, nil, true, true},
	}
	for _, st := range steps {
		gr, err := f.s.SetSources(t.Context(), id, st.sources, st.blocked)
		if err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		if len(gr.Sources) != len(st.sources) || len(gr.Blocked) != len(st.blocked) {
			t.Fatalf("%s: stored %v %v", st.name, gr.Sources, gr.Blocked)
		}
		if f.works(c, home) != st.home || f.works(c, away) != st.away {
			t.Fatalf("%s: live token home=%v away=%v", st.name, f.works(c, home), f.works(c, away))
		}
		for _, where := range []struct {
			ip string
			ok bool
		}{{home, st.home}, {away, st.away}} {
			code, out := f.refreshFrom(where.ip, c.refresh)
			if (code == http.StatusOK) != where.ok {
				t.Fatalf("%s: refresh from %s: %d", st.name, where.ip, code)
			}
			if code == http.StatusOK {
				c = chain{"c", out["access_token"].(string), out["refresh_token"].(string)}
				if f.works(c, home) != st.home || f.works(c, away) != st.away {
					t.Fatalf("%s: a refreshed token lost the sources", st.name)
				}
			}
		}
		if f.grants() != 1 {
			t.Fatalf("%s: a refused refresh dropped the connection", st.name)
		}
	}
	if _, err := f.s.SetSources(t.Context(), id, []string{"@country:Mars"}, nil); err == nil {
		t.Fatal("a bad source was stored")
	}
	if _, err := f.s.SetSources(t.Context(), "0193c7a0-0000-7000-8000-000000000000", nil, nil); err == nil {
		t.Fatal("an unknown connection was updated")
	}
}

func TestRefreshRacingASourcesEditKeepsTheNewSources(t *testing.T) {
	f := newFlow(t)
	var refused []string
	f.s.d.OnRefused = func(grant, name string, ip netip.Addr) { refused = append(refused, grant+" "+name+" "+ip.String()) }
	_, out := f.exchange(f.code(nil, ScopesFor(AccessWrite, false, false)), nil)
	c := chain{"c", out["access_token"].(string), out["refresh_token"].(string)}
	g, _ := f.s.Grants(t.Context())
	id := g[0].ID
	const home, away = "198.51.100.7", "203.0.113.9"
	if _, err := f.s.SetSources(t.Context(), id, []string{"@country:XA", "@country:XB"}, nil); err != nil {
		t.Fatal(err)
	}
	edited := false
	f.as.SetSourceResolver(netmatch.Resolver{Lookup: func(a netip.Addr) (string, uint32) {
		if !edited {
			edited = true
			if _, err := f.s.SetSources(t.Context(), id, []string{"@country:XA"}, nil); err != nil {
				t.Error(err)
			}
		}
		if netip.MustParsePrefix("198.51.100.0/24").Contains(a) {
			return "XA", 64500
		}
		return "XB", 64501
	}})
	code, out := f.refreshFrom(away, c.refresh)
	if code != http.StatusOK {
		t.Fatalf("refresh: %d", code)
	}
	c = chain{"c", out["access_token"].(string), out["refresh_token"].(string)}
	if !f.works(c, home) || f.works(c, away) {
		t.Fatalf("a token refreshed during the edit: home=%v away=%v", f.works(c, home), f.works(c, away))
	}
	if len(refused) != 0 {
		t.Fatalf("reported %q", refused)
	}
	if code, _ := f.refreshFrom(away, c.refresh); code != http.StatusBadRequest {
		t.Fatalf("refresh from a refused address: %d", code)
	}
	if len(refused) != 1 || !strings.HasPrefix(refused[0], id+" oauth-") || !strings.HasSuffix(refused[0], " "+away) {
		t.Fatalf("reported %q", refused)
	}
}
