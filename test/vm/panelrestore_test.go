//go:build vm

package vm

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type panelRestoreSource struct {
	ID        string `json:"id"`
	Set       string `json:"set"`
	Problem   string `json:"problem"`
	Snapshots []struct {
		ID    string `json:"id"`
		Panel bool   `json:"panel"`
	} `json:"snapshots"`
}

type panelRestoreOverview struct {
	Hold *struct {
		Set   string `json:"set"`
		Actor string `json:"actor"`
	} `json:"restore_hold"`
	Failed *struct {
		SetID string `json:"set_id"`
		Error string `json:"error"`
	} `json:"restore_failed"`
}

func TestPanelRestoreUI(t *testing.T) {
	a := Ready(t)
	a.Install(t)
	a.Job(t, "POST", "/webserver/deploy", nil)
	b := secondHost(t)

	adminA := a.adminEnroll(t)
	a.API(t, "POST", "/sites", map[string]any{
		"name": "kept",
		"type": "static",
		"spec": map[string]any{"domains": []string{"kept.test.lan"}, "root": "public"},
	}, nil)
	var storage, set struct {
		ID string `json:"id"`
	}
	a.API(t, "POST", "/backups/storages", map[string]any{"name": "local", "kind": "local", "path": "/srv/vm-repo"}, &storage)
	a.API(t, "POST", "/backups/sets", map[string]any{"name": "vm", "enabled": true, "spec": map[string]any{
		"sources":      []map[string]any{{"kind": "panel"}},
		"storages":     []string{storage.ID},
		"schedule":     "@daily",
		"keep":         map[string]int{"hourly": 0, "daily": 7, "weekly": 0, "monthly": 0, "yearly": 0},
		"check":        false,
		"test_restore": false,
		"notify":       false,
	}}, &set)
	a.Job(t, "POST", "/backups/sets/"+set.ID+"/run", map[string]string{"kind": "backup"})
	var export struct {
		Text     string `json:"text"`
		Complete bool   `json:"complete"`
	}
	a.API(t, "GET", "/backups/exports/keys", nil, &export)
	if !export.Complete || !strings.Contains(export.Text, "RESTIC_PASSWORD") {
		t.Fatalf("keys export: %+v", export)
	}
	local := filepath.Join(t.TempDir(), "repo.tar")
	a.Run(t, "tar -C /srv/vm-repo -cf /root/repo.tar .")
	a.Get(t, "/root/repo.tar", local)
	b.Put(t, local, "/root/repo.tar")
	b.Run(t, "mkdir -p /srv/vm-repo && tar -C /srv/vm-repo -xf /root/repo.tar")

	sb := b.adminSession(t)
	entry := b.admin.entry
	var found struct {
		Sources []panelRestoreSource `json:"sources"`
	}
	sb.want(t, http.StatusOK, "POST", "/api/v1/backups/panel-restore/inspect", map[string]string{"keys": export.Text}, &found)
	var source panelRestoreSource
	for _, s := range found.Sources {
		if s.Set == "vm" {
			source = s
		}
	}
	if source.ID == "" || source.Problem != "" || len(source.Snapshots) != 1 || !source.Snapshots[0].Panel {
		t.Fatalf("sources: %+v", found.Sources)
	}
	stage := func(s *browser) string {
		t.Helper()
		var started struct {
			JobID string `json:"job_id"`
		}
		s.want(t, http.StatusAccepted, "POST", "/api/v1/backups/panel-restore/stage",
			map[string]string{"keys": export.Text, "source": source.ID, "snapshot": source.Snapshots[0].ID}, &started)
		b.WaitJob(t, started.JobID)
		var report struct {
			Account struct {
				Username  string `json:"username"`
				TwoFactor bool   `json:"two_factor"`
			} `json:"account"`
			Backup struct {
				Sites int `json:"sites"`
			} `json:"backup"`
			Lockouts []any  `json:"lockouts"`
			Stage    string `json:"stage"`
		}
		s.want(t, http.StatusOK, "GET", "/api/v1/backups/panel-restore", nil, &report)
		if report.Account.Username != "admin" || !report.Account.TwoFactor || report.Backup.Sites != 1 || len(report.Lockouts) != 0 || report.Stage == "" {
			t.Fatalf("report: %+v", report)
		}
		return report.Stage
	}
	apply := func(s *browser, stage string) {
		t.Helper()
		before := b.instance(t)
		var started struct {
			JobID string `json:"job_id"`
		}
		s.want(t, http.StatusAccepted, "POST", "/api/v1/backups/panel-restore/apply", map[string]any{"stage": stage, "keep_address": true}, &started)
		end := time.Now().Add(3 * time.Minute)
		for {
			if now := b.instance(t); now != "" && now != before {
				return
			}
			if code, data, err := b.Request("GET", "/jobs/"+started.JobID, nil); err == nil && code == http.StatusOK {
				var job struct {
					Status string `json:"status"`
					Error  string `json:"error"`
				}
				if json.Unmarshal(data, &job) == nil && job.Status != "queued" && job.Status != "running" && job.Status != "succeeded" {
					t.Fatalf("apply job %s: %s", job.Status, job.Error)
				}
			}
			if time.Now().After(end) {
				t.Fatal("the panel did not restart after the restore")
			}
			time.Sleep(time.Second)
		}
	}
	signIn := func() *browser {
		t.Helper()
		s := newBrowser(t, sb.base)
		s.want(t, http.StatusOK, "GET", entry, nil, nil)
		var login step
		s.want(t, http.StatusOK, "POST", "/api/v1/auth/login", map[string]string{"username": "admin", "password": adminPassword}, &login)
		var session struct {
			CSRF string `json:"csrf_token"`
		}
		s.want(t, http.StatusOK, "POST", "/api/v1/auth/login/totp", map[string]string{"challenge": login.Challenge, "code": adminA.nextCode(t)}, &session)
		s.csrf = session.CSRF
		s.want(t, http.StatusOK, "POST", "/api/v1/account/sudo/totp", map[string]string{"code": adminA.nextCode(t)}, nil)
		return s
	}

	apply(sb, stage(sb))
	var status struct {
		Authenticated bool `json:"authenticated"`
	}
	sb.want(t, http.StatusOK, "GET", "/api/v1/auth/status", nil, &status)
	if status.Authenticated {
		t.Fatal("the session of the replaced panel still works")
	}
	sa := signIn()
	var sites struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	b.API(t, "GET", "/sites", nil, &sites)
	if data, _ := json.Marshal(sites); !strings.Contains(string(data), `"kept"`) {
		t.Fatalf("site was not restored: %s", data)
	}
	var overview panelRestoreOverview
	b.API(t, "GET", "/backups", nil, &overview)
	if overview.Hold == nil || overview.Hold.Set != "vm" || overview.Hold.Actor != "admin" || overview.Failed != nil {
		t.Fatalf("after the restore: %+v %+v", overview.Hold, overview.Failed)
	}
	b.waitSwap(t, "confirmed", 2*time.Minute)
	b.Run(t, "test -e /opt/ingrest/data/ingrest.db.pre-restore && test -d /opt/ingrest/etc.pre-restore")
	b.API(t, "DELETE", "/backups/restore-hold", nil, nil)
	b.Job(t, "POST", "/webserver/deploy", nil)
	b.WriteFile(t, "/srv/sites/kept/public/index.html", "kept-ok\n")
	if res := b.Outside(t, "http://kept.test.lan/"); res.Status != http.StatusOK || !strings.Contains(res.Body, "kept-ok") {
		t.Fatalf("site after restore: %d %q", res.Status, res.Body)
	}

	next := stage(sa)
	b.WriteFile(t, "/etc/systemd/system/ingrest.service.d/restore-fault.conf",
		"[Service]\nExecStartPre=/bin/sh -c '! grep -qs swapped /opt/ingrest/data/restore/swap.json'\n")
	b.Run(t, "systemctl daemon-reload")
	t.Cleanup(func() {
		_, _ = b.Try("rm -f /etc/systemd/system/ingrest.service.d/restore-fault.conf && systemctl daemon-reload")
	})
	apply(sa, next)
	b.waitSwap(t, "undone", time.Minute)
	sa.want(t, http.StatusOK, "GET", "/api/v1/auth/status", nil, &status)
	if !status.Authenticated {
		t.Fatal("the session was lost although the restore was put back")
	}
	overview = panelRestoreOverview{}
	b.API(t, "GET", "/backups", nil, &overview)
	if overview.Failed == nil || overview.Failed.SetID != set.ID || !strings.Contains(overview.Failed.Error, "start the restored panel") {
		t.Fatalf("failure after the put-back: %+v", overview.Failed)
	}
	sa.want(t, http.StatusNoContent, "DELETE", "/api/v1/backups/restore-failed", nil, nil)
	b.Run(t, "ingrest doctor")

	ownRollback(t, a, adminA, set.ID, storage.ID)
}

func ownRollback(t *testing.T, a *Host, admin adminLogin, setID, storageID string) {
	t.Helper()
	a.API(t, "POST", "/sites", map[string]any{
		"name": "later", "type": "static",
		"spec": map[string]any{"domains": []string{"later.test.lan"}, "root": "public"},
	}, nil)
	var snaps struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	a.API(t, "GET", "/backups/sets/"+setID+"/snapshots?storage="+storageID, nil, &snaps)
	if len(snaps.Items) == 0 {
		t.Fatal("no snapshot of the own set")
	}
	s := admin.browser
	s.want(t, http.StatusOK, "POST", "/api/v1/account/sudo/totp", map[string]string{"code": admin.nextCode(t)}, nil)
	var started struct {
		JobID string `json:"job_id"`
	}
	s.want(t, http.StatusAccepted, "POST", "/api/v1/backups/sets/"+setID+"/panel-restore",
		map[string]string{"storage": storageID, "snapshot": snaps.Items[0].ID}, &started)
	a.WaitJob(t, started.JobID)
	var report struct {
		Stage   string `json:"stage"`
		Purpose string `json:"purpose"`
		Backup  struct {
			Sites int `json:"sites"`
		} `json:"backup"`
	}
	s.want(t, http.StatusOK, "GET", "/api/v1/backups/panel-restore", nil, &report)
	if report.Stage == "" || report.Purpose == "import" || report.Backup.Sites != 1 {
		t.Fatalf("own rollback report: %+v", report)
	}
	before := a.instance(t)
	s.want(t, http.StatusAccepted, "POST", "/api/v1/backups/panel-restore/apply", map[string]any{"stage": report.Stage, "keep_address": true}, &started)
	end := time.Now().Add(3 * time.Minute)
	for {
		if now := a.instance(t); now != "" && now != before {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the panel did not restart after its own rollback")
		}
		time.Sleep(time.Second)
	}
	a.waitSwap(t, "confirmed", 2*time.Minute)
	var sites struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	a.API(t, "GET", "/sites", nil, &sites)
	data, _ := json.Marshal(sites)
	if !strings.Contains(string(data), `"kept"`) || strings.Contains(string(data), `"later"`) {
		t.Fatalf("sites after the own rollback: %s", data)
	}
	a.API(t, "DELETE", "/backups/restore-hold", nil, nil)
}

func (h *Host) instance(t *testing.T) string {
	t.Helper()
	status, data, err := h.Request("GET", "/auth/status", nil)
	if err != nil || status != http.StatusOK {
		return ""
	}
	var out struct {
		Instance string `json:"instance"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out.Instance
}

func (h *Host) waitSwap(t *testing.T, state string, limit time.Duration) {
	t.Helper()
	end := time.Now().Add(limit)
	for {
		out, _ := h.Try("cat /opt/ingrest/data/restore/swap.json")
		if strings.Contains(out, `"state":"`+state+`"`) {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("swap journal never reached %s: %s", state, out)
		}
		time.Sleep(2 * time.Second)
	}
}
