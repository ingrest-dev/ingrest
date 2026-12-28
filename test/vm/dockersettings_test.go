//go:build vm

package vm

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	daemonFile    = "/etc/docker/daemon.json"
	settingsProbe = "vm-docker-settings"
)

const editDaemon = `python3 -I -c 'import json, sys
p = "` + daemonFile + `"
d = json.load(open(p))
d["log-driver"] = "journald"
d["log-opts"] = json.loads(sys.argv[1])
json.dump(d, open(p, "w"), indent=1)' `

type dockerSettings struct {
	DNS             []string     `json:"dns"`
	RegistryMirrors []string     `json:"registry_mirrors"`
	AddressPools    []dockerPool `json:"address_pools"`
	LogMaxSize      string       `json:"log_max_size,omitempty"`
	LogMaxFile      int          `json:"log_max_file,omitempty"`
	LiveRestore     bool         `json:"live_restore,omitempty"`
}

type dockerPool struct {
	Base string `json:"base"`
	Size int    `json:"size"`
}

type dockerSettingsView struct {
	Settings        dockerSettings `json:"settings"`
	Extra           []string       `json:"extra"`
	RestartRequired bool           `json:"restart_required"`
	Restarting      bool           `json:"restarting"`
	JobID           string         `json:"job_id"`
	RestartError    string         `json:"restart_error"`
}

type dockerSaved struct {
	Changed  []string `json:"changed"`
	Reloaded bool     `json:"reloaded"`
	JobID    string   `json:"job_id"`
}

func (h *Host) dockerSettings(t *testing.T) dockerSettingsView {
	t.Helper()
	var out struct {
		Items []dockerSettingsView `json:"items"`
	}
	h.API(t, "GET", "/system/runtimes/config", nil, &out)
	if len(out.Items) != 1 {
		t.Fatalf("engine configs: %+v", out.Items)
	}
	return out.Items[0]
}

func (h *Host) saveDocker(t *testing.T, restart bool, edit func(*dockerSettings)) dockerSaved {
	t.Helper()
	s := h.dockerSettings(t).Settings
	edit(&s)
	var out dockerSaved
	h.API(t, "PUT", "/system/runtimes/docker/config", map[string]any{"settings": s, "restart": restart}, &out)
	return out
}

func (h *Host) dockerStarts(t *testing.T) int {
	t.Helper()
	n, err := strconv.Atoi(strings.TrimSpace(h.Run(t, "journalctl -u docker.service -o cat --no-pager | grep -c '^Starting docker.service' || true")))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (h *Host) probeStarted(t *testing.T) string {
	t.Helper()
	return strings.TrimSpace(h.Run(t, "docker inspect -f '{{.State.Running}} {{.State.StartedAt}}' "+settingsProbe))
}

func (h *Host) dockerInfo(t *testing.T) (live bool, mirrors []string) {
	t.Helper()
	var info struct {
		LiveRestoreEnabled bool
		RegistryConfig     struct{ Mirrors []string }
	}
	if err := json.Unmarshal([]byte(h.Run(t, "docker info -f '{{json .}}'")), &info); err != nil {
		t.Fatal(err)
	}
	return info.LiveRestoreEnabled, info.RegistryConfig.Mirrors
}

func (h *Host) liveRestoreIs(t *testing.T, want bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		live, _ := h.dockerInfo(t)
		if live == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("live restore is %v, want %v", live, want)
		}
		time.Sleep(time.Second)
	}
}

func (h *Host) dockerSettled(t *testing.T, step string, required bool, starts int) {
	t.Helper()
	c := h.dockerSettings(t)
	if c.Restarting || c.JobID != "" || c.RestartError != "" || c.RestartRequired != required {
		t.Fatalf("%s: %+v", step, c)
	}
	if !slices.Contains(c.Extra, "insecure-registries") {
		t.Fatalf("%s: a key the panel does not manage is gone: %v", step, c.Extra)
	}
	if state := strings.TrimSpace(h.Run(t, "systemctl is-active docker || true")); state != "active" {
		t.Fatalf("%s: docker is %s", step, state)
	}
	if n := h.dockerStarts(t); n != starts {
		t.Fatalf("%s: docker started %d times, want %d", step, n, starts)
	}
	if out := strings.TrimSpace(h.Run(t, "stat -c '%a %U:%G' "+daemonFile+"; ls -A /etc/docker | grep ingrest-check || true")); out != "640 root:docker" {
		t.Fatalf("%s: daemon.json access or leftovers: %s", step, out)
	}
	if out := strings.TrimSpace(h.Run(t, "stat -c '%a %U:%G' "+daemonFile+".ingrest-bak 2>/dev/null || true")); out != "" && out != "600 root:root" {
		t.Fatalf("%s: backup access: %s", step, out)
	}
	if out := h.probeStarted(t); !strings.HasPrefix(out, "true ") {
		t.Fatalf("%s: the container is down: %s", step, out)
	}
	h.eventuallyServes(t, 2*time.Minute)
}

func dockerSettingsHost(t *testing.T) *Host {
	t.Helper()
	h := failureHost(t)
	h.Run(t, "cp -a "+daemonFile+" /root/daemon.json.settings && chown root:docker "+daemonFile+" && chmod 640 "+daemonFile)
	t.Cleanup(func() {
		_, _ = h.Try("docker rm -f " + settingsProbe + "; cp -a /root/daemon.json.settings " + daemonFile + "; rm -f " + daemonFile + ".ingrest-bak; " +
			"systemctl reset-failed docker; systemctl restart docker")
		for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(time.Second) {
			var list struct {
				Items []struct{} `json:"items"`
			}
			if status, body, err := h.Request("GET", "/containers", nil); err == nil && status == http.StatusOK && json.Unmarshal(body, &list) == nil && len(list.Items) > 0 {
				return
			}
		}
	})
	h.Run(t, "docker run -d --name "+settingsProbe+" --restart unless-stopped "+testImage+" sleep 86400")
	return h
}

func TestDockerSettings(t *testing.T) {
	h := dockerSettingsHost(t)
	mirrors := h.dockerSettings(t).Settings.RegistryMirrors
	if len(mirrors) == 0 {
		mirrors = []string{"http://192.0.2.10:5000"}
		h.saveDocker(t, false, func(s *dockerSettings) { s.RegistryMirrors = mirrors })
	}
	starts := h.dockerStarts(t)

	before, old := h.probeStarted(t), h.Run(t, "cat "+daemonFile)
	saved := h.saveDocker(t, true, func(s *dockerSettings) { s.LogMaxSize, s.LogMaxFile = "20m", 4 })
	if saved.JobID == "" {
		t.Fatalf("no restart job: %+v", saved)
	}
	if c := h.dockerSettings(t); !c.Restarting || c.JobID != saved.JobID {
		t.Fatalf("the running job is not shown: %+v", c)
	}
	status, body, err := h.Request("PUT", "/system/runtimes/docker/config", map[string]any{"settings": h.dockerSettings(t).Settings, "restart": true})
	if err != nil || status != http.StatusConflict {
		t.Fatalf("a save during the restart: %d %v %s", status, err, body)
	}
	h.WaitJob(t, saved.JobID)
	starts++
	h.dockerSettled(t, "log limits", false, starts)
	if h.probeStarted(t) == before {
		t.Fatal("the container did not restart with the daemon")
	}
	if bak := h.Run(t, "cat "+daemonFile+".ingrest-bak"); bak != old {
		t.Fatalf("backup: %s\nwant %s", bak, old)
	}
	if out := strings.TrimSpace(h.Run(t, "docker run --name vm-log-probe "+testImage+" true && docker inspect -f '{{json .HostConfig.LogConfig.Config}}' vm-log-probe; docker rm vm-log-probe >/dev/null")); out != `{"max-file":"4","max-size":"20m"}` {
		t.Fatalf("log limits of a new container: %s", out)
	}

	h.saveDocker(t, false, func(s *dockerSettings) { s.RegistryMirrors = []string{} })
	h.dockerSettled(t, "mirrors cleared, saved", true, starts)
	if _, m := h.dockerInfo(t); len(m) == 0 {
		t.Fatal("docker dropped the mirrors on a reload: the restart hint is wrong")
	}
	saved = h.saveDocker(t, true, func(s *dockerSettings) {
		s.DNS, s.AddressPools = []string{}, []dockerPool{{Base: "10.213.0.0/16", Size: 24}}
	})
	h.WaitJob(t, saved.JobID)
	starts++
	h.dockerSettled(t, "mirrors cleared, restarted with pools", false, starts)
	if _, m := h.dockerInfo(t); len(m) != 0 {
		t.Fatalf("mirrors after the restart: %v", m)
	}
	if out := h.Run(t, "docker network create vm-pool-probe >/dev/null && docker network inspect -f '{{(index .IPAM.Config 0).Subnet}}' vm-pool-probe; docker network rm vm-pool-probe >/dev/null"); !strings.HasPrefix(out, "10.213.") {
		t.Fatalf("subnet of a new network: %s", out)
	}
	if saved = h.saveDocker(t, true, func(s *dockerSettings) { s.RegistryMirrors = mirrors }); saved.JobID != "" || !saved.Reloaded {
		t.Fatalf("adding mirrors needs only a reload: %+v", saved)
	}
	h.dockerSettled(t, "mirrors added", false, starts)
	if _, m := h.dockerInfo(t); len(m) != len(mirrors) {
		t.Fatalf("mirrors after the reload: %v, want %v", m, mirrors)
	}

	h.Run(t, editDaemon+"'{}' && systemctl reset-failed docker && systemctl restart docker")
	good := h.Run(t, "cat "+daemonFile)
	saved = h.saveDocker(t, true, func(s *dockerSettings) { s.LogMaxSize = "10m" })
	state, reason, log := h.JobResult(t, saved.JobID)
	if state != "failed" || !strings.Contains(reason, "runs with the previous daemon.json") {
		t.Fatalf("settings docker cannot start with: %s %s\n%s", state, reason, log)
	}
	if now := h.Run(t, "cat "+daemonFile); now != good {
		t.Fatalf("daemon.json after the rollback: %s\nwant %s", now, good)
	}
	if c := h.dockerSettings(t); c.Restarting || c.RestartRequired || !strings.Contains(c.RestartError, "previous daemon.json") {
		t.Fatalf("after the rollback: %+v", c)
	}
	if out := h.Run(t, "systemctl is-active docker"); strings.TrimSpace(out) != "active" {
		t.Fatalf("docker after the rollback: %s", out)
	}
	h.eventuallyServes(t, 2*time.Minute)
	starts = h.dockerStarts(t)
	saved = h.saveDocker(t, true, func(s *dockerSettings) { s.DNS = []string{"192.0.2.54"} })
	h.WaitJob(t, saved.JobID)
	starts++
	h.dockerSettled(t, "a good change after the rollback", false, starts)

	h.Run(t, editDaemon+`'{"max-size":"10m"}'`)
	saved = h.saveDocker(t, true, func(s *dockerSettings) { s.DNS = []string{} })
	state, reason, log = h.JobResult(t, saved.JobID)
	if state != "failed" || !strings.Contains(reason, "nor with the previous daemon.json") {
		t.Fatalf("a file broken by hand: %s %s\n%s", state, reason, log)
	}
	if c := h.dockerSettings(t); c.Restarting || c.RestartError == "" {
		t.Fatalf("docker down after both files: %+v", c)
	}
	saved = h.saveDocker(t, true, func(s *dockerSettings) { s.LogMaxSize, s.LogMaxFile = "", 0 })
	h.WaitJob(t, saved.JobID)
	h.dockerSettled(t, "repaired in the form", false, h.dockerStarts(t))
}

func TestDockerLiveRestore(t *testing.T) {
	h := dockerSettingsHost(t)
	starts := h.dockerStarts(t)

	before := h.probeStarted(t)
	saved := h.saveDocker(t, true, func(s *dockerSettings) { s.LiveRestore = true })
	if saved.JobID != "" || !saved.Reloaded {
		t.Fatalf("live restore on needs only a reload: %+v", saved)
	}
	h.liveRestoreIs(t, true)
	h.dockerSettled(t, "live restore on", false, starts)

	saved = h.saveDocker(t, true, func(s *dockerSettings) { s.DNS = []string{"192.0.2.53"} })
	h.WaitJob(t, saved.JobID)
	starts++
	h.dockerSettled(t, "dns with live restore", false, starts)
	if after := h.probeStarted(t); after != before {
		t.Fatalf("live restore did not keep the container: %s, was %s", after, before)
	}
	if out := h.Run(t, "docker run --rm "+testImage+" cat /etc/resolv.conf"); !strings.Contains(out, "192.0.2.53") {
		t.Fatalf("dns of a new container: %s", out)
	}

	if saved = h.saveDocker(t, true, func(s *dockerSettings) { s.LiveRestore = false }); saved.JobID != "" || !saved.Reloaded {
		t.Fatalf("live restore off needs only a reload: %+v", saved)
	}
	h.liveRestoreIs(t, false)
	h.dockerSettled(t, "live restore off", false, starts)
	if after := h.probeStarted(t); after != before {
		t.Fatalf("live restore off touched the container: %s, was %s", after, before)
	}
	saved = h.saveDocker(t, true, func(*dockerSettings) {})
	h.WaitJob(t, saved.JobID)
	starts++
	h.dockerSettled(t, "live restore off, restarted", false, starts)

	h.saveDocker(t, false, func(s *dockerSettings) { s.LiveRestore = true })
	h.liveRestoreIs(t, true)
	saved = h.saveDocker(t, true, func(s *dockerSettings) { s.LiveRestore, s.DNS = false, []string{"192.0.2.55"} })
	h.WaitJob(t, saved.JobID)
	starts++
	h.liveRestoreIs(t, false)
	h.dockerSettled(t, "live restore off with a restart", false, starts)

	control := func(action string) {
		t.Helper()
		var out struct {
			JobID string `json:"job_id"`
		}
		h.Run(t, "systemctl reset-failed docker || true")
		h.API(t, "POST", "/system/runtimes/control", map[string]any{"runtime": "docker", "action": action}, &out)
		h.WaitJob(t, out.JobID)
	}
	refused := func(step string, edit func(*dockerSettings)) {
		t.Helper()
		s := h.dockerSettings(t).Settings
		edit(&s)
		if status, body, err := h.Request("PUT", "/system/runtimes/docker/config", map[string]any{"settings": s, "restart": true}); err != nil || status != http.StatusUnprocessableEntity {
			t.Fatalf("%s: %d %v %s", step, status, err, body)
		}
	}
	for _, actions := range [][]string{{"restart"}, {"stop", "start"}} {
		h.saveDocker(t, false, func(s *dockerSettings) { s.LiveRestore = true })
		h.liveRestoreIs(t, true)
		h.Run(t, `python3 -I -c 'import json
p = "`+daemonFile+`"
d = json.load(open(p))
del d["live-restore"]
json.dump(d, open(p, "w"), indent=1)' && systemctl reload docker && sleep 2`)
		h.liveRestoreIs(t, true)
		for _, a := range actions {
			control(a)
		}
		starts++
		h.liveRestoreIs(t, false)
		h.dockerSettled(t, "live restore left on by an older version, "+strings.Join(actions, " and "), false, starts)
	}

	h.saveDocker(t, false, func(s *dockerSettings) { s.LiveRestore = true })
	h.liveRestoreIs(t, true)
	before = h.probeStarted(t)
	control("stop")
	refused("live restore off while Docker is stopped", func(s *dockerSettings) { s.LiveRestore = false })
	control("start")
	starts++
	h.dockerSettled(t, "started with live restore", false, starts)
	if after := h.probeStarted(t); after != before {
		t.Fatalf("live restore did not keep the container: %s, was %s", after, before)
	}
	h.saveDocker(t, false, func(s *dockerSettings) { s.LiveRestore = false })
	h.liveRestoreIs(t, false)

	const dropIn = "/etc/systemd/system/docker.service.d/zz-live.conf"
	t.Cleanup(func() { _, _ = h.Try("rm -f " + dropIn + "; systemctl daemon-reload") })
	h.Run(t, `python3 -I -c 'import json
p = "`+daemonFile+`"
d = json.load(open(p))
del d["live-restore"]
json.dump(d, open(p, "w"), indent=1)'
mkdir -p "$(dirname `+dropIn+`)"
cmd=$(sed -n 's/^ExecStart=//p' /usr/lib/systemd/system/docker.service)
printf '[Service]\nExecStart=\nExecStart=%s --live-restore\n' "$cmd" > `+dropIn+`
systemctl daemon-reload && systemctl reset-failed docker && systemctl restart docker && rm `+dropIn+` && systemctl daemon-reload`)
	h.liveRestoreIs(t, true)
	before = h.probeStarted(t)
	refused("a restart after the flag is gone", func(s *dockerSettings) { s.DNS = []string{"192.0.2.56"} })
	h.Run(t, editDaemon+"'{}'")
	saved = h.saveDocker(t, true, func(s *dockerSettings) { s.LiveRestore, s.LogMaxSize = true, "10m" })
	state, reason, log := h.JobResult(t, saved.JobID)
	if state != "failed" || !strings.Contains(reason, "restored with live restore on") {
		t.Fatalf("settings docker cannot start with: %s %s\n%s", state, reason, log)
	}
	h.liveRestoreIs(t, true)
	if after := h.probeStarted(t); after != before {
		t.Fatalf("the container did not outlive the flag and the rollback: %s, was %s", after, before)
	}
	starts = h.dockerStarts(t)
	h.saveDocker(t, false, func(s *dockerSettings) { s.LiveRestore = false })
	h.liveRestoreIs(t, false)
	saved = h.saveDocker(t, true, func(*dockerSettings) {})
	h.WaitJob(t, saved.JobID)
	starts++
	h.dockerSettled(t, "live restore off after the flag", false, starts)

	h.Run(t, "docker swarm init --advertise-addr 127.0.0.1 >/dev/null")
	control("stop")
	refused("live restore on in a stopped swarm node", func(s *dockerSettings) { s.LiveRestore = true })
	control("start")
	refused("live restore on in a swarm node", func(s *dockerSettings) { s.LiveRestore = true })
	h.Run(t, "docker swarm leave --force >/dev/null")
	h.dockerSettled(t, "after the swarm", false, h.dockerStarts(t))
}
