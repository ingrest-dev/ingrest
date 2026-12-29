package firewall

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/minisign"
)

type signedServer struct {
	mu    sync.Mutex
	files map[string]string
}

func (f *signedServer) set(name, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if body == "" {
		delete(f.files, name)
		return
	}
	f.files[name] = body
}

func (f *signedServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, ok := f.files[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write([]byte(body))
}

func TestTrustedBotsListSequence(t *testing.T) {
	ctx := t.Context()
	pub, sec, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	files := &signedServer{files: map[string]string{}}
	srv := httptest.NewTLSServer(files)
	defer srv.Close()
	listURL := srv.URL + "/bots/trusted-bots.txt"
	saved := signedLists
	signedLists = map[string]string{listURL: strings.TrimSpace(pub.String())}
	t.Cleanup(func() { signedLists = saved })

	nft := &fakeNFT{}
	s := newService(t, nft)
	s.env.ListsDir = t.TempDir()
	c := srv.Client()
	c.CheckRedirect = httpsOnly
	s.client = c
	s.env.Countries = func([]string) (map[string][]netip.Prefix, error) {
		return map[string][]netip.Prefix{"XA": {netip.MustParsePrefix("66.0.0.0/8")}}, nil
	}
	s.trustedURL = listURL
	const plainID = "019a0000-0000-7000-8000-0000000000b2"
	cfg := Config{Enabled: true, Policy: "accept", GeoBlock: []string{"XA"}, Lists: []IPList{
		{ID: plainID, Name: "office", URL: srv.URL + "/office.txt", Use: listSource},
	}}
	files.set("/office.txt", "203.0.113.7\n")

	publish := func(body string, ts int64, file string) {
		files.set("/bots/trusted-bots.txt", body)
		files.set("/bots/trusted-bots.txt.minisig", sec.Sign([]byte(body), fmt.Sprintf("timestamp:%d\tfile:%s", ts, file)))
	}
	status := func() (trusted FirewallTrustedBots, plain ListStatus) {
		t.Helper()
		lists, err := s.Lists(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range lists {
			if l.ID == trustedID {
				t.Fatal("the trusted bots list shows among the user lists")
			}
			if l.ID == plainID {
				plain = l
			}
		}
		st, err := s.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return st.TrustedBots, plain
	}
	update := func() error {
		err := s.UpdateLists(ctx, true)
		for errors.Is(err, ErrListsBusy) {
			time.Sleep(10 * time.Millisecond)
			err = s.UpdateLists(ctx, true)
		}
		return err
	}
	step := func(name, wantErr string, wantEntries int, wantSigned int64, wantLoaded string) {
		t.Helper()
		err := update()
		trusted, plain := status()
		if wantErr == "" && err != nil || wantErr != "" && (err == nil || !strings.Contains(trusted.Error, wantErr)) {
			t.Fatalf("%s: err %v, list error %q, want %q", name, err, trusted.Error, wantErr)
		}
		if trusted.Entries != wantEntries {
			t.Fatalf("%s: %d entries, want %d", name, trusted.Entries, wantEntries)
		}
		if trusted.SignedAt == nil || trusted.SignedAt.Unix() != wantSigned {
			t.Fatalf("%s: signed at %v, want %d", name, trusted.SignedAt, wantSigned)
		}
		if plain.Error != "" || plain.Entries != 1 || plain.SignedAt != nil {
			t.Fatalf("%s: an unsigned list is affected: %+v", name, plain)
		}
		if !strings.Contains(nft.loaded, wantLoaded) {
			t.Fatalf("%s: %q not loaded:\n%s", name, wantLoaded, nft.loaded)
		}
		exception := strings.Index(nft.loaded, "ip saddr @trusted_bots4 tcp dport { 80, 443 }")
		geo := strings.Index(nft.loaded, "goto "+chainIntelDrop)
		if exception < 0 || geo < 0 || exception > geo {
			t.Fatalf("%s: the exception must come before the country block:\n%s", name, nft.loaded)
		}
	}

	base := time.Now().Add(-48 * time.Hour).Unix()
	ts := func(h int64) int64 { return base + h*3600 }

	publish("# bots\n66.249.64.0/27\n", ts(-20*24), "trusted-bots.txt")
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if err := update(); err == nil || !strings.Contains(err.Error(), "more than 14 days old") {
		t.Fatalf("a copy signed 22 days ago was accepted on a fresh list: %v", err)
	}

	publish("# bots\n66.249.64.0/27\n", ts(1), "trusted-bots.txt")
	step("first signed copy", "", 1, ts(1), "66.249.64.0/27")

	files.set("/bots/trusted-bots.txt", "# bots\n66.249.64.0/27\n66.0.0.0/16\n")
	step("body changed after signing", "signature check failed", 1, ts(1), "66.249.64.0/27")

	publish("66.249.64.0/27\n66.0.0.0/16\n", ts(2), "trusted-bots.txt")
	files.set("/bots/trusted-bots.txt.minisig", "")
	step("signature missing", "404", 1, ts(1), "66.249.64.0/27")

	publish("66.0.0.0/16\n", ts(0), "trusted-bots.txt")
	step("older copy replayed", "older than the one in use", 1, ts(1), "66.249.64.0/27")

	publish("66.0.0.0/16\n", ts(3), "other.txt")
	step("signature of another file", "not this list", 1, ts(1), "66.249.64.0/27")

	publish("# bots\n66.249.64.0/27\n66.249.70.0/24\n", ts(4), "trusted-bots.txt")
	step("newer copy", "", 2, ts(4), "66.249.70.0/24")

	step("same copy again", "", 2, ts(4), "66.249.70.0/24")

	publish("66.0.0.0/16\n", ts(24*400), "trusted-bots.txt")
	step("copy dated a year ahead", "in the future", 2, ts(4), "66.249.70.0/24")

	publish("# bots\n66.249.64.0/27\n", ts(5), "trusted-bots.txt")
	step("next real copy after a future one", "", 1, ts(5), "66.249.64.0/27")

	publish("# bots\n66.249.64.0/27\n66.249.71.0/24\n", ts(48+20), "trusted-bots.txt")
	if err := update(); err != nil {
		t.Fatalf("a copy signed 20 h ahead is within the allowed skew: %v", err)
	}
	trusted, _ := status()
	if now := time.Now().Unix(); trusted.Entries != 2 || trusted.SignedAt == nil || trusted.SignedAt.Unix() > now || trusted.SignedAt.Unix() < now-60 {
		t.Fatalf("a copy signed ahead must be stored as signed now: %+v", trusted)
	}
	publish("66.0.0.0/16\n", ts(48+26), "trusted-bots.txt")
	step("26 h ahead", "in the future", 2, trusted.SignedAt.Unix(), "66.249.71.0/24")
	time.Sleep(1100 * time.Millisecond)
	fresh := time.Now().Unix()
	publish("# bots\n66.249.64.0/27\n", fresh, "trusted-bots.txt")
	step("a correctly dated copy after one signed ahead", "", 1, fresh, "66.249.64.0/27")
}

func TestShownURLHidesSecrets(t *testing.T) {
	for raw, want := range map[string]string{
		"https://feed.example/list.txt?key=s3cret#x": "https://feed.example/list.txt",
		"https://u:p@feed.example/a/b.netset?":       "https://feed.example/a/b.netset",
		"https://feed.example/plain.txt":             "https://feed.example/plain.txt",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := shownURL(u); got != want {
			t.Errorf("%s: got %s, want %s", raw, got, want)
		}
	}
}

func TestFetchErrorsHideQuery(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://plain.example/next?token=t0ken", http.StatusFound)
	}))
	c := srv.Client()
	c.CheckRedirect = httpsOnly
	s := &Service{client: c}
	_, err := s.fetch(t.Context(), srv.URL+"/list.txt?key=s3cret", 1024)
	if err == nil || strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "t0ken") {
		t.Fatalf("redirect error shows a secret: %v", err)
	}
	srv.Close()
	_, err = s.fetch(t.Context(), srv.URL+"/list.txt?key=s3cret", 1024)
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("network error shows a secret: %v", err)
	}
}

func trustedService(t *testing.T, bots string) *Service {
	t.Helper()
	s := newService(t, &fakeNFT{})
	s.env.ListsDir = t.TempDir()
	s.trustedURL = "https://bots.invalid/trusted-bots.txt"
	s.env.Countries = func([]string) (map[string][]netip.Prefix, error) {
		return map[string][]netip.Prefix{"XA": {netip.MustParsePrefix("66.0.0.0/8")}, "XB": {netip.MustParsePrefix("198.51.100.0/24")}}, nil
	}
	s.env.Country = func(ip netip.Addr) string {
		switch {
		case netip.MustParsePrefix("66.0.0.0/8").Contains(ip):
			return "XA"
		case netip.MustParsePrefix("198.51.100.0/24").Contains(ip):
			return "XB"
		}
		return ""
	}
	if err := os.WriteFile(s.listPath(trustedID), []byte(bots), 0o600); err != nil {
		t.Fatal(err)
	}
	st := map[string]listState{trustedID: {URL: s.trustedURL, Use: listSource, Entries: 1, CheckedAt: time.Now()}}
	if err := s.saveListStates(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTrustedBotsSitePortsOnly(t *testing.T) {
	ctx := t.Context()
	s := trustedService(t, "66.249.64.0/27\n")
	const bot, other, xb = "66.249.64.5", "66.1.1.1", "198.51.100.9"
	type probe struct {
		ip    string
		port  int
		allow bool
	}
	steps := []struct {
		name   string
		edit   func(*Config)
		probes []probe
		set    bool
	}{
		{
			"country blocked", func(c *Config) { c.GeoBlock = []string{"XA"} },
			[]probe{{bot, 443, true}, {bot, 80, true}, {bot, 2222, false}, {other, 443, false}},
			true,
		},
		{
			"web only from XB", func(c *Config) { c.Access = []PortAccess{{Service: ServiceWeb, Sources: []string{"@country:XB"}}} },
			[]probe{{bot, 443, true}, {bot, 2222, false}, {other, 443, false}, {xb, 443, true}},
			true,
		},
		{
			"country block removed", func(c *Config) { c.GeoBlock = nil },
			[]probe{{bot, 443, true}, {bot, 2222, true}, {other, 443, false}, {xb, 443, true}},
			true,
		},
		{
			"web only from one address", func(c *Config) { c.Access = []PortAccess{{Service: ServiceWeb, Sources: []string{xb}}} },
			[]probe{{bot, 443, false}, {xb, 443, true}},
			false,
		},
		{"web only from XB, switch off", func(c *Config) {
			c.Access = []PortAccess{{Service: ServiceWeb, Sources: []string{"@country:XB"}}}
			c.TrustedBotsOff = true
		}, []probe{{bot, 443, false}, {xb, 443, true}}, false},
		{"switch on, drop rule by country", func(c *Config) {
			c.TrustedBotsOff = false
			c.Rules = []Rule{{Action: "drop", Protocol: "tcp", Ports: "443", Sources: []string{"@country:XA"}}}
		}, []probe{{bot, 443, false}, {bot, 80, true}, {xb, 443, true}}, true},
		{"ssh only from XB", func(c *Config) {
			c.Rules = nil
			c.Access = []PortAccess{{Service: "ssh", Sources: []string{"@country:XB"}}}
			c.GeoBlock = []string{"XA"}
		}, []probe{{bot, 2222, false}, {bot, 443, true}, {other, 443, false}}, true},
	}
	cfg := Config{Enabled: true, Policy: "drop"}
	for _, st := range steps {
		st.edit(&cfg)
		if _, err := s.Apply(ctx, cfg, false); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		if err := s.Confirm(ctx, ""); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		state, err := s.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		cfg = state.Config
		if state.TrustedBots.Needed != st.set {
			t.Fatalf("%s: needed %v, want %v", st.name, state.TrustedBots.Needed, st.set)
		}
		script := s.nft.(*fakeNFT).script()
		if strings.Contains(script, "set "+setTrusted+"4") != st.set {
			t.Fatalf("%s: trusted bots set rendered %v, want %v:\n%s", st.name, !st.set, st.set, script)
		}
		for line := range strings.Lines(script) {
			if strings.Contains(line, "saddr @"+setTrusted) && (strings.Contains(line, "2222") || strings.Contains(line, "24817") || strings.Contains(line, "5353")) {
				t.Fatalf("%s: trusted bots reach a non-site port: %s", st.name, line)
			}
		}
		for _, p := range st.probes {
			tr, err := s.Trace(ctx, p.ip, p.port, "tcp", false)
			if err != nil {
				t.Fatal(err)
			}
			if tr.Allowed != p.allow {
				t.Fatalf("%s: %s on %d allowed %v, want %v: %+v", st.name, p.ip, p.port, tr.Allowed, p.allow, tr.Steps)
			}
		}
	}
}

func TestTrustedBotsRenderOrder(t *testing.T) {
	ctx := t.Context()
	s := trustedService(t, "66.249.64.0/27\n2001:db8:b07::/48\n")
	cfg := Config{Enabled: true, Policy: "drop", GeoBlock: []string{"XA"}, Access: []PortAccess{{Service: ServiceWeb, Sources: []string{"@country:XB"}}}}
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	script := s.nft.(*fakeNFT).script()
	for _, want := range []string{
		"ip saddr @trusted_bots4 tcp dport { 80, 443 } fib daddr type local counter return comment \"trusted_bots\"",
		"ip6 saddr @trusted_bots6 tcp dport { 80, 443 } fib daddr type local counter return comment \"trusted_bots\"",
		"ip saddr @trusted_bots4 tcp dport 443 accept",
		"elements = { 66.249.64.0/27 }",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("missing %q:\n%s", want, script)
		}
	}
	intel := script[strings.Index(script, "chain "+chainIntel+" {"):]
	if skip, drop := strings.Index(intel, setTrusted), strings.Index(intel, "goto "+chainIntelDrop); skip < 0 || skip > drop {
		t.Fatalf("trusted bots must skip before the country drop:\n%s", intel)
	}
	web := script[strings.Index(script, "tcp dport 443 "):]
	if bots, xb := strings.Index(web, setTrusted), strings.Index(web, "country_xb"); bots < 0 || bots > xb {
		t.Fatalf("trusted bots must be accepted on the web row:\n%s", script)
	}
}

func TestTrustedBotsSkipAutomaticBans(t *testing.T) {
	ctx := t.Context()
	s := trustedService(t, "66.249.64.0/27\n")
	cfg := Config{Enabled: true, Policy: "accept", GeoBlock: []string{"XA"}}
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	res, err := s.Ban(ctx, BanInput{IP: "66.249.64.5", TTL: time.Hour, Source: "shield"})
	if err != nil || !res.Excepted {
		t.Fatalf("a trusted bot was banned: %+v %v", res, err)
	}
	cfg.TrustedBotsOff = true
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if res, err := s.Ban(ctx, BanInput{IP: "66.249.64.5", TTL: time.Hour, Source: "shield"}); err != nil || res.Excepted {
		t.Fatalf("switch off still spares the bot: %+v %v", res, err)
	}
}

func TestDropTrustedException(t *testing.T) {
	const id, other = "019a0000-0000-7000-8000-0000000000c1", "019a0000-0000-7000-8000-0000000000c2"
	lists := func() []IPList {
		return []IPList{{ID: id, Name: "Trusted bots", URL: TrustedBotsURL, Use: listSource}, {ID: other, Name: "office", URL: "https://office.example/list.txt", Use: listSource}}
	}
	tag := "@list:" + id
	steps := []struct {
		name       string
		in         Config
		changed    bool
		lists      int
		exceptions []string
		access     []PortAccess
	}{
		{"exception only", Config{Lists: lists(), Exceptions: []string{tag, "203.0.113.7"}}, true, 1, []string{"203.0.113.7"}, nil},
		{
			"web row with countries",
			Config{Lists: lists(), Access: []PortAccess{{Service: "web", Sources: []string{tag, "@country:XA"}}, {Service: "site:shop", Sources: []string{"@country:XB", tag}}}},
			true, 1, nil,
			[]PortAccess{{Service: "web", Sources: []string{"@country:XA"}}, {Service: "site:shop", Sources: []string{"@country:XB"}}},
		},
		{"web row with only the list", Config{Lists: lists(), Access: []PortAccess{{Service: "web", Sources: []string{tag}}}}, false, 2, nil, []PortAccess{{Service: "web", Sources: []string{tag}}}},
		{
			"ssh row",
			Config{Lists: lists(), Exceptions: []string{tag}, Access: []PortAccess{{Service: "ssh", Sources: []string{tag, "203.0.113.7"}}}},
			true, 2, nil,
			[]PortAccess{{Service: "ssh", Sources: []string{tag, "203.0.113.7"}}},
		},
		{"rule", Config{Lists: lists(), Rules: []Rule{{Sources: []string{tag}}}}, false, 2, nil, nil},
		{"disabled rule", Config{Lists: lists(), Rules: []Rule{{Disabled: true, Sources: []string{tag}}}}, false, 2, nil, nil},
		{"disabled outbound", Config{Lists: lists(), Outbound: []OutboundDeny{{Disabled: true, Destinations: []string{tag}}}}, false, 2, nil, nil},
		{
			"site row with an address",
			Config{Lists: lists(), Access: []PortAccess{{Service: "site:shop", Sources: []string{tag, "203.0.113.7"}}}},
			false, 2, nil,
			[]PortAccess{{Service: "site:shop", Sources: []string{tag, "203.0.113.7"}}},
		},
		{
			"switch off",
			Config{TrustedBotsOff: true, Lists: lists(), Access: []PortAccess{{Service: "web", Sources: []string{tag, "@country:XA"}}}},
			false, 2, nil,
			[]PortAccess{{Service: "web", Sources: []string{tag, "@country:XA"}}},
		},
		{"unused list", Config{Lists: lists()}, true, 1, nil, nil},
		{"block list", Config{Lists: []IPList{{ID: id, URL: TrustedBotsURL}, {ID: other, URL: "https://office.example/list.txt", Use: listSource}}}, false, 2, nil, nil},
	}
	for _, st := range steps {
		c := st.in
		if got := dropTrustedRefs(&c); got != st.changed || len(c.Lists) != st.lists || !slices.Equal(c.Exceptions, st.exceptions) ||
			!slices.EqualFunc(c.Access, st.access, func(a, b PortAccess) bool { return a.Service == b.Service && slices.Equal(a.Sources, b.Sources) }) {
			t.Fatalf("%s: changed %v, %+v", st.name, got, c)
		}
		if dropTrustedRefs(&c) {
			t.Fatalf("%s: second run changed the config: %+v", st.name, c)
		}
		if !slices.ContainsFunc(c.Lists, func(l IPList) bool { return l.ID == other }) {
			t.Fatalf("%s: dropped a list of the user: %+v", st.name, c.Lists)
		}
	}

	c := Config{Enabled: true, Policy: "accept", Lists: lists(), Exceptions: []string{tag}, Rules: []Rule{{Sources: []string{tag}}}}
	var fe *fielderr.Error
	if err := normalizeExceptions(&c); !errors.As(err, &fe) || fe.Field != "exceptions[0]" {
		t.Fatalf("trusted list as an exception: %v", err)
	}
	c.Exceptions = []string{"@list:" + other}
	if err := normalizeExceptions(&c); err != nil {
		t.Fatalf("own source list as an exception: %v", err)
	}

	ctx := t.Context()
	s := newService(t, &fakeNFT{})
	if err := s.save(ctx, Config{Enabled: true, Policy: "accept", GeoBlock: []string{"XA"}, Lists: lists(), Exceptions: []string{"@list:" + id}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	st, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Config.Lists) != 1 || st.Config.Exceptions != nil || st.Config.TrustedBotsOff {
		t.Fatalf("start did not move the exception: %+v", st.Config)
	}
}

func TestTrustedBotsLoadAtStartWhenMissing(t *testing.T) {
	ctx := t.Context()
	pub, sec, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	files := &signedServer{files: map[string]string{}}
	srv := httptest.NewTLSServer(files)
	defer srv.Close()
	listURL := srv.URL + "/bots/trusted-bots.txt"
	saved := signedLists
	signedLists = map[string]string{listURL: strings.TrimSpace(pub.String())}
	t.Cleanup(func() { signedLists = saved })
	body := "66.249.64.0/27\n"
	files.set("/bots/trusted-bots.txt", body)
	files.set("/bots/trusted-bots.txt.minisig", sec.Sign([]byte(body), fmt.Sprintf("timestamp:%d\tfile:trusted-bots.txt", time.Now().Unix())))

	s := newService(t, &fakeNFT{})
	s.env.ListsDir = t.TempDir()
	s.client = srv.Client()
	s.trustedURL = listURL
	if err := s.save(ctx, Config{Enabled: true, Policy: "accept", GeoBlock: []string{"XA"}}, nil); err != nil {
		t.Fatal(err)
	}
	s.updateStale(ctx)
	st, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.TrustedBots.Entries != 1 || st.TrustedBots.SignedAt == nil {
		t.Fatalf("missing list not loaded at start: %+v", st.TrustedBots)
	}
	files.set("/bots/trusted-bots.txt.minisig", "")
	s.updateStale(ctx)
	if st, _ := s.State(ctx); st.TrustedBots.Error != "" {
		t.Fatalf("a list on disk was fetched again: %+v", st.TrustedBots)
	}
}

func TestBanExceptionsForTheEdge(t *testing.T) {
	ctx := t.Context()
	s := trustedService(t, "66.249.64.0/27\n")
	s.env.ASNs = func([]uint32) (map[uint32][]netip.Prefix, error) {
		return map[uint32][]netip.Prefix{64500: {netip.MustParsePrefix("192.0.2.0/24")}}, nil
	}
	s.env.ASN = func(ip netip.Addr) uint32 {
		if netip.MustParsePrefix("192.0.2.0/24").Contains(ip) {
			return 64500
		}
		return 0
	}
	cfg := Config{Enabled: true, Policy: "accept", GeoBlock: []string{"XA"}, Exceptions: []string{"@country:XB", "@asn:64500", "203.0.113.0/24"}}
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	got, err := s.BanExceptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got.Nets, netip.MustParsePrefix("66.249.64.0/27")) || !slices.Contains(got.Nets, netip.MustParsePrefix("203.0.113.0/24")) ||
		!slices.Equal(got.Countries, []string{"XB"}) || !slices.Equal(got.ASNs, []uint32{64500}) {
		t.Fatalf("exceptions for edge holds: %+v", got)
	}
	targets := []netip.Prefix{
		netip.MustParsePrefix("66.249.64.5/32"), netip.MustParsePrefix("198.51.100.9/32"), netip.MustParsePrefix("203.0.113.9/32"),
		netip.MustParsePrefix("66.1.1.1/32"), netip.MustParsePrefix("2001:db8:1:2::/64"), netip.MustParsePrefix("192.0.2.7/32"),
	}
	exempt, err := s.Exempt(ctx, targets)
	if err != nil || !slices.Equal(exempt, []bool{true, true, true, false, false, true}) {
		t.Fatalf("exempt %v: %v %v", targets, exempt, err)
	}
	cfg.TrustedBotsOff = true
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.BanExceptions(ctx); slices.Contains(got.Nets, netip.MustParsePrefix("66.249.64.0/27")) {
		t.Fatalf("trusted bots switched off still skip edge holds: %+v", got)
	}
}
