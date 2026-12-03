//go:build vm

package vm

import (
	"slices"
	"strings"
	"testing"
)

func TestSNIDefaultServer(t *testing.T) {
	h := Shared(t)
	check := func(step string, sni bool) {
		t.Helper()
		var conf struct {
			Content string   `json:"content"`
			Drift   []string `json:"drift"`
		}
		h.API(t, "GET", "/webserver/conf", nil, &conf)
		if len(conf.Drift) != 0 {
			t.Fatalf("%s: drift %v", step, conf.Drift)
		}
		onSocket := strings.Contains(conf.Content, "/https.sock ssl default_server proxy_protocol;")
		onPort := strings.Contains(conf.Content, "listen 443 ssl default_server")
		if onSocket != sni || onPort == sni {
			t.Fatalf("%s: https default server socket %v, port %v, want sni %v", step, onSocket, onPort, sni)
		}
		hello := h.Run(t, "timeout 10 openssl s_client -connect 127.0.0.1:443 -servername nope.test.lan </dev/null 2>&1 || true")
		if strings.Contains(hello, "BEGIN CERTIFICATE") || strings.Contains(hello, "Connection refused") {
			t.Fatalf("%s: unknown name on 443:\n%s", step, hello)
		}
	}
	versions := func() []string {
		t.Helper()
		var out struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		h.API(t, "GET", "/config/versions?limit=1", nil, &out)
		ids := make([]string, len(out.Items))
		for i, v := range out.Items {
			ids[i] = v.ID
		}
		return ids
	}
	rollback := func(id string) {
		t.Helper()
		for _, q := range []string{"?dry_run=true", ""} {
			var res struct {
				Notes []string `json:"notes"`
			}
			h.API(t, "POST", "/config/versions/"+id+"/rollback"+q, nil, &res)
			if slices.ContainsFunc(res.Notes, func(n string) bool { return strings.Contains(n, "main configuration") }) {
				t.Fatalf("rollback%s: %v", q, res.Notes)
			}
		}
	}

	check("before", false)
	before := versions()[0]
	var created struct {
		Site struct {
			ID string `json:"id"`
		} `json:"site"`
	}
	h.API(t, "POST", "/sites", map[string]any{"name": "sniflip", "type": "stream", "spec": map[string]any{
		"domains":   []string{"sniflip.test.lan"},
		"stream":    map[string]any{"passthrough": true, "port": 443, "upstream": "app"},
		"upstreams": []map[string]any{{"name": "app", "servers": []map[string]any{{"address": "127.0.0.1:9"}}}},
	}}, &created)
	h.dropSiteLater(t, "sniflip")
	check("passthrough added", true)
	with := versions()[0]
	h.API(t, "DELETE", "/sites/"+created.Site.ID, nil, nil)
	check("passthrough deleted", false)
	rollback(with)
	check("rolled back to passthrough", true)
	rollback(before)
	check("rolled back before passthrough", false)
	h.Run(t, "ingrest doctor")
}
