//go:build vm

package vm

import (
	"net/http"
	"strings"
	"testing"
)

func TestLongSiteNames(t *testing.T) {
	const size = "server_names_hash_bucket_size"
	long := strings.Repeat("a", 60) + "." + strings.Repeat("b", 60) + ".test.lan"
	h := Shared(t)
	live := func(step string, http, stream string) {
		t.Helper()
		got := h.Run(t, "grep -oE '(server_names|map)_hash_bucket_size [0-9]+' /opt/ingrest/edge/conf/current/edge.conf || true")
		var want []string
		if http != "" {
			want = append(want, size+" "+http)
		}
		if stream != "" {
			want = append(want, "map_hash_bucket_size "+stream)
		}
		if strings.TrimSpace(got) != strings.Join(want, "\n") {
			t.Fatalf("%s: live configuration has %q, want %q", step, got, want)
		}
	}
	edit := func(step, old, text string) {
		t.Helper()
		var conf struct {
			Content string `json:"content"`
			Base    string `json:"base"`
		}
		h.API(t, "GET", "/webserver/conf", nil, &conf)
		if !strings.Contains(conf.Content, old) {
			t.Fatalf("%s: %q is not in the configuration", step, old)
		}
		h.API(t, "PUT", "/webserver/conf", map[string]any{"conf": strings.Replace(conf.Content, old, text, 1), "base": conf.Base}, nil)
	}

	live("before", "", "")
	id := h.createSite(t, "longname", "static", map[string]any{"domains": []string{long, "short.test.lan"}, "root": "public"})
	h.Run(t, "mkdir -p /srv/sites/longname/public && echo long-ok > /srv/sites/longname/public/index.html")
	h.untilBody(t, "http://"+long+"/", http.StatusOK, "long-ok")
	live("long name", "512", "")

	const tokens, ownMap = "server_tokens off;", "stream {\n    map $remote_addr $own {\n        default 0;\n    }\n"
	edit("own size", tokens, tokens+"\n    "+size+" 256;")
	live("own size", "256", "")
	edit("own map", "stream {\n", ownMap)
	h.API(t, "POST", "/sites", map[string]any{"name": "longsni", "type": "stream", "spec": map[string]any{
		"domains":   []string{"sni." + long, "*.wild." + long},
		"stream":    map[string]any{"passthrough": true, "port": 443, "upstream": "app"},
		"upstreams": []map[string]any{{"name": "app", "servers": []map[string]any{{"address": "127.0.0.1:9"}}}},
	}}, nil)
	h.dropSiteLater(t, "longsni")
	live("long passthrough", "256", "512")
	h.untilBody(t, "http://"+long+"/", http.StatusOK, "long-ok")

	edit("own size gone", "\n    "+size+" 256;", "")
	edit("own map gone", ownMap, "stream {\n")
	live("own edits gone", "512", "512")
	conf, updated, _ := h.siteConf(t, id)
	h.API(t, "PUT", "/sites/"+id+"/conf", map[string]any{"conf": size + " 256;\n" + conf, "base_updated_at": updated}, nil)
	live("size in the site file", "", "512")
	h.untilBody(t, "http://"+long+"/", http.StatusOK, "long-ok")

	h.API(t, "DELETE", "/sites/"+id, nil, nil)
	live("long site deleted", "", "512")
	h.Run(t, "ingrest doctor")
}
