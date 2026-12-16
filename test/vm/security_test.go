//go:build vm

package vm

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func (h *Host) Arm(t *testing.T, delay time.Duration) {
	t.Helper()
	h.armTimer(t, delay)
	t.Cleanup(func() { _, _ = h.Try("systemctl stop vmtest-watchdog.timer") })
}

func (h *Host) armTimer(t *testing.T, delay time.Duration) {
	t.Helper()
	h.Run(t, fmt.Sprintf("systemd-run --unit=vmtest-watchdog --on-active=%ds sh -c 'ingrest firewall reset; nft delete table inet vmlock; true'", int(delay.Seconds())))
}

func (h *Host) runnerIP(t *testing.T) string {
	t.Helper()
	return strings.Fields(h.Run(t, "echo $SSH_CLIENT"))[0]
}

func (h *Host) unallow(t *testing.T, ip string) {
	t.Helper()
	h.waitAPI(t, time.Minute)
	var list struct {
		Items []struct {
			ID   string `json:"id"`
			CIDR string `json:"cidr"`
		} `json:"items"`
	}
	h.API(t, "GET", "/firewall/sets/allowlist/entries", nil, &list)
	for _, e := range list.Items {
		if strings.TrimSuffix(e.CIDR, "/32") == ip {
			h.API(t, "DELETE", "/firewall/sets/allowlist/entries/"+e.ID, nil, nil)
		}
	}
}

func (h *Host) portOpen(port int) bool {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(h.IP, fmt.Sprint(port)))
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func (h *Host) wantPort(t *testing.T, port int, open bool) {
	t.Helper()
	if got := h.portOpen(port); got != open {
		t.Fatalf("port %d: open=%v, want %v", port, got, open)
	}
}

func TestWatchdog(t *testing.T) {
	h := Shared(t)
	h.Arm(t, 30*time.Second)
	_, _ = h.Try("nft add table inet vmlock; nft 'add chain inet vmlock in { type filter hook input priority -10; }'; nft add rule inet vmlock in tcp dport 22 drop")
	h.stopTunnel()
	h.closeControl()
	if _, err := h.Try("true"); err == nil {
		t.Fatal("ssh was not closed")
	}
	h.waitSSH(t, 2*time.Minute)
	h.openTunnel(t)
	h.waitAPI(t, time.Minute)
}

func firewallConfig(rules ...map[string]any) map[string]any {
	if rules == nil {
		rules = []map[string]any{}
	}
	return map[string]any{"enabled": true, "policy": "drop", "allow_ping": true, "ssh_rate": 0, "containers": true, "rules": rules}
}

func TestFirewall(t *testing.T) {
	const hostPort, published = 18080, 18081
	h := Shared(t)
	h.Arm(t, 15*time.Minute)
	t.Cleanup(func() {
		_, _ = h.Try("ingrest firewall reset; docker rm -f fw-host fw-pub")
		h.waitAPI(t, time.Minute)
	})
	h.Run(t, "docker run -d --name fw-host --network host "+testImage+" httpd -f -p 18080")
	h.Run(t, "docker run -d --name fw-pub -p 18081:80 "+testImage+" httpd -f -p 80")
	h.wantPort(t, hostPort, true)
	h.wantPort(t, published, true)

	h.API(t, "PUT", "/firewall", firewallConfig(), nil)
	h.wantPort(t, hostPort, false)
	h.wantPort(t, published, false)
	h.wantPort(t, 80, true)
	h.Run(t, "true")

	time.Sleep(8 * time.Second)
	h.wantPort(t, hostPort, true)
	var state struct {
		Active bool `json:"active"`
		Config struct {
			Enabled bool `json:"enabled"`
		} `json:"config"`
	}
	h.API(t, "GET", "/firewall", nil, &state)
	if state.Active || state.Config.Enabled {
		t.Fatalf("unconfirmed change was not reverted: %+v", state)
	}

	h.API(t, "PUT", "/firewall", firewallConfig(map[string]any{"protocol": "tcp", "action": "accept", "ports": fmt.Sprint(hostPort)}), nil)
	h.API(t, "POST", "/firewall/confirm", nil, nil)
	time.Sleep(8 * time.Second)
	h.wantPort(t, hostPort, true)
	h.wantPort(t, published, false)
	h.Run(t, "true")

	h.Reboot(t)
	h.waitPort(t, 80, true)
	h.wantPort(t, published, false)

	h.Run(t, "ingrest firewall reset")
	h.waitAPI(t, time.Minute)
	h.API(t, "GET", "/firewall", nil, &state)
	if state.Active {
		t.Fatalf("reset left the firewall on: %+v", state)
	}
}

func TestShield(t *testing.T) {
	const site = "http://shield.test.lan/"
	h := Shared(t)
	id := h.addSite(t, "shield", "shield.test.lan")
	h.WriteFile(t, "/srv/sites/shield/public/index.html", "shield-ok\n")

	status := func(path string) int {
		t.Helper()
		return h.Outside(t, site+path).Status
	}
	want := func(path string, code int) {
		t.Helper()
		end := time.Now().Add(15 * time.Second)
		for {
			got := status(path)
			if got == code {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("%s: %d, want %d", path, got, code)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	mode := func(m string) {
		t.Helper()
		h.API(t, "PUT", "/shield/sites/"+id, map[string]string{"mode": m}, nil)
	}

	var rule struct {
		Rule struct {
			ID string `json:"id"`
		} `json:"rule"`
	}
	var raw json.RawMessage
	h.API(t, "POST", "/shield/rules", map[string]any{
		"name": "vm", "action": "block",
		"conditions": []map[string]any{{"field": "path", "op": "starts", "values": []string{"/zz-blocked"}}},
	}, &raw)
	if err := json.Unmarshal(raw, &rule); err != nil || rule.Rule.ID == "" {
		t.Fatalf("rule: %v %s", err, raw)
	}

	t.Cleanup(func() {
		h.API(t, "DELETE", "/shield/rules/"+rule.Rule.ID, nil, nil)
	})

	mode("on")
	want("zz-blocked", http.StatusForbidden)
	want("", http.StatusOK)

	mode("log")
	want("zz-blocked", http.StatusNotFound)

	mode("on")
	want("zz-blocked", http.StatusForbidden)
	h.API(t, "PUT", "/shield/rules/"+rule.Rule.ID+"/enabled", map[string]bool{"enabled": false}, nil)
	want("zz-blocked", http.StatusNotFound)
	h.API(t, "PUT", "/shield/rules/"+rule.Rule.ID+"/enabled", map[string]bool{"enabled": true}, nil)
	want("zz-blocked", http.StatusForbidden)

	mode("challenge")
	res := h.Outside(t, site)
	if strings.Contains(res.Body, "shield-ok") {
		t.Fatalf("challenge mode served the page: %d", res.Status)
	}
	h.WriteFile(t, "/srv/sites/shield/public/manifest.webmanifest", `{"name":"shield-manifest"}`)
	fetch := func(method, path string, headers ...string) int {
		t.Helper()
		cmd := "curl -s -o /dev/null -w '%{http_code}' -m 5 -X " + method + " -H 'Host: shield.test.lan' -H 'X-Ingrest-Scan: 1'"
		for _, hd := range headers {
			cmd += " -H '" + hd + "'"
		}
		code, _ := strconv.Atoi(strings.TrimSpace(h.Run(t, cmd+" http://127.0.0.1"+path)))
		return code
	}
	for _, c := range []struct {
		method, path string
		headers      []string
		want         int
	}{
		{"GET", "/manifest.webmanifest", []string{"Sec-Fetch-Dest: manifest"}, http.StatusOK},
		{"GET", "/manifest.webmanifest", nil, http.StatusForbidden},
		{"GET", "/manifest.webmanifest", []string{"Sec-Fetch-Dest: document"}, http.StatusForbidden},
		{"POST", "/manifest.webmanifest", []string{"Sec-Fetch-Dest: manifest"}, http.StatusForbidden},
		{"GET", "/index.html", []string{"Sec-Fetch-Dest: manifest"}, http.StatusForbidden},
		{"GET", "/missing.webmanifest", []string{"Sec-Fetch-Dest: manifest"}, http.StatusForbidden},
		{"GET", "/index.html/manifest.json", []string{"Sec-Fetch-Dest: manifest"}, http.StatusForbidden},
	} {
		if got := fetch(c.method, c.path, c.headers...); got != c.want {
			t.Fatalf("%s %s %v: %d, want %d", c.method, c.path, c.headers, got, c.want)
		}
	}

	mode("off")
	want("zz-blocked", http.StatusNotFound)
	want("", http.StatusOK)
	h.Run(t, "ingrest doctor")
}

func TestHiddenFiles(t *testing.T) {
	const site = "http://hidden.test.lan"
	const root = "/srv/sites/hidden/public"
	h := Shared(t)
	id := h.addSite(t, "hidden", "hidden.test.lan")
	served := []string{"/index.html", "/robots.txt", "/manifest.json", "/_next/x.js", "/.well-known/security.txt", "/env.js", "/README.md", "/sub/page.txt"}
	hidden := []string{"/.env", "/sub/.env", "/env.local", "/CLAUDE.md", "/a/composer.lock", "/db.sql.gz", "/.well-known/.x", "/.git/config", "/error.log"}
	for _, p := range append(served, hidden...) {
		h.WriteFile(t, root+p, "file "+p+"\n")
	}
	h.WriteFile(t, root+"/same.txt", "same-owner\n")
	h.Run(t, "ln -sfn "+root+"/same.txt "+root+"/same-link.txt && ln -sfn /opt/ingrest/edge/logs/access.log "+root+"/log-link.txt && chown -h nobody "+root+"/log-link.txt")

	var saved map[string]any
	h.API(t, "GET", "/webserver/files", nil, &saved)
	files := func(body map[string]any) {
		t.Helper()
		h.API(t, "PUT", "/webserver/files", body, nil)
	}
	t.Cleanup(func() {
		files(map[string]any{"hidden": saved["hidden"], "symlinks": saved["symlinks"]})
	})
	want := func(path string, code int) {
		t.Helper()
		end := time.Now().Add(15 * time.Second)
		for {
			got := h.Outside(t, site+path).Status
			if got == code {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("%s: %d, want %d", path, got, code)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	spec := func(hidden map[string]any) {
		t.Helper()
		var s map[string]any
		h.API(t, "GET", "/sites/"+id, nil, &s)
		sp := s["spec"].(map[string]any)
		sp["hidden"] = hidden
		h.API(t, "PUT", "/sites/"+id, map[string]any{"name": s["name"], "type": s["type"], "enabled": true, "spec": sp}, nil)
	}

	files(map[string]any{"hidden": map[string]any{}, "symlinks": "owner"})
	for _, p := range served {
		want(p, http.StatusOK)
	}
	for _, p := range append(hidden, "/.ENV", "/%2eenv", "/.env;x", "/sub/%2Eenv") {
		want(p, http.StatusNotFound)
	}
	want("/same-link.txt", http.StatusOK)
	if res := h.Outside(t, site+"/log-link.txt"); res.Status == http.StatusOK {
		t.Fatalf("owner mode served a link to the edge log: %.80s", res.Body)
	}

	spec(map[string]any{"allow": []string{"env.local", "*.log"}})
	want("/env.local", http.StatusOK)
	want("/error.log", http.StatusOK)
	want("/.env", http.StatusNotFound)

	spec(map[string]any{"off": true})
	want("/.env", http.StatusOK)
	want("/CLAUDE.md", http.StatusOK)
	spec(nil)
	want("/.env", http.StatusNotFound)

	files(map[string]any{"hidden": map[string]any{"groups": map[string]bool{"agents": false, "docs": true}, "extra": []string{"/sub/"}}, "symlinks": "strict"})
	want("/CLAUDE.md", http.StatusOK)
	want("/README.md", http.StatusNotFound)
	want("/sub/page.txt", http.StatusNotFound)
	want("/same-link.txt", http.StatusNotFound)

	files(map[string]any{"hidden": map[string]any{"off": true}, "symlinks": "off"})
	want("/.git/config", http.StatusOK)
	want("/same-link.txt", http.StatusOK)
	h.Run(t, "ingrest doctor")
}
