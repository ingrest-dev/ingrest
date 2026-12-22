//go:build vm

package vm

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func (h *Host) inApp(t *testing.T, command string) (string, error) {
	t.Helper()
	return h.Try("docker exec egress-app sh -c '" + command + "'")
}

func (h *Host) wantFetch(t *testing.T, target string, ok bool) {
	t.Helper()
	h.wantApp(t, target, "wget -q -T 4 -O /dev/null "+target, ok)
}

func (h *Host) wantConnect(t *testing.T, addr string, ok bool) {
	t.Helper()
	h.wantApp(t, addr, "nc -z -w 4 "+strings.Replace(addr, ":", " ", 1), ok)
}

func (h *Host) wantApp(t *testing.T, target, command string, ok bool) {
	t.Helper()
	end := time.Now().Add(20 * time.Second)
	for {
		_, err := h.inApp(t, command)
		if (err == nil) == ok {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("fetch %s: ok=%v, want %v", target, err == nil, ok)
		}
		time.Sleep(time.Second)
	}
}

func TestEgress(t *testing.T) {
	h := Ready(t)
	h.Install(t)

	var plan struct {
		Blockers []any `json:"blockers"`
	}
	h.API(t, "POST", "/outbound/dns/plan", map[string]any{"enable": true, "restart": true}, &plan)
	if len(plan.Blockers) != 0 {
		t.Fatalf("dns plan: %v", plan.Blockers)
	}
	h.Job(t, "POST", "/outbound/dns/apply", map[string]any{"enable": true, "restart": true})
	t.Cleanup(func() { h.undoJob(t, "/outbound/dns/apply", map[string]any{"enable": false, "restart": true}) })
	h.want(t, "POST", "/outbound/connections/apply", map[string]any{"enable": true}, http.StatusUnprocessableEntity, "invalid")
	h.Job(t, "POST", "/runtime/agent/apply", map[string]any{"enable": true})
	t.Cleanup(func() { h.undoJob(t, "/runtime/agent/apply", map[string]any{"enable": false}) })
	h.Job(t, "POST", "/outbound/connections/apply", map[string]any{"enable": true})
	t.Cleanup(func() {
		_, _, _ = h.Request("DELETE", "/outbound/policies?workload="+url.QueryEscape("container:egress-app"), nil)
		h.undoJob(t, "/outbound/connections/apply", map[string]any{"enable": false})
	})
	h.Run(t, "systemctl is-active ingrest-dns && nft list table inet ingrest-egress >/dev/null")

	h.Run(t, "docker run -d --init --name egress-app --restart unless-stopped "+testImage+" sleep 86400")
	t.Cleanup(func() { _, _ = h.Try("docker rm -f egress-app") })
	resolv, err := h.inApp(t, "cat /etc/resolv.conf")
	if err != nil || !strings.Contains(resolv, "10.253.") {
		t.Fatalf("container resolver: %q %v", resolv, err)
	}
	h.wantFetch(t, "http://example.com/", true)
	h.wantFetch(t, "http://github.com/", true)

	workload := "container:egress-app"
	h.wantDestination(t, workload, "example.com")
	var names struct {
		Items []struct {
			Name     string `json:"name"`
			Workload string `json:"workload"`
		} `json:"items"`
	}
	end := time.Now().Add(2 * time.Minute)
	for found := false; !found; {
		h.API(t, "GET", "/outbound/names", nil, &names)
		for _, n := range names.Items {
			if strings.Contains(n.Name, "example.com") {
				found = true
				if n.Workload != "" {
					workload = n.Workload
				}
			}
		}
		if !found && time.Now().After(end) {
			t.Fatalf("query is not recorded: %+v", names.Items)
		}
		time.Sleep(2 * time.Second)
	}

	var rule struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/outbound/rules", map[string]any{"workload": workload, "name": "github.com", "action": "block", "enabled": true}, &rule)
	h.wantFetch(t, "http://github.com/", false)
	h.API(t, "DELETE", "/outbound/rules/"+rule.ID, nil, nil)

	path := "/outbound/policies?workload=" + url.QueryEscape(workload)
	h.API(t, "PUT", path, map[string]any{"mode": "enforce", "domains": []string{"example.com"}, "cidrs": []string{}}, nil)
	h.wantFetch(t, "http://example.com/", true)
	h.wantFetch(t, "http://github.com/", false)
	h.wantConnect(t, "1.1.1.1:80", false)

	h.want(t, "POST", "/outbound/connections/apply", map[string]any{"enable": false}, http.StatusUnprocessableEntity, "invalid")

	h.Run(t, "docker restart egress-app")
	h.wantFetch(t, "http://example.com/", true)
	h.wantConnect(t, "1.1.1.1:80", false)

	h.API(t, "DELETE", path, nil, nil)
	h.wantConnect(t, "1.1.1.1:80", true)

	h.Job(t, "POST", "/outbound/connections/apply", map[string]any{"enable": false})
	if _, err := h.Try("nft list table inet ingrest-egress"); err == nil {
		t.Fatal("connection tracking left its table")
	}
	h.Job(t, "POST", "/outbound/dns/apply", map[string]any{"enable": false, "restart": true})
	if out, err := h.Try("grep -c 10.253 /etc/docker/daemon.json"); err == nil && strings.TrimSpace(out) != "0" {
		t.Fatalf("daemon.json keeps the resolver: %s", out)
	}
	h.Run(t, "docker restart egress-app")
	h.wantFetch(t, "http://example.com/", true)
	h.Job(t, "POST", "/runtime/agent/apply", map[string]any{"enable": false})
	h.Run(t, "ingrest doctor")
}

func (h *Host) wantDestination(t *testing.T, workload, host string) {
	t.Helper()
	end := time.Now().Add(90 * time.Second)
	for {
		var list struct {
			Items []struct {
				Host string `json:"host"`
			} `json:"items"`
		}
		h.API(t, "GET", "/outbound/destinations?workload="+url.QueryEscape(workload), nil, &list)
		for _, d := range list.Items {
			if d.Host == host {
				return
			}
		}
		if time.Now().After(end) {
			t.Fatalf("no connection of %s to %s seen: %+v", workload, host, list.Items)
		}
		_, _ = h.inApp(t, "wget -q -T 4 -O /dev/null http://"+host+"/")
		time.Sleep(3 * time.Second)
	}
}

func (h *Host) undoJob(t *testing.T, path string, body any) {
	if !t.Failed() {
		return
	}
	status, data, err := h.Request("POST", path, body)
	var started struct {
		JobID string `json:"job_id"`
	}
	if err != nil || status != http.StatusAccepted || json.Unmarshal(data, &started) != nil {
		t.Logf("undo %s: %d %v %s", path, status, err, data)
		return
	}
	h.WaitJob(t, started.JobID)
}
