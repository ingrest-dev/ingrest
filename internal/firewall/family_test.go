package firewall

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"golang.org/x/sys/unix"
)

func ruleLines(out string) []string {
	var lines []string
	in := false
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "# field: "):
			in = l == "# field: rules[0]"
		case strings.HasPrefix(l, "chain ") || l == "}":
			in = false
		case in:
			lines = append(lines, l)
		}
	}
	return lines
}

func TestRuleFamilyEdits(t *testing.T) {
	v4 := netip.MustParseAddr("198.51.100.7")
	v6 := netip.MustParseAddr("2001:db8::7")
	cfg := Config{Enabled: true, Policy: "accept", Rules: []Rule{{Protocol: "tcp", Ports: "8080", Action: "drop"}}}
	countries := map[string][]netip.Prefix{"XH": {netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("2001:db8::/32")}}
	type want struct {
		lines      []string
		v4, v6     string
		exp4, exp6 string
	}
	step := func(name string, edit func(r *Rule), w want) {
		t.Helper()
		next := cfg
		next.Rules = slices.Clone(cfg.Rules)
		edit(&next.Rules[0])
		if err := normalize(&next); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		cfg = next
		r := cfg.Rules[0]
		if r.Family == "" || r.ID == "" {
			t.Fatalf("%s: rule not normalized: %+v", name, r)
		}
		lines := ruleLines(render(renderInput{Config: cfg, Countries: countries}))
		for i := range lines {
			lines[i] = plainNFT(lines[i])
		}
		if !slices.Equal(lines, w.lines) {
			t.Fatalf("%s: rendered\n%s\nwant\n%s", name, strings.Join(lines, "\n"), strings.Join(w.lines, "\n"))
		}
		for _, c := range []struct {
			ip   netip.Addr
			want string
		}{{v4, w.v4}, {v6, w.v6}} {
			in := accessInput{cfg: cfg, caller: Caller{IP: c.ip}, port: 8080, proto: "tcp", country: "XH"}
			steps := trace(in)
			last := steps[len(steps)-1]
			if last.Verdict != c.want {
				t.Fatalf("%s: trace %s = %+v, want %s", name, c.ip, last, c.want)
			}
		}
		if st, _ := evaluate(cfg, nil, FamilyIPv4, "tcp", 8080, false); st != w.exp4 {
			t.Fatalf("%s: ipv4 exposure %s, want %s", name, st, w.exp4)
		}
		if st, _ := evaluate(cfg, nil, FamilyIPv6, "tcp", 8080, false); st != w.exp6 {
			t.Fatalf("%s: ipv6 exposure %s, want %s", name, st, w.exp6)
		}
	}
	rejected := func(name, field string, edit func(r *Rule)) {
		t.Helper()
		next := cfg
		next.Rules = slices.Clone(cfg.Rules)
		edit(&next.Rules[0])
		var fe *fielderr.Error
		if err := normalize(&next); !errors.As(err, &fe) || !strings.HasPrefix(fe.Field, field) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	step("both families", func(*Rule) {}, want{
		lines: []string{"tcp dport 8080 drop"},
		v4:    VerdictDrop, v6: VerdictDrop, exp4: StatusBlocked, exp6: StatusBlocked,
	})
	step("ipv4 only", func(r *Rule) { r.Family = FamilyIPv4 }, want{
		lines: []string{"meta nfproto ipv4 tcp dport 8080 drop"},
		v4:    VerdictDrop, v6: VerdictAccept, exp4: StatusBlocked, exp6: StatusPublic,
	})
	step("ipv4 source", func(r *Rule) { r.Sources = []string{"198.51.100.0/24"} }, want{
		lines: []string{"ip saddr 198.51.100.0/24 meta nfproto ipv4 tcp dport 8080 drop"},
		v4:    VerdictDrop, v6: VerdictAccept, exp4: StatusPublic, exp6: StatusPublic,
	})
	rejected("ipv6 source in an ipv4 rule", "rules[0].sources[1]", func(r *Rule) { r.Sources = append(r.Sources, "2001:db8::/32") })
	rejected("switch to ipv6 with an ipv4 source", "rules[0].sources[0]", func(r *Rule) { r.Family = FamilyIPv6 })
	rejected("unknown family", "rules[0].family", func(r *Rule) { r.Family = "inet" })
	step("country source", func(r *Rule) { r.Sources = []string{"@country:XH"} }, want{
		lines: []string{"ip saddr @country_xh4 meta nfproto ipv4 tcp dport 8080 drop"},
		v4:    VerdictDrop, v6: VerdictAccept, exp4: StatusPublic, exp6: StatusPublic,
	})
	step("ipv6 with a country", func(r *Rule) { r.Family = FamilyIPv6 }, want{
		lines: []string{"ip6 saddr @country_xh6 meta nfproto ipv6 tcp dport 8080 drop"},
		v4:    VerdictAccept, v6: VerdictDrop, exp4: StatusPublic, exp6: StatusPublic,
	})
	step("ipv6 only rule", func(r *Rule) { r.Sources, r.Action = []string{"2001:db8::/32"}, "only" }, want{
		lines: []string{"ip6 saddr 2001:db8::/32 meta nfproto ipv6 tcp dport 8080 accept", "meta nfproto ipv6 tcp dport 8080 drop"},
		v4:    VerdictAccept, v6: VerdictAccept, exp4: StatusPublic, exp6: StatusRestricted,
	})
	step("back to both", func(r *Rule) { r.Family, r.Sources, r.Action = FamilyAny, nil, "drop" }, want{
		lines: []string{"tcp dport 8080 drop"},
		v4:    VerdictDrop, v6: VerdictDrop, exp4: StatusBlocked, exp6: StatusBlocked,
	})
	step("mixed sources in a both rule", func(r *Rule) { r.Sources = []string{"198.51.100.0/24"} }, want{
		lines: []string{"ip saddr 198.51.100.0/24 tcp dport 8080 drop"},
		v4:    VerdictDrop, v6: VerdictAccept, exp4: StatusPublic, exp6: StatusPublic,
	})
	step("only with ipv4 sources in a both rule", func(r *Rule) { r.Action = "only" }, want{
		lines: []string{"ip saddr 198.51.100.0/24 tcp dport 8080 accept", "tcp dport 8080 drop"},
		v4:    VerdictAccept, v6: VerdictDrop, exp4: StatusRestricted, exp6: StatusBlocked,
	})
	step("only gets an ipv6 source", func(r *Rule) { r.Sources = append(r.Sources, "2001:db8::/32") }, want{
		lines: []string{"ip saddr 198.51.100.0/24 tcp dport 8080 accept", "ip6 saddr 2001:db8::/32 tcp dport 8080 accept", "tcp dport 8080 drop"},
		v4:    VerdictAccept, v6: VerdictAccept, exp4: StatusRestricted, exp6: StatusRestricted,
	})
	step("empty family stays both", func(r *Rule) { r.Family, r.Sources, r.Action = "", nil, "drop" }, want{
		lines: []string{"tcp dport 8080 drop"},
		v4:    VerdictDrop, v6: VerdictDrop, exp4: StatusBlocked, exp6: StatusBlocked,
	})
}

func TestRuleFamilyPartialAccess(t *testing.T) {
	cfg := Config{Enabled: true, Policy: "drop", Rules: []Rule{{Protocol: "tcp", Ports: "5432", Action: "accept", Sources: []string{"198.51.100.0/24"}}}}
	if err := normalize(&cfg); err != nil {
		t.Fatal(err)
	}
	if st, _ := evaluate(cfg, nil, FamilyIPv4, "tcp", 5432, false); st != StatusRestricted {
		t.Fatalf("ipv4 %s", st)
	}
	if st, _ := evaluate(cfg, nil, FamilyIPv6, "tcp", 5432, false); st != StatusBlocked {
		t.Fatalf("ipv6 %s: an IPv4 source opens nothing over IPv6", st)
	}
}

func TestExposureFamilies(t *testing.T) {
	cfg := Config{Enabled: true, Policy: "accept", Rules: []Rule{{Protocol: "tcp", Ports: "8443", Action: "drop", Family: FamilyIPv6}}}
	if err := normalize(&cfg); err != nil {
		t.Fatal(err)
	}
	a := netip.MustParseAddr
	socks := []socket{
		{proto: "tcp", addr: a("0.0.0.0"), port: 80, inode: "1"},
		{proto: "tcp", addr: a("::"), port: 80, inode: "2"},
		{proto: "tcp", addr: a("::"), port: 8080, inode: "3"},
		{proto: "tcp", addr: a("::"), port: 8443, inode: "4"},
		{proto: "tcp", addr: a("::"), port: 9000, inode: "5"},
		{proto: "tcp", addr: a("127.0.0.1"), port: 5432, inode: "6"},
		{proto: "tcp", addr: a("::1"), port: 5432, inode: "7"},
		{proto: "tcp", addr: a("127.0.0.1"), port: 6379, inode: "8"},
		{proto: "tcp", addr: a("::"), port: 6379, inode: "9"},
	}
	v6only := map[string]sockDiag{"2": {v6only: true, known: true}, "3": {v6only: true, known: true}, "4": {known: true}, "9": {v6only: true, known: true}}
	published := []publishedPort{
		{PublishedPort: enginePort("web", "0.0.0.0", 3000)},
		{PublishedPort: enginePort("web", "::", 3000)},
	}
	got := buildExposure(cfg, nil, socks, nil, v6only, false, published, nil)
	type fam struct{ family, status string }
	want := map[int][]fam{
		80:   {{FamilyIPv4, StatusPublic}, {FamilyIPv6, StatusPublic}},
		3000: {{FamilyIPv4, StatusPublic}, {FamilyIPv6, StatusPublic}},
		8080: {{FamilyIPv6, StatusPublic}},
		8443: {{FamilyIPv4, StatusPublic}, {FamilyIPv6, StatusBlocked}},
		9000: {{FamilyIPv4, StatusPublic}, {FamilyIPv6, StatusPublic}},
		5432: {{FamilyIPv4, StatusLocal}, {FamilyIPv6, StatusLocal}},
		6379: {{FamilyIPv4, StatusLocal}, {FamilyIPv6, StatusPublic}},
	}
	status := map[int]string{80: StatusPublic, 3000: StatusPublic, 8080: StatusPublic, 8443: StatusPublic, 9000: StatusPublic, 5432: StatusLocal, 6379: StatusPublic}
	if len(got) != len(want) {
		t.Fatalf("%d ports: %+v", len(got), got)
	}
	for _, e := range got {
		var fams []fam
		for _, f := range e.Families {
			fams = append(fams, fam{f.Family, f.Status})
		}
		if !slices.Equal(fams, want[e.Port]) || e.Status != status[e.Port] {
			t.Fatalf("port %d: %s %v, want %s %v", e.Port, e.Status, fams, status[e.Port], want[e.Port])
		}
	}
	if i := slices.IndexFunc(got, func(e Exposure) bool { return e.Port == 3000 }); !slices.Equal(got[i].Addresses, []string{"0.0.0.0", "::"}) {
		t.Fatalf("published addresses %v", got[i].Addresses)
	}
	strict := buildExposure(cfg, nil, socks[4:5], nil, nil, true, nil, nil)
	if len(strict[0].Families) != 1 || strict[0].Families[0].Family != FamilyIPv6 {
		t.Fatalf("bindv6only=1 without sock_diag: %+v", strict[0].Families)
	}
}

func TestV6OnlySockets(t *testing.T) {
	if _, err := os.Stat("/proc/self/net/tcp6"); err != nil {
		t.Skip("no IPv6")
	}
	var lc net.ListenConfig
	only, err := lc.Listen(t.Context(), "tcp6", "[::]:0")
	if err != nil {
		t.Skip(err)
	}
	defer func() { _ = only.Close() }()
	dual, err := lc.Listen(t.Context(), "tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dual.Close() }()
	udp, err := lc.ListenPacket(t.Context(), "udp6", "[::]:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = udp.Close() }()
	got, err := diagSockets()
	if err != nil {
		t.Fatalf("sock_diag: %v", err)
	}
	inode := func(file, proto string, port int) string {
		t.Helper()
		socks, err := parseProcNet(filepath.Join("/proc/self/net", file), proto)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range socks {
			if s.port == port {
				return s.inode
			}
		}
		t.Fatalf("port %d missing in %s", port, file)
		return ""
	}
	port := func(a net.Addr) int {
		_, p, _ := net.SplitHostPort(a.String())
		n, _ := strconv.Atoi(p)
		return n
	}
	for _, c := range []struct {
		name  string
		inode string
		want  bool
	}{
		{"tcp6 listener", inode("tcp6", "tcp", port(only.Addr())), true},
		{"dual-stack listener", inode("tcp6", "tcp", port(dual.Addr())), false},
		{"udp6 socket", inode("udp6", "udp", port(udp.LocalAddr())), true},
	} {
		v := got[c.inode]
		if !v.known || v.v6only != c.want {
			t.Fatalf("%s: v6only %v (known %v), want %v", c.name, v.v6only, v.known, c.want)
		}
	}
}

func enginePort(container, ip string, port int) engine.PublishedPort {
	return engine.PublishedPort{Container: container, IP: ip, HostPort: port, ContainerPort: port, Protocol: "tcp"}
}

func TestHoldsNothingPerFamily(t *testing.T) {
	in := renderInput{Countries: map[string][]netip.Prefix{"XH": {netip.MustParsePrefix("198.51.100.0/24")}}}
	src := []string{"@country:XH"}
	steps := []struct {
		family string
		empty  bool
	}{{FamilyAny, false}, {FamilyIPv6, true}, {FamilyIPv4, false}, {"", false}, {FamilyIPv6, true}}
	for i, st := range steps {
		r := Rule{Action: "only", Family: st.family, Sources: src}
		if got := in.holdsNothing(r, r.Sources); got != st.empty {
			t.Fatalf("step %d family %q: holdsNothing = %v, want %v", i, st.family, got, st.empty)
		}
	}
	in.Countries["XH"] = append(in.Countries["XH"], netip.MustParsePrefix("2001:db8::/32"))
	if r := (Rule{Family: FamilyIPv6}); in.holdsNothing(r, src) {
		t.Fatal("IPv6 prefixes loaded, the rule still reads as empty")
	}
}

func TestExposureListeners(t *testing.T) {
	a := netip.MustParseAddr
	socks := []socket{
		{proto: "tcp", addr: a("0.0.0.0"), port: 80, inode: "1"},
		{proto: "tcp", addr: a("::"), port: 80, inode: "2"},
		{proto: "tcp", addr: a("::"), port: 443, inode: "3"},
		{proto: "tcp", addr: a("203.0.113.5"), port: 2222, inode: "4"},
		{proto: "tcp", addr: a("2001:db8::5"), port: 2222, inode: "5"},
		{proto: "tcp", addr: a("127.0.0.1"), port: 5432, inode: "6"},
		{proto: "tcp", addr: a("::1"), port: 5432, inode: "7"},
		{proto: "udp", addr: a("10.0.0.9"), port: 53, inode: "8"},
	}
	socks = append(socks,
		socket{proto: "udp", addr: a("127.0.0.53"), port: 5353, inode: "9"},
		socket{proto: "tcp", addr: a("10.253.0.1"), port: 853, inode: "10"},
		socket{proto: "tcp", addr: a("0.0.0.0"), port: 8080, inode: "11"},
		socket{proto: "tcp", addr: a("192.0.2.77"), port: 8081, inode: "12"},
	)
	diag := map[string]sockDiag{"2": {v6only: true, known: true}, "3": {known: true}, "5": {v6only: true, known: true}, "7": {v6only: true, known: true}, "11": {ifindex: 3}}
	h := hostIfaces{
		names: map[int]string{1: "lo", 2: "eth0", 3: "wg0", 4: "wg1"},
		addrs: map[netip.Addr][]string{
			a("203.0.113.5"): {"eth0"},
			a("2001:db8::5"): {"eth0"},
			a("127.0.0.1"):   {"lo"},
			a("::1"):         {"lo"},
			a("10.0.0.9"):    {"wg0", "wg1"},
		},
		nets:  []ifaceNet{{netip.MustParsePrefix("127.0.0.0/8"), "lo"}, {netip.MustParsePrefix("203.0.113.5/32"), "eth0"}},
		local: []ifaceNet{{netip.MustParsePrefix("10.253.0.0/30"), "lo"}},
	}
	published := []publishedPort{{PublishedPort: enginePort("web", "", 3000)}, {PublishedPort: enginePort("web", "127.0.0.1", 3001)}}
	got := buildExposure(Config{}, nil, socks, nil, diag, false, published, h.find)
	type l = ExposureListen
	want := map[string][]l{
		"tcp/80":   {{"0.0.0.0", []string{"ipv4"}, []string{}}, {"::", []string{"ipv6"}, []string{}}},
		"tcp/443":  {{"::", []string{"ipv4", "ipv6"}, []string{}}},
		"tcp/2222": {{"2001:db8::5", []string{"ipv6"}, []string{"eth0"}}, {"203.0.113.5", []string{"ipv4"}, []string{"eth0"}}},
		"tcp/5432": {{"127.0.0.1", []string{"ipv4"}, []string{"lo"}}, {"::1", []string{"ipv6"}, []string{"lo"}}},
		"udp/53":   {{"10.0.0.9", []string{"ipv4"}, []string{"wg0", "wg1"}}},
		"tcp/3000": {{"0.0.0.0", []string{"ipv4"}, []string{}}},
		"tcp/3001": {{"127.0.0.1", []string{"ipv4"}, []string{"lo"}}},
		"udp/5353": {{"127.0.0.53", []string{"ipv4"}, []string{"lo"}}},
		"tcp/853":  {{"10.253.0.1", []string{"ipv4"}, []string{"lo"}}},
		"tcp/8080": {{"0.0.0.0", []string{"ipv4"}, []string{"wg0"}}},
		"tcp/8081": {{"192.0.2.77", []string{"ipv4"}, []string{}}},
	}
	if len(got) != len(want) {
		t.Fatalf("%d ports: %+v", len(got), got)
	}
	for _, e := range got {
		k := fmt.Sprintf("%s/%d", e.Protocol, e.Port)
		if !reflect.DeepEqual(e.Listeners, want[k]) {
			t.Fatalf("%s: %+v, want %+v", k, e.Listeners, want[k])
		}
		var addrs []string
		for _, li := range e.Listeners {
			addrs = append(addrs, li.Address)
		}
		if !slices.Equal(addrs, e.Addresses) {
			t.Fatalf("%s: listeners %v, addresses %v", k, addrs, e.Addresses)
		}
	}
}

func TestHostIfacesFindsLoopback(t *testing.T) {
	h := loadHostIfaces()
	for _, addr := range []string{"127.0.0.1", "127.0.0.53"} {
		if names := h.find(netip.MustParseAddr(addr), 0); !slices.Equal(names, []string{"lo"}) {
			t.Fatalf("%s on %v", addr, names)
		}
	}
	if len(h.local) == 0 {
		t.Fatal("no local routes read")
	}
}

func TestDiagReadsBoundDevice(t *testing.T) {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) { serr = unix.SetsockoptString(int(fd), unix.SOL_SOCKET, unix.SO_BINDTODEVICE, "lo") }); err != nil {
			return err
		}
		return serr
	}}
	l, err := lc.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer func() { _ = l.Close() }()
	_, p, _ := net.SplitHostPort(l.Addr().String())
	socks, err := parseProcNet("/proc/self/net/tcp", "tcp")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(socks, func(s socket) bool { return strconv.Itoa(s.port) == p })
	if i < 0 {
		t.Fatal("listener missing")
	}
	got, err := diagSockets()
	if err != nil {
		t.Fatal(err)
	}
	lo, _ := net.InterfaceByName("lo")
	if d := got[socks[i].inode]; int(d.ifindex) != lo.Index {
		t.Fatalf("ifindex %d, want %d", d.ifindex, lo.Index)
	}
}
