//go:build vm

package vm

import (
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	tinyDomain   = "tiny.test.lan"
	tinyMinAvail = 150
)

func (h *Host) available(t *testing.T) int {
	t.Helper()
	n, err := strconv.Atoi(strings.TrimSpace(h.Run(t, `awk '/MemAvailable/{print int($2/1024)}' /proc/meminfo`)))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func waitFor(t *testing.T, limit time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: no result in %s", what, limit)
		}
		time.Sleep(5 * time.Second)
	}
}

const tinyNode = "node:26.15.0-alpine@sha256:df75aada7d777a1df91caffb68473c444bd6c9704280d878e6d66b4f638a58d3"

const tinyDockerfile = `FROM ` + tinyNode + ` AS build
WORKDIR /src
COPY gen.mjs .
RUN node gen.mjs /out
FROM ` + testImage + `
COPY --from=build /out /www
CMD ["httpd", "-f", "-p", "8080", "-h", "/www"]
`

const tinyGen = `import { mkdirSync, writeFileSync } from "node:fs";
const out = process.argv[2];
mkdirSync(out, { recursive: true });
const words = Array.from({ length: 50000 }, (_, i) => "w" + i.toString(36));
for (let p = 0; p < 3000; p++) {
  const body = Array.from({ length: 600 }, (_, i) => words[(p * 31 + i * 7) % words.length]).join(" ");
  writeFileSync(out + "/p" + p + ".html", "<p>" + body + "</p>\n");
}
writeFileSync(out + "/index.html", "tiny\n");
`

func (h *Host) tinyRepo(t *testing.T, publicKey string) string {
	t.Helper()
	h.Run(t, "command -v git >/dev/null || { "+aptProxy()+" && apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get -y -qq install git >/dev/null; }")
	h.Run(t, "id git >/dev/null 2>&1 || useradd --system --create-home --home-dir /srv/git --shell \"$(command -v git-shell)\" git")
	h.WriteFile(t, "/srv/git/.ssh/authorized_keys", publicKey+"\n")
	h.WriteFile(t, "/root/tiny/Dockerfile", tinyDockerfile)
	h.WriteFile(t, "/root/tiny/gen.mjs", tinyGen)
	h.WriteFile(t, "/root/tiny/compose.yml", "services:\n  web:\n    build: .\n    restart: unless-stopped\n")
	h.Run(t, `set -e
git init -q --bare -b main /srv/git/tiny.git
cd /root/tiny && git init -q -b main && git add -A && git -c user.name=vm -c user.email=vm@test.lan commit -q -m first
git push -q /srv/git/tiny.git main
chmod 700 /srv/git/.ssh && chmod 600 /srv/git/.ssh/authorized_keys && chown -R git:git /srv/git`)
	return "ssh://git@127.0.0.1/srv/git/tiny.git"
}

func TestTinyVPS(t *testing.T) {
	addr := os.Getenv("VM_TINY")
	if addr == "" {
		t.Skip("VM_TINY is not set")
	}
	t.Setenv("VM_HOST", addr)
	t.Setenv("VM_RESET", os.Getenv("VM_RESET_TINY"))
	h := Ready(t)
	h.Install(t)
	h.Job(t, "POST", "/webserver/deploy", nil)
	if avail := h.available(t); avail < tinyMinAvail {
		t.Fatalf("idle panel leaves %d MB", avail)
	}

	h.Run(t, "fallocate -l 400M /swapfile && chmod 600 /swapfile && mkswap -q /swapfile && swapon /swapfile")
	h.Run(t, "modprobe zram && echo zstd > /sys/block/zram0/comp_algorithm && echo 460M > /sys/block/zram0/disksize && mkswap -q /dev/zram0 && swapon -p 100 /dev/zram0")

	var key struct {
		KeyID     string `json:"key_id"`
		PublicKey string `json:"public_key"`
	}
	h.API(t, "POST", "/apps/keys", nil, &key)
	source := map[string]any{"provider": "git", "auth": "key", "url": h.tinyRepo(t, key.PublicKey), "branch": "main"}
	var check struct {
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
		HostKey string `json:"host_key"`
	}
	h.API(t, "POST", "/apps/source/check", map[string]any{"source": source, "key_id": key.KeyID}, &check)
	if !check.OK {
		t.Fatalf("source check: %s", check.Error)
	}
	var created struct {
		JobID string `json:"job_id"`
	}
	h.API(t, "POST", "/apps", map[string]any{
		"name": "tiny", "deploy": true, "key_id": key.KeyID, "host_key": check.HostKey,
		"spec": map[string]any{
			"source": source,
			"build":  map[string]any{"builder": "compose", "compose": "compose.yml"},
			"run":    map[string]any{"service": "web", "port": 8080, "domain": tinyDomain, "health": "/", "health_timeout": 300},
		},
	}, &created)
	h.WaitJob(t, created.JobID)
	waitFor(t, 5*time.Minute, "first release", func() bool {
		res, err := h.TryOutside("http://" + tinyDomain + "/")
		return err == nil && res.Status == http.StatusOK
	})

	if out := strings.TrimSpace(h.Run(t, `dmesg | grep -c 'Killed process' || true`)); out != "0" {
		t.Fatalf("OOM killer ran: %s", h.Run(t, `dmesg | grep 'Killed process'`))
	}
	if free := h.Run(t, "df -m --output=avail / | tail -1"); strings.TrimSpace(free) == "0" {
		t.Fatal("disk full")
	}
	h.Run(t, "systemctl is-active ingrest")
	t.Logf("available %d MB, disk free %s MB", h.available(t), strings.TrimSpace(h.Run(t, "df -m --output=avail / | tail -1")))
}
