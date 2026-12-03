//go:build vm

package vm

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const fail2banDropIn = "/etc/fail2ban/jail.d/90-ingrest.local"

func (h *Host) wantSSHFrom(t *testing.T, client *Host, want bool) {
	t.Helper()
	check := fmt.Sprintf("timeout 3 bash -c '</dev/tcp/%s/22'", h.IP)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		_, err := client.Try(check)
		if (err == nil) == want {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("SSH from %s: want reachable=%v", client.IP, want)
}

func TestFail2banFollowsAllowlist(t *testing.T) {
	b := secondHost(t)
	h := Shared(t)
	h.Arm(t, 10*time.Minute)
	ban := "fail2ban-client set sshd banip " + b.IP
	t.Cleanup(func() {
		_, _ = h.Try("fail2ban-client set sshd unbanip " + b.IP)
		_, _ = h.Try("systemctl start ingrest")
	})
	h.Job(t, "POST", "/fail2ban/install", nil)
	h.API(t, "PUT", "/fail2ban/settings", map[string]any{"maxretry": 5, "findtime": 600, "bantime": 3600, "increment": true}, nil)
	h.Run(t, "for i in $(seq 40); do fail2ban-client status sshd && break; sleep 0.5; done")

	t.Log("fail2ban runs before the firewall table")
	if out := h.Run(t, ban+"; sleep 1; nft list table inet f2b-table"); !strings.Contains(out, "hook input priority filter - 1") {
		t.Fatalf("chain of fail2ban:\n%s", out)
	}
	h.wantSSHFrom(t, b, false)

	t.Log("the trace names fail2ban as the step that decided")
	var trace struct {
		Allowed bool `json:"allowed"`
		Steps   []struct {
			Step    string `json:"step"`
			Verdict string `json:"verdict"`
			Detail  string `json:"detail"`
		} `json:"steps"`
	}
	h.API(t, "GET", "/firewall/trace?port=22&address="+b.IP, nil, &trace)
	if trace.Allowed || len(trace.Steps) != 1 || trace.Steps[0].Step != "fail2ban" || trace.Steps[0].Verdict != "drop" || trace.Steps[0].Detail != "sshd" {
		t.Fatalf("trace of a banned address: %+v", trace)
	}
	h.API(t, "GET", "/firewall/trace?port=8080&address="+b.IP, nil, &trace)
	if trace.Steps[0].Verdict != "skip" {
		t.Fatalf("fail2ban on a port it does not guard: %+v", trace)
	}

	t.Log("allowlist reaches ignoreip and lifts the ban")
	var entry struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/firewall/sets/allowlist/entries", map[string]any{"cidr": b.IP}, &entry)
	h.wantSSHFrom(t, b, true)
	if out := h.Run(t, "cat "+fail2banDropIn); !strings.Contains(out, b.IP) {
		t.Fatalf("no address in ignoreip:\n%s", out)
	}

	t.Log("removing it leaves nothing behind")
	h.API(t, "DELETE", "/firewall/sets/allowlist/entries/"+entry.ID, nil, nil)
	if out := h.Run(t, "cat "+fail2banDropIn); strings.Contains(out, b.IP) {
		t.Fatalf("address stays in ignoreip:\n%s", out)
	}

	t.Log("an address in the exceptions works like the allowlist, a country does not reach the file")
	h.Run(t, ban)
	h.wantSSHFrom(t, b, false)
	policy := firewallConfig()
	policy["policy"] = "accept"
	policy["exceptions"] = []string{b.IP, "@asn:64500"}
	geoFree := h.Run(t, "ls "+geoDir+"/asn.mmdb 2>/dev/null || true")
	if geoFree == "" {
		policy["exceptions"] = []string{b.IP}
	}
	h.applyFirewall(t, policy)
	h.wantSSHFrom(t, b, true)
	if out := h.Run(t, "cat "+fail2banDropIn); !strings.Contains(out, b.IP) || strings.Contains(out, "64500") {
		t.Fatalf("ignoreip:\n%s", out)
	}
	policy["exceptions"] = []string{}
	h.applyFirewall(t, policy)
	if out := h.Run(t, "cat "+fail2banDropIn); strings.Contains(out, b.IP) {
		t.Fatalf("address stays in ignoreip:\n%s", out)
	}
	h.Run(t, "ingrest firewall reset")

	t.Log("bans keep working with the panel stopped")
	h.Run(t, "systemctl stop ingrest; "+ban)
	h.wantSSHFrom(t, b, false)
	h.Run(t, "fail2ban-client set sshd unbanip "+b.IP)
	h.wantSSHFrom(t, b, true)
	h.Run(t, "systemctl start ingrest")
	h.waitAPI(t, time.Minute)
}
