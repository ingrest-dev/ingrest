//go:build vm

package vm

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

type jobWait struct {
	Done bool `json:"done"`
	Job  struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	} `json:"job"`
	Lines []struct {
		Line string `json:"line"`
	} `json:"lines"`
}

func (h *Host) crashAfter(t *testing.T, job string, lines int) bool {
	t.Helper()
	end := time.Now().Add(2 * time.Minute)
	for time.Now().Before(end) {
		var w jobWait
		h.API(t, "GET", fmt.Sprintf("/jobs/%s/wait?timeout_s=1&after=0", job), nil, &w)
		if w.Done {
			return false
		}
		if len(w.Lines) >= lines {
			h.killPanel(t)
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("job %s stuck before line %d", job, lines)
	return false
}

func (h *Host) killPanel(t *testing.T) {
	t.Helper()
	h.Run(t, "systemctl kill -s KILL ingrest; systemctl stop ingrest; systemctl reset-failed ingrest")
}

func (h *Host) startPanel(t *testing.T) {
	t.Helper()
	h.Run(t, "systemctl start ingrest")
	h.waitAPI(t, time.Minute)
}

func (h *Host) jobResult(t *testing.T, job string) jobWait {
	t.Helper()
	end := time.Now().Add(time.Minute)
	for {
		var w jobWait
		h.API(t, "GET", fmt.Sprintf("/jobs/%s/wait?timeout_s=5&after=0", job), nil, &w)
		if w.Done {
			return w
		}
		if time.Now().After(end) {
			t.Fatalf("job %s still runs after the restart", job)
		}
	}
}

func TestCrashDuringDeploy(t *testing.T) {
	const site = "http://crash.test.lan/"
	h := Shared(t)
	token := h.Forgejo(t)
	h.NewRepo(t, token, "crash", map[string]string{"Dockerfile": appDockerfile, "index.html": "crash-0\n"})
	a := h.createApp(t, token, "crash", "crash.test.lan", map[string]any{"builder": "dockerfile"})
	h.eventually(t, site, "crash-0")

	deploy := func() string {
		var out struct {
			JobID string `json:"job_id"`
		}
		h.API(t, "POST", "/apps/"+a.ID+"/deploy", map[string]any{}, &out)
		if out.JobID == "" {
			t.Fatal("no deploy job")
		}
		return out.JobID
	}

	version, crashes := 0, 0
	for _, lines := range []int{1, 3, 6, 10, 15, 22, 30, 40} {
		version++
		text := fmt.Sprintf("crash-%d", version)
		h.Commit(t, "crash", map[string]string{"index.html": text + "\n"}, text)
		job := deploy()
		crashed := h.crashAfter(t, job, lines)
		if crashed {
			crashes++
			t.Logf("killed the panel at line %d of the deploy", lines)
			if res := h.Outside(t, site); res.Status != 200 {
				t.Fatalf("site with the panel killed at line %d: %d", lines, res.Status)
			}
			h.startPanel(t)
			h.jobResult(t, job)
		}
		h.WaitJob(t, deploy())
		h.eventually(t, site, text)
		if out := h.Run(t, "docker ps --format '{{.Names}}' | grep -c crash || true"); strings.TrimSpace(out) != "1" {
			t.Fatalf("containers after the crash at line %d: %s", lines, out)
		}
		if !crashed {
			break
		}
	}
	if crashes < 3 {
		t.Fatalf("only %d crashes during deploys", crashes)
	}
	h.Run(t, "ingrest doctor")
}

func TestCrashDuringBackup(t *testing.T) {
	h := Shared(t)
	h.Run(t, "mkdir -p /srv/crashdata && head -c 300000000 /dev/urandom > /srv/crashdata/big.bin")
	t.Cleanup(func() { _, _ = h.Try("rm -f /srv/crashdata/big.bin; rmdir /srv/crashdata") })

	var storage, set struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/backups/storages", map[string]any{"name": "crash", "kind": "local", "path": "/srv/crash-repo"}, &storage)
	h.API(t, "POST", "/backups/sets", map[string]any{"name": "crash", "enabled": true, "spec": map[string]any{
		"sources":      []map[string]any{{"kind": "path", "path": "/srv/crashdata"}},
		"storages":     []string{storage.ID},
		"schedule":     "@daily",
		"keep":         map[string]int{"hourly": 0, "daily": 7, "weekly": 0, "monthly": 0, "yearly": 0},
		"check":        false,
		"test_restore": false,
		"notify":       false,
	}}, &set)
	t.Cleanup(func() {
		h.API(t, "DELETE", "/backups/sets/"+set.ID, nil, nil)
		h.API(t, "DELETE", "/backups/storages/"+storage.ID, nil, nil)
	})

	run := func() string {
		var out struct {
			JobID string `json:"job_id"`
		}
		h.API(t, "POST", "/backups/sets/"+set.ID+"/run", map[string]string{"kind": "backup"}, &out)
		if out.JobID == "" {
			t.Fatal("no backup job")
		}
		return out.JobID
	}
	crashes := 0
	for _, lines := range []int{1, 2, 3} {
		job := run()
		if !h.crashAfter(t, job, lines) {
			h.WaitJob(t, job)
			continue
		}
		crashes++
		t.Logf("killed the panel at line %d of the backup, restic: %s", lines, h.Run(t, "pgrep -a restic || true"))
		h.startPanel(t)
		h.jobResult(t, job)
		h.WaitJob(t, run())
		var snapshots struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		h.API(t, "GET", fmt.Sprintf("/backups/sets/%s/snapshots?storage=%s", set.ID, storage.ID), nil, &snapshots)
		if len(snapshots.Items) == 0 {
			t.Fatalf("no snapshots after the crash at line %d", lines)
		}
	}
	if crashes == 0 {
		t.Fatal("no crash during the backup")
	}
	h.Run(t, "ingrest doctor")
}

func TestForeignHost(t *testing.T) {
	h := Ready(t)
	h.Run(t, "apt-get update -q >/dev/null && DEBIAN_FRONTEND=noninteractive apt-get install -y -q nginx-light >/dev/null && systemctl is-active nginx")
	h.Run(t, "nft add table inet foreign && nft add chain inet foreign keep '{ type filter hook input priority 10; policy accept; }' && nft add rule inet foreign keep tcp dport 9999 counter accept")
	h.Install(t)

	status, data, err := h.Request("POST", "/webserver/deploy", nil)
	t.Logf("deploy over nginx: %d %v %s", status, err, data)
	var job struct {
		JobID string `json:"job_id"`
	}
	if err == nil && json.Unmarshal(data, &job) == nil && job.JobID != "" {
		res := h.jobResult(t, job.JobID)
		t.Logf("deploy over nginx: %s %s", res.Job.Status, res.Job.Error)
		if res.Job.Status == "succeeded" || !strings.Contains(res.Job.Error, "port 80") {
			t.Fatalf("deploy over nginx: %s %s", res.Job.Status, res.Job.Error)
		}
	}
	h.API(t, "GET", "/webserver", nil, nil)
	h.Run(t, "systemctl is-active nginx; curl -fsS -o /dev/null http://127.0.0.1/")
	h.Run(t, "systemctl disable --now nginx")
	h.Job(t, "POST", "/webserver/deploy", nil)
	h.addSite(t, "guest", "guest.test.lan")
	h.WriteFile(t, "/srv/sites/guest/public/index.html", "guest-ok\n")
	h.eventually(t, "http://guest.test.lan/", "guest-ok")

	h.Arm(t, 10*time.Minute)
	t.Cleanup(func() { _, _ = h.Try("ingrest firewall reset"); h.waitAPI(t, time.Minute) })
	h.API(t, "PUT", "/firewall", firewallConfig(), nil)
	if out := h.Run(t, "nft list table inet foreign"); !strings.Contains(out, "9999") {
		t.Fatalf("foreign firewall rules are gone:\n%s", out)
	}
	h.eventually(t, "http://guest.test.lan/", "guest-ok")
}
