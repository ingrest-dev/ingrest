//go:build vm

package vm

import (
	"strings"
	"testing"
	"time"
)

type cronRunView struct {
	ID     string  `json:"id"`
	Status string  `json:"status"`
	Output *string `json:"output"`
	Error  string  `json:"error"`
}

func (h *Host) cronRun(t *testing.T, id string) cronRunView {
	t.Helper()
	var r cronRunView
	h.API(t, "GET", "/cron/runs/"+id, nil, &r)
	return r
}

func (h *Host) waitCronRun(t *testing.T, id string, limit time.Duration, done func(cronRunView) bool) cronRunView {
	t.Helper()
	end := time.Now().Add(limit)
	for {
		r := h.cronRun(t, id)
		if done(r) {
			return r
		}
		if time.Now().After(end) {
			t.Fatalf("cron run %s: %+v", id, r)
		}
		time.Sleep(2 * time.Second)
	}
}

func runOutput(r cronRunView) string {
	if r.Output == nil {
		return ""
	}
	return *r.Output
}

func TestScheduledReboot(t *testing.T) {
	h := Shared(t)
	h.Run(t, "docker rm -f rebootkeep rebootgone >/dev/null 2>&1 || true")
	h.Run(t, "docker run -d --name rebootkeep --restart unless-stopped "+testImage+" sleep 1d >/dev/null")
	h.Run(t, "docker run -d --name rebootgone "+testImage+" sleep 1d >/dev/null")
	t.Cleanup(func() { _, _ = h.Try("docker rm -f rebootkeep rebootgone") })

	var job struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/cron", map[string]any{"name": "vm reboot", "spec": map[string]any{"kind": "reboot", "schedule": "0 4 1 1 *", "lead": 1}}, &job)
	t.Cleanup(func() { _, _, _ = h.Request("DELETE", "/cron/"+job.ID, nil) })
	if status, _, _ := h.Request("POST", "/cron", map[string]any{"name": "vm reboot 2", "spec": map[string]any{"kind": "reboot", "schedule": "@weekly"}}); status != 409 {
		t.Fatalf("second reboot job: %d", status)
	}
	var auto struct {
		Held bool `json:"reboot_held"`
	}
	h.API(t, "GET", "/system/updates/auto", nil, &auto)
	if !auto.Held {
		t.Fatal("unattended-upgrades reboot is not held by the reboot job")
	}

	boot := strings.TrimSpace(h.Run(t, "cat /proc/sys/kernel/random/boot_id"))
	var started struct {
		RunID string `json:"run_id"`
	}
	h.API(t, "POST", "/cron/"+job.ID+"/run", nil, &started)
	h.waitCronRun(t, started.RunID, 30*time.Second, func(r cronRunView) bool { return strings.Contains(runOutput(r), "reboots at") })
	h.API(t, "POST", "/cron/runs/"+started.RunID+"/cancel", nil, nil)
	if r := h.waitCronRun(t, started.RunID, 30*time.Second, func(r cronRunView) bool { return r.Status != "running" }); r.Status != "canceled" {
		t.Fatalf("canceled run: %+v", r)
	}
	time.Sleep(5 * time.Second)
	if got := strings.TrimSpace(h.Run(t, "cat /proc/sys/kernel/random/boot_id")); got != boot {
		t.Fatal("the server rebooted after a cancel")
	}

	var blocker struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/cron", map[string]any{"name": "vm busy", "spec": map[string]any{"kind": "shell", "schedule": "0 4 1 1 *", "command": "sleep 600"}}, &blocker)
	t.Cleanup(func() { _, _, _ = h.Request("DELETE", "/cron/"+blocker.ID, nil) })
	var busy struct {
		RunID string `json:"run_id"`
	}
	h.API(t, "POST", "/cron/"+blocker.ID+"/run", nil, &busy)
	h.API(t, "POST", "/cron/"+job.ID+"/run", nil, &started)
	h.waitCronRun(t, started.RunID, 2*time.Minute, func(r cronRunView) bool { return strings.Contains(runOutput(r), "Waiting for: cron job vm busy") })
	h.API(t, "POST", "/cron/runs/"+busy.RunID+"/cancel", nil, nil)

	h.stopTunnel()
	h.closeControl()
	end := time.Now().Add(3 * time.Minute)
	for {
		if got, err := h.Try("cat /proc/sys/kernel/random/boot_id"); err == nil && strings.TrimSpace(got) != boot && strings.TrimSpace(got) != "" {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the server did not reboot")
		}
		time.Sleep(3 * time.Second)
	}
	h.waitSSH(t, 3*time.Minute)
	h.openTunnel(t)
	h.waitAPI(t, 3*time.Minute)

	r := h.waitCronRun(t, started.RunID, 3*time.Minute, func(r cronRunView) bool { return strings.Contains(runOutput(r), "Back after") })
	if r.Status != "succeeded" || !strings.Contains(runOutput(r), "Not running: rebootgone") || strings.Contains(runOutput(r), "rebootkeep") {
		t.Fatalf("report: %+v %s", r, runOutput(r))
	}
	if state := strings.TrimSpace(h.Run(t, "docker inspect -f '{{.State.Status}}' rebootkeep")); state != "running" {
		t.Fatalf("rebootkeep after the reboot: %s", state)
	}

	h.Run(t, "systemctl restart ingrest")
	h.waitAPI(t, 2*time.Minute)
	time.Sleep(20 * time.Second)
	if n := strings.Count(runOutput(h.cronRun(t, started.RunID)), "Back after"); n != 1 {
		t.Fatalf("%d reports after a panel restart", n)
	}
	var runs struct {
		Items []cronRunView `json:"items"`
	}
	h.API(t, "GET", "/cron/"+job.ID+"/runs", nil, &runs)
	if len(runs.Items) != 2 {
		t.Fatalf("runs after the boot: %+v", runs.Items)
	}
	h.Run(t, "ingrest doctor")
}
