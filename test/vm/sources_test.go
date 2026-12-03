//go:build vm

package vm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/geoip/mmdbtest"
)

const (
	sourcesPort      = 18125
	sourcesPublished = 18126
	sourcesList      = "019a0000-0000-7000-8000-0000000000aa"
	geoDir           = "/opt/ingrest/edge/geoip"
	listsDir         = "/opt/ingrest/data/firewall-lists"
)

func (h *Host) wantPortFrom(t *testing.T, client *Host, port int, want bool) {
	t.Helper()
	check := fmt.Sprintf("timeout 3 bash -c '</dev/tcp/%s/%d'", h.IP, port)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		_, err := client.Try(check)
		if (err == nil) == want {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("port %d from %s: want reachable=%v", port, client.IP, want)
}

func (h *Host) installGeoDB(t *testing.T, name string, data []byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	h.Put(t, path, geoDir+"/"+name)
}

func (h *Host) restartPanel(t *testing.T) {
	t.Helper()
	h.Run(t, "systemctl restart ingrest")
	h.waitAPI(t, time.Minute)
}

func sourceRule(action string, port int, sources ...string) map[string]any {
	return map[string]any{"action": action, "protocol": "tcp", "ports": fmt.Sprint(port), "sources": sources}
}

func TestFirewallSources(t *testing.T) {
	b := secondHost(t)
	h := Shared(t)
	h.Arm(t, 15*time.Minute)
	admin := h.runnerIP(t)
	t.Cleanup(func() { h.unallow(t, admin) })
	t.Cleanup(func() {
		_, _ = h.Try("ingrest firewall reset; docker rm -f src-web src-pub src-cli; cd " + geoDir + " && for f in asn country; do [ -f $f.bak ] && mv -f $f.bak $f.mmdb; done; systemctl restart ingrest")
		h.waitAPI(t, time.Minute)
	})
	t.Cleanup(func() { _, _ = b.Try("docker rm -f src-target") })
	h.Run(t, fmt.Sprintf("docker rm -f src-web; docker run -d --name src-web --network host %s httpd -f -p %d", testImage, sourcesPort))
	h.waitPort(t, sourcesPort, true)
	h.Run(t, "mkdir -p "+geoDir+"; cd "+geoDir+" && for f in asn country; do [ -f $f.mmdb ] && cp -a $f.mmdb $f.bak; done; true")
	prefix := b.IP + "/32"
	h.installGeoDB(t, "asn.mmdb", mmdbtest.ASN(map[string]mmdbtest.AS{prefix: {Number: 64500, Org: "test"}}))
	h.installGeoDB(t, "country.mmdb", mmdbtest.Country(map[string]string{prefix: "AQ"}))
	h.restartPanel(t)
	h.API(t, "POST", "/firewall/sets/allowlist/entries", map[string]any{"cidr": admin}, nil)

	apply := func(extra map[string]any, rules ...map[string]any) {
		t.Helper()
		c := firewallConfig(rules...)
		for k, v := range extra {
			c[k] = v
		}
		h.applyFirewall(t, c)
	}

	t.Log("nothing matches: policy drops")
	apply(nil)
	h.wantPortFrom(t, b, sourcesPort, false)

	t.Log("an AS number opens the port")
	apply(nil, sourceRule("accept", sourcesPort, "@asn:64500"))
	h.wantPortFrom(t, b, sourcesPort, true)
	apply(nil, sourceRule("accept", sourcesPort, "@asn:64501"))
	h.wantPortFrom(t, b, sourcesPort, false)

	t.Log("a source list with private addresses opens the port and drops nothing by itself")
	h.Run(t, fmt.Sprintf("mkdir -p %s; echo %s > %s/%s.txt", listsDir, b.IP, listsDir, sourcesList))
	list := []map[string]any{{"id": sourcesList, "name": "office", "url": "https://list.invalid/office", "use": "source"}}
	apply(map[string]any{"lists": list}, sourceRule("accept", sourcesPort, "@list:"+sourcesList))
	h.wantPortFrom(t, b, sourcesPort, true)
	apply(map[string]any{"lists": list})
	h.wantPortFrom(t, b, sourcesPort, false)

	t.Log("a list that drops cannot be a rule source")
	code, body, err := h.Request("PUT", "/firewall", func() map[string]any {
		c := firewallConfig(sourceRule("accept", sourcesPort, "@list:"+sourcesList))
		c["lists"] = []map[string]any{{"id": sourcesList, "name": "office", "url": "https://list.invalid/office"}}
		return c
	}())
	if err != nil || code < 400 {
		t.Fatalf("%d %s %v", code, body, err)
	}
	var problem map[string]any
	_ = json.Unmarshal(body, &problem)
	t.Log(problem)

	t.Log("a blocked country stays out, on a host port and on a published one")
	h.Run(t, fmt.Sprintf("docker rm -f src-pub; docker run -d --name src-pub -p %d:80 %s httpd -f -p 80", sourcesPublished, testImage))
	h.waitPort(t, sourcesPublished, true)
	accept := []map[string]any{sourceRule("accept", sourcesPort), sourceRule("accept", sourcesPublished)}
	apply(nil, accept...)
	h.wantPortFrom(t, b, sourcesPort, true)
	h.wantPortFrom(t, b, sourcesPublished, true)
	apply(map[string]any{"geo_block": []string{"AQ"}}, accept...)
	h.wantPortFrom(t, b, sourcesPort, false)
	h.wantPortFrom(t, b, sourcesPublished, false)

	t.Log("an exception by AS number lets it through both ways")
	apply(map[string]any{"geo_block": []string{"AQ"}, "exceptions": []string{"@asn:64500"}}, accept...)
	h.wantPortFrom(t, b, sourcesPort, true)
	h.wantPortFrom(t, b, sourcesPublished, true)

	t.Log("a rule still applies to an exception")
	apply(map[string]any{"geo_block": []string{"AQ"}, "exceptions": []string{"@asn:64500"}}, sourceRule("drop", sourcesPort, "@asn:64500"), accept[0], accept[1])
	h.wantPortFrom(t, b, sourcesPort, false)

	t.Log("removing the exception brings the block back")
	apply(map[string]any{"geo_block": []string{"AQ"}}, accept...)
	h.wantPortFrom(t, b, sourcesPort, false)

	t.Log("SSH access and only on a published port: the source passes, nobody else does")
	sshOnly := func(asn string) map[string]any {
		c := firewallConfig(sourceRule("only", sourcesPublished, asn))
		c["access"] = []map[string]any{{"service": "ssh", "sources": []string{asn}}}
		return c
	}
	h.applyFirewall(t, sshOnly("@asn:64500"))
	h.wantSSHFrom(t, b, true)
	h.wantPortFrom(t, b, sourcesPublished, true)
	c := sshOnly("@asn:64501")
	h.installGeoDB(t, "asn.mmdb", mmdbtest.ASN(map[string]mmdbtest.AS{prefix: {Number: 64500, Org: "test"}, "198.18.1.0/24": {Number: 64500, Org: "test"}, "198.18.0.0/24": {Number: 64501, Org: "other"}}))
	h.restartPanel(t)
	h.applyFirewall(t, c)
	h.wantSSHFrom(t, b, false)
	h.wantPortFrom(t, b, sourcesPublished, false)

	t.Log("an update that cuts the source keeps the addresses")
	h.applyFirewall(t, sshOnly("@asn:64500"))
	h.wantSSHFrom(t, b, true)
	h.installGeoDB(t, "asn.mmdb", mmdbtest.ASN(map[string]mmdbtest.AS{"198.18.1.0/30": {Number: 64500, Org: "test"}, "198.18.0.0/24": {Number: 64501, Org: "other"}}))
	h.restartPanel(t)
	h.Run(t, "systemctl kill -s KILL ingrest; systemctl stop ingrest; systemctl start ingrest")
	h.waitAPI(t, time.Minute)
	h.wantSSHFrom(t, b, true)
	var state struct {
		Held []string `json:"held"`
	}
	h.API(t, "GET", "/firewall", nil, &state)
	if len(state.Held) != 1 || state.Held[0] != "asn:64500" {
		t.Fatalf("held %v", state.Held)
	}

	t.Log("accepting the new data takes effect, a revert brings the addresses back")
	h.API(t, "POST", "/firewall/accept-data", nil, nil)
	h.wantSSHFrom(t, b, false)
	h.API(t, "POST", "/firewall/revert", nil, nil)
	h.wantSSHFrom(t, b, true)

	t.Log("an outbound deny by AS cuts a container off that network only")
	h.installGeoDB(t, "asn.mmdb", mmdbtest.ASN(map[string]mmdbtest.AS{prefix: {Number: 64500, Org: "test"}}))
	h.restartPanel(t)
	b.Run(t, fmt.Sprintf("docker rm -f src-target; docker run -d --name src-target --network host %s httpd -f -p %d", testImage, outboundPeerPort))
	b.waitPort(t, outboundPeerPort, true)
	h.Run(t, fmt.Sprintf("docker rm -f src-cli; docker run -d --name src-cli %s sleep 3600", testImage))
	h.wantReach(t, "src-cli", b.IP, outboundPeerPort, true)
	h.applyFirewall(t, outboundConfig(deny("container", "src-cli", map[string]any{"destinations": []string{"@asn:64500"}})))
	h.wantReach(t, "src-cli", b.IP, outboundPeerPort, false)
	h.applyFirewall(t, outboundConfig(deny("container", "src-cli", map[string]any{"destinations": []string{"@asn:64501"}})))
	h.wantReach(t, "src-cli", b.IP, outboundPeerPort, true)

	t.Log("outbound only keeps the listed network and DNS open and drops the rest")
	b.Run(t, fmt.Sprintf("docker rm -f src-dns; docker run -d --name src-dns --network host %s httpd -f -p %s:53", testImage, b.IP))
	h.applyFirewall(t, outboundConfig(deny("container", "src-cli", map[string]any{"action": "only", "destinations": []string{"@asn:64500"}})))
	h.wantReach(t, "src-cli", b.IP, outboundPeerPort, true)
	h.applyFirewall(t, outboundConfig(deny("container", "src-cli", map[string]any{"action": "only", "destinations": []string{"203.0.113.9"}})))
	h.wantReach(t, "src-cli", b.IP, outboundPeerPort, false)
	h.wantReach(t, "src-cli", b.IP, 53, true)
	h.applyFirewall(t, outboundConfig())
	h.wantReach(t, "src-cli", b.IP, outboundPeerPort, true)
	b.Run(t, "docker rm -f src-dns")
}
