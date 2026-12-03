//go:build vm

package vm

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

const failureSite = "http://failure.test.lan/"

func failureHost(t *testing.T) *Host {
	t.Helper()
	h := Shared(t)
	h.addSite(t, "failure", "failure.test.lan")
	h.WriteFile(t, "/srv/sites/failure/public/index.html", "failure-ok\n")
	h.siteServes(t)
	return h
}

func (h *Host) addSite(t *testing.T, name, domain string) string {
	t.Helper()
	var created struct {
		Site struct {
			ID string `json:"id"`
		} `json:"site"`
	}
	h.API(t, "POST", "/sites", map[string]any{
		"name": name,
		"type": "static",
		"spec": map[string]any{"domains": []string{domain}, "root": "public"},
	}, &created)
	h.dropSiteLater(t, name)
	return created.Site.ID
}

func (h *Host) dropSiteLater(t *testing.T, name string) {
	t.Helper()
	t.Cleanup(func() {
		var sites struct {
			Items []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"items"`
		}
		h.API(t, "GET", "/sites", nil, &sites)
		for _, s := range sites.Items {
			if s.Name == name {
				h.API(t, "DELETE", "/sites/"+s.ID, nil, nil)
			}
		}
	})
}

func (h *Host) siteServes(t *testing.T) {
	t.Helper()
	res := h.Outside(t, failureSite)
	if res.Status != http.StatusOK || !strings.Contains(res.Body, "failure-ok") {
		t.Fatalf("site: %d %q", res.Status, res.Body)
	}
}

func (h *Host) eventuallyServes(t *testing.T, limit time.Duration) {
	t.Helper()
	end := time.Now().Add(limit)
	for {
		res, err := h.TryOutside(failureSite)
		if err == nil && res.Status == http.StatusOK && strings.Contains(res.Body, "failure-ok") {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("site did not come back: %+v %v", res, err)
		}
		time.Sleep(time.Second)
	}
}

func TestPanelCrash(t *testing.T) {
	h := failureHost(t)
	h.Run(t, "systemctl kill -s KILL ingrest; systemctl stop ingrest")
	h.siteServes(t)
	h.Run(t, "systemctl start ingrest")
	h.waitAPI(t, time.Minute)
	h.siteServes(t)
	h.Run(t, "ingrest doctor")
}

func TestReboot(t *testing.T) {
	h := failureHost(t)
	h.Reboot(t)
	h.eventuallyServes(t, 2*time.Minute)
	h.Run(t, "ingrest doctor")
}

func TestDockerDown(t *testing.T) {
	h := failureHost(t)
	h.Run(t, "systemctl stop docker.socket docker")
	h.API(t, "GET", "/auth/status", nil, nil)
	if status, data, err := h.Request("GET", "/webserver", nil); err != nil || status >= 500 {
		t.Fatalf("web server status with docker down: %d %v\n%s", status, err, data)
	}
	if status, data, err := h.Request("GET", "/containers", nil); err != nil {
		t.Fatalf("containers with docker down: %d %v\n%s", status, err, data)
	}
	h.Run(t, "systemctl start docker")
	h.eventuallyServes(t, 2*time.Minute)
	h.Run(t, "ingrest doctor")
}

func TestDiskFull(t *testing.T) {
	h := failureHost(t)
	h.Run(t, "fallocate -l \"$(df --output=avail -B1 / | tail -1)\" /fill || true; dd if=/dev/zero of=/fill2 bs=1M 2>/dev/null || true; df / | tail -1")
	h.siteServes(t)
	missing := h.Outside(t, failureSite+"zz-missing")
	if missing.Status != http.StatusNotFound || missing.Body == "" {
		t.Fatalf("stub page on a full disk: %d %q", missing.Status, missing.Body)
	}
	h.API(t, "GET", "/auth/status", nil, nil)
	t.Cleanup(func() {
		_, _ = h.Try("rm -f /fill /fill2")
	})
	body := map[string]any{
		"name": "second",
		"type": "static",
		"spec": map[string]any{"domains": []string{"second.test.lan"}, "root": "public"},
	}
	status, data, err := h.Request("POST", "/sites", body)
	t.Logf("create on a full disk: %d %v %s", status, err, data)
	h.siteServes(t)

	h.Run(t, "rm -f /fill /fill2; sync")
	h.API(t, "GET", "/auth/status", nil, nil)
	if status >= 300 {
		h.API(t, "POST", "/sites", body, nil)
	}
	h.dropSiteLater(t, "second")
	h.WriteFile(t, "/srv/sites/second/public/index.html", "second-ok\n")
	res := h.Outside(t, "http://second.test.lan/")
	if res.Status != http.StatusOK || !strings.Contains(res.Body, "second-ok") {
		t.Fatalf("site after the disk was freed: %d %q", res.Status, res.Body)
	}
	h.siteServes(t)
	h.Run(t, "ingrest doctor")
}
