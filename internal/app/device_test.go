package app

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/backups/devlink/devlinktest"
)

func TestPairedAppKeepsBackups(t *testing.T) {
	r := newPairRig(t)
	r.sudo()
	pair := func(backups bool) *client {
		t.Helper()
		_, code, _ := r.link(backups)
		status, body := r.app(code).do("POST", "/api/v1/pair", laptop)
		if status != 201 {
			t.Fatalf("pair: %d %v", status, body)
		}
		return r.app(body["key"].(string))
	}
	in := map[string]any{"name": "laptop", "platform": "linux", "schedule": "@daily", "sources": []any{map[string]any{"kind": "panel"}}}
	plain := pair(false)
	if status, body := plain.do("POST", "/api/v1/backups/device", in); status != 403 || body["code"] != "scope" {
		t.Fatalf("without the right: %d %v", status, body)
	}
	app := pair(true)
	if status, body := app.do("GET", "/api/v1/backups/device/sources", nil); status != 200 || len(body["items"].([]any)) == 0 {
		t.Fatalf("sources: %d %v", status, body)
	}
	bad := map[string]any{"name": "laptop", "platform": "linux", "schedule": "often", "sources": in["sources"]}
	if status, body := app.do("POST", "/api/v1/backups/device", bad); status != 422 || !strings.Contains(body["errors"].([]any)[0].(map[string]any)["location"].(string), "body.schedule") {
		t.Fatalf("bad schedule: %d %v", status, body)
	}
	status, made := app.do("POST", "/api/v1/backups/device", in)
	if status != 201 {
		t.Fatalf("create: %d %v", status, made)
	}
	path := "/api/v1/backups/device/" + made["id"].(string)
	if status, body := app.do("GET", path, nil); status != 403 || body["code"] != "storage_key" {
		t.Fatalf("without the key: %d %v", status, body)
	}
	if status, body := app.do("GET", "/api/v1/backups", nil); status != 403 {
		t.Fatalf("the app reads ordinary backups: %d %v", status, body)
	}
	due := func() bool {
		t.Helper()
		status, body := app.do("GET", "/api/v1/summary", nil)
		if status != 200 {
			t.Fatalf("summary: %d %v", status, body)
		}
		list, _ := body["servers"].([]any)[0].(map[string]any)["devices"].([]any)
		return len(list) == 1 && list[0].(map[string]any)["id"] == made["id"] && list[0].(map[string]any)["due"] == true
	}
	if !due() {
		t.Fatal("the app is not told to connect")
	}
	pc := &devlinktest.Device{Dir: t.TempDir()}
	t.Cleanup(pc.Disconnect)
	hc := *app.http
	key := http.Header{"Authorization": {"Bearer " + app.bear}, backups.StorageKeyHeader: {made["storage_key"].(string)}}
	go func() { _ = pc.Connect(context.WithoutCancel(t.Context()), r.base+path+"/channel", &hc, key) }()
	online := func() bool {
		d, err := r.a.Backups.Device(t.Context(), made["id"].(string), made["storage_key"].(string))
		return err == nil && d.Connected
	}
	for end := time.Now().Add(10 * time.Second); !online(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the channel did not open")
		}
	}
	if left, err := os.ReadDir(r.a.Config.Paths.Run + "/devices"); err != nil || len(left) != 1 {
		t.Fatalf("sockets %v: %v", left, err)
	}
	_, log := r.ui.do("GET", "/api/v1/audit?q=createBackupDevice", nil)
	for _, secret := range []string{"storage_key", "password"} {
		if strings.Contains(fmt.Sprint(log), made[secret].(string)) {
			t.Fatalf("the audit log keeps the %s", secret)
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, r.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = key.Clone()
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || online() {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
}
