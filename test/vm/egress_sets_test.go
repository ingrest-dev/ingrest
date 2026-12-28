//go:build vm

package vm

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	bulkElements = 400000
	quickStart   = 2 * time.Second
)

func (h *Host) fillBulkTable(t *testing.T) {
	t.Helper()
	h.Run(t, fmt.Sprintf(`awk 'BEGIN { print "table inet vmbulk {"; print "set many {"; print "type ipv4_addr; flags interval"; printf "elements = { ";
for (i = 0; i < %d; i++) { n = i * 2; printf "%%s240.%%d.%%d.%%d", (i ? ", " : ""), int(n / 65536), int(n / 256) %% 256, n %% 256 }
print " }"; print "}"; print "}" }' > /root/vmbulk.nft && nft -f /root/vmbulk.nft`, bulkElements))
}

func (h *Host) wantEgressSets(t *testing.T, step string, want int, gone ...string) {
	t.Helper()
	var names []string
	end := time.Now().Add(20 * time.Second)
	for {
		names = strings.Fields(h.Run(t, `nft -t list table inet ingrest-egress | awk '$1 == "set" {print $2}'`))
		left := false
		for _, g := range gone {
			for _, n := range names {
				left = left || n == g
			}
		}
		if len(names) == want && !left {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%s: want %d sets without %v, got %v", step, want, gone, names)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (h *Host) restartPanelTimed(t *testing.T) time.Duration {
	t.Helper()
	out := h.Run(t, `s=$(date +%s%3N); systemctl restart ingrest; for i in $(seq 1 600); do curl -s -o /dev/null --max-time 1 --unix-socket /run/ingrest/ingrest.sock http://x/api/v1/panel/update && break; sleep 0.05; done; echo $(( $(date +%s%3N) - s ))`)
	ms, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		t.Fatalf("restart time %q: %v", out, err)
	}
	return time.Duration(ms) * time.Millisecond
}

func TestEgressSetsBesideLargeLists(t *testing.T) {
	h := Ready(t)
	h.Install(t)
	h.fillBulkTable(t)
	t.Cleanup(func() { _, _ = h.Try("nft delete table inet vmbulk; rm -f /root/vmbulk.nft; docker rm -f eg-a eg-b") })
	h.Job(t, "POST", "/outbound/dns/apply", map[string]any{"enable": true, "restart": true})
	t.Cleanup(func() { h.undoJob(t, "/outbound/dns/apply", map[string]any{"enable": false, "restart": true}) })
	h.Job(t, "POST", "/runtime/agent/apply", map[string]any{"enable": true})
	t.Cleanup(func() { h.undoJob(t, "/runtime/agent/apply", map[string]any{"enable": false}) })
	h.Job(t, "POST", "/outbound/connections/apply", map[string]any{"enable": true})

	policy := func(name string) string {
		return "/outbound/policies?workload=" + url.QueryEscape("container:"+name)
	}
	t.Cleanup(func() {
		_, _, _ = h.Request("DELETE", policy("eg-a"), nil)
		_, _, _ = h.Request("DELETE", policy("eg-b"), nil)
		h.undoJob(t, "/outbound/connections/apply", map[string]any{"enable": false})
	})
	save := func(name, mode string, cidrs ...string) {
		t.Helper()
		h.API(t, "PUT", policy(name), map[string]any{"mode": mode, "domains": []string{}, "cidrs": cidrs}, nil)
	}
	for _, name := range []string{"eg-a", "eg-b"} {
		h.Run(t, fmt.Sprintf("docker run -d --init --name %s --restart unless-stopped %s sleep 86400", name, testImage))
	}
	const first, second = "1.1.1.1", "1.0.0.1"
	h.wantReach(t, "eg-a", first, 80, true)
	h.wantReach(t, "eg-a", second, 80, true)
	h.wantEgressSets(t, "no policies", 0)

	save("eg-a", "enforce", first+"/32")
	h.wantEgressSets(t, "first policy", 4)
	h.wantReach(t, "eg-a", first, 80, true)
	h.wantReach(t, "eg-a", second, 80, false)
	h.wantReach(t, "eg-b", second, 80, true)

	save("eg-b", "enforce", second+"/32")
	h.wantEgressSets(t, "second policy", 8)
	h.wantReach(t, "eg-b", first, 80, false)
	h.wantReach(t, "eg-b", second, 80, true)

	const stray = "allow_ffffffffffff_4"
	h.Run(t, "nft add set inet ingrest-egress "+stray+" '{ type ipv4_addr; flags timeout; }'")
	h.Run(t, "docker restart -t 0 eg-a")
	h.wantEgressSets(t, "container restarted, stray set removed", 8, stray)
	h.wantReach(t, "eg-a", first, 80, true)
	h.wantReach(t, "eg-a", second, 80, false)

	took := h.restartPanelTimed(t)
	t.Logf("panel answered %s after a restart beside %d addresses", took, bulkElements)
	if took > quickStart {
		t.Errorf("panel start took %s, want under %s", took, quickStart)
	}
	h.waitAPI(t, time.Minute)
	h.wantEgressSets(t, "panel restarted", 8)
	h.wantReach(t, "eg-a", second, 80, false)
	h.wantReach(t, "eg-b", first, 80, false)

	save("eg-a", "report", first+"/32")
	h.wantEgressSets(t, "first policy only reports", 4)
	h.wantReach(t, "eg-a", second, 80, true)
	h.wantReach(t, "eg-b", first, 80, false)

	save("eg-b", "enforce", first+"/32")
	h.wantEgressSets(t, "second policy edited", 4)
	h.wantReach(t, "eg-b", first, 80, true)
	h.wantReach(t, "eg-b", second, 80, false)

	h.API(t, "DELETE", policy("eg-b"), nil, nil)
	h.wantEgressSets(t, "second policy deleted", 0)
	h.wantReach(t, "eg-b", second, 80, true)
	h.API(t, "DELETE", policy("eg-a"), nil, nil)

	h.Job(t, "POST", "/outbound/connections/apply", map[string]any{"enable": false})
	if _, err := h.Try("nft -t list table inet ingrest-egress"); err == nil {
		t.Fatal("connection tracking left its table")
	}
	h.Run(t, "nft -t list table inet vmbulk >/dev/null")
	h.Job(t, "POST", "/outbound/dns/apply", map[string]any{"enable": false, "restart": true})
	h.Job(t, "POST", "/runtime/agent/apply", map[string]any{"enable": false})
}
