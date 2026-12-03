//go:build vm

package vm

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const outboundPeerPort = 18120

func outboundConfig(rules ...map[string]any) map[string]any {
	c := firewallConfig()
	c["policy"] = "accept"
	c["outbound"] = rules
	return c
}

func deny(kind, name string, extra map[string]any) map[string]any {
	r := map[string]any{"target": map[string]any{"kind": kind, "name": name}, "protocol": "any", "action": "drop"}
	for k, v := range extra {
		r[k] = v
	}
	return r
}

func (h *Host) reaches(container, addr string, port int) bool {
	_, err := h.Try(fmt.Sprintf("docker exec %s nc -z -w 3 %s %d", container, addr, port))
	return err == nil
}

func (h *Host) wantReach(t *testing.T, container, addr string, port int, want bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if h.reaches(container, addr, port) == want {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("%s to %s:%d: want reachable=%v", container, addr, port, want)
}

func TestOutboundDeny(t *testing.T) {
	b := secondHost(t)
	h := Shared(t)
	h.Arm(t, 15*time.Minute)
	t.Cleanup(func() {
		_, _ = h.Try("ingrest firewall reset; docker rm -f ob-a ob-b ob-c; docker network rm ob-net")
		h.waitAPI(t, time.Minute)
		_, _ = b.Try("docker rm -f ob-target")
	})
	b.Run(t, fmt.Sprintf("docker run -d --name ob-target --network host %s httpd -f -p %d", testImage, outboundPeerPort))
	b.waitPort(t, outboundPeerPort, true)
	h.Run(t, "docker network create ob-net")
	for _, name := range []string{"ob-a", "ob-b"} {
		h.Run(t, fmt.Sprintf("docker run -d --name %s --network ob-net %s sleep 3600", name, testImage))
	}
	h.Run(t, fmt.Sprintf("docker run -d --name ob-c %s httpd -f -p 80", testImage))
	peer := strings.TrimSpace(h.Run(t, `docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' ob-c`))
	h.wantReach(t, "ob-a", b.IP, outboundPeerPort, true)
	h.wantReach(t, "ob-a", peer, 80, false)

	t.Log("cut off a container: internet goes, a neighbour stays")
	h.Run(t, "docker exec -d ob-b httpd -f -p 8080")
	h.applyFirewall(t, outboundConfig(deny("container", "ob-a", nil)))
	h.wantReach(t, "ob-a", b.IP, outboundPeerPort, false)
	h.wantReach(t, "ob-a", "ob-b", 8080, true)
	h.wantReach(t, "ob-b", b.IP, outboundPeerPort, true)

	t.Log("a recreated container is cut off again")
	h.Run(t, "docker rm -f ob-a")
	h.Run(t, fmt.Sprintf("docker run -d --name ob-a --network ob-net %s sleep 3600", testImage))
	h.wantReach(t, "ob-a", b.IP, outboundPeerPort, false)

	t.Log("a network by port, stopped by a reject")
	h.applyFirewall(t, outboundConfig(deny("network", "ob-net", map[string]any{"protocol": "tcp", "ports": fmt.Sprint(outboundPeerPort), "action": "reject"})))
	h.wantReach(t, "ob-b", b.IP, outboundPeerPort, false)
	h.wantReach(t, "ob-c", b.IP, outboundPeerPort, true)

	t.Log("every workload by destination")
	h.applyFirewall(t, outboundConfig(deny("all", "", map[string]any{"destinations": []string{b.IP}})))
	h.wantReach(t, "ob-b", b.IP, outboundPeerPort, false)
	h.wantReach(t, "ob-c", b.IP, outboundPeerPort, false)

	t.Log("the host by destination, in spite of switches being off")
	if out := h.Run(t, fmt.Sprintf("nc -z -w 3 %s %d && echo reached", b.IP, outboundPeerPort)); !strings.Contains(out, "reached") {
		t.Fatalf("host: %s", out)
	}
	h.applyFirewall(t, outboundConfig(deny("host", "", map[string]any{"destinations": []string{b.IP}})))
	if out, _ := h.Try(fmt.Sprintf("nc -z -w 3 %s %d && echo reached", b.IP, outboundPeerPort)); strings.Contains(out, "reached") {
		t.Fatal("host rule did not apply")
	}
	h.wantReach(t, "ob-c", b.IP, outboundPeerPort, true)

	t.Log("a rule that cuts the server off is refused")
	gw := strings.TrimSpace(h.Run(t, "awk '/^nameserver/{print $2; exit}' /etc/resolv.conf"))
	status, body, err := h.Request("PUT", "/firewall?dry_run=true", outboundConfig(deny("host", "", map[string]any{"destinations": []string{gw}})))
	if err != nil || status != 422 {
		t.Fatalf("resolver rule: %d %s %v", status, body, err)
	}

	t.Log("firewall off lifts every rule")
	off := outboundConfig(deny("container", "ob-c", nil))
	off["enabled"] = false
	h.applyFirewall(t, off)
	h.wantReach(t, "ob-c", b.IP, outboundPeerPort, true)
}
