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
	phpFrontPort  = 19903
	phpFrontIndex = `<?php echo "front ", $_SERVER["REQUEST_URI"], " via ", $_SERVER["SCRIPT_NAME"];`
)

func (h *Host) waitPage(t *testing.T, host, target string, want int, body string) string {
	t.Helper()
	end := time.Now().Add(90 * time.Second)
	for {
		status, got, err := rawGet(t.Context(), h.IP, host, target)
		if err == nil && status == want && strings.Contains(got, body) {
			return got
		}
		if time.Now().After(end) {
			t.Fatalf("%s%s: %d %v %.200s, want %d with %q", host, target, status, err, got, want, body)
		}
		time.Sleep(time.Second)
	}
}

func TestPHPFrontController(t *testing.T) {
	h := Shared(t)
	const dir, domain = "/srv/sites/pf/public", "pf.test.lan"
	h.Run(t, "rm -rf /srv/sites/pf && mkdir -p "+dir+"/css "+dir+"/uploads "+dir+"/admin")
	t.Cleanup(func() { _, _ = h.Try("docker rm -f pf-fpm; rm -rf /srv/sites/pf") })
	h.WriteFile(t, dir+"/index.php", phpFrontIndex)
	h.WriteFile(t, dir+"/admin/index.php", `<?php echo "admin-index";`)
	h.WriteFile(t, dir+"/uploads/x.php", `<?php echo "upload-ran";`)
	h.WriteFile(t, dir+"/css/app.css", "css-ok")
	h.Run(t, "chmod -R a+rX /srv/sites/pf")
	h.Run(t, fmt.Sprintf("docker rm -f pf-fpm >/dev/null 2>&1; docker run -d --name pf-fpm -p 127.0.0.1:%d:9000 -v %s:/var/www/html:ro %s >/dev/null", phpFrontPort, dir, fpmImage))

	id := h.createSite(t, "pf", "static", map[string]any{
		"domains":   []string{domain},
		"static":    map[string]any{"front_controller": true},
		"upstreams": []map[string]any{{"name": "php", "servers": []map[string]any{{"address": fmt.Sprintf("127.0.0.1:%d", phpFrontPort)}}}},
		"locations": []map[string]any{
			{"path": `\.php$`, "match": "regex", "action": "fastcgi", "upstream": "php", "script_root": "/var/www/html"},
			{"path": "/members/", "action": "inherit"},
			{"path": "/staff", "action": "inherit", "access": map[string]any{"rules": []map[string]any{{"action": "deny", "source": "all"}}}},
		},
	})
	h.API(t, "PUT", "/shield/sites/"+id, map[string]any{"mode": "off"}, nil)

	h.waitPage(t, domain, "/", http.StatusOK, "front / via /index.php")
	for target, want := range map[string]string{
		"/users/5?x=1":     "front /users/5?x=1 via /index.php",
		"/index.php/foo":   "front /index.php/foo via /index.php",
		"/members/profile": "front /members/profile via /index.php",
		"/css/app.css":     "css-ok",
		"/admin/":          "admin-index",
	} {
		h.waitPage(t, domain, target, http.StatusOK, want)
	}
	for _, target := range []string{"/uploads/x.php", "/nope.php"} {
		if body := h.waitPage(t, domain, target, http.StatusNotFound, ""); strings.Contains(body, "upload-ran") {
			t.Fatalf("%s ran PHP from an upload folder", target)
		}
	}
	for target, status := range map[string]int{"/staff/list": http.StatusForbidden, "/index.php/staff/list": http.StatusForbidden, "/index.phpstaff": http.StatusNotFound} {
		h.waitPage(t, domain, target, status, "")
	}
	h.waitPage(t, domain, "/uploads/x.php/y", http.StatusOK, "front /uploads/x.php/y via /index.php")

	h.API(t, "PATCH", "/sites/"+id, map[string]any{"spec": map[string]any{"static": map[string]any{"front_controller": false}}}, nil)
	h.waitPage(t, domain, "/users/5", http.StatusNotFound, "")
	h.waitPage(t, domain, "/css/app.css", http.StatusOK, "css-ok")
	h.API(t, "PATCH", "/sites/"+id, map[string]any{"spec": map[string]any{"static": map[string]any{"front_controller": true}}}, nil)
	h.waitPage(t, domain, "/users/6", http.StatusOK, "front /users/6 via /index.php")
}
