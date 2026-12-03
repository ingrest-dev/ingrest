//go:build vm

package vm

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

const dropLogPort = 18127

type firewallDropLine struct {
	Who    string            `json:"who"`
	Fields map[string]string `json:"fields"`
}

func (h *Host) dropLines(t *testing.T, ip string) []firewallDropLine {
	t.Helper()
	q := url.Values{"sources": {"security"}, "only": {"true"}, "range": {"15m"}, "q": {"who:=firewall ip:=" + ip}}
	var out struct {
		Lines []firewallDropLine `json:"lines"`
	}
	h.API(t, "GET", "/logs?"+q.Encode(), nil, &out)
	return out.Lines
}

func (h *Host) waitDropLines(t *testing.T, ip string, port int) []firewallDropLine {
	t.Helper()
	deadline := time.Now().Add(150 * time.Second)
	var all []firewallDropLine
	for {
		all = h.dropLines(t, ip)
		ours := slices.DeleteFunc(slices.Clone(all), func(l firewallDropLine) bool { return l.Fields["port"] != fmt.Sprint(port) })
		if len(ours) > 0 {
			return ours
		}
		if time.Now().After(deadline) {
			t.Fatalf("no drop recorded for %s to port %d: %+v", ip, port, all)
		}
		time.Sleep(5 * time.Second)
	}
}

func (h *Host) nflogBound(t *testing.T) bool {
	t.Helper()
	out, _ := h.Try("cat /proc/net/netfilter/nfnetlink_log")
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) > 0 && f[0] == "4711" {
			return true
		}
	}
	return false
}

func (h *Host) waitNflog(t *testing.T, want bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if h.nflogBound(t) == want {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("log group 4711 bound=%v, want %v", !want, want)
}

func TestFirewallDropLog(t *testing.T) {
	b := secondHost(t)
	h := Shared(t)
	h.Arm(t, 15*time.Minute)
	t.Cleanup(func() { _, _ = h.Try("ingrest firewall reset; docker rm -f dl-web"); h.waitAPI(t, time.Minute) })
	h.Run(t, fmt.Sprintf("docker rm -f dl-web; docker run -d --name dl-web --network host %s httpd -f -p %d", testImage, dropLogPort))
	h.waitPort(t, dropLogPort, true)

	cfg := firewallConfig(sourceRule("drop", dropLogPort, b.IP+"/32"), sourceRule("accept", dropLogPort))
	h.applyFirewall(t, cfg)
	h.wantPortFrom(t, b, dropLogPort, false)
	if h.nflogBound(t) || strings.Contains(h.Run(t, "nft list table inet ingrest"), "drop_log") {
		t.Fatal("drop log is on before it was asked for")
	}

	t.Log("on: the rules log and the panel reads the group")
	cfg["drop_log"] = true
	h.applyFirewall(t, cfg)
	h.waitNflog(t, true)
	var state struct {
		Config struct {
			DropLog bool `json:"drop_log"`
			Rules   []struct {
				ID     string `json:"id"`
				Action string `json:"action"`
			} `json:"rules"`
		} `json:"config"`
		Err string `json:"drop_log_error"`
	}
	h.API(t, "GET", "/firewall", nil, &state)
	if !state.Config.DropLog || state.Err != "" || len(state.Config.Rules) != 2 {
		t.Fatalf("state %+v", state)
	}
	ruleKey := "rule:" + state.Config.Rules[0].ID
	h.wantPortFrom(t, b, dropLogPort, false)
	h.wantPortFrom(t, h, dropLogPort, true)

	lines := h.waitDropLines(t, b.IP, dropLogPort)
	f := lines[len(lines)-1].Fields
	if f["rule"] != ruleKey || f["action"] != "drop" || f["protocol"] != "tcp" || f["packets"] == "" {
		t.Fatalf("drop line %+v", lines)
	}

	t.Log("a panel restart binds the group again")
	h.restartPanel(t)
	h.waitNflog(t, true)

	t.Log("off: the rules stop logging and the group is released")
	cfg["drop_log"] = false
	h.applyFirewall(t, cfg)
	h.waitNflog(t, false)
	if strings.Contains(h.Run(t, "nft list table inet ingrest"), "drop_log") {
		t.Fatal("drop log rules left after turning it off")
	}
	h.wantPortFrom(t, b, dropLogPort, false)

	t.Log("an unconfirmed change turns it off again when it reverts")
	cfg["drop_log"] = true
	h.API(t, "PUT", "/firewall", cfg, nil)
	h.waitNflog(t, true)
	h.API(t, "POST", "/firewall/revert", nil, nil)
	h.waitNflog(t, false)
}
