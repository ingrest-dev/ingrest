//go:build vm

package vm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/geoip/mmdbtest"
)

func (h *Host) putMMDB(t *testing.T, name string, data []byte) string {
	t.Helper()
	local := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(local, data, 0o600); err != nil {
		t.Fatal(err)
	}
	remote := "/root/" + name
	h.Put(t, local, remote)
	return remote
}

func TestGeoIPOwnDatabase(t *testing.T) {
	const visitor = "192.0.2.77"
	h := Shared(t)
	h.Run(t, "ip addr replace "+visitor+"/32 dev lo")
	t.Cleanup(func() { _, _ = h.Try("ip addr del " + visitor + "/32 dev lo; rm -f /root/geo-*.mmdb") })
	id := h.addSite(t, "geoown", "geoown.test.lan")
	h.Run(t, "mkdir -p /srv/sites/geoown/public && echo geo-ok > /srv/sites/geoown/public/index.html")

	status := func() string {
		t.Helper()
		return strings.TrimSpace(h.Run(t, fmt.Sprintf("curl -s -o /dev/null -w '%%{http_code}' --interface %s -H 'Host: geoown.test.lan' http://%s/", visitor, visitor)))
	}
	within := func(want string, limit time.Duration) {
		t.Helper()
		end := time.Now().Add(limit)
		for {
			got := status()
			if got == want {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("status %s, want %s", got, want)
			}
			time.Sleep(time.Second)
		}
	}
	country := func(want string) {
		t.Helper()
		var out struct {
			Country string `json:"country"`
		}
		h.API(t, "GET", "/geoip/lookup?ip="+visitor, nil, &out)
		if out.Country != want {
			t.Fatalf("lookup: %q, want %q", out.Country, want)
		}
	}
	install := func(path string) string {
		t.Helper()
		return h.start(t, "POST", "/geoip/databases/country", map[string]string{"path": path})
	}

	first := h.putMMDB(t, "geo-1.mmdb", mmdbtest.Country(map[string]string{"192.0.2.0/24": "XX"}))
	second := h.putMMDB(t, "geo-2.mmdb", mmdbtest.Country(map[string]string{"192.0.2.0/24": "YY"}))
	flat := h.putMMDB(t, "geo-flat.mmdb", mmdbtest.Build("Custom", []mmdbtest.Record{{Prefix: "192.0.2.0/24", Data: map[string]any{"country": "XX"}}}))

	h.want(t, "POST", "/geoip/databases/country", map[string]string{"path": first}, http.StatusConflict, "not_custom")
	h.API(t, "PUT", "/geoip", map[string]any{"provider": "custom", "auto_update": true}, nil)
	t.Cleanup(func() { h.API(t, "PUT", "/geoip", map[string]any{"provider": "iplocation", "auto_update": true}, nil) })

	var raw json.RawMessage
	h.API(t, "POST", "/shield/rules", map[string]any{
		"name": "geo-own", "action": "block",
		"conditions": []map[string]any{{"field": "country", "op": "in", "values": []string{"XX"}}},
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

	h.WaitJob(t, install(first))
	country("XX")
	within("403", 15*time.Second)

	before := h.Run(t, "sha256sum < /opt/ingrest/edge/geoip/country.mmdb")
	h.waitFailed(t, install(flat), time.Minute)
	if after := h.Run(t, "sha256sum < /opt/ingrest/edge/geoip/country.mmdb"); after != before {
		t.Fatal("a refused file replaced the database")
	}
	country("XX")
	if got := status(); got != "403" {
		t.Fatalf("status after a refused file: %s", got)
	}

	h.WaitJob(t, install(second))
	country("YY")
	within("200", 15*time.Second)
	if h.Run(t, "ls -A /opt/ingrest/edge/geoip | grep -c '^\\.' || true") != "0\n" {
		t.Fatal("temporary files left in the database folder")
	}

	h.Run(t, "systemctl restart ingrest")
	h.waitAPI(t, time.Minute)
	country("YY")
	within("200", 15*time.Second)
}
