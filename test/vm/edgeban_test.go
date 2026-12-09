//go:build vm

package vm

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

var codeRe = regexp.MustCompile(`^\d{3}`)

func TestEdgeBan(t *testing.T) {
	h := Shared(t)
	site := func(name string, ranges []string) string {
		t.Helper()
		var created struct {
			Site struct {
				ID string `json:"id"`
			} `json:"site"`
		}
		h.API(t, "POST", "/sites", map[string]any{
			"name": name,
			"type": "static",
			"spec": map[string]any{
				"domains": []string{name + ".test.lan"}, "root": "public",
				"real_ip": map[string]any{"source": "custom", "ranges": ranges},
			},
		}, &created)
		h.dropSiteLater(t, name)
		h.WriteFile(t, "/srv/sites/"+name+"/public/index.html", "open\n")
		return created.Site.ID
	}
	id := site("edgeban", []string{"127.0.0.1"})
	site("edgeban2", []string{"127.0.0.1"})
	site("edgeother", []string{"127.0.0.0/8"})

	var saved map[string]any
	h.API(t, "GET", "/shield/autoban", nil, &saved)
	on := map[string]any{}
	for k, v := range saved {
		on[k] = v
	}
	on["enabled"] = true
	h.API(t, "PUT", "/shield/autoban", on, nil)
	t.Cleanup(func() { h.API(t, "PUT", "/shield/autoban", saved, nil) })

	var raw json.RawMessage
	h.API(t, "POST", "/shield/rules", map[string]any{
		"name": "vm edge ban", "action": "block", "ban": true,
		"conditions": []map[string]any{{"field": "path", "op": "starts", "values": []string{"/zz-edge-ban"}}},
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

	code := func(name, ip, path string) string {
		t.Helper()
		out, _ := h.Try(fmt.Sprintf("curl -s -o /dev/null -m 5 -w '%%{http_code}' -H 'Host: %s.test.lan' -H 'X-Forwarded-For: %s' http://127.0.0.1%s", name, ip, path))
		return codeRe.FindString(out)
	}
	want := func(step, name, ip, path, status string) {
		t.Helper()
		end := time.Now().Add(15 * time.Second)
		for {
			got := code(name, ip, path)
			if got == status {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("%s: %s %s%s = %s, want %s", step, ip, name, path, got, status)
			}
			time.Sleep(300 * time.Millisecond)
		}
	}
	type ban struct {
		ID    string   `json:"id"`
		CIDR  string   `json:"cidr"`
		Sites []string `json:"sites"`
	}
	bans := func() []ban {
		var out struct {
			Items []ban `json:"items"`
		}
		h.API(t, "GET", "/shield/edge-bans", nil, &out)
		return out.Items
	}
	waitBan := func(cidr string) ban {
		t.Helper()
		end := time.Now().Add(15 * time.Second)
		for {
			for _, b := range bans() {
				if b.CIDR == cidr {
					return b
				}
			}
			if time.Now().After(end) {
				t.Fatalf("no edge ban for %s: %+v", cidr, bans())
			}
			time.Sleep(500 * time.Millisecond)
		}
	}

	want("ready", "edgeban", "198.51.100.7", "/", "200")
	time.Sleep(2 * time.Second)
	if got := code("edgeban", "198.51.100.7", "/zz-edge-ban"); got != "403" {
		t.Fatalf("ban rule: %s, want 403", got)
	}
	if got := code("edgeban", "198.51.100.7", "/"); got != "403" {
		t.Fatalf("the request right after a ban rule match got through: %s", got)
	}
	want("neighbour", "edgeban", "198.51.100.8", "/", "200")

	var allowed struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/firewall/sets/allowlist/entries", map[string]any{"cidr": "198.51.100.50"}, &allowed)
	t.Cleanup(func() { h.API(t, "DELETE", "/firewall/sets/allowlist/entries/"+allowed.ID, nil, nil) })
	time.Sleep(2 * time.Second)
	code("edgeban", "198.51.100.50", "/zz-edge-ban")
	if got := code("edgeban", "198.51.100.50", "/"); got != "200" {
		t.Fatalf("an allowlisted address got an edge hold: %s", got)
	}

	b := waitBan("198.51.100.7")
	for _, x := range bans() {
		if x.CIDR == "198.51.100.50" {
			t.Fatal("an allowlisted address got an edge ban")
		}
	}
	if strings.Join(b.Sites, ",") != "edgeban,edgeban2" {
		t.Fatalf("sites of the ban: %v", b.Sites)
	}
	want("same trust source", "edgeban2", "198.51.100.7", "/", "403")
	want("other trust source", "edgeother", "198.51.100.7", "/", "200")
	var list struct {
		Items []struct {
			CIDR string `json:"cidr"`
		} `json:"items"`
	}
	h.API(t, "GET", "/firewall/sets/blocklist/entries", nil, &list)
	for _, e := range list.Items {
		if e.CIDR == "198.51.100.7" {
			t.Fatal("a header address went to the firewall")
		}
	}

	h.Run(t, "docker restart ingrest-edge")
	want("edge restarted", "edgeban", "198.51.100.8", "/", "200")
	want("ban survives an edge restart", "edgeban", "198.51.100.7", "/", "403")

	h.API(t, "DELETE", "/shield/edge-bans/"+b.ID, nil, nil)
	want("unban", "edgeban", "198.51.100.7", "/", "200")

	if got := code("edgeban", "2001:db8:1:2::7", "/zz-edge-ban"); got != "403" {
		t.Fatalf("IPv6 ban rule: %s", got)
	}
	want("IPv6 /64", "edgeban", "2001:db8:1:2::99", "/", "403")
	want("other /64", "edgeban", "2001:db8:1:3::1", "/", "200")
	v6 := waitBan("2001:db8:1:2::/64")
	h.API(t, "DELETE", "/shield/edge-bans/"+v6.ID, nil, nil)
	want("IPv6 unban", "edgeban", "2001:db8:1:2::99", "/", "200")

	for i := range 16 {
		code("edgeban", fmt.Sprintf("2001:db8:5:%x::1", i), "/zz-edge-ban")
		time.Sleep(200 * time.Millisecond)
	}
	wide := waitBan("2001:db8:5::/48")
	want("IPv6 /48", "edgeban", "2001:db8:5:ff::1", "/", "403")
	want("other /48", "edgeban", "2001:db8:6::1", "/", "200")
	h.API(t, "DELETE", "/shield/edge-bans/"+wide.ID, nil, nil)
	want("IPv6 /48 unban", "edgeban", "2001:db8:5:ff::1", "/", "200")

	var events struct {
		Items []struct {
			Detail string `json:"detail"`
		} `json:"items"`
	}
	h.API(t, "GET", "/shield/events?action=autoban&ip=198.51.100.7", nil, &events)
	if len(events.Items) == 0 || !strings.Contains(events.Items[0].Detail, "edge") {
		t.Fatalf("autoban event: %+v", events.Items)
	}
	h.Run(t, "ingrest doctor")
}
