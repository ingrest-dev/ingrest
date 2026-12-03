package firewall

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func bootService(t *testing.T, nft *fakeNFT) (*Service, *fakeHost) {
	t.Helper()
	s := newService(t, nft)
	root := t.TempDir()
	for _, d := range []string{"/etc/systemd/system", "/run"} {
		if err := os.MkdirAll(root+d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	host := &fakeHost{rules: map[string][]string{}}
	s.env.Root, s.env.Cmd = root, host.run
	s.env.BootDir = filepath.Join(root, "data", "firewall")
	s.env.Uplinks = func(context.Context) ([]string, error) { return []string{"eth0"}, nil }
	s.bootDelay = 0
	return s, host
}

func TestBootRulesLifecycle(t *testing.T) {
	nft := &fakeNFT{}
	s, host := bootService(t, nft)
	file := filepath.Join(s.env.BootDir, bootNft)
	cfg := DefaultConfig()
	cfg.Enabled = true
	confirmed(t, s, cfg)
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "chain early {") || !strings.Contains(nft.script(), "chain early {") {
		t.Fatalf("boot rules must leave the early stage to the panel:\n%s", data)
	}
	unit, err := os.ReadFile(s.path(bootUnitPath))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Before=network-pre.target", "DefaultDependencies=no", " firewall restore --dir " + s.env.BootDir, "WantedBy=sysinit.target"} {
		if !strings.Contains(string(unit), want) {
			t.Fatalf("unit lacks %q:\n%s", want, unit)
		}
	}
	if !slices.Contains(host.calls, "systemctl enable "+BootUnit) {
		t.Fatalf("unit not enabled: %v", host.calls)
	}
	enables := len(host.calls)
	confirmed(t, s, cfg)
	for _, c := range host.calls[enables:] {
		if strings.HasPrefix(c, "systemctl ") {
			t.Fatalf("an unchanged unit is touched again: %v", host.calls[enables:])
		}
	}

	nft.mu.Lock()
	nft.loaded = ""
	nft.mu.Unlock()
	mark := s.path(BootMark)
	if err := restoreBoot(t.Context(), s.env.BootDir, mark, nft); err != nil {
		t.Fatal(err)
	}
	if nft.script() != string(data) {
		t.Fatal("boot restore loaded something else than the saved rules")
	}
	before := nft.fulls
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if nft.fulls != before || !strings.Contains(nft.script(), "chain early {") {
		t.Fatalf("start after a boot restore must add the early stage as a delta (full loads %d -> %d)", before, nft.fulls)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("boot mark left behind")
	}

	cfg.Enabled = false
	confirmed(t, s, cfg)
	if _, err := os.Stat(file); err == nil {
		t.Fatal("boot rules kept with the firewall off")
	}
	if _, err := os.Stat(s.path(bootUnitPath)); err == nil || !slices.Contains(host.calls, "systemctl disable "+BootUnit) {
		t.Fatalf("unit kept with the firewall off: %v", host.calls)
	}
}

func TestBootMarkMismatchLoadsWholeRuleset(t *testing.T) {
	nft := &fakeNFT{}
	s, _ := bootService(t, nft)
	cfg := DefaultConfig()
	cfg.Enabled = true
	confirmed(t, s, cfg)
	if err := os.WriteFile(s.path(BootMark), []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	s2 := NewService(s.st, nft, s.env)
	s2.trustedURL = ""
	before := nft.fulls
	if err := s2.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if nft.fulls != before+1 {
		t.Fatal("a table the boot unit did not load must be replaced whole")
	}
}

func TestResetRemovesBootRules(t *testing.T) {
	nft := &fakeNFT{}
	s, _ := bootService(t, nft)
	cfg := DefaultConfig()
	cfg.Enabled = true
	confirmed(t, s, cfg)
	if err := Reset(t.Context(), s.st, nft, s.env.BootDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.env.BootDir, bootNft)); err == nil {
		t.Fatal("reset leaves rules that come back at the next boot")
	}
}

func TestLoadErrorKeepsCause(t *testing.T) {
	nft := &fakeNFT{checkFn: func(string) ([]byte, error) {
		return nil, errors.New("nft -f -: context deadline exceeded after signal: killed")
	}}
	s := newService(t, nft)
	cfg := DefaultConfig()
	cfg.Enabled = true
	_, err := s.Apply(t.Context(), cfg, false)
	var te *TestError
	if !errors.As(err, &te) || !strings.Contains(te.Output, "deadline exceeded") {
		t.Fatalf("a killed nft must say why: %v", err)
	}
	if slices.Contains(nft.calls, "-c -f -") {
		t.Fatal("a full load is atomic: no separate check pass")
	}
}

func TestBootFollowsEntries(t *testing.T) {
	nft := &fakeNFT{}
	s, _ := bootService(t, nft)
	cfg := DefaultConfig()
	cfg.Enabled = true
	confirmed(t, s, cfg)
	file := filepath.Join(s.env.BootDir, bootNft)
	boot := func() string {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	e, err := s.AddEntry(t.Context(), SetBlock, EntryInput{CIDR: "203.0.113.9", TTL: time.Hour}, netip.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(boot(), "203.0.113.9 timeout 3") {
		t.Fatalf("a new block entry is missing at boot:\n%s", boot())
	}
	applied(t, s, cfg)
	if _, err := s.AddEntry(t.Context(), SetBlock, EntryInput{CIDR: "203.0.113.10"}, netip.Addr{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm(t.Context(), Caller{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(boot(), "203.0.113.10") {
		t.Fatal("an entry added while a change waited is missing after the confirm")
	}
	if err := s.DeleteEntry(t.Context(), SetBlock, e.ID, Caller{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(boot(), "203.0.113.9") {
		t.Fatal("a deleted block entry comes back at boot")
	}
}

func TestBootDropsACMEWindow(t *testing.T) {
	rs, rest, ok := parseScript(resetScript() + "table inet " + Table + " {\n    set " + setACME + " {\n        type inet_service\n        flags timeout\n        elements = { 80 timeout 600s }\n    }\n}\n")
	if !ok || rs == nil {
		t.Fatal("test script does not parse")
	}
	if out := bootScript(rs, rest, nil, time.Now()); strings.Contains(out, "80 timeout") {
		t.Fatalf("an open ACME window survives a reboot:\n%s", out)
	}
}

func TestAgedScript(t *testing.T) {
	script := resetScript() + "table inet " + Table + " {\n    set allowlist4 {\n        type ipv4_addr\n        flags interval, timeout\n        elements = { 192.0.2.1 timeout 100s, 192.0.2.2, 192.0.2.3 timeout 10s }\n    }\n}\n"
	got := agedScript(script, 30*time.Second)
	if !strings.Contains(got, "elements = { 192.0.2.1 timeout 70s, 192.0.2.2 }") {
		t.Fatalf("timeouts must count from the save, expired entries dropped:\n%s", got)
	}
	if agedScript(script, 0) != script {
		t.Fatal("a fresh file changes")
	}
}

func TestRemoveBootForUninstall(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, bootNft), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HasBoot(dir) {
		t.Fatal("saved rules not seen")
	}
	host := &fakeHost{rules: map[string][]string{}}
	if err := RemoveBoot(t.Context(), dir, host.run); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, bootNft)); err == nil {
		t.Fatal("uninstall keeps rules that come back at boot")
	}
}

func TestBootEntriesCoalesce(t *testing.T) {
	nft := &fakeNFT{}
	s, _ := bootService(t, nft)
	cfg := DefaultConfig()
	cfg.Enabled = true
	confirmed(t, s, cfg)
	s.bootDelay = 50 * time.Millisecond
	file := filepath.Join(s.env.BootDir, bootNft)
	for _, ip := range []string{"203.0.113.21", "203.0.113.22"} {
		if _, err := s.AddEntry(t.Context(), SetBlock, EntryInput{CIDR: ip}, netip.Addr{}); err != nil {
			t.Fatal(err)
		}
	}
	if data, _ := os.ReadFile(file); strings.Contains(string(data), "203.0.113.2") {
		t.Fatal("each ban rewrites the boot rules at once")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, _ := os.ReadFile(file)
		if strings.Contains(string(data), "203.0.113.21, 203.0.113.22") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("bans never reached the boot rules:\n%s", data)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestFailedRevertForgetsTrialRules(t *testing.T) {
	nft := &fakeNFT{}
	s, _ := bootService(t, nft)
	cfg := DefaultConfig()
	cfg.Enabled = true
	confirmed(t, s, cfg)
	file := filepath.Join(s.env.BootDir, bootNft)
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	trial := cfg
	trial.Rules = []Rule{{Action: "drop", Protocol: "tcp", Ports: "8081"}}
	applied(t, s, trial)
	nft.checkFn = func(script string) ([]byte, error) {
		if script != resetScript() {
			return []byte("Error: busy"), errors.New("exit status 1")
		}
		return nil, nil
	}
	if err := s.Revert(t.Context()); err == nil {
		t.Fatal("revert loaded rules the fake refuses")
	}
	nft.checkFn = nil
	if _, err := s.AddEntry(t.Context(), SetBlock, EntryInput{CIDR: "203.0.113.30"}, netip.Addr{}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(file)
	if strings.Contains(string(after), "8081") || string(after) != string(before) {
		t.Fatalf("a rejected change became the boot rules:\n%s", after)
	}
}
