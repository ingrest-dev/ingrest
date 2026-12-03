//go:build vm

package vm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const dns01Zone = "dns01.test"

type dns01Lab struct {
	h          *Host
	credential string
	roots      string
	seq        int
}

func (h *Host) dns01Lab(t *testing.T) *dns01Lab {
	t.Helper()
	local := filepath.Join(t.TempDir(), "fakedns")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", local, "./fakedns")
	build.Env = append(build.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fakedns: %v\n%s", err, out)
	}
	h.Put(t, local, "/usr/local/bin/fakedns")
	h.WriteFile(t, "/opt/pebble/pebble.json", pebbleConfigJSON)
	h.Run(t, strings.ReplaceAll(pebbleSetup, "pebble.json -dnsserver 127.0.0.1:8053", "pebble.json -dnsserver 127.0.0.2:53"))
	h.Run(t, "chmod 755 /usr/local/bin/fakedns; systemd-run --unit=vm-fakedns /usr/local/bin/fakedns")
	h.Run(t, "for i in $(seq 30); do curl -fsS -o /dev/null http://127.0.0.1:8056/records && break; sleep 0.2; done")
	h.Run(t, "cp /etc/hosts /root/hosts.dns01; echo '127.0.0.2 ns1."+dns01Zone+"' >> /etc/hosts; mv /etc/resolv.conf /root/resolv.dns01; echo 'nameserver 127.0.0.3' > /etc/resolv.conf")
	t.Cleanup(func() {
		_, _ = h.Try("mv -f /root/resolv.dns01 /etc/resolv.conf; mv -f /root/hosts.dns01 /etc/hosts; systemctl stop vm-pebble vm-challtest vm-fakedns; rm -rf /opt/pebble /usr/local/bin/fakedns")
	})
	lab := &dns01Lab{h: h, roots: h.Run(t, "cat /opt/pebble/ca.pem")}
	lab.servers(t)
	var cred struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/dns-credentials", map[string]any{"name": "fake", "provider": "httpreq", "values": map[string]string{"HTTPREQ_ENDPOINT": "http://127.0.0.1:8056"}}, &cred)
	lab.credential = cred.ID
	t.Cleanup(func() { _, _, _ = h.Request("DELETE", "/dns-credentials/"+cred.ID, nil) })
	return lab
}

func (l *dns01Lab) servers(t *testing.T, list ...string) {
	t.Helper()
	l.h.API(t, "PUT", "/certificates/settings", map[string]any{"email": "vm@test.lan", "ca_roots": l.roots, "dns_servers": append([]string{}, list...), "eab": []any{}}, nil)
}

func (l *dns01Lab) issue(t *testing.T) (certificate, job string) {
	t.Helper()
	l.seq++
	name := fmt.Sprintf("dns%d", l.seq)
	var created struct {
		Certificate struct {
			ID string `json:"id"`
		} `json:"certificate"`
		JobID string `json:"job_id"`
	}
	l.h.API(t, "POST", "/certificates", map[string]any{"name": name, "source": "acme", "spec": map[string]any{
		"domains": []string{name + "." + dns01Zone}, "ca": "custom", "directory_url": "https://localhost:14000/dir", "challenge": "dns", "dns_credential": l.credential,
	}}, &created)
	id := created.Certificate.ID
	t.Cleanup(func() { _, _, _ = l.h.Request("DELETE", "/certificates/"+id, nil) })
	return id, created.JobID
}

func (l *dns01Lab) records(t *testing.T) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	if err := json.Unmarshal([]byte(l.h.Run(t, "curl -fsS http://127.0.0.1:8056/records")), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (l *dns01Lab) noRecords(t *testing.T) {
	t.Helper()
	if left := l.records(t); len(left) != 0 {
		t.Fatalf("TXT records left behind: %v", left)
	}
}

func (l *dns01Lab) hide(t *testing.T, on int) {
	t.Helper()
	l.h.Run(t, fmt.Sprintf("curl -fsS -X POST 'http://127.0.0.1:8056/hide?on=%d'", on))
}

func (h *Host) untilLine(t *testing.T, job, text string, limit time.Duration) {
	t.Helper()
	end := time.Now().Add(limit)
	for time.Now().Before(end) {
		var w jobWait
		h.API(t, "GET", "/jobs/"+job+"/wait?timeout_s=1&after=0", nil, &w)
		for _, l := range w.Lines {
			if strings.Contains(l.Line, text) {
				return
			}
		}
		if w.Done {
			t.Fatalf("job %s ended %s without %q: %s", job, w.Job.Status, text, w.Job.Error)
		}
	}
	t.Fatalf("job %s: no %q in %s", job, text, limit)
}

func TestDNS01Propagation(t *testing.T) {
	h := Shared(t)
	lab := h.dns01Lab(t)

	t.Run("stale system resolver", func(t *testing.T) {
		start := time.Now()
		_, job := lab.issue(t)
		h.WaitJob(t, job)
		if took := time.Since(start); took > 40*time.Second {
			t.Fatalf("issuing took %s", took)
		}
		lab.noRecords(t)
	})

	t.Run("dead system resolver", func(t *testing.T) {
		h.Run(t, "echo 'nameserver 127.0.0.9' > /etc/resolv.conf")
		defer h.Run(t, "echo 'nameserver 127.0.0.3' > /etc/resolv.conf")
		_, job := lab.issue(t)
		h.waitFailed(t, job, 3*time.Minute)
		lab.noRecords(t)
		lab.servers(t, "127.0.0.2")
		defer lab.servers(t)
		_, job = lab.issue(t)
		h.WaitJob(t, job)
	})

	t.Run("cancel while waiting", func(t *testing.T) {
		lab.hide(t, 1)
		defer lab.hide(t, 0)
		id, job := lab.issue(t)
		h.untilLine(t, job, "waiting for", time.Minute)
		h.API(t, "POST", "/jobs/"+job+"/cancel", nil, nil)
		start := time.Now()
		if got := h.jobStatus(t, job); got != "canceled" {
			t.Fatalf("job %s", got)
		}
		if took := time.Since(start); took > 15*time.Second {
			t.Fatalf("cancel took %s", took)
		}
		lab.noRecords(t)
		lab.hide(t, 0)
		h.Job(t, "POST", "/certificates/"+id+"/renew", nil)
	})

	t.Run("silent CA", func(t *testing.T) {
		id, job := lab.issue(t)
		h.WaitJob(t, job)
		lift := h.blackhole(t, "in tcp dport 14000 drop")
		defer lift()
		renew := h.start(t, "POST", "/certificates/"+id+"/renew", nil)
		time.Sleep(2 * time.Second)
		h.cancelJob(t, renew, 20*time.Second)
		within(t, 40*time.Second, "revoke", func() {
			status, data, err := h.Request("POST", "/certificates/"+id+"/revoke", map[string]any{})
			if err != nil || status != http.StatusBadGateway {
				t.Errorf("revoke: %d %v %s", status, err, data)
			}
		})
		lift()
		h.Job(t, "POST", "/certificates/"+id+"/renew", nil)
	})

	t.Run("silent nameserver", func(t *testing.T) {
		lab.servers(t, "127.0.0.3")
		defer lab.servers(t)
		_, job := lab.issueSilent(t)
		w := h.waitFailed(t, job, 3*time.Minute)
		if !strings.Contains(w.Job.Error, "time limit") {
			t.Fatalf("error: %s", w.Job.Error)
		}
		h.answers(t, 5*time.Second, "/certificates")
	})
}

func (l *dns01Lab) issueSilent(t *testing.T) (certificate, job string) {
	t.Helper()
	h := l.h
	h.Arm(t, 5*time.Minute)
	h.Run(t, `nft add table inet vmlock
nft 'add chain inet vmlock in { type filter hook input priority -10; }'
nft add rule inet vmlock in ip daddr 127.0.0.2 meta l4proto '{ tcp, udp }' th dport 53 drop`)
	t.Cleanup(func() { _, _ = h.Try("nft delete table inet vmlock") })
	return l.issue(t)
}
