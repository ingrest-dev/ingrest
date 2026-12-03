//go:build vm

package vm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

const (
	realitySNI       = "www.cloudflare.com"
	realityShortID   = "a1b2c3d4"
	realityPort      = 10002
	realityPlainPort = 8444
	kcpPort          = 10003
	kcpPublicPort    = 8443
)

type realityKeys struct {
	private string
	public  string
}

func (h *Host) realityKeys(t *testing.T, xray string) realityKeys {
	t.Helper()
	out := h.Run(t, xray+" x25519")
	private := regexp.MustCompile(`(?i)private\s*key:\s*(\S+)`).FindStringSubmatch(out)
	public := regexp.MustCompile(`(?i)password[^:]*:\s*(\S+)`).FindStringSubmatch(out)
	if private == nil || public == nil {
		t.Fatalf("x25519 output: %s", out)
	}
	return realityKeys{private: private[1], public: public[1]}
}

func realityInbound(keys realityKeys) map[string]any {
	settings, _ := json.Marshal(map[string]any{
		"clients":    []map[string]any{{"id": xuiClient, "email": "reality@vm", "enable": true, "flow": "xtls-rprx-vision"}},
		"decryption": "none",
	})
	stream, _ := json.Marshal(map[string]any{
		"network":  "tcp",
		"security": "reality",
		"realitySettings": map[string]any{
			"show": false, "target": realitySNI + ":443", "xver": 0, "serverNames": []string{realitySNI},
			"privateKey": keys.private, "shortIds": []string{realityShortID},
		},
	})
	return map[string]any{
		"remark": "reality", "enable": true, "listen": "127.0.0.1", "port": realityPort, "protocol": "vless",
		"settings": string(settings), "streamSettings": string(stream), "sniffing": "{}",
	}
}

func kcpInbound() map[string]any {
	settings, _ := json.Marshal(map[string]any{
		"clients":    []map[string]any{{"id": xuiClient, "email": "kcp@vm", "enable": true}},
		"decryption": "none",
	})
	stream, _ := json.Marshal(map[string]any{"network": "kcp", "security": "none", "kcpSettings": map[string]any{"mtu": 1350, "tti": 20}})
	return map[string]any{
		"remark": "kcp", "enable": true, "listen": "127.0.0.1", "port": kcpPort, "protocol": "vless",
		"settings": string(settings), "streamSettings": string(stream), "sniffing": "{}",
	}
}

func (h *Host) streamSite(t *testing.T, name string, target int, stream map[string]any, domains []string) {
	t.Helper()
	spec := map[string]any{
		"stream":    stream,
		"upstreams": []map[string]any{{"name": "app", "servers": []map[string]any{{"address": fmt.Sprintf("127.0.0.1:%d", target)}}}},
	}
	if len(domains) > 0 {
		spec["domains"] = domains
	}
	stream["upstream"] = "app"
	h.API(t, "POST", "/sites", map[string]any{"name": name, "type": "stream", "spec": spec}, nil)
	h.dropSiteLater(t, name)
}

func (h *Host) streamTraffic(t *testing.T, keys realityKeys, sum string) (reality, plain, kcp int) {
	t.Helper()
	h.streamSite(t, "reality", realityPort, map[string]any{"passthrough": true}, []string{realitySNI})
	h.streamSite(t, "realitytcp", realityPort, map[string]any{"port": realityPlainPort, "protocol": "tcp"}, nil)
	h.streamSite(t, "kcp", kcpPort, map[string]any{"port": kcpPublicPort, "protocol": "udp"}, nil)

	clientStream := map[string]any{
		"network":  "tcp",
		"security": "reality",
		"realitySettings": map[string]any{
			"serverName": realitySNI, "fingerprint": "chrome", "password": keys.public, "shortId": realityShortID,
		},
	}
	reality = h.xrayOutbound(t, "reality", 443, "xtls-rprx-vision", clientStream)
	plain = h.xrayOutbound(t, "reality-tcp", realityPlainPort, "xtls-rprx-vision", clientStream)
	kcp = h.xrayOutbound(t, "kcp", kcpPublicPort, "", map[string]any{"network": "kcp", "security": "none"})
	wantTunnel(t, reality, sum)
	wantTunnel(t, plain, sum)
	wantTunnel(t, kcp, sum)

	if issuer, _ := h.peerCert(t, xuiDomain); issuer == "" {
		t.Fatal("no certificate on the https site next to passthrough")
	}
	if res := h.Outside(t, "https://"+xuiDomain+xuiBase); res.Status >= http.StatusBadRequest {
		t.Fatalf("https site next to passthrough: %d", res.Status)
	}
	if issuer, _ := h.peerCert(t, realitySNI); strings.Contains(issuer, "xhttp") {
		t.Fatalf("passthrough SNI is answered by the edge: %s", issuer)
	}
	return reality, plain, kcp
}
