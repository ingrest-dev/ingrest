//go:build vm

package vm

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	forwardPort  = 18095
	forwardBack  = 18090
	forwardLocal = 18096
	forwardInner = 18097
)

func forwardConfig(enabled bool, list ...map[string]any) map[string]any {
	c := firewallConfig()
	c["enabled"] = enabled
	c["forwards"] = list
	return c
}

func remoteTo(addr string) map[string]any {
	return map[string]any{"protocol": "tcp", "port": forwardPort, "target_addr": addr, "target_port": forwardBack}
}

func localTo() map[string]any {
	return map[string]any{"protocol": "tcp", "port": forwardLocal, "target_port": forwardInner}
}

func (h *Host) applyFirewall(t *testing.T, cfg map[string]any) {
	t.Helper()
	h.API(t, "PUT", "/firewall", cfg, nil)
	h.API(t, "POST", "/firewall/confirm", nil, nil)
}

const (
	meshName = "wgvm"
	meshBase = "10.77.0."
)

func (h *Host) meshLink(t *testing.T, peer, last string) {
	t.Helper()
	h.Run(t, "ip link add "+meshName+" type vxlan id 77 remote "+peer+" dstport 4789 && ip addr add "+meshBase+last+"/24 dev "+meshName+" && ip link set "+meshName+" up")
	t.Cleanup(func() { _, _ = h.Try("ip link del " + meshName) })
}

func (h *Host) waitPort(t *testing.T, port int, open bool) {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		if h.portOpen(port) == open {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("port %d: want open=%v", port, open)
}

func (h *Host) forwardGone(t *testing.T) {
	t.Helper()
	out := h.Run(t, "nft list tables; iptables -S DOCKER-USER; ls /etc/systemd/system/ingrest-forward.service /etc/sysctl.d/60-ingrest-forward.conf 2>&1 || true")
	for _, left := range []string{"ingrest-forward ", "ingrest-forward-", "No such file"} {
		has := strings.Contains(out, left)
		if has != (left == "No such file") {
			t.Fatalf("forward leftovers around %q:\n%s", left, out)
		}
	}
}

func TestPortForward(t *testing.T) {
	b := secondHost(t)
	h := Shared(t)
	h.Arm(t, 20*time.Minute)
	t.Cleanup(func() {
		_, _ = h.Try("systemctl enable --now ingrest; ingrest firewall reset; docker rm -f fwd-inner fwd-pub; ip link del " + meshName)
		h.waitAPI(t, time.Minute)
		if status, _, err := h.Request("PUT", "/firewall", forwardConfig(false)); err == nil && status < 300 {
			_, _, _ = h.Request("POST", "/firewall/confirm", nil)
		}
		_, _ = b.Try("docker rm -f fwd-target; ip link del " + meshName)
	})
	b.Run(t, fmt.Sprintf("docker run -d --name fwd-target --network host %s httpd -f -p %d", testImage, forwardBack))
	h.Run(t, fmt.Sprintf("docker run -d --restart=always --name fwd-inner --network host %s httpd -f -p %d", testImage, forwardInner))
	h.Run(t, "docker run -d --restart=always --name fwd-pub -p 18098:80 "+testImage+" httpd -f -p 80")
	b.waitPort(t, forwardBack, true)

	t.Log("remote and local target behind a drop policy")
	h.applyFirewall(t, forwardConfig(true, remoteTo(b.IP), localTo()))
	h.waitPort(t, forwardPort, true)
	h.waitPort(t, forwardLocal, true)
	h.wantPort(t, forwardInner, false)
	if got := h.Run(t, "sysctl -n net.ipv4.ip_forward"); strings.TrimSpace(got) != "1" {
		t.Fatalf("ip_forward: %s", got)
	}
	if out := h.Run(t, "iptables -S DOCKER-USER"); !strings.Contains(out, "ingrest-forward-tcp-18095") {
		t.Fatalf("no Docker rule:\n%s", out)
	}

	t.Log("a user rule still limits the forward")
	limited := forwardConfig(true, remoteTo(b.IP), localTo())
	limited["rules"] = []map[string]any{{"protocol": "tcp", "ports": fmt.Sprint(forwardPort), "action": "drop"}}
	h.applyFirewall(t, limited)
	h.waitPort(t, forwardPort, false)

	t.Log("Docker restart keeps it")
	h.applyFirewall(t, forwardConfig(true, remoteTo(b.IP), localTo()))
	h.waitPort(t, forwardPort, true)
	h.Run(t, "systemctl restart docker")
	h.waitPort(t, forwardPort, true)

	t.Log("firewall off keeps it")
	h.applyFirewall(t, forwardConfig(false, remoteTo(b.IP), localTo()))
	h.waitPort(t, forwardPort, true)
	h.waitPort(t, forwardLocal, true)

	t.Log("removed outside the panel, the guard restores it")
	h.Run(t, "nft delete table inet ingrest-forward; iptables -F DOCKER-USER")
	h.wantPort(t, forwardPort, false)
	h.waitPort(t, forwardPort, true)

	t.Log("reboot with the panel off")
	h.Run(t, "systemctl disable ingrest")
	h.stopTunnel()
	_, _ = h.Try("systemctl reboot")
	h.closeControl()
	time.Sleep(5 * time.Second)
	h.waitSSH(t, 3*time.Minute)
	h.waitPort(t, forwardPort, true)
	h.waitPort(t, forwardLocal, true)
	if out := h.Run(t, "systemctl is-active ingrest || true"); strings.TrimSpace(out) == "active" {
		t.Fatal("the panel must stay off for this check")
	}
	h.Run(t, "systemctl enable --now ingrest")
	h.openTunnel(t)
	h.waitAPI(t, time.Minute)

	t.Log("into the private network")
	h.meshLink(t, b.IP, "1")
	b.meshLink(t, h.IP, "2")
	mesh := forwardConfig(true, remoteTo(meshBase+"2"), localTo())
	mesh["rules"] = []map[string]any{{"protocol": "udp", "ports": "4789", "action": "accept"}}
	h.applyFirewall(t, mesh)
	h.waitPort(t, forwardPort, true)

	t.Log("revert brings the previous target back")
	moved := forwardConfig(true, localTo())
	moved["rules"] = mesh["rules"]
	h.API(t, "PUT", "/firewall", moved, nil)
	h.waitPort(t, forwardPort, false)
	h.API(t, "POST", "/firewall/revert", nil, nil)
	h.waitPort(t, forwardPort, true)

	t.Log("refused changes")
	for name, f := range map[string]map[string]any{
		"published port": {"protocol": "tcp", "port": 18098, "target_port": 1},
		"ssh port":       {"protocol": "tcp", "port": 22, "target_addr": b.IP, "target_port": 22},
		"loopback":       {"protocol": "tcp", "port": 18099, "target_addr": "127.0.0.1", "target_port": 80},
	} {
		status, body, err := h.Request("PUT", "/firewall?dry_run=true", forwardConfig(true, f))
		if err != nil || status != http.StatusUnprocessableEntity {
			t.Fatalf("%s: %d %s %v", name, status, body, err)
		}
	}

	t.Log("removal leaves nothing")
	h.applyFirewall(t, forwardConfig(false))
	h.waitPort(t, forwardPort, false)
	h.forwardGone(t)

	t.Log("no Docker chains")
	h.Run(t, "systemctl stop docker docker.socket; iptables -P FORWARD ACCEPT; iptables -F FORWARD; iptables -F DOCKER-USER; iptables -X DOCKER-USER")
	t.Cleanup(func() { _, _ = h.Try("systemctl start docker") })
	h.applyFirewall(t, forwardConfig(false, remoteTo(b.IP)))
	h.waitPort(t, forwardPort, true)
	h.applyFirewall(t, forwardConfig(false))
	h.Run(t, "systemctl start docker")
}

const forwardV6Port = 18094

func (h *Host) httpReach(t *testing.T, how, url string) {
	t.Helper()
	cmd := fmt.Sprintf("wget -T 5 -O /dev/null %s 2>&1 | grep -q 404", url)
	if how == "container" {
		cmd = fmt.Sprintf("docker run --rm %s sh -c '%s'", testImage, cmd)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		out, err := h.Try(cmd)
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s does not reach %s: %v %s", how, url, err, out)
		}
		time.Sleep(2 * time.Second)
	}
}

func (h *Host) wantSysctl(t *testing.T, step, want string) {
	t.Helper()
	if got := strings.TrimSpace(h.Run(t, "sysctl -n net.ipv4.ip_forward")); got != want {
		t.Fatalf("%s: ip_forward %s, want %s", step, got, want)
	}
}

func TestPortForwardDockerNftables(t *testing.T) {
	b := secondHost(t)
	h := Shared(t)
	var major int
	if _, err := fmt.Sscanf(h.Run(t, "docker version --format '{{.Server.Version}}'"), "%d.", &major); err != nil || major < 29 {
		t.Skipf("Docker %d has no nftables firewall backend", major)
	}
	h.Arm(t, 20*time.Minute)
	h.Run(t, "cp -a /etc/docker/daemon.json /root/daemon.json.vmtest")
	t.Cleanup(func() {
		_, _ = h.Try("systemctl stop docker docker.socket; mv /root/daemon.json.vmtest /etc/docker/daemon.json; " +
			"nft delete table ip docker-bridges; nft delete table ip6 docker-bridges; " +
			"sysctl -w net.ipv6.conf.all.forwarding=0; ip -6 addr del fd77::1/64 dev eth0")
		if status, _, err := h.Request("PUT", "/firewall", forwardConfig(false)); err == nil && status < 300 {
			_, _, _ = h.Request("POST", "/firewall/confirm", nil)
		}
		_, _ = h.Try("systemctl start docker")
		_, _ = b.Try("docker rm -f fwd-target; ip -6 addr del fd77::2/64 dev eth0")
	})
	b.Run(t, "ip -6 addr add fd77::2/64 dev eth0 nodad")
	b.Run(t, fmt.Sprintf("docker rm -f fwd-target >/dev/null 2>&1; docker run -d --name fwd-target --network host %s httpd -f -p %d", testImage, forwardBack))
	b.waitPort(t, forwardBack, true)
	target := fmt.Sprintf("http://%s:%d/", b.IP, forwardBack)
	v6 := map[string]any{"protocol": "tcp", "port": forwardV6Port, "target_addr": "fd77::2", "target_port": forwardBack}
	sysctlFile := "/etc/sysctl.d/60-ingrest-forward.conf"
	dockerWorks := func(step string) {
		t.Helper()
		state := ""
		for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(time.Second) {
			state = strings.TrimSpace(h.Run(t, "systemctl is-active docker || true"))
			if state != "activating" || time.Now().After(deadline) {
				break
			}
		}
		if state != "active" {
			t.Fatalf("%s: docker %s", step, state)
		}
		h.wantSysctl(t, step, "1")
		h.httpReach(t, "container", target)
	}

	t.Log("a forward under the iptables backend records ip_forward off")
	h.Run(t, "sysctl -w net.ipv4.ip_forward=0")
	h.applyFirewall(t, forwardConfig(true, remoteTo(b.IP)))
	h.waitPort(t, forwardPort, true)
	h.wantSysctl(t, "iptables backend", "1")
	if out := h.Run(t, "head -1 "+sysctlFile); strings.TrimSpace(out) != "# previous 0" {
		t.Fatalf("saved value: %s", out)
	}

	t.Log("the owner moves Docker to nftables and reboots")
	h.Run(t, "systemctl stop docker docker.socket && "+
		`jq '. + {"firewall-backend": "nftables"}' /root/daemon.json.vmtest > /etc/docker/daemon.json && systemctl start docker`)
	h.Reboot(t)
	h.Run(t, "nft list table ip docker-bridges >/dev/null")
	if out, err := h.Try("iptables -S DOCKER-USER"); err == nil {
		t.Fatalf("iptables chains survived the reboot:\n%s", out)
	}
	dockerWorks("nftables backend")
	h.Run(t, "ip -6 addr add fd77::1/64 dev eth0 nodad && sysctl -w net.ipv6.conf.all.forwarding=1")

	t.Log("IPv4 and IPv6 forwards")
	h.applyFirewall(t, forwardConfig(true, remoteTo(b.IP), v6))
	h.waitPort(t, forwardPort, true)
	b.httpReach(t, "host", fmt.Sprintf("http://[fd77::1]:%d/", forwardV6Port))
	h.httpReach(t, "container", target)

	t.Log("removing the last forward keeps ip_forward for Docker, also across a reboot")
	h.applyFirewall(t, forwardConfig(true))
	h.waitPort(t, forwardPort, false)
	dockerWorks("forwards removed")
	if _, err := h.Try("test -s " + sysctlFile); err != nil {
		t.Fatal("the panel dropped the only persistent ip_forward=1 while Docker needs it")
	}
	h.Reboot(t)
	dockerWorks("reboot without forwards")

	t.Log("a forward again survives a reboot, then removed")
	h.applyFirewall(t, forwardConfig(true, remoteTo(b.IP)))
	h.waitPort(t, forwardPort, true)
	h.Reboot(t)
	h.waitPort(t, forwardPort, true)
	dockerWorks("reboot with a forward")
	h.applyFirewall(t, forwardConfig(true))
	h.waitPort(t, forwardPort, false)
	dockerWorks("removed again")
}
