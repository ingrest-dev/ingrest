//go:build vm

package vm

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

type vmKernel struct {
	State   string `json:"state"`
	Reason  string `json:"reason"`
	Denials bool   `json:"denials"`
}

type vmDenial struct {
	Path    string `json:"path"`
	Site    string `json:"site"`
	Profile string `json:"profile"`
	Count   int    `json:"count"`
}

func TestEdgeAppArmor(t *testing.T) {
	h := Shared(t)
	var k vmKernel
	h.API(t, "GET", "/webserver/kernel", nil, &k)
	if k.State != "active" || !k.Denials {
		t.Fatalf("kernel rules on a Debian/Ubuntu VM: %+v", k)
	}
	if got := h.Run(t, "docker inspect ingrest-edge --format '{{.AppArmorProfile}}'"); strings.TrimSpace(got) != "ingrest-edge" {
		t.Fatalf("edge profile %q", got)
	}
	if out := h.Run(t, "cat /sys/kernel/security/apparmor/profiles"); !strings.Contains(out, "ingrest-edge-worker (enforce)") {
		t.Fatalf("worker profile not loaded:\n%s", out)
	}
	if out := h.Run(t, `for p in $(pgrep -f 'nginx: worker'); do cat /proc/$p/attr/apparmor/current; echo; done`); !strings.Contains(out, "ingrest-edge//&ingrest-edge-worker") {
		t.Fatalf("workers are not stacked:\n%s", out)
	}

	const name, domain = "aa1", "aa1.test.lan"
	var created struct {
		Site struct {
			ID string `json:"id"`
		} `json:"site"`
	}
	spec := map[string]any{"domains": []string{domain}, "root": "public"}
	h.API(t, "POST", "/sites", map[string]any{"name": name, "type": "static", "spec": spec}, &created)
	id := created.Site.ID
	t.Cleanup(func() {
		_, _, _ = h.Request("PUT", "/webserver/kernel", map[string]any{"off": false})
		_, _, _ = h.Request("DELETE", "/sites/"+id, nil)
		_, _ = h.Try("rm -rf /srv/sites/" + name)
	})
	dir := "/srv/sites/" + name
	h.Run(t, fmt.Sprintf(`set -e
cd %[1]s
mkdir -p public data
echo hello > public/index.html
echo SECRET=1 > public/.env
echo private > data/secret.txt
ln -sfn ../data/secret.txt public/link.txt
ln -sfn .env public/env.txt
chown -R --reference=%[1]s public data`, dir))
	get := func(path string) string {
		t.Helper()
		return strings.TrimSpace(h.Run(t, fmt.Sprintf(`curl -s -o /dev/null -w '%%{http_code}' -H 'Host: %s' http://127.0.0.1%s`, domain, path)))
	}
	expect := func(step string, want map[string]string) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for {
			bad := ""
			for path, code := range want {
				if got := get(path); got != code {
					bad += fmt.Sprintf(" %s=%s (want %s)", path, got, code)
				}
			}
			if bad == "" {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s:%s", step, bad)
			}
			time.Sleep(time.Second)
		}
	}
	expect("new site", map[string]string{"/": "200", "/index.html": "200", "/.env": "404", "/link.txt": "404", "/env.txt": "404"})

	var denials struct {
		Items []vmDenial `json:"items"`
	}
	h.API(t, "GET", "/webserver/kernel/denials?site="+name, nil, &denials)
	found := map[string]vmDenial{}
	for _, d := range denials.Items {
		found[d.Path] = d
	}
	if d := found[dir+"/data/secret.txt"]; d.Profile != "ingrest-edge-worker" || d.Count < 1 || d.Site != name {
		t.Fatalf("worker denial missing: %+v", denials.Items)
	}
	if _, ok := found[dir+"/public/.env"]; !ok {
		t.Fatalf(".env denial missing: %+v", denials.Items)
	}

	spec["read"] = []string{"data"}
	h.API(t, "PUT", "/sites/"+id, map[string]any{"name": name, "type": "static", "enabled": true, "spec": spec}, nil)
	expect("read data", map[string]string{"/link.txt": "200", "/.env": "404", "/env.txt": "404"})
	delete(spec, "read")
	h.API(t, "PUT", "/sites/"+id, map[string]any{"name": name, "type": "static", "enabled": true, "spec": spec}, nil)
	expect("read dropped", map[string]string{"/link.txt": "404", "/": "200"})

	h.API(t, "PUT", "/webserver/kernel", map[string]any{"off": true}, &k)
	if k.State != "off" {
		t.Fatalf("off: %+v", k)
	}
	if got := h.Run(t, "docker inspect ingrest-edge --format '{{.AppArmorProfile}}'"); strings.TrimSpace(got) != "docker-default" {
		t.Fatalf("edge profile after off %q", got)
	}
	expect("rules off", map[string]string{"/link.txt": "200", "/.env": "404", "/env.txt": "200", "/": "200"})

	h.API(t, "PUT", "/webserver/kernel", map[string]any{"off": false}, &k)
	if k.State != "active" {
		t.Fatalf("on: %+v", k)
	}
	expect("rules on", map[string]string{"/link.txt": "404", "/.env": "404", "/env.txt": "404", "/": "200"})
}
