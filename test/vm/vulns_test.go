//go:build vm

package vm

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

type vulnSources map[string]any

func trivySources(disabled bool) vulnSources {
	return vulnSources{
		"engine": "trivy", "check_minutes": 60, "full_hours": 24, "host": true, "osv": false, "osv_exclude": []string{},
		"kev": true, "epss": true, "db_repositories": []string{"ghcr.io/aquasecurity/trivy-db:2", "mirror.gcr.io/aquasec/trivy-db:2"},
		"disabled": disabled,
	}
}

type vulnStatus struct {
	Engine   string         `json:"engine"`
	Disabled bool           `json:"disabled"`
	Open     map[string]int `json:"open"`
	Targets  []any          `json:"targets"`
}

func (h *Host) vulnStatus(t *testing.T) vulnStatus {
	t.Helper()
	var st vulnStatus
	h.API(t, "GET", "/vulns", nil, &st)
	return st
}

func (h *Host) liveVulnResponses(t *testing.T) int {
	t.Helper()
	var out struct {
		Items []map[string]any `json:"items"`
	}
	h.API(t, "GET", "/vulns/responses?live=true", nil, &out)
	return len(out.Items)
}

func TestVulnsLifecycle(t *testing.T) {
	h := Shared(t)
	var policies map[string]any
	h.API(t, "GET", "/vulns/response", nil, &policies)
	t.Cleanup(func() { h.API(t, "PUT", "/vulns/response", policies, nil) })
	h.API(t, "PUT", "/vulns/response", map[string]any{"max_sites": 3, "exempt": []string{}, "policies": []map[string]any{{
		"name": "Any", "enabled": true, "min_severity": "low", "min_cvss": 0, "signals": map[string]any{"kev": false, "epss": 0, "new_hours": 0},
		"roles": []string{"runtime", "build"}, "include_dev": false, "fix_available": false, "exposure": "any", "sites": []string{}, "packages": []string{},
		"action": "notify", "grace_minutes": 0, "auto_restore": false, "ai": "off", "ai_confidence": 0.8,
	}}}, nil)

	h.API(t, "PUT", "/vulns/sources", trivySources(false), nil)
	h.Job(t, "POST", "/vulns/scan", nil)
	st := h.vulnStatus(t)
	if st.Engine != "trivy" || len(st.Targets) == 0 {
		t.Fatalf("scan found nothing to check: %+v", st)
	}
	found := 0
	for _, n := range st.Open {
		found += n
	}
	if found > 0 && h.liveVulnResponses(t) == 0 {
		t.Fatalf("%d open findings but no live response", found)
	}

	h.API(t, "PUT", "/vulns/sources", trivySources(true), nil)
	live := h.liveVulnResponses(t)
	for end := time.Now().Add(15 * time.Second); live != 0 && time.Now().Before(end); live = h.liveVulnResponses(t) {
		time.Sleep(500 * time.Millisecond)
	}
	if live != 0 {
		t.Fatalf("scanner off, %d responses stay live", live)
	}
	if status, body, err := h.Request("POST", "/vulns/scan", nil); err != nil || status < 400 || status >= 500 {
		t.Fatalf("scan while off: %d %s %v", status, body, err)
	}
	st = h.vulnStatus(t)
	if !st.Disabled || len(st.Targets) == 0 {
		t.Fatalf("turning off must keep the findings readable: %+v", st)
	}

	var dry map[string]any
	h.API(t, "DELETE", "/vulns/data?dry_run=true", nil, &dry)
	if dry["targets"].(float64) == 0 || dry["disk_bytes"].(float64) == 0 {
		t.Fatalf("dry run: %v", dry)
	}
	if strings.TrimSpace(h.Run(t, "test -d /opt/ingrest/data/vulns/cache/db && echo yes")) != "yes" {
		t.Fatal("a dry run removed the database")
	}
	var refs []string
	for _, r := range dry["images"].([]any) {
		refs = append(refs, r.(string))
	}
	h.Run(t, "docker save -o /root/trivy-image.tar "+strings.Join(refs, " "))
	var purge struct {
		Images []string `json:"images"`
		Errors []string `json:"errors"`
	}
	h.API(t, "DELETE", "/vulns/data", nil, &purge)
	if len(purge.Errors) > 0 || len(purge.Images) == 0 {
		t.Fatalf("purge: %+v", purge)
	}
	for _, ref := range purge.Images {
		if _, err := h.Try("docker image inspect " + ref); err == nil {
			t.Fatalf("image %s is still there", ref)
		}
	}
	if out, _ := h.Try("test -e /opt/ingrest/data/vulns && echo left"); strings.Contains(out, "left") {
		t.Fatal("the data directory is still there")
	}
	st = h.vulnStatus(t)
	if st.Engine != "" || st.Disabled || len(st.Targets) != 0 {
		t.Fatalf("after purge: %+v", st)
	}
	if status, _, _ := h.Request("POST", "/vulns/scan", nil); status == http.StatusAccepted {
		t.Fatal("a scan started without an engine")
	}

	h.Run(t, "docker load -q -i /root/trivy-image.tar >/dev/null && rm /root/trivy-image.tar")
	h.Run(t, linkData("vulns/cache"))
	h.API(t, "PUT", "/vulns/sources", trivySources(false), nil)
	h.Job(t, "POST", "/vulns/scan", nil)
	st = h.vulnStatus(t)
	if st.Engine != "trivy" || len(st.Targets) == 0 {
		t.Fatalf("scan after purge: %+v", st)
	}
	useTrivy(t, h.MCP(t))
}
