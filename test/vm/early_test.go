//go:build vm

package vm

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/geoip/mmdbtest"
)

const (
	earlyPort     = 18128
	earlyPeerPort = 18129
	earlyUDPPort  = 18130
)

func (h *Host) traceFrom(t *testing.T, client *Host, attempt func()) string {
	t.Helper()
	uplink := strings.TrimSpace(h.Run(t, "ip route show default | awk '{print $5; exit}'"))
	h.Run(t, fmt.Sprintf(`nft -f - <<'EOF'
table inet vmtrace {
    chain c {
        type filter hook ingress devices = { %q } priority -600; policy accept;
        ip saddr %s meta nftrace set 1
    }
}
EOF`, uplink, client.IP))
	defer func() {
		if out, err := h.Try("nft delete table inet vmtrace"); err != nil {
			t.Errorf("delete vmtrace: %v\n%s", err, out)
		}
	}()
	h.Run(t, "rm -f /root/trace.txt; (timeout 15 nft monitor trace > /root/trace.txt 2>&1 &) ; sleep 1")
	attempt()
	time.Sleep(time.Second)
	_, _ = h.Try("pkill -x nft")
	return h.Run(t, "cat /root/trace.txt")
}

func wantEarlyDrop(t *testing.T, trace, chain string) {
	t.Helper()
	dropped := false
	for _, line := range strings.Split(trace, "\n") {
		if strings.Contains(line, "inet ingrest "+chain+" ") && strings.Contains(line, "(verdict drop)") {
			dropped = true
		}
		if strings.Contains(line, "inet ingrest input") || strings.Contains(line, "inet ingrest forward") {
			t.Fatalf("the packet reached the base chains:\n%s", trace)
		}
	}
	if !dropped {
		t.Fatalf("no drop in %s:\n%s", chain, trace)
	}
}

func TestFirewallEarly(t *testing.T) {
	b := secondHost(t)
	h := Shared(t)
	h.Arm(t, 15*time.Minute)
	admin := h.runnerIP(t)
	t.Cleanup(func() { h.unallow(t, admin) })
	t.Cleanup(func() {
		_, _ = h.Try("nft delete table inet vmtrace; ingrest firewall reset; docker rm -f early-web; cd " + geoDir + " && for f in asn country; do [ -f $f.bak ] && mv -f $f.bak $f.mmdb; done; systemctl restart ingrest")
		h.waitAPI(t, time.Minute)
	})
	t.Cleanup(func() { _, _ = b.Try("docker rm -f early-peer") })
	h.Run(t, fmt.Sprintf("docker rm -f early-web; docker run -d --name early-web --network host %s httpd -f -p %d", testImage, earlyPort))
	h.waitPort(t, earlyPort, true)
	b.Run(t, fmt.Sprintf("docker rm -f early-peer; docker run -d --name early-peer --network host %s httpd -f -p %d", testImage, earlyPeerPort))
	b.waitPort(t, earlyPeerPort, true)
	h.Run(t, "mkdir -p "+geoDir+"; cd "+geoDir+" && for f in asn country; do [ -f $f.mmdb ] && cp -a $f.mmdb $f.bak; done; true")
	h.installGeoDB(t, "country.mmdb", mmdbtest.Country(map[string]string{b.IP + "/32": "AQ"}))
	h.installGeoDB(t, "asn.mmdb", mmdbtest.ASN(map[string]mmdbtest.AS{b.IP + "/32": {Number: 64500, Org: "test"}}))
	h.restartPanel(t)
	h.API(t, "POST", "/firewall/sets/allowlist/entries", map[string]any{"cidr": admin}, nil)

	accept := sourceRule("accept", earlyPort)
	geo := firewallConfig(accept)
	geo["geo_block"] = []string{"AQ"}

	t.Log("a blocked country is dropped on ingress, before conntrack")
	h.applyFirewall(t, firewallConfig(accept))
	h.wantPortFrom(t, b, earlyPort, true)
	h.applyFirewall(t, geo)
	if out := h.Run(t, "nft list chain inet ingrest early"); !strings.Contains(out, "hook ingress") {
		t.Fatalf("no early chain:\n%s", out)
	}
	wantEarlyDrop(t, h.traceFrom(t, b, func() { h.wantPortFrom(t, b, earlyPort, false) }), "intel_geo_aq")

	t.Log("ping and UDP to a port that cannot take replies are dropped on ingress")
	wantEarlyDrop(t, h.traceFrom(t, b, func() { _, _ = b.Try("ping -c 1 -W 1 " + h.IP) }), "intel_geo_aq")
	wantEarlyDrop(t, h.traceFrom(t, b, func() {
		b.Run(t, fmt.Sprintf("bash -c 'echo x > /dev/udp/%s/%d'", h.IP, earlyUDPPort))
	}), "intel_geo_aq")

	t.Log("replies from the blocked country to our own connections pass")
	b.wantPortFrom(t, h, earlyPeerPort, true)

	t.Log("a blocked ASN is dropped on ingress the same way and opens again")
	h.applyFirewall(t, firewallConfig(accept))
	h.wantPortFrom(t, b, earlyPort, true)
	network := firewallConfig(accept)
	network["asn_block"] = []uint32{64500}
	h.applyFirewall(t, network)
	wantEarlyDrop(t, h.traceFrom(t, b, func() { h.wantPortFrom(t, b, earlyPort, false) }), "intel_asn_64500")
	b.wantPortFrom(t, h, earlyPeerPort, true)

	t.Log("an autoban is dropped on ingress too")
	h.applyFirewall(t, firewallConfig(accept))
	h.wantPortFrom(t, b, earlyPort, true)
	var entry struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/firewall/sets/blocklist/entries", map[string]any{"cidr": b.IP, "ttl": 600}, &entry)
	wantEarlyDrop(t, h.traceFrom(t, b, func() { h.wantPortFrom(t, b, earlyPort, false) }), "early_new")
	b.wantPortFrom(t, h, earlyPeerPort, true)
	h.API(t, "DELETE", "/firewall/sets/blocklist/entries/"+entry.ID, nil, nil)
	h.wantPortFrom(t, b, earlyPort, true)

	t.Log("early drops reach the drop log")
	geo["drop_log"] = true
	h.applyFirewall(t, geo)
	h.waitNflog(t, true)
	h.wantPortFrom(t, b, earlyPort, false)
	if lines := h.waitDropLines(t, b.IP, earlyPort); lines[len(lines)-1].Fields["rule"] != "geo:AQ" {
		t.Fatalf("drop lines %+v", lines)
	}

	t.Log("a deleted early chain comes back")
	h.Run(t, "nft delete chain inet ingrest early")
	deadline := time.Now().Add(45 * time.Second)
	for {
		if _, err := h.Try("nft list chain inet ingrest early"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the guard did not restore the early chain")
		}
		time.Sleep(2 * time.Second)
	}
	h.wantPortFrom(t, b, earlyPort, false)
}
