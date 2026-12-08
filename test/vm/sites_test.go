//go:build vm

package vm

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	pebbleTar        = "/root/cache/pebble.tar.gz"
	challtestTar     = "/root/cache/challtest.tar.gz"
	pebbleURL        = "https://github.com/letsencrypt/pebble/releases/download/v2.10.1/pebble-linux-amd64.tar.gz"
	pebbleSHA256     = "4f2fcb5bca8c85c9cf73ad140fccfc0d2be40bd81ab99879c79b7b8a0b4f70ed"
	challtestURL     = "https://github.com/letsencrypt/pebble/releases/download/v2.10.1/pebble-challtestsrv-linux-amd64.tar.gz"
	challtestSHA256  = "e93a5aa25ecdf3af2f9fbb2de32b0173e64a2eae81002a4ccfe35fa6f4f60b92"
	pebbleConfigJSON = `{"pebble":{"listenAddress":"127.0.0.1:14000","managementListenAddress":"127.0.0.1:15000",
"certificate":"/opt/pebble/cert.pem","privateKey":"/opt/pebble/key.pem","httpPort":80,"tlsPort":443}}`
	pebbleSetup = `set -e
mkdir -p /opt/pebble && cd /opt/pebble
tar xzf ` + pebbleTar + ` --strip-components=3 -C /opt/pebble
tar xzf ` + challtestTar + ` --strip-components=3 -C /opt/pebble
chmod 755 /opt/pebble /opt/pebble/pebble /opt/pebble/pebble-challtestsrv
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 2 -subj /CN=vm-ca -keyout ca.key -out ca.pem 2>/dev/null
openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj /CN=localhost -keyout key.pem -out cert.csr 2>/dev/null
printf 'subjectAltName=DNS:localhost,IP:127.0.0.1\n' > san.cnf
openssl x509 -req -in cert.csr -CA ca.pem -CAkey ca.key -CAcreateserial -days 2 -extfile san.cnf -out cert.pem 2>/dev/null
systemd-run --unit=vm-challtest /opt/pebble/pebble-challtestsrv -defaultIPv4 127.0.0.1 -defaultIPv6 '' -http01 '' -https01 '' -tlsalpn01 '' -doh '' -dnsserver 127.0.0.1:8053 -management 127.0.0.1:8055
systemd-run --unit=vm-pebble --setenv=PEBBLE_VA_NOSLEEP=1 --setenv=PEBBLE_WFE_NONCEREJECT=0 /opt/pebble/pebble -config /opt/pebble/pebble.json -dnsserver 127.0.0.1:8053
for i in $(seq 30); do curl -fsSk -o /dev/null https://localhost:14000/dir && exit 0; sleep 1; done
journalctl -u vm-pebble -n 20 --no-pager
exit 1
`
)

func (h *Host) peerCert(t *testing.T, domain string) (issuer, fingerprint string) {
	t.Helper()
	dialer := &tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true, ServerName: domain}}
	conn, err := dialer.DialContext(context.Background(), "tcp", net.JoinHostPort(h.IP, "443"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	leaf := conn.(*tls.Conn).ConnectionState().PeerCertificates[0]
	return leaf.Issuer.CommonName, fmt.Sprintf("%x", sha256.Sum256(leaf.Raw))
}

func (h *Host) untilCert(t *testing.T, domain string, ok func(issuer, fingerprint string) bool) {
	t.Helper()
	end := time.Now().Add(time.Minute)
	for {
		issuer, fingerprint := h.peerCert(t, domain)
		if ok(issuer, fingerprint) {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%s still serves %s %s", domain, issuer, fingerprint)
		}
		time.Sleep(time.Second)
	}
}

func TestACME(t *testing.T) {
	const domain = "acme.test.lan"
	h := Shared(t)
	h.WriteFile(t, "/opt/pebble/pebble.json", pebbleConfigJSON)
	h.Run(t, pebbleSetup)
	t.Cleanup(func() { _, _ = h.Try("systemctl stop vm-pebble vm-challtest; rm -rf /opt/pebble") })

	id := h.addSite(t, "acme", domain)
	h.Run(t, "mkdir -p /srv/sites/acme/public && echo acme-ok > /srv/sites/acme/public/index.html")
	h.API(t, "PUT", "/certificates/settings", map[string]any{"email": "vm@test.lan", "ca_roots": h.Run(t, "cat /opt/pebble/ca.pem"), "dns_servers": []string{}, "eab": []any{}}, nil)

	var created struct {
		Certificate struct {
			ID string `json:"id"`
		} `json:"certificate"`
		JobID string `json:"job_id"`
	}
	h.API(t, "POST", "/certificates", map[string]any{"name": "acme", "source": "acme", "spec": map[string]any{
		"domains": []string{domain}, "ca": "custom", "directory_url": "https://localhost:14000/dir", "challenge": "http",
	}}, &created)
	h.WaitJob(t, created.JobID)

	var site map[string]any
	h.API(t, "GET", "/sites/"+id, nil, &site)
	spec := site["spec"].(map[string]any)
	spec["tls"] = map[string]any{"certificate": created.Certificate.ID}
	h.API(t, "PUT", "/sites/"+id, map[string]any{"name": site["name"], "type": site["type"], "enabled": true, "spec": spec}, nil)

	var first string
	h.untilCert(t, domain, func(issuer, fingerprint string) bool {
		first = fingerprint
		return strings.Contains(issuer, "Pebble")
	})
	if res := h.Outside(t, "http://"+domain+"/"); res.Status != http.StatusMovedPermanently && res.Status != http.StatusPermanentRedirect {
		t.Fatalf("plain http: %d", res.Status)
	}
	if res := h.Outside(t, "https://"+domain+"/"); res.Status != http.StatusOK || !strings.Contains(res.Body, "acme-ok") {
		t.Fatalf("https: %d %s", res.Status, res.Body)
	}

	h.Job(t, "POST", "/certificates/"+created.Certificate.ID+"/renew", nil)
	h.untilCert(t, domain, func(_, fingerprint string) bool { return fingerprint != first })
	if res := h.Outside(t, "https://"+domain+"/"); res.Status != http.StatusOK {
		t.Fatalf("https after renewal: %d", res.Status)
	}
}

func (h *Host) siteConf(t *testing.T, id string) (conf, updated string, spec map[string]any) {
	t.Helper()
	var site struct {
		UpdatedAt string         `json:"updated_at"`
		Spec      map[string]any `json:"spec"`
	}
	h.API(t, "GET", "/sites/"+id, nil, &site)
	var config struct {
		Content string `json:"content"`
	}
	h.API(t, "GET", "/sites/"+id+"/config", nil, &config)
	return config.Content, site.UpdatedAt, site.Spec
}

func (h *Host) body(t *testing.T, url string) (int, string) {
	t.Helper()
	res := h.Outside(t, url)
	return res.Status, res.Body
}

func (h *Host) untilBody(t *testing.T, url string, status int, text string) {
	t.Helper()
	end := time.Now().Add(20 * time.Second)
	for {
		got, body := h.body(t, url)
		if got == status && strings.Contains(body, text) {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%s: %d %q, want %d %q", url, got, body, status, text)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (h *Host) want(t *testing.T, method, path string, body any, status int, code string) {
	t.Helper()
	got, data, err := h.Request(method, path, body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	if got != status {
		t.Fatalf("%s %s: %d, want %d\n%s", method, path, got, status, data)
	}
	if code != "" {
		var res struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(data, &res); err != nil || res.Code != code {
			t.Fatalf("%s %s: code %q, want %q\n%s", method, path, res.Code, code, data)
		}
	}
}

func TestSiteEdits(t *testing.T) {
	const (
		site = "http://edit.test.lan/"
		hand = "\n    location = /hand {\n        return 200 \"hand-ok\\n\";\n    }\n"
	)
	h := Shared(t)
	id := h.createSite(t, "edit", "static", map[string]any{"domains": []string{"edit.test.lan"}, "root": "public", "security_headers": []string{}})
	h.Run(t, "mkdir -p /srv/sites/edit/public && echo edit-ok > /srv/sites/edit/public/index.html")
	h.untilBody(t, site, http.StatusOK, "edit-ok")

	before, updated, _ := h.siteConf(t, id)
	var versions struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	h.API(t, "GET", "/config/versions?limit=1", nil, &versions)
	clean := versions.Items[0].ID

	at := strings.LastIndex(before, "}")
	edited := before[:at] + hand + before[at:]
	h.API(t, "PUT", "/sites/"+id+"/conf", map[string]any{"conf": edited, "base_updated_at": updated}, nil)
	h.untilBody(t, site+"hand", http.StatusOK, "hand-ok")

	h.want(t, "PUT", "/sites/"+id+"/conf", map[string]any{"conf": edited, "base_updated_at": updated}, http.StatusConflict, "")

	conf, updated, spec := h.siteConf(t, id)
	if !strings.Contains(conf, "location = /hand") {
		t.Fatalf("hand edit is not in the file:\n%s", conf)
	}
	h.want(t, "PUT", "/sites/"+id+"/conf", map[string]any{"conf": conf + "\nnot nginx", "base_updated_at": updated}, http.StatusUnprocessableEntity, "")
	h.untilBody(t, site+"hand", http.StatusOK, "hand-ok")

	spec["security_headers"] = []string{"nosniff"}
	put := map[string]any{"name": "edit", "type": "static", "enabled": true, "spec": spec, "base_updated_at": updated}
	h.API(t, "PUT", "/sites/"+id+"?dry_run=true", put, nil)
	if res := h.Outside(t, site); res.Header.Get("X-Content-Type-Options") != "" {
		t.Fatal("dry run changed the site")
	}
	h.API(t, "PUT", "/sites/"+id, put, nil)
	end := time.Now().Add(20 * time.Second)
	for h.Outside(t, site).Header.Get("X-Content-Type-Options") == "" {
		if time.Now().After(end) {
			t.Fatal("form change did not reach the site")
		}
		time.Sleep(200 * time.Millisecond)
	}
	h.untilBody(t, site+"hand", http.StatusOK, "hand-ok")
	spec["security_headers"] = []string{"nosniff", "frame"}
	h.want(t, "PUT", "/sites/"+id, put, http.StatusConflict, "")

	h.API(t, "POST", "/config/versions/"+clean+"/rollback?dry_run=true", nil, nil)
	h.untilBody(t, site+"hand", http.StatusOK, "hand-ok")
	h.API(t, "POST", "/config/versions/"+clean+"/rollback", nil, nil)
	h.untilBody(t, site+"hand", http.StatusNotFound, "")
	if res := h.Outside(t, site); res.Status != http.StatusOK || res.Header.Get("X-Content-Type-Options") != "" {
		t.Fatalf("after rollback: %d %v", res.Status, res.Header)
	}
	conf, _, _ = h.siteConf(t, id)
	if strings.Contains(conf, "location = /hand") {
		t.Fatalf("rollback left the hand edit:\n%s", conf)
	}
	h.Run(t, "ingrest doctor")
}
