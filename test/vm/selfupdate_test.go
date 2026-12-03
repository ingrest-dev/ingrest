//go:build vm

package vm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/minisign"
)

const (
	chanDir  = "/root/selfupdate-chan"
	chanPort = "18099"
	goodV    = "9.0.0-dev.1.gselfup"
	goodV2   = "9.0.0-dev.2.gselfup"
	badV     = "9.0.1-dev.1.gbad"
)

type selfUpdateChannel struct {
	h   *Host
	sec *minisign.SecretKey
	dir string
}

func (c *selfUpdateChannel) publish(t *testing.T, ver, binary string, at time.Time) {
	t.Helper()
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	manifest, err := json.Marshal(map[string]any{
		"version": ver, "channel": "stable", "published_at": at.UTC(),
		"assets": map[string]any{runtime.GOOS + "_" + runtime.GOARCH: map[string]any{"url": ver, "sha256": hex.EncodeToString(sum[:]), "size": len(data)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{"stable.json": manifest, "stable.json.minisig": []byte(c.sec.Sign(manifest, "file:stable.json"))} {
		if err := os.WriteFile(filepath.Join(c.dir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
		c.h.Put(t, filepath.Join(c.dir, name), chanDir+"/"+name)
	}
	c.h.Put(t, binary, chanDir+"/"+ver)
}

func buildVersion(t *testing.T, ver string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "ingrest")
	cmd := exec.CommandContext(context.Background(), "go", "build", "-trimpath", "-ldflags", "-s -w -X github.com/ingrest-dev/ingrest/internal/version.Version="+ver, "-o", out, "./cmd/ingrest")
	cmd.Dir = "../.."
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", ver, err, data)
	}
	return out
}

func (h *Host) panelVersion() string {
	status, data, err := h.Request("GET", "/panel/update", nil)
	if err != nil || status != 200 {
		return ""
	}
	var st struct {
		Current string `json:"current"`
	}
	if json.Unmarshal(data, &st) != nil {
		return ""
	}
	return st.Current
}

func (h *Host) waitVersion(t *testing.T, want string, limit time.Duration) {
	t.Helper()
	end := time.Now().Add(limit)
	for h.panelVersion() != want {
		if time.Now().After(end) {
			out, _ := h.Try("systemctl status ingrest --no-pager | head -5; /opt/ingrest/bin/ingrest version")
			t.Fatalf("panel did not come back on %s:\n%s", want, out)
		}
		time.Sleep(2 * time.Second)
	}
}

func (h *Host) updateAuto(t *testing.T) string {
	t.Helper()
	var st struct {
		Auto string `json:"auto"`
	}
	h.API(t, "GET", "/panel/update", nil, &st)
	return st.Auto
}

func (h *Host) previousRelease(t *testing.T) (map[string]any, bool) {
	t.Helper()
	out, err := h.Try("cat /opt/ingrest/data/updates/previous/release.json")
	if err != nil {
		return nil, false
	}
	var p map[string]any
	if json.Unmarshal([]byte(out), &p) != nil {
		t.Fatalf("release.json: %s", out)
	}
	return p, true
}

func (h *Host) waitConfirmed(t *testing.T, from, installed string) {
	t.Helper()
	end := time.Now().Add(2 * time.Minute)
	for {
		p, ok := h.previousRelease(t)
		if ok && p["confirmed"] == true && p["version"] == from && p["installed"] == installed && !h.guardArmed() {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("update not confirmed or guards still armed (%v): %v", h.guardArmed(), p)
		}
		time.Sleep(3 * time.Second)
	}
}

func (h *Host) guardArmed() bool {
	out, _ := h.Try("test -e /etc/systemd/system/ingrest-update-guard-boot.timer && echo armed; systemctl is-active ingrest-update-guard.timer")
	return strings.Contains(out, "armed") || strings.Contains(out, "\nactive") || strings.HasPrefix(out, "active")
}

func TestPanelSelfUpdate(t *testing.T) {
	good, good2 := buildVersion(t, goodV), buildVersion(t, goodV2)
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad")
	if err := os.WriteFile(bad, []byte("#!/bin/sh\nif [ \"$1\" = version ]; then echo "+badV+"; exit 0; fi\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pub, sec, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(pub.String())
	key := lines[len(lines)-1]
	h := Ready(t)
	h.Install(t)
	base := strings.TrimSpace(h.Run(t, "/opt/ingrest/bin/ingrest version"))
	h.Run(t, "mkdir -p "+chanDir+" && systemd-run --unit=vmtest-chan --collect python3 -m http.server "+chanPort+" --bind 127.0.0.1 --directory "+chanDir)
	t.Cleanup(func() { _, _ = h.Try("systemctl stop vmtest-chan") })
	h.Run(t, "c=/opt/ingrest/etc/config.yaml; printf 'update:\\n  url: http://127.0.0.1:"+chanPort+"\\n  public_key: "+key+"\\n' >> $c; systemctl restart ingrest")
	h.waitAPI(t, time.Minute)
	c := &selfUpdateChannel{h: h, sec: sec, dir: dir}
	now := time.Now()
	var created struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
	}
	h.adminSession(t).want(t, http.StatusCreated, "POST", "/api/v1/tokens", map[string]any{"name": "vm-revoked", "scopes": []string{"sites:read"}}, &created)
	tok := created.Item
	if tok.ID == "" {
		t.Fatal("token created without an id")
	}

	t.Log("a signed release installs, restarts and confirms")
	c.publish(t, goodV, good, now)
	h.API(t, "POST", "/panel/update/check", nil, nil)
	if auto := h.updateAuto(t); auto != "off" {
		t.Fatalf("auto %q before the update", auto)
	}
	var job struct {
		JobID string `json:"job_id"`
	}
	h.API(t, "POST", "/panel/update/apply", nil, &job)
	h.waitVersion(t, goodV, 5*time.Minute)
	h.waitConfirmed(t, base, goodV)
	if out, _ := h.Try("test -e /etc/systemd/system/ingrest-update-guard-boot.timer && echo armed"); strings.Contains(out, "armed") {
		t.Fatal("boot guard left after the confirmation")
	}
	if out, _ := h.Try("systemctl is-active ingrest-update-guard.timer"); strings.TrimSpace(out) == "active" {
		t.Fatal("rollback guard still armed after the confirmation")
	}
	h.API(t, "PUT", "/panel/update", map[string]string{"channel": "stable", "auto": "security"}, nil)
	h.adminSession(t).want(t, http.StatusNoContent, "DELETE", "/api/v1/tokens/"+tok.ID, nil, nil)
	var access struct {
		Port int `json:"port"`
	}
	h.API(t, "GET", "/panel/access", nil, &access)
	h.API(t, "PUT", "/panel/access", map[string]any{"port": access.Port, "public": map[string]any{"enabled": true, "domain": "hooks.selfupdate.example"}}, nil)

	t.Log("a rollback over the same schema restores the binary and keeps the live database")
	if status, data, err := h.Request("POST", "/panel/update/rollback", nil); err == nil && status >= 300 {
		t.Fatalf("rollback: %d %s", status, data)
	}
	h.waitVersion(t, base, 3*time.Minute)
	if auto := h.updateAuto(t); auto != "security" {
		t.Fatalf("auto %q after the rollback: the live database was not kept", auto)
	}
	if got := strings.TrimSpace(h.Run(t, "cat /opt/ingrest/data/updates/skip")); got != goodV {
		t.Fatalf("skip %q", got)
	}
	var tokens struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	h.adminSession(t).want(t, http.StatusOK, "GET", "/api/v1/tokens", nil, &tokens)
	for _, it := range tokens.Items {
		if it.ID == tok.ID {
			t.Fatal("a token revoked after the update came back with the database snapshot")
		}
	}
	var after struct {
		Public struct {
			Domain string `json:"domain"`
		} `json:"public"`
	}
	h.API(t, "GET", "/panel/access", nil, &after)
	if after.Public.Domain != "hooks.selfupdate.example" {
		t.Fatalf("public domain %q after the rollback: config.yaml and the database disagree", after.Public.Domain)
	}
	if _, ok := h.previousRelease(t); ok {
		t.Fatal("rollback point kept after the rollback")
	}

	t.Log("a rollback over a migrated schema restores the snapshot with the live credentials")
	pg := h.newPg(t, "rbk", 0)
	c.publish(t, goodV2, good2, now.Add(30*time.Second))
	h.API(t, "POST", "/panel/update/check", nil, nil)
	h.API(t, "POST", "/panel/update/apply", nil, &job)
	h.waitVersion(t, goodV2, 5*time.Minute)
	h.waitConfirmed(t, base, goodV2)
	h.API(t, "PUT", "/panel/update", map[string]string{"channel": "stable", "auto": "off"}, nil)
	h.API(t, "POST", "/postgres/"+pg.ID+"/roles/postgres/rotate", nil, nil)
	h.API(t, "GET", "/postgres/"+pg.ID+"/databases", nil, nil)
	h.Run(t, `python3 -c 'import json; p = "/opt/ingrest/data/updates/previous/release.json"; d = json.load(open(p)); d["schema"] -= 1; json.dump(d, open(p, "w"))'`)
	if status, data, err := h.Request("POST", "/panel/update/rollback", nil); err == nil && status >= 300 {
		t.Fatalf("rollback: %d %s", status, data)
	}
	h.waitVersion(t, base, 3*time.Minute)
	if auto := h.updateAuto(t); auto != "security" {
		t.Fatalf("auto %q after the rollback: the database snapshot was not restored", auto)
	}
	if status, data, err := h.Request("GET", "/postgres/"+pg.ID+"/databases", nil); err != nil || status != http.StatusOK {
		t.Fatalf("instance after the rollback (password rotated after the update): %d %v %s", status, err, data)
	}

	t.Log("a release that never starts is rolled back by the guard")
	c.publish(t, badV, bad, now.Add(time.Minute))
	h.API(t, "POST", "/panel/update/check", nil, nil)
	h.API(t, "POST", "/panel/update/apply", nil, &job)
	end := time.Now().Add(3 * time.Minute)
	for strings.TrimSpace(h.Run(t, "/opt/ingrest/bin/ingrest version || true")) != badV {
		if time.Now().After(end) {
			t.Fatal("the broken release was not installed")
		}
		time.Sleep(2 * time.Second)
	}
	if out := h.Run(t, "ls /etc/systemd/system/; systemctl list-timers --all --no-pager"); !strings.Contains(out, "ingrest-update-guard-boot.timer") || !strings.Contains(out, "ingrest-update-guard.timer") {
		t.Fatalf("guards not armed for the broken release:\n%s", out)
	}
	end = time.Now().Add(2 * time.Minute)
	for h.panelVersion() != "" {
		if time.Now().After(end) {
			t.Fatal("the panel did not restart into the broken release")
		}
		time.Sleep(2 * time.Second)
	}
	h.Run(t, "systemd-run --unit=vmtest-lock --collect flock /opt/ingrest/data/updates/.lock sleep 20")
	h.Run(t, "sleep 1; systemctl start ingrest-update-guard.service")
	h.waitVersion(t, base, 4*time.Minute)
	if out := h.Run(t, "journalctl -u ingrest-update-guard --no-pager"); !strings.Contains(out, "a panel update is running") {
		t.Fatalf("the guard did not meet the held lock first:\n%s", out)
	}
	end = time.Now().Add(time.Minute)
	for {
		out, _ := h.Try("systemctl is-active ingrest-update-guard.service")
		if s := strings.TrimSpace(out); s != "active" && s != "activating" {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the guard run did not end")
		}
		time.Sleep(time.Second)
	}
	if got := strings.TrimSpace(h.Run(t, "cat /opt/ingrest/data/updates/skip")); got != badV {
		out, _ := h.Try("journalctl -u ingrest-update-guard -u ingrest-update-guard-boot -u ingrest --no-pager -n 60; cat /opt/ingrest/data/updates/history.pending; ls -la /opt/ingrest/data/updates")
		t.Fatalf("skip %q after the guard:\n%s", got, out)
	}
	if out, _ := h.Try("test -e /etc/systemd/system/ingrest-update-guard-boot.timer && echo armed"); strings.Contains(out, "armed") {
		t.Fatal("boot guard left after the guard rollback")
	}
	if _, ok := h.previousRelease(t); ok {
		t.Fatal("rollback point kept after the guard rollback")
	}
	h.Run(t, "ingrest doctor")
}
