//go:build vm

package vm

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

type blockEntry struct {
	ID      string    `json:"id"`
	CIDR    string    `json:"cidr"`
	Comment string    `json:"comment"`
	Created time.Time `json:"created_at"`
}

func (h *Host) blockEntries(t *testing.T, ip string) []blockEntry {
	t.Helper()
	var list struct {
		Items []blockEntry `json:"items"`
	}
	h.API(t, "GET", "/firewall/sets/blocklist/entries", nil, &list)
	return slices.DeleteFunc(list.Items, func(e blockEntry) bool { return strings.TrimSuffix(e.CIDR, "/32") != ip })
}

func TestAutobanSparesLocalNetworks(t *testing.T) {
	const outside, gateway = "203.0.113.9", "203.0.113.1"
	h := Shared(t)
	h.Arm(t, 10*time.Minute)
	t.Cleanup(func() {
		_, _ = h.Try("docker rm -f ab-one ab-two; docker network rm ab-net; ip netns del ab-ext; ip link del ab0; ingrest firewall reset")
		h.waitAPI(t, time.Minute)
	})
	h.applyFirewall(t, firewallConfig())

	h.API(t, "POST", "/sites", map[string]any{
		"name": "autolocal", "type": "static", "spec": map[string]any{"domains": []string{"autolocal.test.lan"}, "root": "public"},
	}, nil)
	h.dropSiteLater(t, "autolocal")
	h.WriteFile(t, "/srv/sites/autolocal/public/index.html", "open\n")

	var saved map[string]any
	h.API(t, "GET", "/shield/autoban", nil, &saved)
	delete(saved, "$schema")
	h.API(t, "PUT", "/shield/autoban", map[string]any{"enabled": true, "ban_ttl": 600, "window": 600, "blocks": 5, "limited": 5, "errors": 5, "escalate": false}, nil)
	t.Cleanup(func() { h.API(t, "PUT", "/shield/autoban", saved, nil) })

	h.Run(t, "docker network create ab-net && docker run -d --name ab-one "+testImage+" sleep 1h && docker run -d --name ab-two --network ab-net "+testImage+" sleep 1h")
	h.Run(t, fmt.Sprintf("ip netns add ab-ext && ip link add ab0 type veth peer name ab1 netns ab-ext && ip addr add %s/24 dev ab0 && ip link set ab0 up && ip -n ab-ext addr add %s/24 dev ab1 && ip -n ab-ext link set ab1 up", gateway, outside))

	inside := func(name, path string) string {
		return fmt.Sprintf("docker exec %s wget -q -T 3 -O - --header 'Host: autolocal.test.lan' http://%s%s", name, h.IP, path)
	}
	fromOutside := func(path string) string {
		return fmt.Sprintf("ip netns exec ab-ext curl -sf -m 3 -H 'Host: autolocal.test.lan' http://%s%s", gateway, path)
	}
	open := func(command string) bool {
		out, err := h.Try(command)
		return err == nil && strings.TrimSpace(out) == "open"
	}
	for _, c := range []string{inside("ab-one", "/"), inside("ab-two", "/"), fromOutside("/")} {
		if !open(c) {
			t.Fatalf("no page before the errors: %s", c)
		}
	}
	for _, c := range []string{inside("ab-one", "/missing"), inside("ab-two", "/missing"), fromOutside("/missing")} {
		h.Run(t, "for i in $(seq 12); do "+c+" >/dev/null 2>&1; done; true")
	}

	end := time.Now().Add(30 * time.Second)
	for len(h.blockEntries(t, outside)) == 0 {
		if time.Now().After(end) {
			t.Fatal("an outside address with the same errors was not banned")
		}
		time.Sleep(500 * time.Millisecond)
	}
	if open(fromOutside("/")) {
		t.Fatal("the banned outside address still opens the site")
	}
	for _, name := range []string{"ab-one", "ab-two"} {
		ip := strings.TrimSpace(h.Run(t, "docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "+name))
		if got := h.blockEntries(t, ip); ip == "" || len(got) != 0 {
			t.Fatalf("container %s (%s) was banned: %+v", name, ip, got)
		}
		if !open(inside(name, "/")) {
			t.Fatalf("container %s lost the site", name)
		}
	}
}
