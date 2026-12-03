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
	tinyDomain   = "pocket.test.lan"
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

func TestTinyVPS(t *testing.T) {
	addr, repo := os.Getenv("VM_TINY"), os.Getenv("VM_TINY_REPO")
	if addr == "" || repo == "" {
		t.Skip("VM_TINY or VM_TINY_REPO is not set")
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

	env := []map[string]any{}
	for k, v := range map[string]string{"ENCRYPTION_KEY": strings.Repeat("ab", 16), "MODE": "static", "SITE_URL": "http://" + tinyDomain, "PROJECT_NAME": "pocket"} {
		env = append(env, map[string]any{"key": k, "value": v, "scope": "both"})
	}
	var created struct {
		JobID string `json:"job_id"`
	}
	h.API(t, "POST", "/apps", map[string]any{
		"name": "pocket", "deploy": true, "env": env,
		"spec": map[string]any{
			"source": map[string]any{"provider": "github", "auth": "none", "url": repo, "branch": "main"},
			"build":  map[string]any{"builder": "compose", "compose": "compose.yml", "profiles": []string{"static"}},
			"run":    map[string]any{"service": "pocketbase", "port": 8090, "domain": tinyDomain, "health_timeout": 300},
		},
	}, &created)
	h.WaitJob(t, created.JobID)

	waitFor(t, 5*time.Minute, "builder", func() bool {
		return strings.Contains(h.Run(t, "docker logs --tail 3 ingrest-app-pocket-builder-1 2>&1 || true"), "builder listening")
	})
	h.Run(t, `docker exec ingrest-app-pocket-builder-1 bun -e 'await fetch("http://127.0.0.1:4322/", {method: "POST"})'`)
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
