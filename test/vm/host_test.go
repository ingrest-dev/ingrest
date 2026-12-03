//go:build vm

package vm

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

type hostEngine struct {
	Runtime string `json:"runtime"`
	Active  bool   `json:"active"`
}

func (h *Host) engineActive(t *testing.T, runtime string) bool {
	t.Helper()
	var out struct {
		Engines []hostEngine `json:"engines"`
	}
	h.API(t, "GET", "/system/services", nil, &out)
	for _, e := range out.Engines {
		if e.Runtime == runtime {
			return e.Active
		}
	}
	t.Fatalf("no engine %s in %+v", runtime, out.Engines)
	return false
}

func (h *Host) unitsDown(t *testing.T, step string) {
	t.Helper()
	out, _ := h.Try("systemctl is-active docker.service docker.socket")
	if strings.Contains(strings.ReplaceAll(out, "inactive", ""), "active") {
		t.Fatalf("%s: docker came back: %s", step, out)
	}
}

func (h *Host) swapLine(t *testing.T) string {
	t.Helper()
	return h.Run(t, "grep '^/ingrest.swap' /proc/swaps || true")
}

func TestHostSwapAndTuning(t *testing.T) {
	h := Shared(t)
	h.Job(t, "PUT", "/system/swap", map[string]any{"size_mb": 256})
	if !strings.Contains(h.swapLine(t), "file") {
		t.Fatal("swap is not active")
	}
	h.API(t, "PUT", "/system/tuning/bbr", map[string]any{"on": true}, nil)
	h.API(t, "PUT", "/system/tuning/swappiness", map[string]any{"on": true}, nil)
	h.Reboot(t)
	if !strings.Contains(h.swapLine(t), "file") {
		t.Fatal("swap did not survive a reboot")
	}
	got := strings.TrimSpace(h.Run(t, "sysctl -n net.ipv4.tcp_congestion_control net.core.default_qdisc vm.swappiness | tr '\\n' ' '"))
	if got != "bbr fq 10" {
		t.Fatalf("tuning after a reboot: %q", got)
	}

	h.Job(t, "PUT", "/system/swap", map[string]any{"size_mb": 512})
	if size := strings.Fields(h.swapLine(t)); len(size) < 3 || size[2] < "5" {
		t.Fatalf("resize: %v", size)
	}
	if out, _ := h.Try("ls /ingrest.swap.new"); !strings.Contains(out, "No such file") {
		t.Fatalf("leftover: %s", out)
	}
	h.API(t, "PUT", "/system/tuning/bbr", map[string]any{"on": false}, nil)
	h.API(t, "PUT", "/system/tuning/swappiness", map[string]any{"on": false}, nil)
	got = strings.TrimSpace(h.Run(t, "sysctl -n net.ipv4.tcp_congestion_control vm.swappiness | tr '\\n' ' '; ls /etc/sysctl.d/60-ingrest-tuning.conf /etc/modules-load.d/ingrest-tuning.conf 2>&1 | grep -c 'No such'"))
	if got != "cubic 60 2" {
		t.Fatalf("after turning off: %q", got)
	}
	h.Job(t, "DELETE", "/system/swap", nil)
	if h.swapLine(t) != "" {
		t.Fatal("swap is still active")
	}
	if out, _ := h.Try("ls /ingrest.swap /etc/systemd/system/ingrest.swap.swap 2>&1 | grep -c 'No such'"); strings.TrimSpace(out) != "2" {
		t.Fatalf("files left: %s", out)
	}
}

func TestDockerControl(t *testing.T) {
	h := failureHost(t)

	h.Job(t, "POST", "/system/runtimes/control", map[string]any{"runtime": "docker", "action": "stop"})
	t.Cleanup(func() { _, _ = h.Try("systemctl start docker.socket docker.service") })
	h.unitsDown(t, "stop")
	if h.engineActive(t, "docker") {
		t.Fatal("reported as active")
	}
	for _, p := range []string{"/containers", "/images", "/system/runtimes", "/panel/system"} {
		if status, _, err := h.Request("GET", p, nil); err != nil || status >= http.StatusInternalServerError && status != http.StatusServiceUnavailable {
			t.Errorf("%s with docker stopped: %d %v", p, status, err)
		}
	}
	h.API(t, "POST", "/cron/system/apps.builder/run", nil, nil)
	time.Sleep(20 * time.Second)
	h.unitsDown(t, "panel calls while stopped")
	var tasks struct {
		Items []struct {
			Key       string `json:"key"`
			LastError string `json:"last_error"`
		} `json:"items"`
	}
	h.API(t, "GET", "/cron/system", nil, &tasks)
	for _, task := range tasks.Items {
		if task.LastError != "" {
			t.Logf("task %s while docker is stopped: %s", task.Key, task.LastError)
		}
		if task.Key == "apps.builder" && task.LastError != "" {
			t.Errorf("the idle check fails while docker is stopped: %s", task.LastError)
		}
	}

	h.killPanel(t)
	h.startPanel(t)
	h.unitsDown(t, "panel restart while stopped")

	h.Job(t, "POST", "/system/runtimes/control", map[string]any{"runtime": "docker", "action": "start"})
	if !h.engineActive(t, "docker") {
		t.Fatal("not active after start")
	}
	h.eventuallyServes(t, 2*time.Minute)

	h.Job(t, "POST", "/system/runtimes/control", map[string]any{"runtime": "docker", "action": "restart"})
	if !h.engineActive(t, "docker") {
		t.Fatal("not active after restart")
	}
	h.eventuallyServes(t, 2*time.Minute)

	h.Job(t, "POST", "/rootless/users", map[string]any{"name": "vmctl", "create": true})
	t.Cleanup(func() {
		if u := h.rootlessUser(t, "vmctl"); u != nil {
			h.API(t, "DELETE", "/rootless/users/"+u.ID, nil, nil)
		}
	})
	h.Job(t, "POST", "/system/runtimes/control", map[string]any{"runtime": "docker@vmctl", "action": "stop"})
	h.killPanel(t)
	h.startPanel(t)
	time.Sleep(15 * time.Second)
	if h.engineActive(t, "docker@vmctl") {
		t.Fatal("repair started a daemon stopped on purpose")
	}
	h.Job(t, "POST", "/system/runtimes/control", map[string]any{"runtime": "docker@vmctl", "action": "start"})
	if !h.engineActive(t, "docker@vmctl") {
		t.Fatal("rootless engine did not start")
	}
}

func TestPanelAndServerControl(t *testing.T) {
	h := failureHost(t)

	before := h.Run(t, "systemctl show ingrest --property=MainPID")
	h.API(t, "POST", "/panel/restart", nil, nil)
	time.Sleep(4 * time.Second)
	h.waitAPI(t, time.Minute)
	if after := h.Run(t, "systemctl show ingrest --property=MainPID"); after == before {
		t.Fatal("the panel did not restart")
	}

	h.API(t, "POST", "/panel/stop", nil, nil)
	time.Sleep(5 * time.Second)
	if state := strings.TrimSpace(h.Run(t, "systemctl is-active ingrest || true")); state != "inactive" {
		t.Fatalf("panel state: %q", state)
	}
	h.eventuallyServes(t, 30*time.Second)
	h.startPanel(t)

	boot := h.Run(t, "cat /proc/sys/kernel/random/boot_id")
	status, _, err := h.Request("POST", "/system/reboot", nil)
	if err != nil || status != http.StatusAccepted {
		t.Fatalf("reboot: %d %v", status, err)
	}
	h.stopTunnel()
	h.closeControl()
	time.Sleep(10 * time.Second)
	h.waitSSH(t, 3*time.Minute)
	h.openTunnel(t)
	h.waitAPI(t, 3*time.Minute)
	if h.Run(t, "cat /proc/sys/kernel/random/boot_id") == boot {
		t.Fatal("the server did not reboot")
	}
	h.eventuallyServes(t, 2*time.Minute)
}

func TestBuilderStopsWhenIdle(t *testing.T) {
	const site = "http://idle.test.lan/"
	h := Shared(t)
	token := h.Forgejo(t)
	h.NewRepo(t, token, "idle", map[string]string{"Dockerfile": appDockerfile, "index.html": "idle-v1\n"})
	a := h.createApp(t, token, "idle", "idle.test.lan", map[string]any{"builder": "dockerfile"})
	h.eventually(t, site, "idle-v1")

	state := func() string {
		out := strings.TrimSpace(h.Run(t, "docker ps -a --filter name=^ingrest-buildkit$ --format '{{.State}}'; docker volume ls -q --filter name=^ingrest-buildkit$"))
		switch out {
		case "running\ningrest-buildkit":
			return "running"
		case "ingrest-buildkit":
			return "removed"
		}
		return out
	}
	runTask := func() {
		h.API(t, "POST", "/cron/system/apps.builder/run", nil, nil)
		time.Sleep(15 * time.Second)
	}
	runTask()
	if got := state(); got != "running" {
		t.Fatalf("stopped right after a build: %s", got)
	}
	h.killPanel(t)
	h.startPanel(t)
	runTask()
	if got := state(); got != "removed" {
		t.Fatalf("after a restart with an idle builder: %s", got)
	}

	var cache struct {
		Present bool  `json:"present"`
		Stopped bool  `json:"stopped"`
		Size    int64 `json:"size"`
	}
	h.API(t, "GET", "/apps/build-cache", nil, &cache)
	if !cache.Present || !cache.Stopped {
		t.Fatalf("cache view: %+v", cache)
	}
	h.Job(t, "POST", "/apps/"+a.ID+"/deploy", map[string]any{})
	if got := state(); got != "running" {
		t.Fatalf("after the next build: %s", got)
	}
	h.killPanel(t)
	h.startPanel(t)
	runTask()
	if got := state(); got != "removed" {
		t.Fatalf("second stop: %s", got)
	}
	var freed map[string]any
	h.API(t, "POST", "/apps/build-cache/prune", map[string]any{"keep_days": 0}, &freed)
	if got := state(); got != "running" {
		t.Fatalf("cleanup must start a removed builder: %s", got)
	}
}
