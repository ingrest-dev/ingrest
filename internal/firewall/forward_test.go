package firewall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

type fakeHost struct {
	mu       sync.Mutex
	calls    []string
	docker   bool
	rules    map[string][]string
	forward  string
	failOn   string
	sysctlV6 string
}

func (h *fakeHost) run(_ context.Context, name string, args ...string) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cmd := name + " " + strings.Join(args, " ")
	h.calls = append(h.calls, cmd)
	if h.failOn != "" && strings.Contains(cmd, h.failOn) {
		return []byte("failed"), errors.New("exit 1")
	}
	switch name {
	case "iptables", "ip6tables":
		if !h.docker {
			return []byte("No chain"), errors.New("exit 1")
		}
		switch args[2] {
		case "-S":
			out := "-N DOCKER-USER\n"
			for _, r := range h.rules[name] {
				head, tag, _ := strings.Cut(r, "--comment ")
				tag, tail, _ := strings.Cut(tag, " ")
				out += "-A DOCKER-USER " + head + `--comment "` + tag + `" ` + tail + "\n"
			}
			return []byte(out), nil
		case "-I":
			h.rules[name] = append(h.rules[name], strings.Join(args[4:], " "))
		case "-D":
			line := strings.Join(args[4:], " ")
			if !slices.Contains(h.rules[name], line) {
				return []byte("Bad rule"), errors.New("exit 1")
			}
			h.rules[name] = slices.DeleteFunc(h.rules[name], func(r string) bool { return r == line })
		}
	case "sysctl":
		if args[0] == "-n" {
			if args[1] == ipv6Forward {
				return []byte(h.sysctlV6 + "\n"), nil
			}
			return []byte(h.forward + "\n"), nil
		}
		if v, ok := strings.CutPrefix(args[1], ipv4Forward+"="); ok {
			if v == "" {
				return []byte("invalid argument"), errors.New("exit 255")
			}
			h.forward = v
		}
	}
	return nil, nil
}

func forwardRig(t *testing.T) (*Service, *fakeNFT, *fakeHost) {
	t.Helper()
	nft := &fakeNFT{}
	s := newService(t, nft)
	h := &fakeHost{docker: true, rules: map[string][]string{}, forward: "0", sysctlV6: "0"}
	root := t.TempDir()
	for _, d := range []string{"/etc/sysctl.d", "/etc/systemd/system"} {
		if err := os.MkdirAll(root+d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s.env.Cmd = h.run
	s.env.Root = root
	s.env.Drift = drift.New()
	s.env.ForwardDir = filepath.Join(root, "data", "firewall")
	return s, nft, h
}

func remoteForward() Forward {
	return Forward{Protocol: "tcp", Port: 18080, TargetAddr: "10.9.0.5", TargetPort: 80}
}

func localForward() Forward {
	return Forward{Protocol: "tcp", Port: 18081, TargetPort: 18082}
}

func applied(t *testing.T, s *Service, c Config) {
	t.Helper()
	if _, err := s.Apply(t.Context(), c, false); err != nil {
		t.Fatal(err)
	}
}

func confirmed(t *testing.T, s *Service, c Config) {
	t.Helper()
	applied(t, s, c)
	if err := s.Confirm(t.Context(), Caller{}); err != nil {
		t.Fatal(err)
	}
}

func (s *Service) hasFile(name string) bool {
	_, err := os.Stat(name)
	return err == nil
}

func TestForwardNormalize(t *testing.T) {
	bad := []struct {
		name  string
		list  []Forward
		field string
	}{
		{"loopback", []Forward{{Protocol: "tcp", Port: 1, TargetAddr: "127.0.0.1", TargetPort: 2}}, "forwards[0].target_addr"},
		{"loopback v6", []Forward{{Protocol: "tcp", Port: 1, TargetAddr: "::1", TargetPort: 2}}, "forwards[0].target_addr"},
		{"any", []Forward{{Protocol: "tcp", Port: 1, TargetAddr: "0.0.0.0", TargetPort: 2}}, "forwards[0].target_addr"},
		{"junk", []Forward{{Protocol: "tcp", Port: 1, TargetAddr: "host", TargetPort: 2}}, "forwards[0].target_addr"},
		{"same local port", []Forward{{Protocol: "tcp", Port: 1, TargetPort: 1}}, "forwards[0].target_port"},
		{"port", []Forward{{Protocol: "tcp", Port: 0, TargetPort: 1}}, "forwards[0].port"},
		{"protocol", []Forward{{Protocol: "icmp", Port: 1, TargetPort: 2}}, "forwards[0].protocol"},
		{"interface", []Forward{{Protocol: "tcp", Interface: "bad name", Port: 1, TargetPort: 2}}, "forwards[0].interface"},
		{"duplicate", []Forward{{Protocol: "tcp", Port: 1, TargetPort: 2}, {Protocol: "tcp", Port: 1, TargetPort: 3}}, "forwards[1].port"},
		{"any interface overlaps", []Forward{{Protocol: "tcp", Interface: "eth0", Port: 1, TargetPort: 2}, {Protocol: "tcp", Port: 1, TargetPort: 3}}, "forwards[1].port"},
	}
	for _, tc := range bad {
		c := Config{Forwards: tc.list}
		err := normalize(&c)
		var fe *fielderr.Error
		if !errors.As(err, &fe) || fe.Field != tc.field {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	c := Config{Forwards: []Forward{
		{Protocol: "tcp", Interface: "eth0", Port: 1, TargetPort: 2},
		{Protocol: "tcp", Interface: "eth1", Port: 1, TargetPort: 3},
		{Protocol: "udp", Port: 1, TargetPort: 2},
		{Protocol: "tcp", Port: 1, TargetPort: 4, Disabled: true},
	}}
	if err := normalize(&c); err != nil {
		t.Fatal(err)
	}
	if c.Forwards[0].ID == "" {
		t.Fatal("id not assigned")
	}
}

func TestForwardRender(t *testing.T) {
	list := []Forward{
		{ID: "a", Protocol: "tcp", Port: 8080, TargetPort: 80},
		{ID: "b", Protocol: "udp", Interface: "eth0", Port: 5000, TargetAddr: "10.0.0.2", TargetPort: 53},
		{ID: "c", Protocol: "tcp", Port: 9000, TargetAddr: "fd00::1", TargetPort: 90},
		{ID: "d", Protocol: "tcp", Port: 9001, TargetPort: 91, Disabled: true},
	}
	got := renderForwards(list)
	for _, want := range []string{
		`fib daddr type local tcp dport 8080 redirect to :80 comment "a"`,
		`meta nfproto ipv4 iifname "eth0" fib daddr type local udp dport 5000 dnat ip to 10.0.0.2:53 comment "b"`,
		`meta nfproto ipv6 fib daddr type local tcp dport 9000 dnat ip6 to [fd00::1]:90 comment "c"`,
		`ct status dnat ip daddr 10.0.0.2 udp dport 53 masquerade comment "b"`,
		`ct status dnat ip6 daddr fd00::1 tcp dport 90 masquerade comment "c"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "9001") {
		t.Fatal("a disabled forward was rendered")
	}
	in := render(renderInput{Config: Config{Enabled: true, Policy: "drop", Containers: true, Forwards: list}})
	input, forward, ok := strings.Cut(in, "chain forward")
	if !ok {
		t.Fatal(in)
	}
	local := "ct status dnat meta l4proto tcp ct original proto-dst 8080 accept"
	remote := "ct status dnat meta l4proto udp ct original proto-dst 5000 accept"
	if !strings.Contains(input, local) || strings.Contains(input, remote) {
		t.Fatalf("redirect reaches input:\n%s", input)
	}
	if !strings.Contains(forward, remote) || strings.Contains(forward, local) {
		t.Fatalf("dnat reaches forward:\n%s", forward)
	}
	if strings.Index(forward, remote) > strings.LastIndex(forward, "policy") {
		t.Fatal("the accept must come before the drop policy")
	}
}

func TestForwardSequence(t *testing.T) {
	s, nft, h := forwardRig(t)
	ctx := t.Context()
	nftFile := filepath.Join(s.env.ForwardDir, forwardNft)
	unit := s.path(forwardUnitPath)

	c := DefaultConfig()
	c.Forwards = []Forward{remoteForward(), localForward()}
	applied(t, s, c)
	if !strings.Contains(nft.script(), "dnat ip to 10.9.0.5:80") {
		t.Fatalf("not installed:\n%s", nft.script())
	}
	if len(h.rules["iptables"]) != 1 || h.forward != "1" {
		t.Fatalf("host not ready: %v, forward %s", h.rules, h.forward)
	}
	if s.hasFile(nftFile) || s.hasFile(unit) {
		t.Fatal("an unconfirmed change must not survive a reboot")
	}

	if err := s.Revert(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(nft.script(), "dnat ip to") {
		t.Fatalf("revert kept the forward:\n%s", nft.script())
	}
	if len(h.rules["iptables"]) != 0 || s.hasFile(s.path(forwardSysctl)) {
		t.Fatalf("revert left the host changed: %v", h.rules)
	}

	confirmed(t, s, c)
	if !s.hasFile(nftFile) || !s.hasFile(unit) {
		t.Fatal("a confirmed forward must survive a reboot")
	}
	st, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c = st.Config

	c.Enabled = true
	confirmed(t, s, c)
	c.Enabled = false
	confirmed(t, s, c)
	if strings.Contains(nft.script(), "table inet ingrest {") || !strings.Contains(nft.script(), "table inet "+ForwardTable+" {") {
		t.Fatalf("firewall off must keep only forwards:\n%s", nft.script())
	}
	if len(h.rules["iptables"]) != 1 {
		t.Fatalf("firewall off dropped the Docker rule: %v", h.rules)
	}

	c.Forwards[0].TargetPort = 81
	confirmed(t, s, c)
	if len(h.rules["iptables"]) != 1 || !strings.Contains(h.rules["iptables"][0], "10.9.0.5-81") {
		t.Fatalf("stale Docker rule: %v", h.rules)
	}

	c.Forwards[0].Disabled = true
	confirmed(t, s, c)
	if len(h.rules["iptables"]) != 0 || s.hasFile(s.path(forwardSysctl)) {
		t.Fatalf("disabled forward left the host changed: %v", h.rules)
	}
	if !s.hasFile(unit) {
		t.Fatal("the local forward still needs the unit")
	}

	c.Forwards = nil
	confirmed(t, s, c)
	if strings.Contains(nft.script(), "table inet "+ForwardTable+" {") || !strings.Contains(nft.script(), "delete table inet "+ForwardTable) {
		t.Fatalf("last forward left the table:\n%s", nft.script())
	}
	if s.hasFile(nftFile) || s.hasFile(unit) {
		t.Fatal("last forward left boot files")
	}
}

func TestForwardKeepsIPForwardThatWasOn(t *testing.T) {
	s, _, h := forwardRig(t)
	h.forward = "1"
	c := DefaultConfig()
	c.Forwards = []Forward{remoteForward()}
	confirmed(t, s, c)
	h.docker = false
	c.Forwards = nil
	confirmed(t, s, c)
	if h.forward != "1" {
		t.Fatalf("ip_forward was on before: %s", h.forward)
	}
}

func TestForwardReturnsIPForwardWithoutDocker(t *testing.T) {
	s, _, h := forwardRig(t)
	h.docker = false
	c := DefaultConfig()
	c.Forwards = []Forward{remoteForward()}
	confirmed(t, s, c)
	if h.forward != "1" {
		t.Fatal("no forward without ip_forward")
	}
	c.Forwards = nil
	confirmed(t, s, c)
	if h.forward != "0" {
		t.Fatalf("ip_forward stays on: %s", h.forward)
	}
}

func TestForwardNeedsIPv6ForwardingOn(t *testing.T) {
	s, _, h := forwardRig(t)
	c := DefaultConfig()
	c.Forwards = []Forward{{Protocol: "tcp", Port: 18080, TargetAddr: "fd00::5", TargetPort: 80}}
	_, err := s.Apply(t.Context(), c, true)
	var fe *fielderr.Error
	if !errors.As(err, &fe) || fe.Field != "forwards[0].target_addr" {
		t.Fatalf("v6: %v", err)
	}
	if slices.ContainsFunc(h.calls, func(c string) bool { return strings.Contains(c, "-w net.ipv6") }) {
		t.Fatal("the panel must not turn IPv6 forwarding on")
	}
	h.sysctlV6 = "1"
	confirmed(t, s, c)
	if len(h.rules["ip6tables"]) != 1 || len(h.rules["iptables"]) != 0 {
		t.Fatalf("v6 rule: %v", h.rules)
	}
}

func TestForwardGuardRestores(t *testing.T) {
	s, nft, h := forwardRig(t)
	c := DefaultConfig()
	c.Forwards = []Forward{remoteForward()}
	confirmed(t, s, c)
	st, err := s.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	h.rules["iptables"] = nil
	s.guardForwards(t.Context(), st.Config)
	if len(h.rules["iptables"]) != 1 {
		t.Fatalf("Docker rule not restored: %v", h.rules)
	}
	nft.mu.Lock()
	nft.loaded = resetScript()
	nft.mu.Unlock()
	s.guardForwards(t.Context(), st.Config)
	if !strings.Contains(nft.script(), "table inet "+ForwardTable+" {") {
		t.Fatalf("table not restored:\n%s", nft.script())
	}
	before := len(h.calls)
	s.guardForwards(t.Context(), st.Config)
	for _, call := range h.calls[before:] {
		if strings.Contains(call, " -I ") || strings.Contains(call, " -D ") {
			t.Fatalf("a healthy host was touched: %s", call)
		}
	}
}

func TestForwardBootRestoreDoesNotNeedThePanel(t *testing.T) {
	s, _, h := forwardRig(t)
	c := DefaultConfig()
	c.Forwards = []Forward{remoteForward()}
	confirmed(t, s, c)
	h.rules["iptables"] = nil
	nft := &fakeNFT{}
	if err := RestoreForwards(t.Context(), s.env.ForwardDir, nft, h.run); err != nil {
		t.Fatal(err)
	}
	if len(h.rules["iptables"]) != 1 {
		t.Fatalf("Docker rule: %v", h.rules)
	}
	if !slices.ContainsFunc(nft.calls, func(c string) bool { return strings.HasPrefix(c, "-f ") && strings.HasSuffix(c, forwardNft) }) {
		t.Fatalf("nft: %v", nft.calls)
	}
}

func TestForwardFailedHostSyncRestoresRules(t *testing.T) {
	s, nft, h := forwardRig(t)
	c := DefaultConfig()
	c.Forwards = []Forward{remoteForward()}
	h.failOn = "-I DOCKER-USER"
	if _, err := s.Apply(t.Context(), c, false); err == nil {
		t.Fatal("a failed sync must fail the change")
	}
	if strings.Contains(nft.script(), "dnat ip to") {
		t.Fatalf("rules stayed after a failure:\n%s", nft.script())
	}
	st, err := s.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.Pending != nil {
		t.Fatal("nothing should wait for a confirmation")
	}
}

func TestForwardExpiredChangeRollsBack(t *testing.T) {
	s, nft, h := forwardRig(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	c := DefaultConfig()
	c.Forwards = []Forward{remoteForward()}
	applied(t, s, c)
	now = now.Add(2 * s.window)
	if err := s.expire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(nft.script(), "dnat ip to") || len(h.rules["iptables"]) != 0 {
		t.Fatalf("expired change stayed: %v\n%s", h.rules, nft.script())
	}
}

func setDockerBackend(t *testing.T, s *Service, nft *fakeNFT, how string) {
	t.Helper()
	file := s.path(dockerDaemon)
	nft.mu.Lock()
	nft.dockerNft = how == "table"
	nft.mu.Unlock()
	if how != "daemon.json" {
		if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(`{"log-driver":"local","firewall-backend":"nftables"}`), 0o644); err != nil {
		t.Fatal(err)
	}
}

func v6Forward() Forward {
	return Forward{Protocol: "udp", Port: 18443, TargetAddr: "fd00::5", TargetPort: 443}
}

func TestForwardDockerNftablesKeepsIPForward(t *testing.T) {
	for _, how := range []string{"daemon.json", "table"} {
		t.Run(how, func(t *testing.T) {
			s, nft, h := forwardRig(t)
			h.docker, h.sysctlV6 = false, "1"
			setDockerBackend(t, s, nft, how)
			sysctl := s.path(forwardSysctl)
			step := func(name string, list []Forward, forward string, file bool) {
				t.Helper()
				c := DefaultConfig()
				c.Forwards = list
				confirmed(t, s, c)
				s.guardForwards(t.Context(), c)
				if h.forward != forward || s.hasFile(sysctl) != file {
					t.Fatalf("%s: ip_forward %s, sysctl file %v", name, h.forward, s.hasFile(sysctl))
				}
			}
			step("remote v4", []Forward{remoteForward()}, "1", true)
			step("remote v4 and v6", []Forward{remoteForward(), v6Forward()}, "1", true)
			step("v6 only", []Forward{v6Forward()}, "1", true)
			step("local only", []Forward{localForward()}, "1", true)
			step("remote again", []Forward{remoteForward()}, "1", true)
			step("none", nil, "1", true)
			step("none again", nil, "1", true)
			setDockerBackend(t, s, nft, "")
			step("Docker off nftables", nil, "0", false)
		})
	}
}

func TestForwardDockerNftablesKeepsFileWhenForwardWasOn(t *testing.T) {
	s, nft, h := forwardRig(t)
	h.docker, h.forward = false, "1"
	setDockerBackend(t, s, nft, "daemon.json")
	sysctl := s.path(forwardSysctl)
	for _, list := range [][]Forward{{remoteForward()}, nil, nil} {
		c := DefaultConfig()
		c.Forwards = list
		confirmed(t, s, c)
		s.guardForwards(t.Context(), c)
		if h.forward != "1" || !s.hasFile(sysctl) {
			t.Fatalf("forwards %v: ip_forward %s, sysctl file %v", list, h.forward, s.hasFile(sysctl))
		}
	}
	setDockerBackend(t, s, nft, "")
	c := DefaultConfig()
	confirmed(t, s, c)
	s.guardForwards(t.Context(), c)
	if h.forward != "1" || s.hasFile(sysctl) {
		t.Fatalf("Docker off nftables: ip_forward %s, sysctl file %v", h.forward, s.hasFile(sysctl))
	}
}

func TestForwardLeftoverDockerUserWithNftables(t *testing.T) {
	s, nft, h := forwardRig(t)
	c := DefaultConfig()
	c.Forwards = []Forward{remoteForward()}
	confirmed(t, s, c)
	setDockerBackend(t, s, nft, "daemon.json")
	second := Forward{Protocol: "tcp", Port: 18085, TargetAddr: "10.9.0.6", TargetPort: 80}
	c.Forwards = append(c.Forwards, second)
	confirmed(t, s, c)
	s.guardForwards(t.Context(), c)
	if len(h.rules["iptables"]) != 2 {
		t.Fatalf("a leftover chain may still drop forwards until reboot, its accepts must follow the list: %v", h.rules)
	}
	c.Forwards = nil
	confirmed(t, s, c)
	if len(h.rules["iptables"]) != 0 || h.forward != "1" {
		t.Fatalf("rules %v, ip_forward %s", h.rules, h.forward)
	}
}

func TestForwardDockerBackendSwitch(t *testing.T) {
	s, nft, h := forwardRig(t)
	c := DefaultConfig()
	c.Forwards = []Forward{remoteForward()}
	confirmed(t, s, c)
	if len(h.rules["iptables"]) != 1 || h.forward != "1" {
		t.Fatalf("iptables backend: rules %v, ip_forward %s", h.rules["iptables"], h.forward)
	}

	h.docker, h.rules = false, map[string][]string{}
	setDockerBackend(t, s, nft, "table")
	c.Forwards = nil
	confirmed(t, s, c)
	if h.forward != "1" {
		t.Fatalf("switched to nftables: ip_forward %s", h.forward)
	}

	c.Forwards = []Forward{remoteForward()}
	h.forward = "0"
	confirmed(t, s, c)
	setDockerBackend(t, s, nft, "")
	c.Forwards = nil
	confirmed(t, s, c)
	if h.forward != "0" {
		t.Fatalf("Docker gone: ip_forward %s", h.forward)
	}
}

func TestEntryIDsAndCommentsReplay(t *testing.T) {
	keep := "01a16e00-0000-7000-8000-0000000000c1"
	c := Config{
		Policy:   "accept",
		Rules:    []Rule{{ID: keep, Action: "accept", Ports: "80", Comment: "  web  "}, {ID: keep, Action: "accept", Ports: "81"}, {Action: "drop", Ports: "82"}},
		Forwards: []Forward{{ID: keep, Protocol: "tcp", Port: 1, TargetPort: 2, Comment: " fwd "}, {ID: keep, Protocol: "tcp", Port: 3, TargetPort: 4}},
	}
	check := func(step string) {
		t.Helper()
		if err := normalize(&c); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		for kind, ids := range map[string][]string{"rules": {c.Rules[0].ID, c.Rules[1].ID, c.Rules[2].ID}, "forwards": {c.Forwards[0].ID, c.Forwards[1].ID}} {
			if ids[0] != keep {
				t.Fatalf("%s: %s lost the first id: %v", step, kind, ids)
			}
			seen := map[string]bool{}
			for _, id := range ids {
				if seen[id] {
					t.Fatalf("%s: duplicate %s id %s", step, kind, id)
				}
				seen[id] = true
			}
		}
		if c.Rules[0].Comment != "web" || c.Forwards[0].Comment != "fwd" {
			t.Fatalf("%s: comments %q %q", step, c.Rules[0].Comment, c.Forwards[0].Comment)
		}
	}
	check("first save")
	before := []string{c.Rules[1].ID, c.Rules[2].ID, c.Forwards[1].ID}
	check("save again")
	if after := []string{c.Rules[1].ID, c.Rules[2].ID, c.Forwards[1].ID}; !slices.Equal(before, after) {
		t.Fatalf("ids moved on a second save: %v -> %v", before, after)
	}
	for _, bad := range []struct {
		edit  func(*Config)
		field string
	}{
		{func(c *Config) { c.Forwards[1].ID = "nope" }, "forwards[1].id"},
		{func(c *Config) { c.Forwards[0].Comment = "a\nb" }, "forwards[0].comment"},
		{func(c *Config) { c.Forwards[0].Interface = "bad name" }, "forwards[0].interface"},
		{func(c *Config) { c.Rules[2].ID = "nope" }, "rules[2].id"},
		{func(c *Config) { c.Rules[1].Interface = strings.Repeat("e", 16) }, "rules[1].interface"},
	} {
		cp := c
		cp.Rules, cp.Forwards = slices.Clone(c.Rules), slices.Clone(c.Forwards)
		bad.edit(&cp)
		var fe *fielderr.Error
		if err := normalize(&cp); !errors.As(err, &fe) || fe.Field != bad.field {
			t.Fatalf("want %s, got %v", bad.field, err)
		}
	}
}

func TestForwardTurnsIPForwardBackOn(t *testing.T) {
	s, _, h := forwardRig(t)
	h.docker = false
	c := DefaultConfig()
	c.Forwards = []Forward{remoteForward()}
	h.failOn = "sysctl -w"
	if _, err := s.Apply(t.Context(), c, false); err == nil {
		t.Fatal("a failed sysctl -w went unnoticed")
	}
	h.failOn = ""
	confirmed(t, s, c)
	if h.forward != "1" {
		t.Fatalf("after a failed first try: ip_forward %s", h.forward)
	}
	h.forward = "0"
	c.AllowPing = !c.AllowPing
	confirmed(t, s, c)
	if h.forward != "1" {
		t.Fatalf("after a hand reset: ip_forward %s", h.forward)
	}
	c.Forwards = nil
	confirmed(t, s, c)
	if h.forward != "0" {
		t.Fatalf("after the last forward: ip_forward %s", h.forward)
	}
}

func TestForwardKeepsTheOldIPForwardUntilRestored(t *testing.T) {
	s, _, h := forwardRig(t)
	h.docker = false
	c := DefaultConfig()
	c.Forwards = []Forward{remoteForward()}
	confirmed(t, s, c)
	c.Forwards = nil
	h.failOn = "sysctl -w " + ipv4Forward + "=0"
	if _, err := s.Apply(t.Context(), c, false); err == nil {
		t.Fatal("a failed restore of ip_forward went unnoticed")
	}
	h.failOn = ""
	confirmed(t, s, c)
	if h.forward != "0" {
		t.Fatalf("ip_forward outlived the last forward: %s", h.forward)
	}
}

func TestForwardUnitEnableIsRetried(t *testing.T) {
	s, _, h := forwardRig(t)
	c := DefaultConfig()
	c.Forwards = []Forward{remoteForward()}
	applied(t, s, c)
	h.failOn = "systemctl enable"
	if err := s.Confirm(t.Context(), Caller{}); err == nil {
		t.Fatal("a failed enable went unnoticed")
	}
	h.failOn = ""
	before := len(h.calls)
	c.AllowPing = !c.AllowPing
	confirmed(t, s, c)
	if !slices.Contains(h.calls[before:], "systemctl enable "+ForwardUnit) {
		t.Fatalf("enable not retried: %v", h.calls[before:])
	}
}

func TestForwardDropsAnUnreadableIPForwardRecord(t *testing.T) {
	s, _, h := forwardRig(t)
	h.docker = false
	c := DefaultConfig()
	c.Forwards = []Forward{remoteForward()}
	confirmed(t, s, c)
	file := s.path(forwardSysctl)
	if err := os.WriteFile(file, []byte(previousMark+"\n"+ipv4Forward+" = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c.Forwards = nil
	confirmed(t, s, c)
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("record without a previous value stays: %v", err)
	}
	c.AllowPing = !c.AllowPing
	confirmed(t, s, c)
}
