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
	wafPort    = 19917
	wafBackend = `import http.server

class H(http.server.BaseHTTPRequestHandler):
    def answer(self):
        n = int(self.headers.get("Content-Length") or 0)
        self.rfile.read(n)
        self.send_response(200)
        self.send_header("Content-Type", "text/plain")
        self.end_headers()
        self.wfile.write(b"app-ok\n")
    do_GET = answer
    do_POST = answer
    def log_message(self, *args):
        pass

http.server.ThreadingHTTPServer(("127.0.0.1", %d), H).serve_forever()
`
)

func TestWAF(t *testing.T) {
	h := Shared(t)
	var web struct {
		Settings struct {
			Runtime string   `json:"runtime"`
			Modules []string `json:"modules"`
		} `json:"settings"`
	}
	h.API(t, "GET", "/webserver", nil, &web)
	if !slices.Contains(web.Settings.Modules, "modsecurity") {
		h.API(t, "PUT", "/webserver/settings", map[string]any{"runtime": web.Settings.Runtime, "modules": append(slices.Clone(web.Settings.Modules), "modsecurity")}, nil)
		t.Cleanup(func() { h.API(t, "PUT", "/webserver/settings", web.Settings, nil) })
	}
	h.WriteFile(t, "/root/waf-backend.py", fmt.Sprintf(wafBackend, wafPort))
	h.Run(t, "systemctl stop vm-waf 2>/dev/null; systemd-run --unit=vm-waf python3 /root/waf-backend.py")
	t.Cleanup(func() { _, _ = h.Try("systemctl stop vm-waf; rm -f /root/waf-backend.py") })
	local := map[string]any{
		"rules":   []map[string]string{{"action": "allow", "source": "127.0.0.1"}, {"action": "deny", "source": "all"}},
		"auth":    true,
		"satisfy": "any",
	}
	users := []map[string]string{{"name": "vm", "password": "waf-vm-pass"}}
	create := func(name string, spec map[string]any) string {
		t.Helper()
		var created struct {
			Site struct {
				ID string `json:"id"`
			} `json:"site"`
		}
		typ := "static"
		if _, ok := spec["proxy"]; ok {
			typ = "proxy"
		}
		spec["domains"], spec["auth_users"], spec["access"] = []string{name + ".test.lan"}, users, local
		h.API(t, "POST", "/sites", map[string]any{"name": name, "type": typ, "spec": spec}, &created)
		h.dropSiteLater(t, name)
		return created.Site.ID
	}
	id := create("waf", map[string]any{
		"upstreams": []map[string]any{{"name": "app", "servers": []map[string]string{{"address": fmt.Sprintf("127.0.0.1:%d", wafPort)}}}},
		"proxy":     map[string]any{"upstream": "app"},
	})
	files := create("waffiles", map[string]any{"root": "public"})
	h.WriteFile(t, "/srv/sites/waffiles/public/index.html", "files-ok\n")

	profile := func(site string, body map[string]any) {
		t.Helper()
		h.API(t, "PUT", "/shield/waf/sites/"+site, body, nil)
	}
	t.Cleanup(func() {
		profile(id, map[string]any{"exclusions": []any{}})
		profile(files, map[string]any{"exclusions": []any{}})
	})

	curl := func(args string) string {
		t.Helper()
		return strings.TrimSpace(h.Run(t, "curl -s -o /dev/null -w '%{http_code}' -H 'Host: waf.test.lan' "+args))
	}
	upload := func(disposition string) string {
		t.Helper()
		h.Run(t, fmt.Sprintf(`printf -- '--b\r\nContent-Disposition: form-data; name="f"; %%s\r\n\r\nx\r\n--b--\r\n' %q >/tmp/waf-upload`, disposition))
		return curl("-H 'Content-Type: multipart/form-data; boundary=b' --data-binary @/tmp/waf-upload http://127.0.0.1/")
	}
	xss := "'http://127.0.0.1/?q=%3Cscript%3Ealert(1)%3C%2Fscript%3E'"
	want := func(name, got, code string) {
		t.Helper()
		if got != code {
			t.Errorf("%s: %s, want %s", name, got, code)
		}
	}
	settle := func(code string) {
		t.Helper()
		end := time.Now().Add(30 * time.Second)
		for curl(xss) != code {
			if time.Now().After(end) {
				t.Fatalf("xss stays %s, want %s", curl(xss), code)
			}
			time.Sleep(time.Second)
		}
	}

	want("before the profile", curl(xss), "200")
	block := map[string]any{"profile": map[string]any{"mode": "block", "paranoia": 1, "inbound": 5, "outbound": 4}, "exclusions": []any{}}
	profile(files, block)
	profile(id, block)
	settle("403")

	want("plain page", curl("http://127.0.0.1/"), "200")
	want("sql injection", curl("'http://127.0.0.1/?id=1%27%20OR%201=1--'"), "403")
	want("path traversal", curl("'http://127.0.0.1/?f=../../etc/passwd'"), "403")
	want("form body", curl("--data-urlencode 'q=<script>alert(1)</script>' http://127.0.0.1/"), "403")
	want("text upload", upload(`filename="ok.txt"`), "200")
	want("php upload", upload(`filename="shell.php"`), "403")
	want("php upload behind filename*", upload(`filename="ok.txt"; filename*=UTF-8''shell.php`), "403")
	fileGet := func(path string) string {
		t.Helper()
		return strings.Join(strings.Fields(h.Run(t, "curl -s -w ' %{http_code}' -H 'Host: waffiles.test.lan' '"+path+"'")), " ")
	}
	want("file from disk skips the WAF", fileGet("http://127.0.0.1/index.html?q=%3Cscript%3Ealert(1)%3C%2Fscript%3E"), "files-ok 200")
	want("folder index from disk skips the WAF", fileGet("http://127.0.0.1/?id=1%27%20OR%201=1--"), "files-ok 200")
	if t.Failed() {
		return
	}

	profile(id, map[string]any{"profile": map[string]any{"mode": "detect", "paranoia": 1, "inbound": 5, "outbound": 4}, "exclusions": []any{}})
	settle("200")

	profile(id, map[string]any{"exclusions": []any{}})
	settle("200")
	want("page after the profile is gone", curl("http://127.0.0.1/"), "200")
	h.Run(t, "ingrest doctor")
}
