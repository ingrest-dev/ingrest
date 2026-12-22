//go:build vm

package vm

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func (h *Host) keys(t *testing.T) (string, string) {
	t.Helper()
	status, data, err := h.Request("GET", "/backups/keys", nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("keys: %d %v", status, err)
	}
	text := string(data)
	repo := regexp.MustCompile(`RESTIC_REPOSITORY='([^']+)'`).FindStringSubmatch(text)
	pass := regexp.MustCompile(`RESTIC_PASSWORD='([^']+)'`).FindStringSubmatch(text)
	if repo == nil || pass == nil {
		t.Fatal("no repository in the exported keys")
	}
	return repo[1], pass[1]
}

func TestBackupRestore(t *testing.T) {
	h := Ready(t)
	h.Install(t)
	h.Job(t, "POST", "/webserver/deploy", nil)
	h.API(t, "POST", "/sites", map[string]any{
		"name": "kept",
		"type": "static",
		"spec": map[string]any{"domains": []string{"kept.test.lan"}, "root": "public"},
	}, nil)
	h.WriteFile(t, "/srv/vmdata/a.txt", "original\n")

	var storage, set struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/backups/storages", map[string]any{"name": "local", "kind": "local", "path": "/srv/vm-repo"}, &storage)
	h.API(t, "POST", "/backups/sets", map[string]any{"name": "vm", "enabled": true, "spec": map[string]any{
		"sources":      []map[string]any{{"kind": "path", "path": "/srv/vmdata"}, {"kind": "panel"}},
		"storages":     []string{storage.ID},
		"schedule":     "@daily",
		"keep":         map[string]int{"hourly": 0, "daily": 7, "weekly": 0, "monthly": 0, "yearly": 0},
		"check":        false,
		"test_restore": false,
		"notify":       false,
	}}, &set)
	h.Job(t, "POST", "/backups/sets/"+set.ID+"/run", map[string]string{"kind": "backup"})

	var snapshots struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	h.API(t, "GET", fmt.Sprintf("/backups/sets/%s/snapshots?storage=%s", set.ID, storage.ID), nil, &snapshots)
	if len(snapshots.Items) == 0 {
		t.Fatal("no snapshots after the run")
	}
	snapshot := snapshots.Items[0].ID
	var contents struct {
		Items []struct {
			Key  string `json:"key"`
			Kind string `json:"kind"`
		} `json:"items"`
	}
	h.API(t, "GET", fmt.Sprintf("/backups/sets/%s/snapshots/%s?storage=%s", set.ID, snapshot, storage.ID), nil, &contents)
	var items []string
	for _, it := range contents.Items {
		if it.Kind == "path" {
			items = append(items, it.Key)
		}
	}
	if len(items) == 0 {
		t.Fatalf("no path item in the snapshot: %+v", contents)
	}

	h.WriteFile(t, "/srv/vmdata/a.txt", "damaged\n")
	h.Job(t, "POST", "/backups/sets/"+set.ID+"/restore", map[string]any{"storage": storage.ID, "snapshot": snapshot, "items": items, "mode": "original"})
	if got := strings.TrimSpace(h.Run(t, "cat /srv/vmdata/a.txt")); got != "original" {
		t.Fatalf("restored file: %q", got)
	}

	repo, password := h.keys(t)
	local := filepath.Join(t.TempDir(), "repo.tar")
	h.Run(t, "tar -C "+repo+" -cf /root/repo.tar .")
	h.Get(t, "/root/repo.tar", local)

	h.stopTunnel()
	h = Ready(t)
	h.Install(t)
	if !h.setupRequired(t) {
		t.Fatal("the host was not clean")
	}
	h.Put(t, local, "/root/repo.tar")
	h.Put(t, cmp.Or(os.Getenv("VM_RESTIC"), "/opt/backup/bin/restic"), "/usr/local/bin/restic")
	h.Run(t, "mkdir -p /root/repo && tar -C /root/repo -xf /root/repo.tar")
	h.WriteFile(t, "/root/repo.pass", password)
	h.Run(t, "systemctl stop ingrest && ingrest restore --repo /root/repo --password-file /root/repo.pass && systemctl start ingrest")
	h.waitAPI(t, 2*time.Minute)
	var sites struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	h.API(t, "GET", "/sites", nil, &sites)
	if data, _ := json.Marshal(sites); !strings.Contains(string(data), `"kept"`) {
		t.Fatalf("site was not restored: %s", data)
	}
	type held struct {
		Hold *struct {
			SetID    string `json:"set_id"`
			Set      string `json:"set"`
			Snapshot string `json:"snapshot"`
			Actor    string `json:"actor"`
			Items    []struct {
				Key string `json:"key"`
			} `json:"items"`
		} `json:"restore_hold"`
	}
	var overview held
	h.API(t, "GET", "/backups", nil, &overview)
	hold := overview.Hold
	if hold == nil || hold.SetID != set.ID || hold.Set != "vm" || hold.Actor != "cli" || !strings.HasPrefix(snapshot, hold.Snapshot) ||
		len(hold.Items) != 1 || hold.Items[0].Key != items[0] {
		t.Fatalf("restore hold: %+v", hold)
	}
	h.API(t, "DELETE", "/backups/restore-hold", nil, nil)
	overview = held{}
	h.API(t, "GET", "/backups", nil, &overview)
	if overview.Hold != nil {
		t.Fatalf("hold after resume: %+v", overview.Hold)
	}
	h.Job(t, "POST", "/webserver/deploy", nil)
	h.WriteFile(t, "/srv/sites/kept/public/index.html", "kept-ok\n")
	res := h.Outside(t, "http://kept.test.lan/")
	if res.Status != http.StatusOK || !strings.Contains(res.Body, "kept-ok") {
		t.Fatalf("site after restore: %d %q", res.Status, res.Body)
	}
	h.Run(t, "ingrest doctor")
}
