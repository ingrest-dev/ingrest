//go:build vm

package vm

import (
	"strings"
	"testing"
	"time"
)

const (
	crashUser     = "vmcrash"
	crashPassword = "vm-crash-password-1"
	crashRepo     = "vm/crash"
)

func (h *Host) crashRegistry(t *testing.T) (image, login, logout string) {
	t.Helper()
	h.privateRegistry(t, crashUser, crashPassword)
	h.Run(t, "cp /opt/vmreg/cert.pem /usr/local/share/ca-certificates/vmreg.crt && update-ca-certificates >/dev/null 2>&1")
	t.Cleanup(func() {
		_, _ = h.Try("rm -f /usr/local/share/ca-certificates/vmreg.crt && update-ca-certificates --fresh >/dev/null 2>&1")
		h.restartPanel(t)
	})
	h.restartPanel(t)
	var reg struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/registries", map[string]any{"name": crashUser, "host": registryHost, "username": crashUser, "password": crashPassword}, &reg)
	t.Cleanup(func() { _, _, _ = h.Request("DELETE", "/registries/"+reg.ID, nil) })
	h.pushVersions(t, crashUser, crashPassword, crashRepo, map[string]bool{"1.0.0": true, "1.0.2": true})
	return registryHost + "/" + crashRepo, "printf %s '" + crashPassword + "' | docker login " + registryHost + " -u " + crashUser + " --password-stdin >/dev/null 2>&1; ", "; docker logout " + registryHost + " >/dev/null"
}

func (h *Host) waitLogLine(t *testing.T, job, text string) {
	t.Helper()
	end := time.Now().Add(3 * time.Minute)
	for time.Now().Before(end) {
		var w jobWait
		h.API(t, "GET", "/jobs/"+job+"/wait?timeout_s=1&after=0", nil, &w)
		for _, l := range w.Lines {
			if strings.Contains(l.Line, text) {
				return
			}
		}
		if w.Done {
			t.Fatalf("job %s ended before %q: %s %s", job, text, w.Job.Status, w.Job.Error)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("job %s never logged %q", job, text)
}

func (h *Host) imageID(t *testing.T, ref string) string {
	t.Helper()
	return strings.TrimSpace(h.Run(t, "docker image inspect -f '{{.Id}}' "+ref+" 2>/dev/null || true"))
}

func TestKillPanelBeforeImageScan(t *testing.T) {
	h := Shared(t)
	image, login, logout := h.crashRegistry(t)
	h.Run(t, login+"docker rm -f scan >/dev/null 2>&1; docker run -d --name scan --restart unless-stopped "+image+":1.0.0 >/dev/null"+logout)
	t.Cleanup(func() { _, _ = h.Try("docker rm -f scan >/dev/null 2>&1") })
	old := h.imageID(t, image+":1.0.0")
	h.Run(t, login+`mkdir -p /opt/vmreg/rebuild && cd /opt/vmreg/rebuild && printf 'FROM `+image+`:1.0.0\nLABEL rev=2\n' > Dockerfile && docker build -q -t `+image+`:rebuilt . >/dev/null && docker tag `+image+`:rebuilt `+image+`:1.0.0 && docker push -q `+image+`:1.0.0 >/dev/null && docker rmi `+image+`:rebuilt >/dev/null && docker tag `+old+` `+image+`:1.0.0`+logout)
	if got := h.imageID(t, image+":1.0.0"); got != old {
		t.Fatalf("setup: the local tag points at %s, want %s", got, old)
	}
	var gate map[string]any
	h.API(t, "GET", "/vulns/images", nil, &gate)
	delete(gate, "checks")
	t.Cleanup(func() { h.API(t, "PUT", "/vulns/images", gate, nil) })
	h.API(t, "PUT", "/vulns/images", map[string]any{"scan_unused": false, "gate": map[string]any{"mode": "warn", "min_severity": "critical", "fix_available": false, "kev": false}}, nil)
	h.API(t, "PUT", "/vulns/sources", trivySources(false), nil)
	t.Cleanup(func() { h.API(t, "PUT", "/vulns/sources", trivySources(true), nil) })

	h.Job(t, "POST", "/containers/updates/check", nil)
	id := h.ctrUpdates(t)["scan"].ID
	job := h.start(t, "POST", "/containers/"+id+"/update", map[string]any{"snapshot": false})
	h.waitLogLine(t, job, "for vulnerabilities before it starts")
	h.killPanel(t)
	if moved := h.imageID(t, image+":1.0.0"); moved == old {
		t.Fatal("the scan started before the pull moved the tag; the kill came too late to test anything")
	}
	h.startPanel(t)
	end := time.Now().Add(2 * time.Minute)
	for h.imageID(t, image+":1.0.0") != old {
		if time.Now().After(end) {
			t.Fatalf("the tag still points at the unscanned image %s", h.imageID(t, image+":1.0.0"))
		}
		time.Sleep(2 * time.Second)
	}
	if got := strings.TrimSpace(h.Run(t, "docker inspect -f '{{.Image}} {{.State.Running}}' scan")); got != old+" true" {
		t.Fatalf("scan runs %q, want the old image", got)
	}
}

func TestDockerDownPastRecoveryWindow(t *testing.T) {
	h := Shared(t)
	image, login, logout := h.crashRegistry(t)
	h.Run(t, login+"docker rm -f swp >/dev/null 2>&1; docker run -d --name swp --restart unless-stopped "+image+":1.0.0 >/dev/null"+logout)
	t.Cleanup(func() { _, _ = h.Try("systemctl start docker; docker rm -f swp >/dev/null 2>&1") })
	old := strings.TrimSpace(h.Run(t, "docker inspect -f '{{.Id}}' swp"))

	h.Job(t, "POST", "/containers/updates/check", nil)
	id := h.ctrUpdates(t)["swp"].ID
	job := h.start(t, "POST", "/containers/"+id+"/update", map[string]any{"snapshot": false, "tag": "1.0.2"})
	h.waitLogLine(t, job, "Starting")
	h.killPanel(t)
	h.Run(t, "systemctl stop docker.socket docker")
	h.startPanel(t)
	time.Sleep(4 * time.Minute)
	h.Run(t, "systemctl start docker")
	end := time.Now().Add(3 * time.Minute)
	for {
		names := h.Run(t, "docker ps -a --format '{{.Names}} {{.ID}}' | grep -E '^swp' || true")
		got := strings.TrimSpace(h.Run(t, "docker inspect -f '{{.Id}} {{.State.Running}}' swp 2>/dev/null || true"))
		if !strings.Contains(names, "-ingrest-old-") && got == old+" true" {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("the interrupted swap is not resolved without a restart: %s / %s", names, got)
		}
		time.Sleep(5 * time.Second)
	}
	if _, _, err := h.Request("DELETE", "/containers/"+old, nil); err != nil {
		t.Fatal(err)
	}
}
