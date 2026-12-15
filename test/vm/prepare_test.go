//go:build vm

package vm

import (
	"cmp"
	"maps"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"testing"
)

const (
	dataCache    = "/root/cache/panel-data"
	builderCache = "/root/cache/builder"
)

var builderVolumes = map[string]string{"ingrest-buildkit": "--label dev.ingrest.system=true", "ingrest-railpack-mise": ""}

func (h *Host) warmBuilders(t *testing.T) {
	t.Helper()
	h.Run(t, aptProxy()+" && apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get -y -qq install git >/dev/null")
	h.Run(t, "mkdir -p "+prepareCache+" && "+forgejoDownload.fetch())
	h.seedMise(t)
	token := h.Forgejo(t)
	h.NewRepo(t, token, "warmnode", map[string]string{
		"package.json": `{"name":"warmnode","version":"1.0.0","scripts":{"start":"node server.js"}}` + "\n",
		"server.js":    `require("http").createServer((q,r)=>r.end("node-ok\n")).listen(8080)` + "\n",
	})
	node := h.createApp(t, token, "warmnode", "warmnode.test.lan", map[string]any{"builder": "railpack"})
	h.eventually(t, "http://warmnode.test.lan/", "node-ok")
	h.NewRepo(t, token, "warmdf", map[string]string{"Dockerfile": appDockerfile, "index.html": "df-ok\n"})
	df := h.createApp(t, token, "warmdf", "warmdf.test.lan", map[string]any{"builder": "dockerfile"})
	h.eventually(t, "http://warmdf.test.lan/", "df-ok")
	for _, a := range []app{node, df} {
		h.Job(t, "DELETE", "/apps/"+a.ID+"?site=true", nil)
	}
	h.Run(t, "rm -rf /srv/apps/warmnode /srv/apps/warmdf; ! docker ps -aq --filter label=dev.ingrest.app | grep -q .")
	script := "set -e; docker stop ingrest-buildkit >/dev/null; rm -rf " + builderCache + "; mkdir -p " + builderCache
	for _, v := range slices.Sorted(maps.Keys(builderVolumes)) {
		script += "; tar --numeric-owner --xattrs --xattrs-include='*' -C \"$(docker volume inspect -f '{{.Mountpoint}}' " + v + ")\" -cf " + builderCache + "/" + v + ".tar ."
	}
	h.Run(t, script)
}

func linkData(sub string) string {
	src, dst := path.Join(dataCache, sub), path.Join("/opt/ingrest/data", sub)
	return "test ! -d " + src + " || { mkdir -p " + dst + " && cp -alf " + src + "/. " + dst + "/; }"
}

func restoreBuilders() string {
	var s []string
	for _, v := range slices.Sorted(maps.Keys(builderVolumes)) {
		tar := builderCache + "/" + v + ".tar"
		s = append(s, "if [ -f "+tar+" ] && ! docker volume inspect "+v+" >/dev/null 2>&1; then docker volume create "+builderVolumes[v]+" "+v+
			" >/dev/null && tar --numeric-owner --xattrs --xattrs-include='*' -C \"$(docker volume inspect -f '{{.Mountpoint}}' "+v+")\" -xf "+tar+"; fi")
	}
	return strings.Join(s, "; ")
}

func TestPrepareSnapshot(t *testing.T) {
	if os.Getenv("VM_PREPARE") == "" {
		t.Skip("only through make vmready")
	}
	h := Fresh(t)
	h.Install(t)
	h.Job(t, "POST", "/webserver/deploy", nil)
	if !t.Run("builders", func(t *testing.T) { h.warmBuilders(t) }) {
		t.FailNow()
	}
	h.Run(t, "systemctl disable --now forgejo >/dev/null 2>&1; rm -rf /etc/systemd/system/forgejo.service /opt/forgejo /root/repos; systemctl daemon-reload; userdel git 2>/dev/null; true")
	h.API(t, "POST", "/sites", map[string]any{"name": "seed", "type": "static", "spec": map[string]any{"domains": []string{"seed.test.lan"}, "root": "public"}}, nil)
	s := h.MCP(t)
	useTrivy(t, s)
	mcpJob(t, s, call(t, s, "vulns_scan", nil))
	h.Run(t, "rm -rf "+dataCache+" && mkdir -p "+dataCache+" && cd /opt/ingrest/data && m=$(ls -d tools vulns/cache 2>/dev/null; true) && if [ -n \"$m\" ]; then cp -a --parents $m "+dataCache+"/; fi")
	image := strings.TrimSpace(h.Run(t, `docker inspect ingrest-edge --format '{{.Config.Image}}'`))
	h.Run(t, "docker save "+image+" -o /root/edge.tar")
	h.Run(t, "ingrest uninstall --purge --yes")
	h.Run(t, "docker load -i /root/edge.tar && rm -rf /root/edge.tar /root/ingrest* /root/install.sh")
	h.Run(t, restoreBuilders())
	h.Put(t, cmp.Or(os.Getenv("VM_RESTIC"), "/opt/backup/bin/restic"), "/usr/local/bin/restic")
	h.Run(t, prepareScript())
	h.Run(t, "sync")
	h.close()
	cmd := exec.CommandContext(t.Context(), "sh", "-c", env(t, "VM_SNAPSHOT_CMD")+" ready")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("snapshot: %v\n%s", err, out)
	}
}
