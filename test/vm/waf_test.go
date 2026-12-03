//go:build vm

package vm

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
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
	var created struct {
		Site struct {
			ID string `json:"id"`
		} `json:"site"`
	}
	h.API(t, "POST", "/sites", map[string]any{
		"name": "waf",
		"type": "static",
		"spec": map[string]any{
			"domains":    []string{"waf.test.lan"},
			"root":       "public",
			"auth_users": []map[string]string{{"name": "vm", "password": "waf-vm-pass"}},
			"access": map[string]any{
				"rules":   []map[string]string{{"action": "allow", "source": "127.0.0.1"}, {"action": "deny", "source": "all"}},
				"auth":    true,
				"satisfy": "any",
			},
		},
	}, &created)
	h.dropSiteLater(t, "waf")
	id := created.Site.ID
	h.WriteFile(t, "/srv/sites/waf/public/index.html", "waf-ok\n")

	profile := func(body map[string]any) {
		t.Helper()
		h.API(t, "PUT", "/shield/waf/sites/"+id, body, nil)
	}
	t.Cleanup(func() { profile(map[string]any{"exclusions": []any{}}) })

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
	profile(map[string]any{"profile": map[string]any{"mode": "block", "paranoia": 1, "inbound": 5, "outbound": 4}, "exclusions": []any{}})
	settle("403")

	want("plain page", curl("http://127.0.0.1/"), "200")
	want("sql injection", curl("'http://127.0.0.1/?id=1%27%20OR%201=1--'"), "403")
	want("path traversal", curl("'http://127.0.0.1/?f=../../etc/passwd'"), "403")
	want("form body", curl("--data-urlencode 'q=<script>alert(1)</script>' http://127.0.0.1/"), "403")
	want("text upload", upload(`filename="ok.txt"`), "405")
	want("php upload", upload(`filename="shell.php"`), "403")
	want("php upload behind filename*", upload(`filename="ok.txt"; filename*=UTF-8''shell.php`), "403")
	if t.Failed() {
		return
	}

	profile(map[string]any{"profile": map[string]any{"mode": "detect", "paranoia": 1, "inbound": 5, "outbound": 4}, "exclusions": []any{}})
	settle("200")

	profile(map[string]any{"exclusions": []any{}})
	settle("200")
	want("page after the profile is gone", curl("http://127.0.0.1/"), "200")
	h.Run(t, "ingrest doctor")
}
