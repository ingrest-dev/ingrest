//go:build vm

package vm

import (
	"fmt"
	"strings"
	"testing"
)

const protectedPort = 19912

func TestProtectedPaths(t *testing.T) {
	h := Shared(t)
	h.WriteFile(t, "/root/protected-backend.py", fmt.Sprintf(headersBackend, protectedPort))
	h.Run(t, "systemctl stop vm-protected 2>/dev/null; systemd-run --unit=vm-protected python3 /root/protected-backend.py")
	t.Cleanup(func() { _, _ = h.Try("systemctl stop vm-protected; rm -f /root/protected-backend.py") })

	root := "/srv/sites/pp-static/public"
	h.Run(t, fmt.Sprintf("mkdir -p %[1]s/admin %[1]s/wp-admin && echo admin-file > %[1]s/admin/a.txt && echo wp-file > %[1]s/wp-admin/a.txt && echo wp-dat > %[1]s/wp-admin/x.dat && echo open-file > %[1]s/open.txt", root))
	t.Cleanup(func() { _, _ = h.Try("rm -rf /srv/sites/pp-static") })
	h.createSite(t, "pp-static", "static", map[string]any{
		"domains":    []string{"pp-static.test.lan"},
		"static":     map[string]any{},
		"auth_users": []map[string]string{{"name": "vm", "password": "pp-vm-pass"}},
		"upstreams":  []map[string]any{{"name": "app", "servers": []map[string]any{{"address": fmt.Sprintf("127.0.0.1:%d", protectedPort)}}}},
		"locations": []map[string]any{
			{"path": "/admin/", "action": "inherit", "access": map[string]any{"rules": []map[string]string{{"action": "deny", "source": "all"}}}},
			{"path": "/wp-admin/", "action": "inherit", "access": map[string]any{"auth": true}},
			{"path": `\.php$`, "match": "regex", "action": "proxy", "upstream": "app"},
		},
		"raw": "location ~* \\.txt$ {\n    add_header X-Raw 1 always;\n    try_files $uri =404;\n}\nlocation ~\\.dat$ {\n    add_header X-Raw 1 always;\n    try_files $uri =404;\n}\nlocation ~ \\.note$ {\n    add_header X-Raw 1 always;\n    return 200 \"a\n  b\nc\";\n}",
	})
	h.waitBody(t, "pp-static.test.lan", "/open.txt", "open-file")

	get := func(target, user string) (int, string, string) {
		t.Helper()
		auth := ""
		if user != "" {
			auth = "-u " + user
		}
		out := h.Run(t, fmt.Sprintf("curl -sS -o /root/pp-body -D /root/pp-head %s -w '%%{http_code}' -H 'Host: pp-static.test.lan' 'http://127.0.0.1%s'; echo; cat /root/pp-head; echo ---; cat /root/pp-body", auth, target))
		code, rest, _ := strings.Cut(out, "\n")
		head, body, _ := strings.Cut(rest, "---\n")
		var status int
		if _, err := fmt.Sscanf(code, "%d", &status); err != nil {
			t.Fatalf("%s: %q", target, out)
		}
		return status, strings.ToLower(head), strings.TrimSpace(body)
	}
	const user = "vm:pp-vm-pass"
	for _, tc := range []struct {
		target, user string
		status       int
		body         string
		raw          bool
	}{
		{"/admin/", "", 403, "", false},
		{"/admin/a.txt", "", 403, "", false},
		{"/admin/x.php", "", 403, "", false},
		{"/admin/x.php", user, 403, "", false},
		{"/wp-admin/x.php", "", 401, "", false},
		{"/wp-admin/a.txt", "", 401, "", false},
		{"/wp-admin/x.php", user, 200, "backend /wp-admin/x.php", false},
		{"/wp-admin/a.txt", user, 200, "wp-file", true},
		{"/wp-admin/x.dat", "", 401, "", false},
		{"/wp-admin/x.dat", user, 200, "wp-dat", true},
		{"/x.php", "", 200, "backend /x.php", false},
		{"/open.txt", "", 200, "open-file", true},
		{"/x.note", "", 200, "a\n  b\nc", true},
		{"/wp-admin/x.note", user, 200, "a\n  b\nc", true},
	} {
		status, head, body := get(tc.target, tc.user)
		if status != tc.status || tc.body != "" && body != tc.body {
			t.Errorf("%s (user %q): %d %q, want %d %q", tc.target, tc.user, status, body, tc.status, tc.body)
		}
		if status == 200 && strings.Contains(head, "x-raw: 1") != tc.raw {
			t.Errorf("%s: X-Raw %v, want %v", tc.target, !tc.raw, tc.raw)
		}
	}
}
