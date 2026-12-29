//go:build vm

package vm

import (
	"embed"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

//go:embed edgelua/*.sh
var edgeLua embed.FS

func TestEdgeLua(t *testing.T) {
	h := Shared(t)
	h.Run(t, "mkdir -p /root/edgelua")
	for _, name := range []string{"api.sh", "clean.sh", "fixtures.sh", "check.sh"} {
		data, err := edgeLua.ReadFile("edgelua/" + name)
		if err != nil {
			t.Fatal(err)
		}
		h.WriteFile(t, "/root/edgelua/"+name, string(data))
	}
	h.Run(t, "chmod 755 /root/edgelua/*.sh && docker pull -q "+testImage)
	t.Cleanup(func() { _, _ = h.Try("sh /root/edgelua/clean.sh; rm -rf /root/edgelua") })
	h.Run(t, "sh /root/edgelua/clean.sh")
	t.Log(h.Run(t, "sh /root/edgelua/fixtures.sh"))
	out, err := h.Try("bash /root/edgelua/check.sh 2>&1")
	t.Log(out)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`pass=(\d+) fail=(\d+)`).FindStringSubmatch(out)
	if m == nil || m[2] != "0" || m[1] != "44" {
		t.Fatalf("checks: %v", m)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "FAIL ") {
			t.Error(l)
		}
	}
}

func TestHealthCheckReadsOnlyTheStatus(t *testing.T) {
	h := Shared(t)
	const name = "health-stream"
	t.Cleanup(func() { _, _ = h.Try("docker rm -f " + name) })
	const answer = `read -r line; case "$line" in HEAD*) printf "HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: close\r\n\r\n";; *) exec tr "\000" a </dev/zero;; esac`
	h.Run(t, "docker rm -f "+name+" >/dev/null 2>&1; docker run -d --name "+name+" -p 127.0.0.1:18099:8080 "+testImage+
		" nc -lk -p 8080 -e sh -c '"+answer+"'")
	largest := func() int {
		worst := 0
		for _, f := range strings.Fields(h.Run(t, "ps -C nginx -o rss=")) {
			n, err := strconv.Atoi(f)
			if err != nil {
				t.Fatal(err)
			}
			worst = max(worst, n>>10)
		}
		return worst
	}
	before := largest()
	h.createSite(t, "health", "proxy", map[string]any{
		"domains": []string{"health.test.lan"},
		"proxy":   map[string]any{"upstream": "app"},
		"upstreams": []map[string]any{{
			"name": "app", "servers": []map[string]any{{"address": "127.0.0.1:18099"}},
			"health": map[string]any{"path": "/", "interval": 2, "timeout": 2, "fails": 1},
		}},
	})
	var seen []int
	for range 10 {
		time.Sleep(2 * time.Second)
		seen = append(seen, largest())
	}
	if grown := slices.Max(seen) - before; grown > 100 {
		t.Fatalf("a web server worker grew by %d MiB during health checks: %v", grown, seen)
	}
	h.Run(t, "grep -q 'health_app server 127.0.0.1:18099 failed health checks: not an HTTP response' /opt/ingrest/edge/logs/error.log")
}
