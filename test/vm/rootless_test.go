//go:build vm

package vm

import (
	"strings"
	"testing"
	"time"
)

const rootlessCompose = `services:
  web:
    image: ` + testImage + `
    restart: unless-stopped
    command: ["sh", "-c", "mkdir -p /www && echo rootless-ok > /www/index.html && exec httpd -f -p 8080 -h /www"]
    ports:
      - 127.0.0.1:18081:8080
`

const rootlessVolumeCompose = `services:
  writer:
    image: ` + testImage + `
    user: "1000"
    init: true
    command: ["sh", "-c", "echo written > /data/out && exec sleep 600"]
    volumes:
      - ./data:/data
`

type rootlessUser struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	UID     int    `json:"uid"`
	Active  bool   `json:"active"`
	Runtime string `json:"runtime"`
	Error   string `json:"error"`
}

func (h *Host) rootlessUser(t *testing.T, name string) *rootlessUser {
	t.Helper()
	var status struct {
		Users []rootlessUser `json:"users"`
	}
	h.API(t, "GET", "/rootless", nil, &status)
	for i := range status.Users {
		if status.Users[i].Name == name {
			return &status.Users[i]
		}
	}
	return nil
}

func TestRootless(t *testing.T) {
	h := Shared(t)
	h.Job(t, "POST", "/rootless/users", map[string]any{"name": "vmroot", "create": true})
	t.Cleanup(func() {
		if u := h.rootlessUser(t, "vmroot"); u != nil {
			h.API(t, "DELETE", "/rootless/users/"+u.ID, nil, nil)
		}
	})
	u := h.rootlessUser(t, "vmroot")
	if u == nil || !u.Active || u.Error != "" {
		t.Fatalf("rootless user: %+v", u)
	}
	if u.Runtime != "docker@vmroot" {
		t.Fatalf("runtime %q", u.Runtime)
	}

	var created struct {
		JobID string `json:"job_id"`
		Stack struct {
			ID string `json:"id"`
		} `json:"stack"`
	}
	h.API(t, "POST", "/stacks", map[string]any{"name": "rl", "runtime": u.Runtime, "deploy": true, "compose": rootlessCompose, "env": ""}, &created)
	t.Cleanup(func() {
		h.Job(t, "DELETE", "/stacks/"+created.Stack.ID+"?purge=true", nil)
	})
	h.WaitJob(t, created.JobID)

	h.API(t, "POST", "/sites", map[string]any{
		"name": "rl",
		"type": "proxy",
		"spec": map[string]any{
			"domains":   []string{"rl.test.lan"},
			"upstreams": []map[string]any{{"name": "app", "servers": []map[string]any{{"address": "127.0.0.1:18081"}}}},
			"proxy":     map[string]any{"upstream": "app"},
		},
	}, nil)
	h.dropSiteLater(t, "rl")
	h.eventually(t, "http://rl.test.lan/", "rootless-ok")

	owners := strings.Fields(h.Run(t, "ps -eo user:32,cmd | awk '/httpd -f -p 8080/ && !/awk/ {print $1}' | sort -u"))
	if len(owners) == 0 {
		t.Fatal("no container process on the host")
	}
	for _, owner := range owners {
		if owner == "root" {
			t.Fatal("rootless container process runs as host root")
		}
	}
	if out, err := h.Try("su -s /bin/sh vmroot -c 'test -w /var/run/docker.sock && echo writable'"); err == nil && strings.Contains(out, "writable") {
		t.Fatal("rootless user can write the root docker socket")
	}
	if out, err := h.Try("su -s /bin/sh vmroot -c 'cat /opt/ingrest/data/ingrest.db' | wc -c"); err == nil && strings.TrimSpace(out) != "0" {
		t.Fatalf("rootless user reads the panel database: %s bytes", out)
	}

	var writer struct {
		JobID string `json:"job_id"`
		Stack struct {
			ID string `json:"id"`
		} `json:"stack"`
	}
	h.API(t, "POST", "/stacks", map[string]any{"name": "rlvol", "runtime": u.Runtime, "deploy": true, "compose": rootlessVolumeCompose, "env": ""}, &writer)
	t.Cleanup(func() {
		h.Job(t, "DELETE", "/stacks/"+writer.Stack.ID+"?purge=true", nil)
	})
	h.WaitJob(t, writer.JobID)
	h.waitFile(t, "/srv/stacks/rlvol/data/out", "written")
	start := strings.TrimSpace(h.Run(t, "awk -F: '$1==\"vmroot\"{print $2}' /etc/subuid"))
	want := h.Run(t, "echo $(("+start+"+999))")
	if got := h.Run(t, "stat -c %u /srv/stacks/rlvol/data"); strings.TrimSpace(got) != strings.TrimSpace(want) {
		t.Fatalf("volume owner %s, want %s", got, want)
	}

	h.Reboot(t)
	end := time.Now().Add(2 * time.Minute)
	for {
		res, err := h.TryOutside("http://rl.test.lan/")
		if err == nil && res.Status == 200 && strings.Contains(res.Body, "rootless-ok") {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("rootless app did not return after reboot: %+v %v", res, err)
		}
		time.Sleep(2 * time.Second)
	}
	h.Run(t, "ingrest doctor")
}
