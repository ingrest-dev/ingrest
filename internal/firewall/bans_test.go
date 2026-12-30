package firewall

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type banRig struct {
	*fwMachine
	want   map[string]time.Time
	lifted []string
}

func newBanRig(t *testing.T) *banRig {
	r := &banRig{fwMachine: newFwMachine(t), want: map[string]time.Time{}}
	r.watch()
	return r
}

func (r *banRig) watch() {
	r.s.OnEntryLifted(func(_ context.Context, _, cidr string) { r.lifted = append(r.lifted, cidr) })
}

func (r *banRig) ban(t *testing.T, ttl time.Duration, ips ...string) []BanResult {
	t.Helper()
	var list []BanInput
	for _, ip := range ips {
		list = append(list, BanInput{IP: ip, TTL: ttl, Reason: "shield", Source: "shield", Escalate: true})
	}
	res, err := r.s.BanAll(t.Context(), list)
	if err != nil {
		t.Fatal(err)
	}
	for i, ip := range ips {
		if !res[i].Already && !res[i].Excepted {
			r.want[ip] = r.now.Add(res[i].TTL)
		}
	}
	return res
}

func (r *banRig) id(t *testing.T, cidr string) string {
	t.Helper()
	list, err := r.s.Entries(t.Context(), SetBlock)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list, func(e Entry) bool { return e.CIDR == cidr })
	if i < 0 {
		t.Fatalf("%s is not listed", cidr)
	}
	return list[i].ID
}

func (r *banRig) verify(t *testing.T, step string) {
	t.Helper()
	var want []string
	expired := map[string]bool{}
	for cidr, until := range r.want {
		if !until.IsZero() && !until.After(r.now) {
			expired[cidr] = true
			continue
		}
		want = append(want, fmt.Sprintf("%s %t", cidr, !until.IsZero()))
	}
	slices.Sort(want)
	list, err := r.s.Entries(t.Context(), SetBlock)
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, e := range list {
		rows = append(rows, fmt.Sprintf("%s %t", e.CIDR, e.ExpiresAt != nil))
		if e.ExpiresAt != nil && !e.ExpiresAt.Equal(r.want[e.CIDR]) {
			t.Fatalf("%s: %s ends at %s, want %s", step, e.CIDR, e.ExpiresAt, r.want[e.CIDR])
		}
	}
	slices.Sort(rows)
	boot, err := os.ReadFile(filepath.Join(r.s.env.BootDir, bootNft))
	if err != nil {
		t.Fatal(err)
	}
	elems := func(script string) []string {
		rs, _, ok := parseScript(script)
		if !ok {
			t.Fatalf("%s: does not parse:\n%s", step, script)
		}
		var out []string
		for _, fam := range []string{"4", "6"} {
			o, _ := rs.find(SetBlock + fam)
			for e := range strings.SplitSeq(o.elems, ", ") {
				if cidr, _, timed := strings.Cut(e, " timeout "); cidr != "" && !expired[cidr] {
					out = append(out, fmt.Sprintf("%s %t", cidr, timed))
				}
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	for name, got := range map[string][]string{"database": rows, "loaded rules": elems(r.nft.script()), "boot file": elems(string(boot))} {
		if !slices.Equal(got, want) {
			t.Fatalf("%s: %s %v, want %v", step, name, got, want)
		}
	}
}

func TestBanSequence(t *testing.T) {
	r := newBanRig(t)
	ctx := t.Context()
	const day = 24 * time.Hour

	r.ban(t, time.Hour, "198.51.100.1", "2001:db8:0:1::/64")
	r.verify(t, "two families in one batch")

	hand, err := r.s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "203.0.113.0/24"}, netip.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	r.want[hand.CIDR] = time.Time{}
	r.verify(t, "ban by hand")

	res := r.ban(t, day, "203.0.113.7", "198.51.100.2", "2001:db8:0:1::/64", fwBot)
	if !res[0].Already || res[1].Repeat != 1 || !res[2].Already || !res[3].Excepted {
		t.Fatalf("mixed batch: %+v", res)
	}
	r.verify(t, "covered, new, listed and trusted addresses")

	res = r.ban(t, day, "198.51.100.3", "198.51.100.3")
	if res[0].Repeat != 1 || !res[1].Already {
		t.Fatalf("same address twice: %+v", res)
	}
	r.verify(t, "same address twice")

	r.now = r.now.Add(2 * time.Hour)
	r.verify(t, "first bans ended")
	r.nft.failOn = "add element"
	if _, err := r.s.BanAll(ctx, []BanInput{{IP: "198.51.100.4", TTL: day, Source: "shield"}, {IP: "2001:db8:0:4::/64", TTL: day, Source: "shield"}}); err == nil {
		t.Fatal("a failed nft add was accepted")
	}
	r.nft.failOn = ""
	r.verify(t, "failed batch")
	if res = r.ban(t, day, "198.51.100.1"); res[0].Repeat != 2 || res[0].TTL != 2*day {
		t.Fatalf("repeat after the end: %+v", res)
	}
	r.verify(t, "banned again")

	if res = r.ban(t, day, "198.51.100.4"); res[0].Repeat != 1 {
		t.Fatalf("a failed ban counts as a repeat: %+v", res)
	}
	r.verify(t, "full")
	if _, noted := r.s.env.Drift.Get("firewall.bans_full"); noted || len(r.lifted) > 0 {
		t.Fatalf("a full list replaced bans: %v", r.lifted)
	}

	r.ban(t, day, "2001:db8:0:5::/64", "198.51.100.5")
	for _, cidr := range []string{"198.51.100.2", "198.51.100.3"} {
		delete(r.want, cidr)
	}
	r.verify(t, "over the limit")
	if !slices.Equal(r.lifted, []string{"198.51.100.2", "198.51.100.3"}) {
		t.Fatalf("replaced bans: %v", r.lifted)
	}
	if it, ok := r.s.env.Drift.Get("firewall.bans_full"); !ok || it.Args[0] != "4" {
		t.Fatalf("notice: %+v", it)
	}

	hand, err = r.s.AddEntry(ctx, SetBlock, EntryInput{CIDR: "192.0.2.128/25"}, netip.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	r.want[hand.CIDR] = time.Time{}
	r.verify(t, "ban by hand on a full list")

	if err := r.s.DeleteEntry(ctx, SetBlock, r.id(t, "198.51.100.5"), Caller{}); err != nil {
		t.Fatal(err)
	}
	delete(r.want, "198.51.100.5")
	r.verify(t, "removed")

	r.s.disarm()
	r.start()
	r.watch()
	if err := r.s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	r.verify(t, "restart")
	r.ban(t, day, "198.51.100.6")
	r.verify(t, "ban after a restart")

	file := r.s.listPath(trustedID)
	if err := os.WriteFile(file+".new", []byte("198.51.100.8\n2001:db8:0:9::9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(file+".new", file); err != nil {
		t.Fatal(err)
	}
	if err := r.s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	r.verify(t, "list changed")
	res = r.ban(t, day, "198.51.100.8", "2001:db8:0:9::/64")
	if !res[0].Excepted || !res[1].Excepted {
		t.Fatalf("addresses of the new list: %+v", res)
	}
	r.verify(t, "new list")

	cfg := r.state(t).Config
	cfg.Exceptions = []string{"198.51.100.6", "2001:db8::/32"}
	if _, err := r.s.Apply(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := r.s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	for _, cidr := range []string{"198.51.100.6", "2001:db8:0:5::/64"} {
		delete(r.want, cidr)
	}
	r.verify(t, "exceptions lift bans")
}

func TestFullBanListSurvivesFailedReload(t *testing.T) {
	r := newBanRig(t)
	const day = 24 * time.Hour
	r.ban(t, day, "198.51.100.1", "198.51.100.2", "198.51.100.3", "2001:db8:0:1::/64")
	r.nft.checkFn = func(script string) ([]byte, error) {
		if strings.HasPrefix(script, "flush set") {
			return nil, errors.New("nft busy")
		}
		return nil, nil
	}
	if _, err := r.s.BanAll(t.Context(), []BanInput{{IP: "198.51.100.9", TTL: day, Source: "shield"}}); err == nil {
		t.Fatal("a failed reload was accepted")
	}
	r.nft.checkFn = nil
	r.verify(t, "failed reload")
	r.s.guard(t.Context(), 1)
	r.verify(t, "guard after a failed reload")
	if len(r.lifted) > 0 {
		t.Fatalf("kept bans reported as lifted: %v", r.lifted)
	}
	r.ban(t, day, "198.51.100.9")
	delete(r.want, "198.51.100.1")
	r.verify(t, "replaced once nft works")
	if !slices.Equal(r.lifted, []string{"198.51.100.1"}) {
		t.Fatalf("replaced bans: %v", r.lifted)
	}
}

func TestExceptionListsAreParsedOnce(t *testing.T) {
	s := newService(t, &fakeNFT{})
	s.env.ListsDir = t.TempDir()
	drop := IPList{ID: blockListID, Name: "drop", URL: "https://example.com/drop"}
	office := IPList{ID: sourceListID, Name: "office", URL: "https://example.com/office", Use: listSource}
	cfg := Config{Lists: []IPList{drop, office}, Exceptions: []string{listPrefix + office.ID}}
	write := func(l IPList, text string) {
		t.Helper()
		if _, err := writeList(s.listPath(l.ID), []netip.Prefix{netip.MustParsePrefix(text)}); err != nil {
			t.Fatal(err)
		}
	}
	write(drop, "203.0.113.0/24")
	write(office, "198.51.100.0/24")
	first := s.exceptionLists(t.Context(), cfg)
	if len(first) != 1 || len(first[office.ID]) != 1 {
		t.Fatalf("lists %v, want only the one of the exception", first)
	}
	if again := s.exceptionLists(t.Context(), cfg); &again[office.ID][0] != &first[office.ID][0] {
		t.Fatal("an unchanged list was parsed again")
	}
	write(office, "198.51.101.0/24")
	if got := s.exceptionLists(t.Context(), cfg)[office.ID]; len(got) != 1 || got[0].String() != "198.51.101.0/24" {
		t.Fatalf("changed list: %v", got)
	}
	if err := os.Remove(s.listPath(office.ID)); err != nil {
		t.Fatal(err)
	}
	if got := s.exceptionLists(t.Context(), cfg); len(got) != 0 {
		t.Fatalf("removed list: %v", got)
	}
	cfg.Exceptions = nil
	if got := s.exceptionLists(t.Context(), cfg); len(got) != 0 || len(s.parsed) != 0 {
		t.Fatalf("unused list kept: %v %v", got, s.parsed)
	}
}

func TestOverlapping(t *testing.T) {
	var used []netip.Prefix
	for _, p := range []string{"198.51.100.0/24", "203.0.113.7/32", "203.0.113.64/26", "2001:db8::/48", "2001:db8:1:1::5/128"} {
		used = append(used, netip.MustParsePrefix(p))
	}
	slices.SortFunc(used, netip.Prefix.Compare)
	for _, c := range []string{
		"198.51.100.0/32", "198.51.100.255/32", "198.51.101.0/32", "198.51.99.255/32", "198.51.0.0/16", "203.0.113.0/24", "203.0.113.7/32", "203.0.113.8/32",
		"203.0.113.127/32", "203.0.113.128/32", "0.0.0.0/8", "255.255.255.255/32", "2001:db8:0:ffff::/64", "2001:db8:1::/64", "2001:db8:1:1::/64", "::/64", "ffff::/64",
	} {
		p := netip.MustParsePrefix(c)
		_, got := overlapping(used, p)
		if want := slices.ContainsFunc(used, p.Overlaps); got != want {
			t.Errorf("%s: %v, want %v", c, got, want)
		}
	}
}
