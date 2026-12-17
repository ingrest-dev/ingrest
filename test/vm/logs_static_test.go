//go:build vm

package vm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/alerts"
)

func TestSkipStatic(t *testing.T) {
	h := Shared(t)
	name := fmt.Sprintf("ls%d", time.Now().Unix()%100000)
	domain := name + ".test.lan"
	dir := "/srv/sites/" + name + "/public"
	const accessLog = "/opt/ingrest/edge/logs/access.log"
	h.Run(t, "rm -rf /srv/sites/"+name+" && mkdir -p "+dir)
	t.Cleanup(func() { _, _ = h.Try("rm -rf /srv/sites/" + name) })
	for file, body := range map[string]string{
		"index.html": "ls-index", "app.css": "ls-css", "logo.png": "ls-png", ".hidden.css": "ls-hidden", "zz-ls-block.js": "ls-block",
	} {
		h.WriteFile(t, dir+"/"+file, body)
	}
	h.Run(t, "chmod -R a+rX /srv/sites/"+name)
	id := h.createSite(t, name, "static", map[string]any{"domains": []string{domain}})

	var raw json.RawMessage
	h.API(t, "POST", "/shield/rules", map[string]any{
		"name": "vm skip static", "action": "block",
		"conditions": []map[string]any{{"field": "path", "op": "starts", "values": []string{"/zz-ls-block"}}},
	}, &raw)
	var rule struct {
		Rule struct {
			ID string `json:"id"`
		} `json:"rule"`
	}
	if err := json.Unmarshal(raw, &rule); err != nil || rule.Rule.ID == "" {
		t.Fatalf("rule: %v %s", err, raw)
	}
	t.Cleanup(func() { h.API(t, "DELETE", "/shield/rules/"+rule.Rule.ID, nil, nil) })
	h.API(t, "PUT", "/shield/sites/"+id, map[string]string{"mode": "on"}, nil)
	h.waitPage(t, domain, "/index.html", http.StatusOK, "ls-index")

	setSkip := func(on bool) {
		t.Helper()
		logs := map[string]any{"skip_static": on}
		h.API(t, "PATCH", "/sites/"+id, map[string]any{"spec": map[string]any{"logs": logs}}, nil)
		want := "0"
		if on {
			want = "1"
		}
		end := time.Now().Add(60 * time.Second)
		for {
			out := h.Run(t, "grep -c 'if=$ingrest_log_static' /opt/ingrest/edge/conf/current/http.d/"+name+".conf || true")
			if strings.TrimSpace(out) == want {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("skip %v: site config has %q lines with the condition", on, out)
			}
			time.Sleep(time.Second)
		}
	}
	mark := strconv.FormatInt(time.Now().UnixNano(), 36)
	get := func(path string, want int, headers ...string) {
		t.Helper()
		cmd := fmt.Sprintf("curl -s -o /dev/null -m 5 -w '%%{http_code}' -H 'Host: %s'", domain)
		for _, hd := range headers {
			cmd += fmt.Sprintf(" -H '%s'", hd)
		}
		out := h.Run(t, cmd+" 'http://127.0.0.1"+path+"'")
		if got := strings.TrimSpace(out); got != strconv.Itoa(want) {
			t.Fatalf("%s: status %s, want %d", path, got, want)
		}
	}
	logged := func(m string) bool {
		return strings.TrimSpace(h.Run(t, fmt.Sprintf("grep -c 'm=%s' %s || true", m, accessLog))) != "0"
	}
	waitLogged := func(m string) {
		t.Helper()
		end := time.Now().Add(30 * time.Second)
		for !logged(m) {
			if time.Now().After(end) {
				t.Fatalf("%s never reached the access log", m)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	etag := ""
	for l := range strings.SplitSeq(h.Run(t, fmt.Sprintf("curl -s -D - -o /dev/null -m 5 -H 'Host: %s' http://127.0.0.1/app.css", domain)), "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok && strings.EqualFold(k, "etag") {
			etag = strings.TrimSpace(v)
		}
	}
	if etag == "" {
		t.Fatal("app.css has no ETag")
	}

	setSkip(true)
	skipped := map[string]func(){
		mark + "-css":   func() { get("/app.css?m="+mark+"-css", http.StatusOK) },
		mark + "-png":   func() { get("/logo.png?m="+mark+"-png", http.StatusOK) },
		mark + "-range": func() { get("/app.css?m="+mark+"-range", http.StatusPartialContent, "Range: bytes=0-1") },
		mark + "-304":   func() { get("/app.css?m="+mark+"-304", http.StatusNotModified, "If-None-Match: "+etag) },
	}
	for _, send := range skipped {
		send()
	}
	kept := []struct {
		m    string
		send func()
	}{
		{mark + "-404", func() { get("/missing.css?m="+mark+"-404", http.StatusNotFound) }},
		{mark + "-hidden", func() { get("/.hidden.css?m="+mark+"-hidden", http.StatusNotFound) }},
		{mark + "-block", func() { get("/zz-ls-block.js?m="+mark+"-block", http.StatusForbidden, "X-Ingrest-Scan: 1") }},
		{mark + "-html", func() { get("/index.html?m="+mark+"-html", http.StatusOK) }},
	}
	for _, k := range kept {
		k.send()
	}
	for _, k := range kept {
		waitLogged(k.m)
	}
	for m := range skipped {
		if logged(m) {
			t.Fatalf("%s was logged with skip_static on", m)
		}
	}

	lines := func() int {
		out := h.Run(t, fmt.Sprintf(`grep '"site":"%s"' %s | grep -vc '"user_agent":"%s"' || true`, name, accessLog, alerts.ProbeUA))
		n, _ := strconv.Atoi(strings.TrimSpace(out))
		return n
	}
	var a struct {
		Totals struct {
			Requests int64 `json:"requests"`
			S3xx     int64 `json:"s3xx"`
		} `json:"totals"`
	}
	end := time.Now().Add(3 * time.Minute)
	for {
		h.API(t, "GET", "/sites/"+id+"/analytics?range=24h", nil, &a)
		want := int64(lines() + len(skipped))
		if a.Totals.Requests == want && a.Totals.S3xx >= 1 {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("analytics %+v, want %d requests (logged plus skipped) and the 304", a.Totals, want)
		}
		time.Sleep(5 * time.Second)
	}

	setSkip(false)
	get("/app.css?m="+mark+"-after", http.StatusOK)
	waitLogged(mark + "-after")
}
