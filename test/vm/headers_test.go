//go:build vm

package vm

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	headersPort    = 19911
	headersBackend = `import http.server

class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Type", "text/plain")
        if self.path.startswith("/accel"):
            self.send_header("X-Accel-Redirect", "/protected/file.txt")
        if self.path.startswith("/own") or self.path.startswith("/accel"):
            self.send_header("Referrer-Policy", "no-referrer")
            self.send_header("X-Frame-Options", "DENY")
            self.send_header("X-Content-Type-Options", "nosniff")
        self.end_headers()
        self.wfile.write(b"backend " + self.path.encode())

    def log_message(self, *args):
        pass

http.server.ThreadingHTTPServer(("127.0.0.1", %d), H).serve_forever()
`
)

var defaultSecurityHeaders = map[string]string{
	"x-content-type-options": "nosniff",
	"x-frame-options":        "SAMEORIGIN",
	"referrer-policy":        "strict-origin-when-cross-origin",
}

func (h *Host) responseHeaders(t *testing.T, host, target string) (int, map[string][]string) {
	t.Helper()
	out := h.Run(t, fmt.Sprintf("curl -sS -o /dev/null -D - -H 'Host: %s' 'http://127.0.0.1%s'", host, target))
	lines := strings.Split(strings.ReplaceAll(out, "\r", ""), "\n")
	var status int
	if _, err := fmt.Sscanf(lines[0], "HTTP/1.1 %d", &status); err != nil {
		t.Fatalf("%s%s: %q", host, target, out)
	}
	hs := map[string][]string{}
	for _, l := range lines[1:] {
		if name, value, ok := strings.Cut(l, ":"); ok {
			k := strings.ToLower(strings.TrimSpace(name))
			hs[k] = append(hs[k], strings.TrimSpace(value))
		}
	}
	return status, hs
}

func (h *Host) createSite(t *testing.T, name string, typ string, spec map[string]any) string {
	t.Helper()
	var created struct {
		Site struct {
			ID string `json:"id"`
		} `json:"site"`
	}
	h.API(t, "POST", "/sites", map[string]any{"name": name, "type": typ, "spec": spec}, &created)
	h.dropSiteLater(t, name)
	return created.Site.ID
}

func TestSecurityHeaders(t *testing.T) {
	h := Shared(t)
	h.WriteFile(t, "/root/headers-backend.py", fmt.Sprintf(headersBackend, headersPort))
	h.Run(t, "systemctl stop vm-headers 2>/dev/null; systemd-run --unit=vm-headers python3 /root/headers-backend.py")
	t.Cleanup(func() { _, _ = h.Try("systemctl stop vm-headers; rm -f /root/headers-backend.py") })

	h.Run(t, "mkdir -p /srv/sites/sh-static/public && echo static-ok > /srv/sites/sh-static/public/index.html")
	t.Cleanup(func() { _, _ = h.Try("rm -rf /srv/sites/sh-static") })
	h.createSite(t, "sh-static", "static", map[string]any{"domains": []string{"sh-static.test.lan"}, "static": map[string]any{}})
	upstream := []map[string]any{{"name": "app", "servers": []map[string]any{{"address": fmt.Sprintf("127.0.0.1:%d", headersPort)}}}}
	h.createSite(t, "sh-proxy", "proxy", map[string]any{
		"domains": []string{"sh-proxy.test.lan"}, "upstreams": upstream, "proxy": map[string]any{"upstream": "app"},
		"cache": map[string]any{"ttl": 60, "status_header": true},
	})
	h.createSite(t, "sh-none", "proxy", map[string]any{
		"domains": []string{"sh-none.test.lan"}, "upstreams": upstream, "proxy": map[string]any{"upstream": "app"}, "security_headers": []string{},
	})
	h.Run(t, "mkdir -p /srv/sites/sh-accel/files/protected && echo accel-ok > /srv/sites/sh-accel/files/protected/file.txt")
	t.Cleanup(func() { _, _ = h.Try("rm -rf /srv/sites/sh-accel") })
	h.createSite(t, "sh-accel", "proxy", map[string]any{
		"domains": []string{"sh-accel.test.lan"}, "upstreams": upstream, "proxy": map[string]any{"upstream": "app"}, "root": "files",
		"raw": "location /protected/ {\n    internal;\n    root /srv/sites/sh-accel/files;\n}",
	})
	h.waitBody(t, "sh-accel.test.lan", "/accel", "accel-ok")
	h.waitBody(t, "sh-static.test.lan", "/", "static-ok")
	h.waitBody(t, "sh-proxy.test.lan", "/bare", "backend")

	expect := func(host, target string, want map[string]string) map[string][]string {
		t.Helper()
		_, hs := h.responseHeaders(t, host, target)
		for name, value := range want {
			got := hs[name]
			if value == "" {
				if len(got) > 0 {
					t.Errorf("%s%s: %s %q, want none", host, target, name, got)
				}
				continue
			}
			if !slices.Equal(got, []string{value}) {
				t.Errorf("%s%s: %s %q, want one %q", host, target, name, got, value)
			}
		}
		return hs
	}

	expect("sh-static.test.lan", "/", defaultSecurityHeaders)
	expect("sh-static.test.lan", "/missing", defaultSecurityHeaders)
	expect("sh-proxy.test.lan", "/bare", defaultSecurityHeaders)
	own := map[string]string{"x-content-type-options": "nosniff", "x-frame-options": "DENY", "referrer-policy": "no-referrer"}
	for i := range 3 {
		hs := expect("sh-proxy.test.lan", "/own", own)
		if i > 0 && !slices.Equal(hs["x-cache-status"], []string{"HIT"}) {
			t.Errorf("/own request %d: cache %q, want HIT", i, hs["x-cache-status"])
		}
		time.Sleep(200 * time.Millisecond)
	}
	expect("sh-accel.test.lan", "/accel", defaultSecurityHeaders)
	expect("sh-none.test.lan", "/bare", map[string]string{"x-content-type-options": "", "x-frame-options": "", "referrer-policy": ""})
}
