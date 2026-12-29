package firewall

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestBlockedBy(t *testing.T) {
	ip := netip.MustParseAddr("198.51.100.20")
	base := accessInput{
		ess:    []Port{{Protocol: "tcp", Port: 24817}, {Protocol: "tcp", Port: 443}},
		caller: Caller{IP: ip, Iface: "eth0"},
		port:   24817,
	}
	cases := []struct {
		name string
		cfg  Config
		mod  func(*accessInput)
		want string
	}{
		{"disabled", Config{Policy: "drop", Rules: []Rule{{Action: "drop", Protocol: "tcp", Ports: "24817"}}}, nil, ""},
		{"essential port", Config{Enabled: true, Policy: "drop"}, nil, ""},
		{"drop rule before essentials", Config{Enabled: true, Policy: "accept", Rules: []Rule{{Action: "drop", Protocol: "tcp", Ports: "1-65535"}}}, nil, "rules[0]"},
		{"drop rule for other source", Config{Enabled: true, Rules: []Rule{{Action: "drop", Protocol: "tcp", Ports: "24817", Sources: []string{"203.0.113.0/24"}}}}, nil, ""},
		{"drop on other interface", Config{Enabled: true, Rules: []Rule{{Action: "drop", Protocol: "tcp", Ports: "24817", Interface: "eth1"}}}, nil, ""},
		{"drop on own interface", Config{Enabled: true, Rules: []Rule{{Action: "drop", Protocol: "any", Ports: "24817", Interface: "eth0"}}}, nil, "rules[0]"},
		{"accept first wins", Config{Enabled: true, Rules: []Rule{{Action: "accept", Protocol: "tcp", Ports: "24817", Sources: []string{"198.51.100.0/24"}}, {Action: "drop", Protocol: "tcp", Ports: "24817"}}}, nil, ""},
		{"country rule", Config{Enabled: true, Rules: []Rule{{Action: "reject", Protocol: "tcp", Sources: []string{"@country:XN"}}}}, func(in *accessInput) { in.country = "XN" }, "rules[0]"},
		{"geo block", Config{Enabled: true, GeoBlock: []string{"XN"}}, func(in *accessInput) { in.country = "XN" }, "geo_block"},
		{"geo block allowlisted", Config{Enabled: true, GeoBlock: []string{"XN"}}, func(in *accessInput) {
			in.country = "XN"
			in.allow = []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}
		}, ""},
		{"reputation list", Config{Enabled: true, Lists: []IPList{{ID: "l1"}}}, func(in *accessInput) {
			in.lists = map[string][]netip.Prefix{"l1": {netip.MustParsePrefix("198.51.100.0/22")}}
		}, "lists[0]"},
		{"policy drop on unlisted port", Config{Enabled: true, Policy: "drop"}, func(in *accessInput) { in.port = 8443 }, "policy"},
	}
	for _, c := range cases {
		in := base
		in.cfg = c.cfg
		if c.mod != nil {
			c.mod(&in)
		}
		if got := blockedBy(in); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func TestApplyRefusesLockout(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	me := Caller{IP: netip.MustParseAddr("198.51.100.20"), Ports: []int{24817}}
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Rules = []Rule{{Action: "accept", Ports: "80"}, {Action: "drop", Protocol: "tcp", Ports: "20000-30000"}}
	if err := normalize(&cfg); err != nil {
		t.Fatal(err)
	}
	var fe *fielderr.Error
	if err := s.CheckAccess(ctx, cfg, me); !errors.As(err, &fe) || fe.Field != "rules[1]" {
		t.Fatalf("lockout not refused: %v", err)
	}
	if err := s.CheckAccess(ctx, cfg, Caller{}); err != nil {
		t.Fatalf("local caller: %v", err)
	}
	if _, err := s.AddEntry(ctx, SetAllow, EntryInput{CIDR: "198.51.100.20"}, netip.Addr{}); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckAccess(ctx, cfg, me); err != nil {
		t.Fatalf("allowlisted caller refused: %v", err)
	}
}

func TestOwnLockoutWarnsAndApplies(t *testing.T) {
	s := newService(t, &fakeNFT{})
	ctx := t.Context()
	me := Caller{IP: netip.MustParseAddr("198.51.100.20"), Ports: []int{24817}}
	cfg := DefaultConfig()
	type lock struct {
		field string
		port  int
	}
	steps := []struct {
		name string
		edit func(*Config)
		want []lock
	}{
		{"enable", func(c *Config) { c.Enabled = true }, nil},
		{"drop my network on the panel port", func(c *Config) {
			c.Rules = []Rule{{Action: "drop", Protocol: "tcp", Ports: "24817", Sources: []string{"198.51.100.0/24"}}}
		}, []lock{{"rules[0]", 24817}}},
		{"panel sources elsewhere too", func(c *Config) {
			c.Access = []PortAccess{{Service: ServicePanel, Sources: []string{"203.0.113.0/24"}}}
		}, []lock{{"access[0]", 0}, {"rules[0]", 24817}}},
		{"panel sources back", func(c *Config) { c.Access = nil }, []lock{{"rules[0]", 24817}}},
		{"rule only for another port", func(c *Config) { c.Rules[0].Ports = "8080" }, nil},
		{"firewall off", func(c *Config) { c.Enabled = false }, nil},
	}
	for _, step := range steps {
		step.edit(&cfg)
		next := cfg
		if err := normalize(&next); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		locks, err := s.Lockouts(ctx, next, me)
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		var got []lock
		for _, l := range locks {
			if l.Address != "198.51.100.20" || l.Message == "" {
				t.Fatalf("%s: lockout %+v", step.name, l)
			}
			got = append(got, lock{l.Field, l.Port})
		}
		if !slices.Equal(got, step.want) {
			t.Fatalf("%s: lockouts %v, want %v", step.name, got, step.want)
		}
		if err := s.CheckAccess(ctx, next, me); (err != nil) != (len(step.want) > 0) {
			t.Fatalf("%s: CheckAccess %v", step.name, err)
		}
		if _, err := s.Apply(ctx, next, false); err != nil && !errors.Is(err, ErrNoChange) {
			t.Fatalf("%s: apply refused: %v", step.name, err)
		}
		if st, _ := s.State(ctx); st.Pending != nil {
			if err := s.Confirm(ctx, ""); err != nil {
				t.Fatalf("%s: confirm refused: %v", step.name, err)
			}
		}
	}
}

func TestConfirmAfterDeadline(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Rules = []Rule{{Action: "drop", Ports: "9000"}}
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.disarm()
	s.mu.Unlock()
	s.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	if err := s.Confirm(ctx, ""); !errors.Is(err, ErrExpired) {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(nft.script(), "9000") {
		t.Fatal("expired change still loaded")
	}
}

func TestExpireEarlyRearms(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Rules = []Rule{{Action: "drop", Ports: "9000"}}
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.disarm()
	s.mu.Unlock()
	s.now = func() time.Time { return time.Now().Add(-time.Minute) }
	if err := s.expire(ctx); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	armed := s.timer != nil
	s.disarm()
	s.mu.Unlock()
	if !armed {
		t.Fatal("early expiry left the change without a timer")
	}
	if st, _ := s.State(ctx); st.Pending == nil {
		t.Fatal("early expiry reverted the change")
	}
}

func TestBlocklistBeforeEstablished(t *testing.T) {
	out := render(renderInput{Config: Config{Enabled: true, Policy: "drop", Containers: true}})
	for _, chain := range []string{"chain input", "chain forward"} {
		body := out[strings.Index(out, chain):]
		block := strings.Index(body, "@blocklist4 ct direction original counter drop")
		est := strings.Index(body, "ct state established,related accept")
		if block < 0 || est < 0 || block > est {
			t.Fatalf("%s: blocklist must drop before established connections\n%s", chain, out)
		}
	}
}

func TestDiffSummarizesSets(t *testing.T) {
	var many []string
	for i := range 50 {
		many = append(many, netip.AddrFrom4([4]byte{1, 2, 3, byte(i)}).String())
	}
	a := "set x {\n    elements = { 9.9.9.9 }\n}\n"
	b := "set x {\n    elements = { " + strings.Join(many, ", ") + " }\n}\n"
	d := diff(a, b)
	if strings.Contains(d, "1.2.3.40") || !strings.Contains(d, "50 elements") || !strings.Contains(d, "9.9.9.9") {
		t.Fatal(d)
	}
}

func TestListRedirectsStayHTTPS(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("5.5.5.5\n")) }))
	defer plain.Close()
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/list.txt", http.StatusFound)
	}))
	defer tls.Close()
	s := newService(t, &fakeNFT{})
	c := tls.Client()
	c.CheckRedirect = httpsOnly
	s.client = c
	if _, err := s.fetchList(t.Context(), IPList{URL: tls.URL}); err == nil || !strings.Contains(err.Error(), "not a plain https URL") {
		t.Fatalf("redirect to http followed: %v", err)
	}
}

func TestParseListSkipsTimes(t *testing.T) {
	list, _, err := parseList(strings.NewReader("2026-10-28 12:34:56 5.8.10.7 ssh\n"), false)
	if err != nil || len(list) != 1 || list[0].String() != "5.8.10.7/32" {
		t.Fatalf("%v %v", list, err)
	}
}

func TestListsSpareSessions(t *testing.T) {
	dir := t.TempDir()
	s := newService(t, &fakeNFT{})
	s.env.ListsDir = dir
	s.env.Protected = func(context.Context) []netip.Addr { return []netip.Addr{netip.MustParseAddr("5.8.10.7")} }
	if err := os.WriteFile(filepath.Join(dir, "l1.txt"), []byte("5.8.10.0/24\n6.6.6.0/24\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := s.listPrefixes(t.Context(), Config{Lists: []IPList{{ID: "l1"}}})["l1"]
	if len(got) != 1 || got[0].String() != "6.6.6.0/24" {
		t.Fatalf("got %v", got)
	}
}

func TestSSHPortsFallback(t *testing.T) {
	s := newService(t, &fakeNFT{})
	ctx := t.Context()
	fail := false
	s.env.SSHPorts = func(context.Context) ([]int, error) {
		if fail {
			return nil, errors.New("Missing privilege separation directory")
		}
		return []int{2222}, nil
	}
	if p := s.sshPorts(ctx); len(p) != 1 || p[0] != 2222 {
		t.Fatal(p)
	}
	fail = true
	s.savedSSH = nil
	if p := s.sshPorts(ctx); len(p) != 1 || p[0] != 2222 {
		t.Fatalf("fallback ignored the last known port: %v", p)
	}
}

func TestEvaluateInterfaceRule(t *testing.T) {
	cfg := Config{Enabled: true, Policy: "drop", Rules: []Rule{{ID: "ts", Protocol: "tcp", Ports: "42010", Interface: "tailscale0", Action: "accept"}}}
	if st, _ := evaluate(cfg, nil, FamilyIPv4, "tcp", 42010, false); st != StatusRestricted {
		t.Fatalf("interface-only port shown as %s", st)
	}
}

func TestDeleteEntryKeepsRowWhenNftFails(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	cfg := DefaultConfig()
	cfg.Enabled = true
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	e, err := s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "203.0.113.9"}, netip.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	nft.failOn = "delete element"
	if err := s.DeleteEntry(ctx, SetBlock, e.ID, Caller{}); err == nil {
		t.Fatal("nft failure ignored")
	}
	if list, _ := s.Entries(ctx, SetBlock); len(list) != 1 {
		t.Fatal("entry removed from the database although nft still has it")
	}
}

func changesNFT(cmd string) bool {
	return !strings.HasPrefix(cmd, "list ") && !strings.HasPrefix(cmd, "-t list ") && !strings.HasPrefix(cmd, "-j ")
}

func TestEntryEditsStayConsistent(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	cfg := DefaultConfig()
	cfg.Enabled = true
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	var lifted int
	s.OnEntryLifted(func(context.Context, string, string) { lifted++ })
	nft.failAfter = "add element"
	if _, err := s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "203.0.113.10"}, netip.Addr{}); err == nil {
		t.Fatal("a failed nft add was accepted")
	}
	nft.failAfter = ""
	if list, _ := s.Entries(ctx, SetBlock); len(list) != 0 || nft.has(setName(SetBlock, "203.0.113.10"), "203.0.113.10") {
		t.Fatalf("a refused add left the entry %v or its element behind", list)
	}
	for _, resyncFails := range []bool{false, true} {
		nft.failOn = "add element"
		if resyncFails {
			nft.checkFn = func(script string) ([]byte, error) {
				if strings.HasPrefix(script, "flush set") {
					return nil, errors.New("nft busy")
				}
				return nil, nil
			}
		}
		if _, err := s.st.DB.ExecContext(ctx, `CREATE TRIGGER keep BEFORE DELETE ON firewall_entries BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
			t.Fatal(err)
		}
		kept, err := s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "203.0.113.11"}, netip.Addr{})
		nft.failOn, nft.checkFn = "", nil
		if _, derr := s.st.DB.ExecContext(ctx, `DROP TRIGGER keep`); derr != nil {
			t.Fatal(derr)
		}
		if err != nil {
			t.Fatalf("resync fails %v: an add whose rollback failed is stored, so the call must say so: %v", resyncFails, err)
		}
		if s.setsStale != resyncFails {
			t.Fatalf("resync fails %v: sets stale %v", resyncFails, s.setsStale)
		}
		s.guard(ctx, 1)
		if !nft.has(setName(SetBlock, "203.0.113.11"), "203.0.113.11") {
			t.Fatalf("resync fails %v: the stored entry is not enforced", resyncFails)
		}
		if err := s.DeleteEntry(ctx, SetBlock, kept.ID, Caller{}); err != nil || nft.has(setName(SetBlock, "203.0.113.11"), "203.0.113.11") {
			t.Fatalf("removing the kept entry: %v", err)
		}
	}
	e, err := s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "203.0.113.9", TTL: time.Hour}, netip.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	type state struct {
		comment string
		expiry  *time.Time
		present bool
	}
	want := state{expiry: e.ExpiresAt, present: true}
	ttl := func(d time.Duration) *time.Duration { return &d }
	text := func(s string) *string { return &s }
	vanish := func(on bool) {
		q := `DROP TRIGGER IF EXISTS vanish`
		if on {
			q = `CREATE TRIGGER vanish BEFORE UPDATE ON firewall_entries BEGIN SELECT RAISE(IGNORE); END`
		}
		if _, err := s.st.DB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	fail := func(op string, on bool) {
		q := `DROP TRIGGER IF EXISTS fail_` + op
		if on {
			q = `CREATE TRIGGER fail_` + op + ` BEFORE ` + op + ` ON firewall_entries BEGIN SELECT RAISE(ABORT, 'disk full'); END`
		}
		if _, err := s.st.DB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	steps := []struct {
		name, failOn string
		failAfter    string
		lostRestore  bool
		goneRestore  bool
		resyncFails  bool
		cancel       bool
		dbFail       string
		vanish       bool
		expire       bool
		update       *EntryUpdate
		lift         bool
		next         func(*state, *Entry)
	}{
		{name: "comment only", update: &EntryUpdate{Comment: text("noted")}, next: func(w *state, r *Entry) { w.comment = "noted" }},
		{name: "shorten, nft delete fails", failOn: "delete element", update: &EntryUpdate{TTL: ttl(time.Minute)}},
		{name: "shorten, nft add fails", failOn: "add element", update: &EntryUpdate{TTL: ttl(time.Minute)}},
		{name: "shorten, row purged meanwhile", vanish: true, update: &EntryUpdate{TTL: ttl(time.Minute)}},
		{name: "shorten, request canceled mid-way", cancel: true, update: &EntryUpdate{TTL: ttl(time.Minute)}},
		{name: "shorten, nft delete commits then fails", failAfter: "delete element", update: &EntryUpdate{TTL: ttl(time.Minute)}},
		{name: "make permanent", update: &EntryUpdate{TTL: ttl(0)}, next: func(w *state, r *Entry) { w.expiry = nil }},
		{name: "make temporary", update: &EntryUpdate{TTL: ttl(time.Hour), Comment: text("back")}, lift: true, next: func(w *state, r *Entry) {
			w.comment, w.expiry = "back", r.ExpiresAt
		}},
		{name: "shorten, rollback write fails", failOn: "add element", lostRestore: true, update: &EntryUpdate{TTL: ttl(30 * time.Minute)}, lift: true, next: func(w *state, r *Entry) {
			w.expiry = r.ExpiresAt
		}},
		{name: "shorten, rollback write and resync fail", failOn: "add element", lostRestore: true, resyncFails: true, update: &EntryUpdate{TTL: ttl(20 * time.Minute)}, lift: true, next: func(w *state, r *Entry) {
			w.expiry = r.ExpiresAt
		}},
		{name: "change ttl, row gone before rollback", failOn: "add element", goneRestore: true, update: &EntryUpdate{TTL: ttl(2 * time.Hour)}},
		{name: "change ttl, set resync fails", failOn: "add element", resyncFails: true, update: &EntryUpdate{TTL: ttl(3 * time.Hour)}},
		{name: "extend", update: &EntryUpdate{TTL: ttl(48 * time.Hour)}, next: func(w *state, r *Entry) { w.expiry = r.ExpiresAt }},
		{name: "shorten", update: &EntryUpdate{TTL: ttl(time.Minute)}, lift: true, next: func(w *state, r *Entry) { w.expiry = r.ExpiresAt }},
		{name: "delete, nft fails", failOn: "delete element"},
		{name: "delete, nft delete commits then fails", failAfter: "delete element"},
		{name: "delete, request canceled mid-way", cancel: true},
		{name: "delete, database fails", dbFail: "DELETE"},
		{name: "edit after expiry", expire: true, update: &EntryUpdate{TTL: ttl(time.Hour), Comment: text("late")}},
		{name: "comment after expiry", update: &EntryUpdate{Comment: text("late")}},
		{name: "delete after expiry", lift: true},
	}
	expired := false
	for _, st := range steps {
		if st.expire {
			expired = true
			s.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
		}
		nft.failOn, nft.failAfter = st.failOn, st.failAfter
		vanish(st.vanish)
		if st.dbFail != "" {
			fail(st.dbFail, true)
		}
		sctx, cancel := context.WithCancel(ctx)
		nft.after = func(cmd string) {
			if !strings.HasPrefix(cmd, "delete element") {
				return
			}
			switch {
			case st.cancel:
				cancel()
			case st.lostRestore:
				fail("UPDATE", true)
			case st.goneRestore:
				vanish(true)
			}
		}
		if st.resyncFails {
			nft.checkFn = func(script string) ([]byte, error) {
				if strings.HasPrefix(script, "flush set") {
					return nil, errors.New("nft busy")
				}
				return nil, nil
			}
		}
		before, calls := lifted, len(nft.calls)
		var reply *Entry
		var err error
		if st.update != nil {
			reply, err = s.UpdateEntry(sctx, SetBlock, e.ID, *st.update, Caller{})
		} else {
			err = s.DeleteEntry(sctx, SetBlock, e.ID, Caller{})
		}
		cancel()
		nft.after, nft.failAfter, nft.checkFn, nft.failOn = nil, "", nil, ""
		vanish(false)
		fail("UPDATE", false)
		if st.dbFail != "" {
			fail(st.dbFail, false)
		}
		if st.resyncFails {
			if !s.setsStale {
				t.Fatalf("%s: a failed set resync must be retried", st.name)
			}
			s.guard(ctx, 1)
			if s.setsStale {
				t.Fatalf("%s: the guard did not resync the sets", st.name)
			}
		}
		missing := st.vanish || expired && st.update != nil
		ok := err == nil
		if ok != (st.lostRestore || st.failOn == "" && st.failAfter == "" && !st.cancel && st.dbFail == "" && !missing) {
			t.Fatalf("%s: %v", st.name, err)
		}
		if st.goneRestore && errors.Is(err, ErrNotFound) {
			t.Fatalf("%s: an nft failure must not read as not found: %v", st.name, err)
		}
		if missing && (!errors.Is(err, ErrNotFound) || slices.ContainsFunc(nft.calls[calls:], changesNFT)) {
			t.Fatalf("%s: a gone entry must answer not found and leave nft alone: %v %v", st.name, err, nft.calls[calls:])
		}
		if ok && st.update == nil {
			want.present = false
		} else if ok && st.next != nil {
			st.next(&want, reply)
		}
		if st.goneRestore {
			row, err := s.st.Q.GetFirewallEntry(ctx, db.GetFirewallEntryParams{ID: e.ID, NodeID: store.LocalNode})
			if err != nil {
				t.Fatal(err)
			}
			want.expiry = entryOut(row).ExpiresAt
		}
		if got := lifted - before; got != map[bool]int{true: 1}[ok && st.lift] {
			t.Fatalf("%s: lift reported %d times", st.name, got)
		}
		active, _ := s.Entries(ctx, SetBlock)
		if !expired && nft.has(setName(SetBlock, "203.0.113.9"), "203.0.113.9") != (len(active) == 1) {
			t.Fatalf("%s: nft has the element = %v, active entries %v", st.name, len(active) != 1, active)
		}
		if !expired && len(active) == 1 && nft.timeout(setName(SetBlock, "203.0.113.9"), "203.0.113.9") != (active[0].ExpiresAt != nil) {
			t.Fatalf("%s: nft timeout differs from the stored expiry %+v", st.name, active[0])
		}
		row, gerr := s.st.Q.GetFirewallEntry(ctx, db.GetFirewallEntryParams{ID: e.ID, NodeID: store.LocalNode})
		if !want.present {
			if !errors.Is(gerr, sql.ErrNoRows) {
				t.Fatalf("%s: entry still stored: %+v", st.name, row)
			}
			continue
		}
		if gerr != nil {
			t.Fatal(gerr)
		}
		stored := entryOut(row)
		if stored.Comment != want.comment || (stored.ExpiresAt == nil) != (want.expiry == nil) || stored.ExpiresAt != nil && !stored.ExpiresAt.Equal(*want.expiry) {
			t.Fatalf("%s: stored %+v, want %+v", st.name, stored, want)
		}
		if ok && st.update != nil && (reply.Comment != stored.Comment || (reply.ExpiresAt == nil) != (stored.ExpiresAt == nil) || reply.ExpiresAt != nil && !reply.ExpiresAt.Equal(*stored.ExpiresAt)) {
			t.Fatalf("%s: reply %+v differs from the stored entry %+v", st.name, reply, stored)
		}
	}
}

func TestFailedConfirmKeepsTheTimer(t *testing.T) {
	s := newService(t, &fakeNFT{})
	ctx := t.Context()
	cfg := DefaultConfig()
	cfg.Enabled = true
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.st.DB.ExecContext(ctx, `CREATE TRIGGER no_save BEFORE UPDATE ON firewall_state BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, ""); err == nil {
		t.Fatal("confirm succeeded without saving")
	}
	s.mu.Lock()
	armed := s.timer != nil
	s.mu.Unlock()
	if !armed {
		t.Fatal("a failed confirm disarmed the rollback")
	}
}

func TestRemoteCallerIsTheController(t *testing.T) {
	s := newService(t, &fakeNFT{})
	browser, controller := netip.MustParseAddr("198.51.100.20"), netip.MustParseAddr("100.64.0.1")
	ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Source: auth.SourceUI, Actor: "admin@main", SessionID: "remote:main:s1", Remote: true, IP: browser})
	ctx = httpx.WithAgentPeer(ctx, controller)
	ctx = context.WithValue(ctx, http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("100.64.0.2"), Port: 51234})
	if c := s.caller(ctx); c.IP != controller || len(c.Ports) != 0 {
		t.Fatalf("remote caller %+v", c)
	}
	cfg := DefaultConfig()
	cfg.Enabled, cfg.Policy = true, "drop"
	cfg.Rules = []Rule{{Action: "drop", Protocol: "tcp", Ports: "1-65535"}}
	if err := normalize(&cfg); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckAccess(ctx, cfg, s.caller(ctx)); err != nil {
		t.Fatalf("inbound rules cannot cut the outgoing tunnel, yet the change was refused: %v", err)
	}
	if _, err := s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "100.64.0.0/10"}, s.caller(ctx).IP); err == nil {
		t.Fatal("a blocklist entry covering the controller was accepted")
	}
	local := auth.WithPrincipal(t.Context(), &auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s1", IP: browser})
	if c := s.caller(local); c.IP != browser || !slices.Contains(c.Ports, 24817) {
		t.Fatalf("local caller %+v", c)
	}
}

func TestListFileSurvivesARevertedRemoval(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("5.5.5.0/24\n")) }))
	defer srv.Close()
	nft := &fakeNFT{}
	s := newService(t, nft)
	s.env.ListsDir = t.TempDir()
	s.client = srv.Client()
	ctx := t.Context()
	update := func(step string) {
		t.Helper()
		for {
			err := s.UpdateLists(ctx, true)
			if errors.Is(err, ErrListsBusy) {
				time.Sleep(5 * time.Millisecond)
				continue
			}
			if err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			return
		}
	}
	confirmedHasList := func(step string) {
		t.Helper()
		st, err := s.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.listPrefixes(ctx, st.Config)[blockListID]; len(st.Config.Lists) > 0 && len(got) != 1 {
			t.Fatalf("%s: the confirmed block list has no data: %v", step, got)
		}
	}
	cfg := Config{Enabled: true, Policy: "accept", Lists: []IPList{{ID: blockListID, Name: "bad", URL: srv.URL + "/bad"}}}
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	update("subscribed")
	confirmedHasList("subscribed")

	without := cfg
	without.Lists = nil
	if _, err := s.Apply(ctx, without, false); err != nil {
		t.Fatal(err)
	}
	update("removal pending")
	confirmedHasList("removal pending")
	if err := s.Revert(ctx); err != nil {
		t.Fatal(err)
	}
	confirmedHasList("removal reverted")
	if !strings.Contains(nft.script(), "5.5.5.0/24") {
		t.Fatalf("the restored rules lost the list:\n%s", nft.script())
	}

	if _, err := s.Apply(ctx, without, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	update("removal confirmed")
	if _, err := os.Stat(s.listPath(blockListID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an unsubscribed list stays on disk: %v", err)
	}
}

func TestDryRunKeepsTheRenderedWorkloads(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	addr := netip.MustParseAddr("172.17.0.2")
	s.env.Workloads = func(context.Context) (Workloads, error) {
		return Workloads{Containers: map[string][]netip.Addr{"web": {addr}}}, nil
	}
	cfg := Config{Enabled: true, Policy: "accept", Outbound: []OutboundDeny{{Target: DenyTarget{Kind: TargetContainer, Name: "web"}, Destinations: []string{"1.1.1.1"}}}}
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(nft.script(), "172.17.0.2") {
		t.Fatalf("container address missing:\n%s", nft.script())
	}
	addr = netip.MustParseAddr("172.17.0.3")
	if _, err := s.Apply(ctx, cfg, true); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(nft.script(), "172.17.0.3") {
		t.Fatal("a dry run loaded rules")
	}
	s.refreshWorkloads(ctx)
	if !strings.Contains(nft.script(), "172.17.0.3") {
		t.Fatalf("the new container address never reached the kernel after a dry run:\n%s", nft.script())
	}
}

func TestTraceSeesForwards(t *testing.T) {
	cfg := Config{Enabled: true, Policy: "drop", Containers: true, Forwards: []Forward{
		{Protocol: "tcp", Port: 18110, TargetPort: 18111, Interface: "wg0"},
		{Protocol: "tcp", Port: 18080, TargetAddr: "192.0.2.10", TargetPort: 80},
		{Protocol: "tcp", Port: 18090, TargetPort: 18091},
		{Protocol: "tcp", Port: 18100, TargetPort: 18101, Disabled: true},
		{Protocol: "tcp", Port: 18120, TargetAddr: "192.0.2.10", TargetPort: 80, Interface: "wg0"},
	}}
	if err := normalize(&cfg); err != nil {
		t.Fatal(err)
	}
	ip := netip.MustParseAddr("203.0.113.9")
	cases := []struct {
		port    int
		iface   string
		forward bool
		want    string
	}{
		{18080, "eth0", true, "accept forwards[1]"},
		{18080, "eth0", false, "drop policy"},
		{18090, "eth0", false, "accept forwards[2]"},
		{18090, "eth0", true, "drop policy"},
		{18100, "eth0", false, "drop policy"},
		{18110, "wg0", false, "accept forwards[0]"},
		{18110, "eth0", false, "drop policy"},
		{18120, "wg0", true, "accept forwards[4]"},
		{18120, "eth0", true, "drop policy"},
	}
	for _, c := range cases {
		steps := trace(accessInput{cfg: cfg, caller: Caller{IP: ip, Iface: c.iface}, port: c.port, proto: "tcp", forward: c.forward})
		last := steps[len(steps)-1]
		if got := last.Verdict + " " + last.Field; got != c.want {
			t.Errorf("%d %s forward=%t: got %s, want %s", c.port, c.iface, c.forward, got, c.want)
		}
	}
}

func TestParseListMappedPrefixes(t *testing.T) {
	list, _, err := parseList(strings.NewReader("::ffff:508:a00/120\n::ffff:606:606\n::ffff:0:0/96\n"), false)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(list))
	for i, p := range list {
		got[i] = p.String()
	}
	if strings.Join(got, ",") != "5.8.10.0/24,6.6.6.6/32" {
		t.Fatalf("got %v", got)
	}
}

func TestExposureRestrictedPanel(t *testing.T) {
	cfg := Config{Enabled: true, Policy: "drop"}
	ess := []Port{{Protocol: "tcp", Port: 24817, Sources: []string{"10.0.0.0/8"}}, {Protocol: "tcp", Port: 22}}
	if st, via := evaluate(cfg, ess, FamilyIPv4, "tcp", 24817, false); st != StatusRestricted || via != "essential" {
		t.Fatalf("limited panel port: %s %s", st, via)
	}
	if st, _ := evaluate(cfg, ess, FamilyIPv4, "tcp", 22, false); st != StatusPublic {
		t.Fatalf("open essential: %s", st)
	}
}

func TestFailedRefreshKeepsTheRenderedWorkloads(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	w := Workloads{Bridges: map[string]string{"web": "br-aaa"}}
	s.env.Workloads = func(context.Context) (Workloads, error) { return w, nil }
	cfg := Config{Enabled: true, Policy: "accept", Outbound: []OutboundDeny{{Target: DenyTarget{Kind: TargetNetwork, Name: "web"}, Destinations: []string{"1.1.1.1"}}}}
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	w.Bridges = map[string]string{"web": "br-bbb"}
	nft.checkFn = func(string) ([]byte, error) { return []byte("check failed"), errors.New("exit status 1") }
	s.refreshWorkloads(ctx)
	if strings.Contains(nft.script(), "br-bbb") {
		t.Fatal("rules that failed the check were loaded")
	}
	nft.checkFn = nil
	s.refreshWorkloads(ctx)
	if !strings.Contains(nft.script(), "br-bbb") {
		t.Fatalf("the new bridge never reached the kernel after a failed refresh:\n%s", nft.script())
	}

	w.Bridges = map[string]string{"web": "br-ccc"}
	nft.mu.Lock()
	nft.failOn = "-f -"
	nft.mu.Unlock()
	s.refreshWorkloads(ctx)
	nft.mu.Lock()
	nft.failOn, nft.loaded = "", ""
	nft.mu.Unlock()
	s.refreshWorkloads(ctx)
	if !strings.Contains(nft.script(), "br-ccc") {
		t.Fatal("a refresh whose load failed was never retried")
	}
}

func TestDryRunLeavesNoHeldSources(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	s.env.ListsDir = t.TempDir()
	ctx := t.Context()
	cfg := Config{Enabled: true, Policy: "accept", Rules: []Rule{{Action: "only", Protocol: "tcp", Ports: "8443", Sources: []string{"@list:" + blockListID}}}, Lists: []IPList{{ID: blockListID, Name: "office", URL: "https://example.com/office", Use: "source"}}}
	if err := os.MkdirAll(filepath.Join(s.env.ListsDir, "only"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.onlyPath("@list:"+blockListID), []byte(`["10.0.0.0/8"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := writeList(s.listPath(blockListID), []netip.Prefix{netip.MustParsePrefix("10.1.1.1/32")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(ctx, cfg, true); err != nil {
		t.Fatal(err)
	}
	if held := s.held.Load(); held != nil && len(*held) > 0 {
		t.Fatalf("a dry run reported held sources: %v", *held)
	}
}

func TestListsRefreshOnEveryLoopRun(t *testing.T) {
	var fetches atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetches.Add(1)
		_, _ = w.Write([]byte("5.5.5.0/24\n"))
	}))
	defer srv.Close()
	nft := &fakeNFT{}
	s := newService(t, nft)
	s.env.ListsDir = t.TempDir()
	s.client = srv.Client()
	ctx := t.Context()
	cfg := Config{Enabled: true, Policy: "accept", Lists: []IPList{{ID: blockListID, Name: "bad", URL: srv.URL + "/bad"}}}
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for fetches.Load() == 0 || s.listsBusy() {
		if time.Now().After(deadline) {
			t.Fatal("the lists were never fetched after the confirm")
		}
		time.Sleep(5 * time.Millisecond)
	}
	start := time.Now()
	update := func(step string, at time.Duration, want int32) {
		t.Helper()
		s.now = func() time.Time { return start.Add(at) }
		for {
			before := fetches.Load()
			err := s.UpdateLists(ctx, false)
			if errors.Is(err, ErrListsBusy) {
				time.Sleep(5 * time.Millisecond)
				continue
			}
			if err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			if got := fetches.Load() - before; got != want {
				t.Fatalf("%s: %d fetches, want %d", step, got, want)
			}
			return
		}
	}
	update("same run again", time.Second, 0)
	update("next loop run started a few seconds early", ListRefresh-5*time.Second, 1)
	update("right after", ListRefresh, 0)
	update("loop run after that", 2*ListRefresh, 1)
}

func TestHostSyncFailureKeepsTheLoadedState(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	w := Workloads{Bridges: map[string]string{"web": "br-aaa"}}
	s.env.Workloads = func(context.Context) (Workloads, error) { return w, nil }
	cfg := Config{Enabled: true, Policy: "accept", Outbound: []OutboundDeny{{Target: DenyTarget{Kind: TargetNetwork, Name: "web"}, Destinations: []string{"1.1.1.1"}}}}
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	s.env.Cmd = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if slices.Contains(args, "-S") {
			return []byte("-A DOCKER-USER -j ACCEPT -m comment --comment \"" + dockerRuleTag + "stale\"\n"), nil
		}
		if slices.Contains(args, "-D") {
			return []byte("busy"), errors.New("exit status 4")
		}
		return nil, nil
	}
	w.Bridges = map[string]string{"web": "br-bbb"}
	s.refreshWorkloads(ctx)
	if !strings.Contains(nft.script(), "br-bbb") {
		t.Fatal("the new bridge was not loaded")
	}
	if got := s.renderState().loads.Bridges["web"]; got != "br-bbb" {
		t.Fatalf("render state %q after a host sync failure, want the loaded br-bbb", got)
	}
	installs := s.installs
	s.refreshWorkloads(ctx)
	if s.installs != installs {
		t.Fatal("an unchanged workload shape reloaded the whole table after a host sync failure")
	}
}

func TestHostSyncFailureNeverWipesTheTable(t *testing.T) {
	nft := &fakeNFT{listing: ruleListing(3)}
	s := newService(t, nft)
	board := drift.New()
	s.env.Drift = board
	ctx := t.Context()
	cfg := Config{Enabled: true, Policy: "accept"}
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	s.env.Cmd = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if slices.Contains(args, "-S") {
			return []byte("-A DOCKER-USER -j ACCEPT -m comment --comment \"" + dockerRuleTag + "stale\"\n"), nil
		}
		if slices.Contains(args, "-D") {
			return []byte("busy"), errors.New("exit status 4")
		}
		return nil, nil
	}
	intact := func(step string) {
		t.Helper()
		if l := nft.script(); l == resetScript() || !strings.Contains(l, "table inet "+Table+" {") {
			t.Fatalf("%s: the ingrest table was wiped after a host sync failure", step)
		}
	}
	if err := s.Start(ctx); err == nil {
		t.Fatal("start hid the host sync failure")
	}
	intact("start")
	cfg.Policy = "drop"
	if _, err := s.Apply(ctx, cfg, false); err == nil {
		t.Fatal("apply hid the host sync failure")
	}
	intact("apply rollback")
	nft.setListing(ruleListing(2))
	s.guard(ctx, 1)
	intact("guard restore")
	if l := board.List(); len(l) != 1 || l[0].Code != "firewall_changed" {
		t.Fatalf("guard restored the rules but noted %+v", l)
	}
}

func TestExpireRearmsAfterAFailedRead(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Rules = []Rule{{Action: "drop", Ports: "9000"}}
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.disarm()
	s.mu.Unlock()
	s.now = func() time.Time { return time.Now().Add(time.Hour) }
	var good string
	if err := s.st.DB.QueryRowContext(ctx, `SELECT confirmed FROM firewall_state`).Scan(&good); err != nil {
		t.Fatal(err)
	}
	if _, err := s.st.DB.ExecContext(ctx, `UPDATE firewall_state SET confirmed = '{'`); err != nil {
		t.Fatal(err)
	}
	if err := s.expire(ctx); err == nil {
		t.Fatal("expire read a damaged state")
	}
	s.mu.Lock()
	armed := s.timer != nil
	s.disarm()
	s.mu.Unlock()
	if !armed {
		t.Fatal("a failed read left the unconfirmed change without a rollback timer")
	}
	if _, err := s.st.DB.ExecContext(ctx, `UPDATE firewall_state SET confirmed = ?`, good); err != nil {
		t.Fatal(err)
	}
	if err := s.expire(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.State(ctx); st.Pending != nil {
		t.Fatal("the retry did not roll the change back")
	}
}

func TestWorkloadsLookupErrorKeepsTheDenies(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx := t.Context()
	var lookErr error
	s.env.Workloads = func(context.Context) (Workloads, error) {
		if lookErr != nil {
			return Workloads{Containers: map[string][]netip.Addr{}, Users: map[string]int{}}, lookErr
		}
		return Workloads{Bridges: map[string]string{"web": "br-aaa"}, Users: map[string]int{"app": 1500}}, nil
	}
	cfg := Config{Enabled: true, Policy: "accept", Outbound: []OutboundDeny{
		{Target: DenyTarget{Kind: TargetNetwork, Name: "web"}, Destinations: []string{"1.1.1.1"}},
		{Target: DenyTarget{Kind: TargetUser, Name: "app"}, Destinations: []string{"1.0.0.1"}},
	}}
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	want := func(step string) {
		t.Helper()
		if got := nft.script(); !strings.Contains(got, "br-aaa") || !strings.Contains(got, "1500") {
			t.Fatalf("%s: denies gone from the ruleset:\n%s", step, got)
		}
	}
	want("applied")
	lookErr = errors.New("docker restarting")
	s.refreshWorkloads(ctx)
	want("refresh during a failed lookup")
	cfg.AllowPing = true
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	want("apply during a failed lookup")
}

func (s *Service) listsBusy() bool {
	s.listsMu.Lock()
	defer s.listsMu.Unlock()
	return s.listsRunning
}

func TestListsUpdateCalledDuringARunGetsItsRun(t *testing.T) {
	var fetches atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fetches.Add(1) == 1 {
			<-release
		}
		_, _ = w.Write([]byte("5.5.5.0/24\n"))
	}))
	defer srv.Close()
	s := newService(t, &fakeNFT{})
	s.env.ListsDir = t.TempDir()
	s.client = srv.Client()
	ctx := t.Context()
	cfg := Config{Enabled: true, Policy: "accept", Lists: []IPList{{ID: blockListID, Name: "bad", URL: srv.URL + "/bad"}}}
	if err := s.save(ctx, cfg, nil); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.UpdateLists(ctx, true) }()
	for fetches.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	if err := s.UpdateLists(ctx, true); !errors.Is(err, ErrListsBusy) {
		t.Fatalf("second update: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := fetches.Load(); got != 2 {
		t.Fatalf("an update asked for during a run was lost: %d fetches", got)
	}
}

func TestListsForcedUpdateDuringARunStaysForced(t *testing.T) {
	var fetches atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fetches.Add(1) == 1 {
			<-release
		}
		_, _ = w.Write([]byte("5.5.5.0/24\n"))
	}))
	defer srv.Close()
	s := newService(t, &fakeNFT{})
	s.env.ListsDir = t.TempDir()
	s.client = srv.Client()
	ctx := t.Context()
	cfg := Config{Enabled: true, Policy: "accept", Lists: []IPList{{ID: blockListID, Name: "bad", URL: srv.URL + "/bad"}}}
	if err := s.save(ctx, cfg, nil); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.UpdateLists(ctx, false) }()
	for fetches.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	if err := s.UpdateLists(ctx, true); !errors.Is(err, ErrListsBusy) {
		t.Fatalf("second update: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := fetches.Load(); got != 2 {
		t.Fatalf("a forced update asked for during a run was not forced: %d fetches", got)
	}
	if err := s.UpdateLists(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got := fetches.Load(); got != 2 {
		t.Fatalf("the force outlived its run: %d fetches", got)
	}
}

func TestListsUpdateFreeAfterAPanic(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("5.5.5.0/24\n"))
	}))
	defer srv.Close()
	s := newService(t, &fakeNFT{})
	s.env.ListsDir = t.TempDir()
	s.client = srv.Client()
	ctx := t.Context()
	cfg := Config{Enabled: true, Policy: "accept", Lists: []IPList{{ID: blockListID, Name: "bad", URL: srv.URL + "/bad"}}}
	if err := s.save(ctx, cfg, nil); err != nil {
		t.Fatal(err)
	}
	s.env.Protected = func(context.Context) []netip.Addr { panic("lookup") }
	func() {
		defer func() { _ = recover() }()
		_ = s.UpdateLists(ctx, true)
	}()
	if s.listsBusy() {
		t.Fatal("a panicked run keeps the lists busy")
	}
	s.env.Protected = nil
	if err := s.UpdateLists(ctx, true); err != nil {
		t.Fatalf("update after a panicked run: %v", err)
	}
}

func TestListsRefetchALostFile(t *testing.T) {
	var fetches atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetches.Add(1)
		_, _ = w.Write([]byte("5.5.5.0/24\n"))
	}))
	defer srv.Close()
	s := newService(t, &fakeNFT{})
	s.env.ListsDir = t.TempDir()
	s.client = srv.Client()
	ctx := t.Context()
	cfg := Config{Enabled: true, Policy: "accept", Lists: []IPList{{ID: blockListID, Name: "bad", URL: srv.URL + "/bad"}}}
	if err := s.save(ctx, cfg, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateLists(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.listPath(blockListID)); err != nil {
		t.Fatal(err)
	}
	if !s.staleLists(ctx, cfg) {
		t.Fatal("a lost list file is not stale")
	}
	if err := s.UpdateLists(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got := fetches.Load(); got != 2 {
		t.Fatalf("a lost list file was not fetched again: %d fetches", got)
	}
	if _, err := os.Stat(s.listPath(blockListID)); err != nil {
		t.Fatal(err)
	}
}

func TestListsRefetchANewURL(t *testing.T) {
	var paths []string
	var mu sync.Mutex
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		_, _ = w.Write([]byte("5.5.5.0/24\n"))
	}))
	defer srv.Close()
	s := newService(t, &fakeNFT{})
	s.env.ListsDir = t.TempDir()
	s.client = srv.Client()
	ctx := t.Context()
	cfg := Config{Enabled: true, Policy: "accept", Lists: []IPList{{ID: blockListID, Name: "bad", URL: srv.URL + "/a"}}}
	if err := s.save(ctx, cfg, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateLists(ctx, false); err != nil {
		t.Fatal(err)
	}
	cfg.Lists[0].URL = srv.URL + "/b"
	if err := s.save(ctx, cfg, nil); err != nil {
		t.Fatal(err)
	}
	if !s.staleLists(ctx, cfg) {
		t.Fatal("a list with a new URL is not stale")
	}
	if err := s.UpdateLists(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateLists(ctx, false); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(paths, []string{"/a", "/b"}) {
		t.Fatalf("fetched %v", paths)
	}
}

func TestLockoutsInAnotherDatabase(t *testing.T) {
	s := newService(t, &fakeNFT{})
	other := NewService(storetest.Open(t), nil, s.env)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Rules = []Rule{{Action: "drop", Protocol: "tcp", Ports: "24817", Sources: []string{"198.51.100.0/24"}}}
	if err := normalize(&cfg); err != nil {
		t.Fatal(err)
	}
	if err := other.save(t.Context(), cfg, nil); err != nil {
		t.Fatal(err)
	}
	ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s", IP: netip.MustParseAddr("198.51.100.20")})
	fields := func(allow []string, ports ...int) []string {
		t.Helper()
		locks, err := s.LockoutsIn(ctx, other.st, allow, ports, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range locks {
			out = append(out, l.Field)
		}
		return out
	}
	if got := fields(nil); !slices.Equal(got, []string{"rules[0]"}) {
		t.Fatalf("lockouts %v", got)
	}
	if got := fields([]string{"192.0.2.0/24"}); !slices.Equal(got, []string{"rules[0]", "allow_ips"}) {
		t.Fatalf("lockouts with allow_ips %v", got)
	}
	if got := fields([]string{"198.51.100.0/24"}); !slices.Equal(got, []string{"rules[0]"}) {
		t.Fatalf("lockouts with my allow_ips %v", got)
	}
	if got := fields(nil, []int{}...); len(got) != 0 {
		t.Fatalf("lockouts on this panel's port for a backup without one %v", got)
	}
	if got := fields(nil, 8443); len(got) != 0 {
		t.Fatalf("lockouts on another panel port %v", got)
	}
	if got := fields([]string{"192.0.2.0/24"}, 8443, 24817); !slices.Equal(got, []string{"rules[0]", "allow_ips"}) {
		t.Fatalf("lockouts on the backup ports %v", got)
	}
	if got, _, _ := s.load(t.Context()); got.Enabled {
		t.Fatal("the check changed this panel's firewall")
	}
}

func TestLockoutsInUseTheBackupListeners(t *testing.T) {
	s := newService(t, &fakeNFT{})
	other := NewService(storetest.Open(t), nil, s.env)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Policy = "drop"
	if err := normalize(&cfg); err != nil {
		t.Fatal(err)
	}
	if err := other.save(t.Context(), cfg, nil); err != nil {
		t.Fatal(err)
	}
	ctx := auth.WithPrincipal(t.Context(), &auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s", IP: netip.MustParseAddr("198.51.100.20")})
	fields := func(listen *PanelListen) []string {
		t.Helper()
		locks, err := s.LockoutsIn(ctx, other.st, nil, []int{8443}, false, listen)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range locks {
			out = append(out, l.Field)
		}
		return out
	}
	if got := fields(nil); len(got) == 0 {
		t.Fatal("the backup port is not open under this panel's listeners, expected a lockout")
	}
	if got := fields(&PanelListen{Port: 8443}); len(got) != 0 {
		t.Fatalf("the backup panel port is open in the backup firewall %v", got)
	}
	if got := fields(&PanelListen{Port: 8443, Closed: true}); len(got) == 0 {
		t.Fatal("a closed backup panel keeps its port shut")
	}
}
