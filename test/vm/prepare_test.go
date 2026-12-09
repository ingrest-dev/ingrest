//go:build vm

package vm

import (
	"cmp"
	"os"
	"os/exec"
	"strings"
	"testing"
)

const dataCache = "/root/cache/panel-data.tar"

func TestPrepareSnapshot(t *testing.T) {
	if os.Getenv("VM_PREPARE") == "" {
		t.Skip("only through make vmready")
	}
	h := Fresh(t)
	h.Install(t)
	h.Job(t, "POST", "/webserver/deploy", nil)
	h.API(t, "POST", "/sites", map[string]any{"name": "seed", "type": "static", "spec": map[string]any{"domains": []string{"seed.test.lan"}, "root": "public"}}, nil)
	s := h.MCP(t)
	useTrivy(t, s)
	mcpJob(t, s, call(t, s, "vulns_scan", nil))
	h.Run(t, "mkdir -p /root/cache && cd /opt/ingrest/data && rm -f "+dataCache+" && m=$(ls -d tools vulns/cache 2>/dev/null; true) && if [ -n \"$m\" ]; then tar -cf "+dataCache+" $m; fi")
	image := strings.TrimSpace(h.Run(t, `docker inspect ingrest-edge --format '{{.Config.Image}}'`))
	h.Run(t, "docker save "+image+" -o /root/edge.tar")
	h.Run(t, "ingrest uninstall --purge --yes")
	h.Run(t, "docker load -i /root/edge.tar && rm -rf /root/edge.tar /root/ingrest* /root/install.sh")
	h.Run(t, "for image in "+testImage+" "+postgresImage+" "+xuiImage+"; do for i in 1 2 3 4; do docker pull -q $image && break; sleep 10; done; docker image inspect $image >/dev/null; done")
	h.Put(t, cmp.Or(os.Getenv("VM_RESTIC"), "/opt/backup/bin/restic"), "/usr/local/bin/restic")
	h.Run(t, "mkdir -p /root/cache && curl -fsSL -o /root/cache/forgejo "+forgejoURL+" && echo '"+forgejoSHA256+"  /root/cache/forgejo' | sha256sum -c -")
	h.Run(t, "curl -fsSL -o /root/cache/x-ui.tar.gz "+xuiURL+" && echo '"+xuiSHA256+"  /root/cache/x-ui.tar.gz' | sha256sum -c -")
	h.Run(t, "curl -fsSL -o "+pebbleTar+" "+pebbleURL+" && echo '"+pebbleSHA256+"  "+pebbleTar+"' | sha256sum -c -")
	h.Run(t, "curl -fsSL -o "+challtestTar+" "+challtestURL+" && echo '"+challtestSHA256+"  "+challtestTar+"' | sha256sum -c -")
	h.Run(t, "apt-get install -y -qq git")
	h.Run(t, "sync")
	h.close()
	cmd := exec.CommandContext(t.Context(), "sh", "-c", env(t, "VM_SNAPSHOT_CMD")+" ready")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("snapshot: %v\n%s", err, out)
	}
}
