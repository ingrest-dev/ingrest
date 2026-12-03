//go:build vm

package vm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	xuiURL      = "https://github.com/MHSanaei/3x-ui/releases/download/v3.11.0/x-ui-linux-amd64.tar.gz"
	xuiSHA256   = "0ddfa4702f595442e2962acd81addc768fdacaa4ff2672c971a0463dae744916"
	xuiImage    = "ghcr.io/mhsanaei/3x-ui:v3.11.0"
	xuiPassword = "vm-xui-password-1"
	xuiClient   = "0199f0a0-0000-7000-8000-00000000a001"
	xuiPort     = 2053
	xuiBase     = "/xsecret/"
	xuiDomain   = "xhttp.test.lan"
	xuiSocket   = "/run/ingrest/upstreams/xhttp.sock"
	xuiTCPPath  = "/xtcp"
	xuiSockPath = "/xsock"
	xuiTCPPort  = 10001
	xuiPayload  = 5 << 20
	xuiCompose  = `services:
  xui:
    image: ` + xuiImage + `
    container_name: xui
    network_mode: host
    restart: unless-stopped
    extra_hosts:
      - tunnel.test.lan:127.0.0.1
    volumes:
      - /srv/xui/db:/etc/x-ui
      - /run/ingrest/upstreams:/run/ingrest/upstreams
`
	xuiAllowPrivate = `import json, sqlite3, sys
c = json.load(open(sys.argv[1]))
c["inbounds"] = [i for i in c["inbounds"] if i.get("tag") == "api"]
c["routing"]["rules"] = [r for r in c["routing"]["rules"] if "ip" not in r]
c["outbounds"][0]["settings"]["finalRules"] = [{"action": "allow"}]
db = sqlite3.connect(sys.argv[2])
db.execute("delete from settings where key = 'xrayTemplateConfig'")
db.execute("insert into settings(key, value) values('xrayTemplateConfig', ?)", (json.dumps(c),))
db.commit()
`
	xuiUnit = `[Unit]
Description=x-ui
After=network.target

[Service]
WorkingDirectory=/usr/local/x-ui
ExecStart=/usr/local/x-ui/x-ui
Restart=always

[Install]
WantedBy=multi-user.target
`
)

func (h *Host) xuiAPI(t *testing.T, token, path string, body any) {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	h.WriteFile(t, "/root/xui-body.json", string(data))
	url := fmt.Sprintf("http://127.0.0.1:%d%s%s", xuiPort, xuiBase, path)
	out := h.Run(t, "curl -fsS -H 'Authorization: Bearer "+token+"' -H 'Content-Type: application/json' -d @/root/xui-body.json "+url)
	var res struct {
		Success bool   `json:"success"`
		Msg     string `json:"msg"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil || !res.Success {
		t.Fatalf("%s: %s", path, out)
	}
}

func xuiInbound(remark, listen string, port int, path, mode string) map[string]any {
	settings, _ := json.Marshal(map[string]any{
		"clients":    []map[string]any{{"id": xuiClient, "email": remark + "@vm", "enable": true}},
		"decryption": "none",
	})
	stream, _ := json.Marshal(map[string]any{
		"network":       "xhttp",
		"security":      "none",
		"xhttpSettings": map[string]any{"path": path, "mode": mode},
	})
	return map[string]any{
		"remark": remark, "enable": true, "listen": listen, "port": port, "protocol": "vless",
		"settings": string(settings), "streamSettings": string(stream), "sniffing": "{}",
	}
}

func (h *Host) xuiSite(t *testing.T) string {
	t.Helper()
	var created struct {
		Certificate struct {
			ID string `json:"id"`
		} `json:"certificate"`
	}
	h.API(t, "POST", "/certificates", map[string]any{"name": "xhttp", "source": "selfsigned", "spec": map[string]any{"domains": []string{xuiDomain}}}, &created)
	cert := created.Certificate
	t.Cleanup(func() {
		if status, data, err := h.Request("DELETE", "/certificates/"+cert.ID, nil); err != nil || status >= 300 {
			t.Logf("delete certificate: %d %v %s", status, err, data)
		}
	})
	var site struct {
		Site struct {
			ID string `json:"id"`
		} `json:"site"`
	}
	h.API(t, "POST", "/sites", map[string]any{
		"name": "xhttp",
		"type": "proxy",
		"spec": map[string]any{
			"domains": []string{xuiDomain},
			"tls":     map[string]any{"certificate": cert.ID, "keep_http": true},
			"proxy":   map[string]any{},
			"upstreams": []map[string]any{
				{"name": "ui", "servers": []map[string]any{{"address": fmt.Sprintf("127.0.0.1:%d", xuiPort)}}},
				{"name": "tcp", "servers": []map[string]any{{"address": fmt.Sprintf("127.0.0.1:%d", xuiTCPPort)}}},
			},
			"locations": []map[string]any{
				{"path": strings.TrimSuffix(xuiBase, "/"), "action": "proxy", "upstream": "ui"},
				{
					"path": xuiTCPPath, "action": "proxy", "upstream": "tcp",
					"no_buffering": true, "no_request_buffering": true, "read_timeout": 3600, "send_timeout": 3600, "max_body_size": "0",
				},
			},
			"raw": "location " + xuiSockPath + " {\n    grpc_pass grpc://unix:" + xuiSocket + ";\n    grpc_read_timeout 3600s;\n    grpc_send_timeout 3600s;\n    client_max_body_size 0;\n}\n",
		},
	}, &site)
	h.dropSiteLater(t, "xhttp")
	return site.Site.ID
}

func (h *Host) xuiTarget(t *testing.T) string {
	t.Helper()
	h.Run(t, "grep -q tunnel.test.lan /etc/hosts || echo '127.0.0.1 tunnel.test.lan' >> /etc/hosts")
	h.API(t, "POST", "/sites", map[string]any{
		"name": "tunnel",
		"type": "static",
		"spec": map[string]any{"domains": []string{"tunnel.test.lan"}, "root": "public"},
	}, nil)
	h.dropSiteLater(t, "tunnel")
	h.Run(t, fmt.Sprintf("mkdir -p /srv/sites/tunnel/public && head -c %d /dev/urandom > /srv/sites/tunnel/public/big.bin && chmod 644 /srv/sites/tunnel/public/big.bin", xuiPayload))
	return strings.Fields(h.Run(t, "sha256sum /srv/sites/tunnel/public/big.bin"))[0]
}

func xrayBinary(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", ".vmtest", "xray"))
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "x-ui", "bin", "xray-linux-amd64")
	if _, err := os.Stat(binary); err == nil {
		return binary
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("curl -fsSL -o x-ui.tar.gz %s && echo '%s  x-ui.tar.gz' | sha256sum -c - && tar xzf x-ui.tar.gz x-ui/bin/xray-linux-amd64", xuiURL, xuiSHA256)
	cmd := exec.CommandContext(context.Background(), "sh", "-c", script)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fetch xray: %v\n%s", err, out)
	}
	return binary
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func (h *Host) certPin(t *testing.T) string {
	t.Helper()
	dialer := &tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true, ServerName: xuiDomain}}
	conn, err := dialer.DialContext(context.Background(), "tcp", net.JoinHostPort(h.IP, "443"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	return fmt.Sprintf("%x", sha256.Sum256(conn.(*tls.Conn).ConnectionState().PeerCertificates[0].Raw))
}

func (h *Host) xrayClient(t *testing.T, path, mode string) int {
	t.Helper()
	return h.xrayOutbound(t, path, 443, "", map[string]any{
		"network":       "xhttp",
		"security":      "tls",
		"tlsSettings":   map[string]any{"serverName": xuiDomain, "alpn": []string{"h2"}, "pinnedPeerCertSha256": h.certPin(t)},
		"xhttpSettings": map[string]any{"path": path, "mode": mode},
	})
}

func (h *Host) xrayOutbound(t *testing.T, path string, target int, flow string, stream map[string]any) int {
	t.Helper()
	port := freePort(t)
	user := map[string]any{"id": xuiClient, "encryption": "none"}
	if flow != "" {
		user["flow"] = flow
	}
	config, err := json.Marshal(map[string]any{
		"log":      map[string]any{"loglevel": "warning"},
		"inbounds": []map[string]any{{"listen": "127.0.0.1", "port": port, "protocol": "socks", "settings": map[string]any{"udp": false}}},
		"outbounds": []map[string]any{{
			"protocol":       "vless",
			"settings":       map[string]any{"vnext": []map[string]any{{"address": h.IP, "port": target, "users": []map[string]any{user}}}},
			"streamSettings": stream,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "client.json")
	if err := os.WriteFile(file, config, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var logs bytes.Buffer
	cmd := exec.CommandContext(ctx, xrayBinary(t), "run", "-c", file)
	cmd.Stdout, cmd.Stderr = &logs, &logs
	cmd.Env = []string{"XRAY_LOCATION_ASSET=" + t.TempDir()}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("xray client %s:\n%s", path, logs.String())
		}
	})
	end := time.Now().Add(10 * time.Second)
	for time.Now().Before(end) {
		if c, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			c.Close()
			return port
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("xray client did not start:\n%s", logs.String())
	return 0
}

func wantTunnel(t *testing.T, port int, sum string, extra ...string) {
	t.Helper()
	args := append([]string{"-fsS", "--max-time", "120", "-o", "-", "-x", fmt.Sprintf("socks5h://127.0.0.1:%d", port)}, extra...)
	args = append(args, "http://tunnel.test.lan/big.bin")
	out, err := exec.CommandContext(context.Background(), "curl", args...).Output()
	if err != nil {
		t.Fatalf("download through the tunnel: %v", err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(out)); got != sum || len(out) != xuiPayload {
		t.Fatalf("tunnel payload: %d bytes, sum %s, want %s", len(out), got, sum)
	}
}

func settleTunnel(t *testing.T, port int) {
	t.Helper()
	end := time.Now().Add(time.Minute)
	for {
		err := exec.CommandContext(context.Background(), "curl", "-fsS", "--max-time", "10", "-r", "0-1023", "-o", "/dev/null",
			"-x", fmt.Sprintf("socks5h://127.0.0.1:%d", port), "http://tunnel.test.lan/big.bin").Run()
		if err == nil {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("tunnel is down after the reboot: %v", err)
		}
		time.Sleep(time.Second)
	}
}

func (h *Host) wantPanelPage(t *testing.T) {
	t.Helper()
	res := h.Outside(t, "https://"+xuiDomain+xuiBase)
	if res.Status >= 400 || !strings.Contains(res.Body, "<") {
		t.Fatalf("x-ui page through the site: %d", res.Status)
	}
	if res := h.Outside(t, "https://"+xuiDomain+"/"); res.Status == http.StatusOK && strings.Contains(strings.ToLower(res.Body), "x-ui") {
		t.Fatal("x-ui answers outside the secret path")
	}
}

func (h *Host) xuiTraffic(t *testing.T) {
	sum := h.xuiTarget(t)
	site := h.xuiSite(t)
	h.wantPanelPage(t)
	tcp := h.xrayClient(t, xuiTCPPath, "packet-up")
	sock := h.xrayClient(t, xuiSockPath, "stream-up")
	wantTunnel(t, tcp, sum)
	wantTunnel(t, sock, sum)
	reality, plain, kcp := h.streamTraffic(t, h.xuiKeys, sum)
	all := func() {
		t.Helper()
		for _, port := range []int{tcp, sock, reality, plain, kcp} {
			wantTunnel(t, port, sum)
		}
	}
	mode := h.Run(t, "stat -c '%a %G' "+xuiSocket)
	t.Logf("socket: %s", strings.TrimSpace(mode))

	if h.xuiSlowStream {
		wantTunnel(t, tcp, sum, "--limit-rate", "70k")
	}
	h.wantPort(t, xuiPort, false)
	h.wantPort(t, xuiTCPPort, false)

	h.Arm(t, 5*time.Minute)
	h.API(t, "PUT", "/firewall", firewallConfig(), nil)
	t.Cleanup(func() { _, _ = h.Try("ingrest firewall reset"); h.waitAPI(t, time.Minute) })
	h.API(t, "POST", "/firewall/confirm", nil, nil)
	all()
	h.wantPort(t, xuiPort, false)
	h.wantPort(t, 2096, false)

	h.API(t, "PUT", "/shield/sites/"+site, map[string]string{"mode": "on"}, nil)
	all()

	h.Reboot(t)
	end := time.Now().Add(2 * time.Minute)
	for time.Now().Before(end) {
		if res, err := h.TryOutside("https://" + xuiDomain + xuiBase); err == nil && res.Status < 400 {
			break
		}
		time.Sleep(2 * time.Second)
	}
	h.wantPanelPage(t)
	h.Run(t, "grep -q tunnel.test.lan /etc/hosts || echo '127.0.0.1 tunnel.test.lan' >> /etc/hosts")
	settleTunnel(t, tcp)
	settleTunnel(t, sock)
	all()
	h.Run(t, "ingrest doctor")
}

type xuiInstall struct {
	binary string
	xray   string
	config string
	db     string
	stop   string
	start  string
}

func (h *Host) xuiConfigure(t *testing.T, x xuiInstall) {
	t.Helper()
	h.Run(t, fmt.Sprintf("%s setting -username vm -password %s -port %d -webBasePath %s -listenIP 127.0.0.1", x.binary, xuiPassword, xuiPort, xuiBase))
	h.Run(t, x.start)
	end := time.Now().Add(30 * time.Second)
	for {
		if _, err := h.Try(fmt.Sprintf("curl -fsS -o /dev/null http://127.0.0.1:%d%s", xuiPort, xuiBase)); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("x-ui did not start")
		}
		time.Sleep(time.Second)
	}
	lines := strings.Fields(h.Run(t, x.binary+" setting -getApiToken"))
	token := lines[len(lines)-1]
	h.xuiAPI(t, token, "panel/api/inbounds/add", xuiInbound("tcp", "127.0.0.1", xuiTCPPort, xuiTCPPath, "packet-up"))
	h.xuiAPI(t, token, "panel/api/inbounds/add", xuiInbound("sock", xuiSocket+",0660", 0, xuiSockPath, "stream-up"))
	keys := h.realityKeys(t, x.xray)
	h.xuiKeys = keys
	h.xuiAPI(t, token, "panel/api/inbounds/add", realityInbound(keys))
	h.xuiAPI(t, token, "panel/api/inbounds/add", kcpInbound())
	waitSocket := "for i in $(seq 30); do test -S " + xuiSocket + " && exit 0; sleep 1; done; exit 1"
	h.Run(t, waitSocket)
	h.WriteFile(t, "/root/xui-private.py", xuiAllowPrivate)
	h.Run(t, fmt.Sprintf("%s > /root/xui-config.json && %s && python3 /root/xui-private.py /root/xui-config.json %s && %s", x.config, x.stop, x.db, x.start))
	h.Run(t, waitSocket)
}

func TestXUIHost(t *testing.T) {
	h := Shared(t)
	h.xuiSlowStream = true
	t.Cleanup(func() { h.xuiSlowStream = false })
	h.Run(t, "mkdir -p /etc/x-ui && tar xzf /root/cache/x-ui.tar.gz -C /usr/local")
	h.WriteFile(t, "/etc/systemd/system/x-ui.service", xuiUnit)
	t.Cleanup(func() {
		_, _ = h.Try("systemctl disable --now x-ui; rm -rf /usr/local/x-ui /etc/x-ui " + xuiSocket + " /etc/systemd/system/x-ui.service; sed -i /tunnel.test.lan/d /etc/hosts")
	})
	h.Run(t, "systemctl daemon-reload")
	h.xuiConfigure(t, xuiInstall{
		binary: "cd /usr/local/x-ui && ./x-ui",
		xray:   "/usr/local/x-ui/bin/xray-linux-amd64",
		config: "cat /usr/local/x-ui/bin/config.json",
		db:     "/etc/x-ui/x-ui.db",
		stop:   "systemctl stop x-ui",
		start:  "systemctl enable --now x-ui",
	})
	h.xuiTraffic(t)
}

func TestXUIContainer(t *testing.T) {
	h := Shared(t)
	var created struct {
		JobID string `json:"job_id"`
		Stack struct {
			ID string `json:"id"`
		} `json:"stack"`
	}
	h.Run(t, "mkdir -p /srv/xui/db")
	h.API(t, "POST", "/stacks", map[string]any{"name": "xui", "deploy": false, "compose": xuiCompose, "env": ""}, &created)
	t.Cleanup(func() {
		h.Job(t, "DELETE", "/stacks/"+created.Stack.ID+"?purge=true", nil)
		_, _ = h.Try("rm -rf /srv/xui " + xuiSocket + "; sed -i /tunnel.test.lan/d /etc/hosts")
	})
	run := "docker run --rm --entrypoint /app/x-ui -v /srv/xui/db:/etc/x-ui " + xuiImage
	h.xuiConfigure(t, xuiInstall{
		binary: run,
		xray:   "docker exec xui /app/bin/xray-linux-amd64",
		config: "docker exec xui cat /app/bin/config.json",
		db:     "/srv/xui/db/x-ui.db",
		stop:   "docker stop xui",
		start:  "docker compose -f /srv/stacks/xui/compose.yml up -d && docker start xui",
	})
	h.xuiTraffic(t)
}
