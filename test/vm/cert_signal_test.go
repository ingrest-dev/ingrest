//go:build vm

package vm

import (
	"strings"
	"testing"
	"time"
)

func TestCertificateSignalKeepsRestarts(t *testing.T) {
	h := Ready(t)
	h.Install(t)
	h.Run(t, `for n in vmsig-hup vmsig-raw; do docker run -d --name $n --network none --restart unless-stopped busybox:1.36.1 sh -c 'trap "echo reloaded" HUP; while :; do sleep 1; done'; done`)
	t.Cleanup(func() { h.Run(t, "docker rm -f vmsig-hup vmsig-raw") })
	var out struct {
		Certificate struct {
			ID string `json:"id"`
		} `json:"certificate"`
	}
	h.API(t, "POST", "/certificates", map[string]any{"name": "vmsig", "source": "selfsigned", "spec": map[string]any{
		"domains": []string{"vmsig.test.lan"}, "deploy": map[string]any{"containers": []string{"vmsig-hup"}, "signal": "HUP"},
	}}, &out)
	id := out.Certificate.ID
	t.Cleanup(func() { _, _, _ = h.Request("DELETE", "/certificates/"+id, nil) })
	reloads := func() int { return strings.Count(h.Run(t, "docker logs vmsig-hup 2>&1"), "reloaded") }
	before := reloads()
	h.Job(t, "POST", "/certificates/"+id+"/renew", nil)
	for end := time.Now().Add(10 * time.Second); reloads() == before; time.Sleep(time.Second) {
		if time.Now().After(end) {
			t.Fatal("the container got no HUP after the renewal")
		}
	}
	h.Run(t, "docker kill -s HUP vmsig-raw")
	h.Run(t, `pids=$(docker inspect -f '{{.State.Pid}}' vmsig-hup vmsig-raw); systemctl stop docker.socket docker; kill -9 $pids 2>/dev/null; sleep 1; systemctl start docker`)
	h.waitAPI(t, time.Minute)
	state := func(name string) string {
		return strings.TrimSpace(h.Run(t, "docker inspect -f '{{.State.Status}}' "+name))
	}
	if got := state("vmsig-hup"); got != "running" {
		t.Fatalf("the container signaled by the panel is %s after a Docker restart", got)
	}
	if got := state("vmsig-raw"); got != "exited" {
		t.Fatalf("the container signaled by docker kill is %s: Docker no longer counts it as stopped by hand", got)
	}
}
