//go:build vm

package vm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func (h *Host) start(t *testing.T, method, path string, body any) string {
	t.Helper()
	end := time.Now().Add(2 * time.Minute)
	for {
		status, data, err := h.Request(method, path, body)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		if status == http.StatusConflict && time.Now().Before(end) {
			time.Sleep(2 * time.Second)
			continue
		}
		if status >= 300 {
			t.Fatalf("%s %s: %d\n%s", method, path, status, data)
		}
		var out struct {
			JobID string `json:"job_id"`
		}
		if err := json.Unmarshal(data, &out); err != nil || out.JobID == "" {
			t.Fatalf("%s %s: no job: %v\n%s", method, path, err, data)
		}
		return out.JobID
	}
}

func (h *Host) jobLines(t *testing.T, id string) int {
	t.Helper()
	var w jobWait
	h.API(t, "GET", "/jobs/"+id+"/wait?timeout_s=1&after=0", nil, &w)
	return len(w.Lines)
}

func (h *Host) waitLine(t *testing.T, id string, lines int) {
	t.Helper()
	end := time.Now().Add(2 * time.Minute)
	for time.Now().Before(end) {
		if n := h.jobLines(t, id); n >= lines {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("job %s stuck before line %d", id, lines)
}

func (h *Host) waitFailed(t *testing.T, id string, limit time.Duration) jobWait {
	t.Helper()
	end := time.Now().Add(limit)
	for {
		var w jobWait
		h.API(t, "GET", "/jobs/"+id+"/wait?timeout_s=5&after=0", nil, &w)
		if w.Done {
			if w.Job.Status == "succeeded" {
				t.Fatalf("job %s succeeded through the fault", id)
			}
			if w.Job.Error == "" {
				t.Fatalf("job %s %s with no error", id, w.Job.Status)
			}
			t.Logf("job %s %s: %s", id, w.Job.Status, w.Job.Error)
			return w
		}
		if time.Now().After(end) {
			var log strings.Builder
			for _, l := range w.Lines {
				log.WriteString(l.Line + "\n")
			}
			t.Fatalf("job %s still runs %s after the fault\n%s", id, limit, log.String())
		}
	}
}

func (h *Host) killSteps(t *testing.T, run func() string, check func()) {
	t.Helper()
	first := run()
	h.WaitJob(t, first)
	total := h.jobLines(t, first)
	check()
	kills := 0
	for line := 1; line < total; line += max(1, total/6) {
		job := run()
		killed := h.crashAfter(t, job, line)
		if killed {
			kills++
			h.startPanel(t)
		}
		r := h.jobResult(t, job)
		t.Logf("line %d of %d: killed %v, job %s %s", line, total, killed, r.Job.Status, r.Job.Error)
		check()
	}
	if kills < 2 {
		t.Fatalf("only %d kills in a job of %d lines", kills, total)
	}
}

func (h *Host) powerLoss(t *testing.T) {
	t.Helper()
	h.Run(t, "sync; sysctl -q kernel.sysrq=1")
	h.stopTunnel()
	_, _ = h.Try("nohup sh -c 'sleep 0.2; echo b > /proc/sysrq-trigger' >/dev/null 2>&1 &")
	h.closeControl()
	time.Sleep(5 * time.Second)
	h.waitSSH(t, 3*time.Minute)
	h.openTunnel(t)
	h.waitAPI(t, 3*time.Minute)
}

func (h *Host) containersOf(t *testing.T, name string) int {
	t.Helper()
	out := h.Run(t, "docker ps -a --format '{{.Names}}' | grep -c '^ingrest-pg-"+name+"' || true")
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		t.Fatalf("containers of %s: %q", name, out)
	}
	return n
}

func (p pgInstance) healthy(t *testing.T, query, want string) {
	t.Helper()
	p.waitSQL(t, "shop", query, want)
	if n := p.h.containersOf(t, p.Name); n != 1 {
		t.Fatalf("%d containers of %s\n%s", n, p.Name, p.h.Run(t, "docker ps -a --format '{{.Names}} {{.Status}}'"))
	}
	if out := p.h.Run(t, "docker volume ls -q | grep -c '^ingrest-pg-"+p.Name+"' || true"); strings.TrimSpace(out) > "3" {
		t.Fatalf("volumes of %s pile up: %s\n%s", p.Name, out, p.h.Run(t, "docker volume ls -q"))
	}
}

func TestKillPanelDuringPitrRestore(t *testing.T) {
	h := Shared(t)
	p, _ := h.pitrInstance(t, "killr")
	h.archived(t, p, "insert into items values (2, 'kept')")
	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/backup", nil)
	h.killSteps(t, func() string {
		return h.start(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "inplace"})
	}, func() { p.healthy(t, "select count(*) from items", "2") })
	h.Run(t, "ingrest doctor")
}

func TestKillPanelDuringDumpRestore(t *testing.T) {
	h := Shared(t)
	p := h.newPg(t, "killd", 0)
	p.sql(t, "postgres", "create database shop")
	p.sql(t, "shop", "create table items(id int primary key); insert into items values (1), (2);")
	p.sql(t, "shop", "create table blob as select g, md5(g::text) from generate_series(1, 3000000) g")
	h.Job(t, "POST", "/postgres/"+p.ID+"/dumps", map[string]any{"database": "shop"})
	var dumps struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	h.API(t, "GET", "/postgres/"+p.ID+"/dumps", nil, &dumps)
	if len(dumps.Items) == 0 {
		t.Fatal("no dump")
	}
	h.killSteps(t, func() string {
		return h.start(t, "POST", "/postgres/"+p.ID+"/restore", map[string]any{"database": "shop", "mode": "clean", "dump": dumps.Items[0].ID})
	}, func() { p.healthy(t, "select count(*) from items", "2") })
}

func TestKillPanelDuringMajorUpgrade(t *testing.T) {
	h := Shared(t)
	var info struct {
		Majors []int `json:"majors"`
	}
	h.API(t, "GET", "/postgres", nil, &info)
	if len(info.Majors) < 2 {
		t.Skipf("majors: %v", info.Majors)
	}
	old, next := info.Majors[0], info.Majors[0]
	for _, m := range info.Majors {
		old, next = min(old, m), max(next, m)
	}
	p := h.newPg(t, "killm", old)
	p.sql(t, "postgres", "create database shop")
	p.sql(t, "shop", "create table items(id int primary key); insert into items values (1);")
	h.killSteps(t, func() string {
		return h.start(t, "POST", "/postgres/"+p.ID+"/major-upgrade", map[string]any{"major": next})
	}, func() {
		p.healthy(t, "select count(*) from items", "1")
		if got := p.sql(t, "shop", "show server_version_num"); strings.HasPrefix(got, strconv.Itoa(next)) {
			h.Job(t, "POST", "/postgres/"+p.ID+"/major-upgrade/rollback", nil)
			p.healthy(t, "select count(*) from items", "1")
		}
	})
}

func TestPostgresRollbackWithPitr(t *testing.T) {
	h := Shared(t)
	var info struct {
		Majors []int `json:"majors"`
	}
	h.API(t, "GET", "/postgres", nil, &info)
	if len(info.Majors) < 2 {
		t.Skipf("majors: %v", info.Majors)
	}
	old, next := info.Majors[0], info.Majors[0]
	for _, m := range info.Majors {
		old, next = min(old, m), max(next, m)
	}
	p, _ := h.pitrInstanceOf(t, "rollp", old)
	h.archived(t, p, "insert into items values (2, 'before')")
	h.Job(t, "POST", "/postgres/"+p.ID+"/major-upgrade", map[string]any{"major": next})
	h.archived(t, p, "insert into items values (3, 'on the new major')")
	time.Sleep(2 * time.Second)
	inside := strings.TrimSpace(h.Run(t, "date -u +%Y-%m-%dT%H:%M:%SZ"))
	time.Sleep(2 * time.Second)
	h.Job(t, "POST", "/postgres/"+p.ID+"/major-upgrade/rollback", nil)
	p.waitSQL(t, "shop", "select count(*) from items", "2")
	h.archived(t, p, "insert into items values (4, 'after the rollback')")

	status, data, err := h.Request("POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "new", "name": "rollcopy", "time": inside})
	if err != nil || status < 400 || !strings.Contains(string(data), "abandoned") {
		t.Fatalf("restore into the rolled back upgrade: %d %v\n%s", status, err, data)
	}
	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "inplace"})
	p.waitSQL(t, "shop", "select string_agg(id::text, ',' order by id) from items", "1,2,4")
}

func TestPowerLossKeepsAcknowledgedChanges(t *testing.T) {
	h := failureHost(t)
	p := h.newPg(t, "power", 0)
	p.sql(t, "postgres", "create database shop")
	p.sql(t, "shop", "create table items(id int primary key); insert into items values (1);")
	h.addSite(t, "power", "power.test.lan")
	h.Run(t, "echo power-ok > /srv/sites/power/public/index.html; sync")
	p.sql(t, "shop", "insert into items values (2)")
	h.powerLoss(t)
	h.eventuallyServes(t, 2*time.Minute)
	h.eventually(t, "http://power.test.lan/", "power-ok")
	p.waitSQL(t, "shop", "select count(*) from items", "2")
	h.Run(t, "ingrest doctor")
}

func TestPowerLossDuringPitrRestore(t *testing.T) {
	h := Shared(t)
	p, _ := h.pitrInstance(t, "powerr")
	h.archived(t, p, "insert into items values (2, 'kept')")
	job := h.start(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "inplace"})
	h.waitLine(t, job, 4)
	h.powerLoss(t)
	h.jobResult(t, job)
	p.healthy(t, "select count(*) from items", "2")
	h.Run(t, "ingrest doctor")
}

func TestDockerStopsDuringPitrRestore(t *testing.T) {
	h := Shared(t)
	p, _ := h.pitrInstance(t, "dockr")
	h.archived(t, p, "insert into items values (2, 'kept')")
	job := h.start(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "inplace"})
	h.waitLine(t, job, 5)
	t.Cleanup(func() { _, _ = h.Try("systemctl reset-failed docker.socket docker; systemctl start docker") })
	h.Run(t, "systemctl stop docker.socket docker")
	h.waitFailed(t, job, 3*time.Minute)
	h.Run(t, "systemctl start docker")
	p.healthy(t, "select count(*) from items", "2")
	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "inplace"})
	p.healthy(t, "select count(*) from items", "2")
}

func TestPanelStartsWithoutDocker(t *testing.T) {
	h := failureHost(t)
	h.killPanel(t)
	t.Cleanup(func() { _, _ = h.Try("systemctl start docker; systemctl start ingrest") })
	h.Run(t, "systemctl stop docker.socket docker")
	h.Run(t, "systemctl start ingrest")
	h.waitAPI(t, time.Minute)
	for _, path := range []string{"/postgres", "/containers", "/stacks", "/webserver", "/sites"} {
		if status, data, err := h.Request("GET", path, nil); err != nil || status >= 500 {
			t.Errorf("GET %s with no docker: %d %v\n%s", path, status, err, data)
		}
	}
	h.Run(t, "systemctl start docker")
	h.eventuallyServes(t, 2*time.Minute)
	h.Run(t, "ingrest doctor")
}

func TestSiteChangeWithoutDocker(t *testing.T) {
	h := failureHost(t)
	t.Cleanup(func() { _, _ = h.Try("systemctl start docker") })
	h.Run(t, "systemctl stop docker.socket docker")
	status, data, err := h.Request("POST", "/sites", map[string]any{
		"name": "nodocker",
		"type": "static",
		"spec": map[string]any{"domains": []string{"nodocker.test.lan"}, "root": "public"},
	})
	t.Logf("create with no docker: %d %v %s", status, err, data)
	if err != nil || status != http.StatusServiceUnavailable {
		t.Fatalf("create with no docker: %d %v\n%s", status, err, data)
	}
	h.dropSiteLater(t, "nodocker")
	h.Run(t, "systemctl reset-failed docker.socket docker; systemctl start docker")
	h.eventuallyServes(t, 2*time.Minute)
	if status < 300 {
		h.Run(t, "echo nodocker-ok > /srv/sites/nodocker/public/index.html")
		h.eventually(t, "http://nodocker.test.lan/", "nodocker-ok")
	}
	h.Run(t, "ingrest doctor")
}

func TestEdgeRefusesBrokenConfig(t *testing.T) {
	h := failureHost(t)
	var conf struct {
		Conf string `json:"conf"`
	}
	h.API(t, "GET", "/webserver/conf", nil, &conf)
	status, data, err := h.Request("PUT", "/webserver/conf", map[string]any{"conf": conf.Conf + "\nnot_a_directive here;\n"})
	if err != nil || status < 400 || status >= 500 {
		t.Fatalf("broken config: %d %v\n%s", status, err, data)
	}
	h.siteServes(t)
	var after struct {
		Conf string `json:"conf"`
	}
	h.API(t, "GET", "/webserver/conf", nil, &after)
	if after.Conf != conf.Conf {
		t.Fatal("a refused config changed the stored file")
	}
	h.Job(t, "POST", "/webserver/deploy", nil)
	h.siteServes(t)
}

func TestEdgeBrokenFileOnDisk(t *testing.T) {
	h := failureHost(t)
	dir := strings.TrimSpace(h.Run(t, "readlink -f /opt/ingrest/edge/conf/current"))
	t.Cleanup(func() { _, _ = h.Try("sed -i '/^broken_on_disk/d' " + dir + "/edge.conf") })
	h.Run(t, "for f in "+dir+"/edge.conf; do echo 'broken_on_disk;' >> $f; done")
	h.Run(t, "docker kill -s HUP ingrest-edge")
	time.Sleep(2 * time.Second)
	h.siteServes(t)
	h.addSite(t, "after-broken", "afterbroken.test.lan")
	h.Run(t, "echo after-ok > /srv/sites/after-broken/public/index.html")
	h.eventually(t, "http://afterbroken.test.lan/", "after-ok")
	h.siteServes(t)
	h.Run(t, "docker restart ingrest-edge")
	h.eventuallyServes(t, time.Minute)
	h.Run(t, "ingrest doctor")
}

func TestEdgeContainerLost(t *testing.T) {
	h := failureHost(t)
	image := func() string {
		return strings.TrimSpace(h.Run(t, "docker inspect --format '{{.Image}}' ingrest-edge"))
	}
	built := image()
	h.Run(t, "docker kill ingrest-edge")
	h.eventuallyServes(t, 90*time.Second)
	h.Run(t, "docker rm -f ingrest-edge")
	h.eventuallyServes(t, 2*time.Minute)
	if got := image(); got != built {
		t.Fatalf("a lost container rebuilt the image: %s -> %s", built, got)
	}
	h.Run(t, "ingrest doctor")
}

func TestPanelBrokenConfigFile(t *testing.T) {
	h := failureHost(t)
	h.killPanel(t)
	h.Run(t, "cp /opt/ingrest/etc/config.yaml /root/config.keep")
	t.Cleanup(func() {
		_, _ = h.Try("cp /root/config.keep /opt/ingrest/etc/config.yaml; systemctl reset-failed ingrest; systemctl start ingrest")
	})
	h.Run(t, "printf 'listen: [\\n\\tbroken' >> /opt/ingrest/etc/config.yaml")
	if _, err := h.Try("systemctl start ingrest"); err == nil {
		time.Sleep(2 * time.Second)
	}
	log := h.Run(t, "journalctl -u ingrest -n 12 --no-pager")
	if !strings.Contains(log, "config") {
		t.Fatalf("the failure does not name the config:\n%s", log)
	}
	h.siteServes(t)
	h.Run(t, "systemctl stop ingrest; cp /root/config.keep /opt/ingrest/etc/config.yaml; systemctl reset-failed ingrest")
	h.startPanel(t)
	h.siteServes(t)
}

func TestPanelCorruptDatabase(t *testing.T) {
	h := failureHost(t)
	h.killPanel(t)
	h.Run(t, "cd /opt/ingrest/data && mkdir -p /root/db.keep && cp -a ingrest.db* /root/db.keep/")
	restore := "systemctl stop ingrest; systemctl reset-failed ingrest; cd /opt/ingrest/data && rm -f ingrest.db-wal ingrest.db-shm && cp -a /root/db.keep/ingrest.db* . ; systemctl start ingrest"
	t.Cleanup(func() {
		_, _ = h.Try(restore)
		h.waitAPI(t, time.Minute)
	})
	h.Run(t, "cd /opt/ingrest/data && rm -f ingrest.db-wal ingrest.db-shm && dd if=/dev/urandom of=ingrest.db bs=4096 count=8 conv=notrunc status=none")
	_, _ = h.Try("systemctl start ingrest")
	time.Sleep(3 * time.Second)
	log := h.Run(t, "journalctl -u ingrest -n 12 --no-pager")
	if !strings.Contains(strings.ToLower(log), "database") {
		t.Fatalf("the failure does not name the database:\n%s", log)
	}
	h.siteServes(t)
	h.Run(t, restore)
	h.waitAPI(t, time.Minute)
	h.siteServes(t)
}

func TestDiskFullDuringPitrRestore(t *testing.T) {
	h := Shared(t)
	p, _ := h.pitrInstance(t, "fullr")
	p.sql(t, "shop", "create table blob as select g, md5(g::text) from generate_series(1, 2000000) g")
	h.archived(t, p, "insert into items values (2, 'kept')")
	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/backup", nil)
	job := h.start(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "inplace"})
	t.Cleanup(func() { _, _ = h.Try("rm -f /fill") })
	h.waitLine(t, job, 4)
	h.Run(t, "fallocate -l \"$(df --output=avail -B1 / | tail -1)\" /fill || true")
	h.waitFailed(t, job, 5*time.Minute)
	h.Run(t, "rm -f /fill; sync")
	p.healthy(t, "select count(*) from items", "2")
}

func TestPostgresKilledDuringBaseBackup(t *testing.T) {
	h := Shared(t)
	p, _ := h.pitrInstance(t, "killb")
	p.sql(t, "shop", "create table blob as select g, md5(g::text) from generate_series(1, 2000000) g")
	job := h.start(t, "POST", "/postgres/"+p.ID+"/pitr/backup", nil)
	h.waitLine(t, job, 1)
	h.Run(t, "kill -9 $(docker inspect --format '{{.State.Pid}}' ingrest-pg-killb)")
	h.waitFailed(t, job, 2*time.Minute)
	p.waitSQL(t, "shop", "select count(*) from items", "1")
	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/backup", nil)
}

func TestPitrStorageOffline(t *testing.T) {
	h := Shared(t)
	p, dir := h.pitrInstance(t, "offs")
	h.archived(t, p, "insert into items values (2, 'before')")
	t.Cleanup(func() { _, _ = h.Try("chattr -R -i " + dir) })
	h.Run(t, "chattr -R +i "+dir)
	p.sql(t, "shop", "insert into items values (3, 'while offline')")
	p.sql(t, "postgres", "select pg_switch_wal()")
	p.waitSQL(t, "postgres", "select failed_count > 0 from pg_stat_archiver", "t")
	var state map[string]any
	h.API(t, "GET", "/postgres/"+p.ID+"/pitr", nil, &state)
	t.Logf("offline state: %v", state["panel"])
	if text, _ := json.Marshal(state["panel"]); !strings.Contains(string(text), "error") && !strings.Contains(string(text), "fail") {
		t.Fatalf("the panel does not show the failing archive: %v", state)
	}
	h.Run(t, "chattr -R -i "+dir)
	h.archived(t, p, "insert into items values (4, 'after')")
	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "inplace"})
	p.waitSQL(t, "shop", "select count(*) from items", "4")
}

func TestBackupStorageOffline(t *testing.T) {
	h := Shared(t)
	h.Run(t, "mkdir -p /srv/offdata && echo data > /srv/offdata/a.txt")
	var storage, set struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/backups/storages", map[string]any{"name": "off", "kind": "local", "path": "/srv/off-repo"}, &storage)
	h.API(t, "POST", "/backups/sets", map[string]any{"name": "off", "enabled": true, "spec": map[string]any{
		"sources":      []map[string]any{{"kind": "path", "path": "/srv/offdata"}},
		"storages":     []string{storage.ID},
		"schedule":     "@daily",
		"keep":         map[string]int{"hourly": 0, "daily": 7, "weekly": 0, "monthly": 0, "yearly": 0},
		"check":        false,
		"test_restore": false,
		"notify":       false,
	}}, &set)
	t.Cleanup(func() {
		_, _ = h.Try("chattr -R -i /srv/off-repo; rm -rf /srv/off-repo /srv/offdata")
		h.API(t, "DELETE", "/backups/sets/"+set.ID, nil, nil)
		h.API(t, "DELETE", "/backups/storages/"+storage.ID, nil, nil)
	})
	h.Job(t, "POST", "/backups/sets/"+set.ID+"/run", map[string]string{"kind": "backup"})
	h.Run(t, "chattr -R +i /srv/off-repo")
	job := h.start(t, "POST", "/backups/sets/"+set.ID+"/run", map[string]string{"kind": "backup"})
	h.waitFailed(t, job, 3*time.Minute)
	h.Run(t, "chattr -R -i /srv/off-repo")
	h.Job(t, "POST", "/backups/sets/"+set.ID+"/run", map[string]string{"kind": "backup"})
}

func TestGitRemoteDown(t *testing.T) {
	const site = "http://gitdown.test.lan/"
	h := Shared(t)
	token := h.Forgejo(t)
	h.NewRepo(t, token, "gitdown", map[string]string{"Dockerfile": appDockerfile, "index.html": "gitdown-0\n"})
	a := h.createApp(t, token, "gitdown", "gitdown.test.lan", map[string]any{"builder": "dockerfile"})
	h.eventually(t, site, "gitdown-0")
	t.Cleanup(func() { _, _ = h.Try("systemctl start forgejo") })
	h.Run(t, "systemctl stop forgejo")
	job := h.start(t, "POST", "/apps/"+a.ID+"/deploy", map[string]any{})
	h.waitFailed(t, job, 3*time.Minute)
	if res := h.Outside(t, site); res.Status != http.StatusOK || !strings.Contains(res.Body, "gitdown-0") {
		t.Fatalf("live release with the remote down: %d %q", res.Status, res.Body)
	}
	h.Run(t, "systemctl start forgejo; for i in $(seq 1 60); do curl -fs -o /dev/null http://127.0.0.1:3000/ && break; sleep 1; done")
	h.Commit(t, "gitdown", map[string]string{"index.html": "gitdown-1\n"}, "next")
	h.WaitJob(t, h.start(t, "POST", "/apps/"+a.ID+"/deploy", map[string]any{}))
	h.eventually(t, site, "gitdown-1")
}

func TestRegistryDown(t *testing.T) {
	h := failureHost(t)
	block := "ip route replace blackhole 192.0.2.1; for n in registry-1.docker.io auth.docker.io production.cloudflare.docker.com; do echo \"192.0.2.1 $n\" >> /etc/hosts; done; docker rmi busybox:1.36.0 >/dev/null 2>&1 || true"
	unblock := "sed -i '/^192.0.2.1 /d' /etc/hosts; ip route del blackhole 192.0.2.1"
	t.Cleanup(func() { _, _ = h.Try(unblock) })
	lift := func() {}
	if rules := h.cacheBlock(t, "reject with tcp reset"); rules != nil {
		lift = h.blackhole(t, rules...)
	}
	h.Run(t, block)
	var created struct {
		JobID string `json:"job_id"`
		Stack struct {
			ID string `json:"id"`
		} `json:"stack"`
	}
	const compose = "services:\n  app:\n    image: busybox:1.36.0\n    command: sleep 600\n"
	h.API(t, "POST", "/stacks", map[string]any{"name": "regdown", "deploy": true, "compose": compose, "env": ""}, &created)
	t.Cleanup(func() { h.Job(t, "DELETE", "/stacks/"+created.Stack.ID+"?purge=true", nil) })
	h.waitFailed(t, created.JobID, 4*time.Minute)
	h.siteServes(t)
	h.Run(t, unblock)
	lift()
	h.Job(t, "POST", "/stacks/"+created.Stack.ID+"/apply", stackApply(compose))
	h.Run(t, "docker ps --format '{{.Names}}' | grep -q regdown")
}

type systemTask struct {
	Key       string `json:"key"`
	Running   bool   `json:"running"`
	Queued    bool   `json:"queued"`
	LastRun   string `json:"last_run"`
	LastError string `json:"last_error"`
}

func (h *Host) systemTask(t *testing.T, key string) systemTask {
	t.Helper()
	var list struct {
		Items []systemTask `json:"items"`
	}
	started := time.Now()
	h.API(t, "GET", "/cron/system", nil, &list)
	if d := time.Since(started); d > 3*time.Second {
		t.Errorf("task list took %s", d)
	}
	for _, x := range list.Items {
		if x.Key == key {
			return x
		}
	}
	t.Fatalf("no system task %s", key)
	return systemTask{}
}

func (h *Host) runTask(t *testing.T, key string, limit time.Duration) systemTask {
	t.Helper()
	end := time.Now().Add(limit)
	asked := false
	for {
		x := h.systemTask(t, key)
		switch {
		case asked && !x.Running && !x.Queued:
			if x.LastError != "" {
				t.Logf("%s: %s", key, x.LastError)
			}
			return x
		case !asked && !x.Running && !x.Queued:
			switch status, data, err := h.Request("POST", "/cron/system/"+key+"/run", nil); {
			case err == nil && status == http.StatusAccepted:
				asked = true
				continue
			case err != nil || status != http.StatusConflict:
				t.Fatalf("run %s: %d %s %v", key, status, data, err)
			}
		}
		if time.Now().After(end) {
			t.Fatalf("task %s did not finish the requested run within %s", key, limit)
		}
		time.Sleep(time.Second)
	}
}

func TestNetworkOutage(t *testing.T) {
	for _, tc := range []struct {
		name, cut, back string
	}{
		{"no route", "ip route save default > /root/route.keep; ip route del default", "ip route restore < /root/route.keep"},
		{"no dns", "cp /etc/resolv.conf /root/resolv.keep; ip route replace blackhole 192.0.2.1; echo 'nameserver 192.0.2.1' > /etc/resolv.conf", "cp /root/resolv.keep /etc/resolv.conf; ip route del blackhole 192.0.2.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := failureHost(t)
			t.Cleanup(func() { _, _ = h.Try(tc.back) })
			h.Run(t, tc.cut)
			for _, key := range []string{"firewall.lists", "geoip.update", "panel.updates", "shield.bots", "os.updates"} {
				h.runTask(t, key, 3*time.Minute)
			}
			h.siteServes(t)
			if status, data, err := h.Request("GET", "/alerts", nil); err != nil || status >= 500 {
				t.Fatalf("alerts: %d %v\n%s", status, err, data)
			}
			h.Run(t, tc.back)
			h.runTask(t, "os.updates", 3*time.Minute)
			h.Run(t, "ingrest doctor")
		})
	}
}

func TestKillPanelDuringSiteChanges(t *testing.T) {
	h := failureHost(t)
	id := h.addSite(t, "churn", "churn.test.lan")
	h.Run(t, "echo churn-ok > /srv/sites/churn/public/index.html")
	h.eventually(t, "http://churn.test.lan/", "churn-ok")
	var site map[string]any
	h.API(t, "GET", "/sites/"+id, nil, &site)
	for i := range 6 {
		spec, _ := site["spec"].(map[string]any)
		spec["domains"] = []string{"churn.test.lan", fmt.Sprintf("churn%d.test.lan", i)}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _, _ = h.Request("PUT", "/sites/"+id, map[string]any{"spec": spec})
		}()
		time.Sleep(time.Duration(30*i) * time.Millisecond)
		h.killPanel(t)
		<-done
		h.siteServes(t)
		h.startPanel(t)
		h.siteServes(t)
		h.eventually(t, "http://churn.test.lan/", "churn-ok")
	}
	h.Run(t, "ingrest doctor")
}

func (h *Host) answers(t *testing.T, limit time.Duration, paths ...string) {
	t.Helper()
	slots := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for _, path := range paths {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			type result struct {
				status int
				err    error
			}
			done := make(chan result, 1)
			started := time.Now()
			go func() {
				status, _, err := h.Request("GET", path, nil)
				done <- result{status, err}
			}()
			select {
			case r := <-done:
				if took := time.Since(started); took > time.Second {
					t.Logf("GET %s: %d %v in %s", path, r.status, r.err, took.Round(time.Millisecond))
				}
			case <-time.After(limit):
				t.Errorf("GET %s did not answer in %s", path, limit)
			}
		})
	}
	wg.Wait()
}

func readPaths(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile("../../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	var out []string
	for path, ops := range spec.Paths {
		if _, ok := ops["get"]; ok && !strings.Contains(path, "{") && !strings.HasSuffix(path, "/events") {
			out = append(out, path)
		}
	}
	slices.Sort(out)
	return out
}

func TestDockerHung(t *testing.T) {
	h := failureHost(t)
	p := h.newPg(t, "hung", 0)
	resume := "kill -CONT $(pidof dockerd)"
	t.Cleanup(func() { _, _ = h.Try(resume) })
	h.Run(t, "kill -STOP $(pidof dockerd)")
	h.siteServes(t)
	h.answers(t, 30*time.Second, readPaths(t)...)
	h.Run(t, resume+"; docker ps -q > /dev/null")
	p.waitSQL(t, "postgres", "select 1", "1")
	end := time.Now().Add(2 * time.Minute)
	for {
		var list struct {
			Runtimes []string `json:"runtimes"`
		}
		h.API(t, "GET", "/postgres", nil, &list)
		if len(list.Runtimes) > 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the panel does not see docker after it recovered")
		}
		time.Sleep(time.Second)
	}
	h.answers(t, 20*time.Second, "/containers", "/postgres")
	h.Run(t, "ingrest doctor")
}

func TestLogsBeforeEpochRefused(t *testing.T) {
	h := Shared(t)
	id := strings.TrimSpace(h.Run(t, "docker ps -q -f name=^ingrest-edge$"))
	for _, query := range []string{"since=0663-11-29T00:16:03Z", "until=1901-06-03T01:04:46Z"} {
		status, body, err := h.Request("GET", "/containers/"+id+"/logs?"+query, nil)
		if err != nil || status != http.StatusUnprocessableEntity {
			t.Fatalf("%s: %d %v %s", query, status, err, body)
		}
	}
	status, body, err := h.Request("GET", "/containers/"+id+"/logs?since=2020-01-01T00:00:00Z", nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("recent since: %d %v %s", status, err, body)
	}
}

func TestPostgresFrozen(t *testing.T) {
	h := Shared(t)
	frozen := h.newPg(t, "frozen", 0)
	other := h.newPg(t, "other", 0)
	t.Cleanup(func() { _, _ = h.Try("docker unpause ingrest-pg-frozen") })
	h.Run(t, "docker pause ingrest-pg-frozen")
	h.answers(t, 20*time.Second, "/postgres", "/postgres/"+frozen.ID, "/postgres/"+other.ID)
	status, data, err := h.Request("POST", "/postgres/"+frozen.ID+"/dumps", map[string]any{"database": "postgres"})
	t.Logf("dump of a frozen server: %d %v %s", status, err, data)
	other.sql(t, "postgres", "select 1")
	h.Run(t, "docker unpause ingrest-pg-frozen")
	frozen.waitSQL(t, "postgres", "select 1", "1")
}

func TestDockerStopsDuringDeploy(t *testing.T) {
	const site = "http://dockd.test.lan/"
	h := Shared(t)
	token := h.Forgejo(t)
	h.NewRepo(t, token, "dockd", map[string]string{"Dockerfile": appDockerfile, "index.html": "dockd-0\n"})
	a := h.createApp(t, token, "dockd", "dockd.test.lan", map[string]any{"builder": "dockerfile"})
	h.eventually(t, site, "dockd-0")
	h.Commit(t, "dockd", map[string]string{"index.html": "dockd-1\n"}, "next")
	job := h.start(t, "POST", "/apps/"+a.ID+"/deploy", map[string]any{})
	h.waitLine(t, job, 4)
	t.Cleanup(func() { _, _ = h.Try("systemctl start docker") })
	h.Run(t, "systemctl stop docker.socket docker")
	h.waitFailed(t, job, 3*time.Minute)
	h.Run(t, "systemctl start docker")
	h.eventually(t, site, "dockd-0")
	h.WaitJob(t, h.start(t, "POST", "/apps/"+a.ID+"/deploy", map[string]any{}))
	h.eventually(t, site, "dockd-1")
	if out := h.Run(t, "docker ps --format '{{.Names}}' | grep -c dockd || true"); strings.TrimSpace(out) != "1" {
		t.Fatalf("containers after the outage: %s", out)
	}
}

func TestKillPanelDuringStackApply(t *testing.T) {
	h := Shared(t)
	compose := func(n int) string {
		return fmt.Sprintf("services:\n  a:\n    image: %s\n    command: sleep 60%d\n  b:\n    image: %s\n    command: sleep 60%d\n", testImage, n, testImage, n)
	}
	var created struct {
		JobID string `json:"job_id"`
		Stack struct {
			ID string `json:"id"`
		} `json:"stack"`
	}
	h.API(t, "POST", "/stacks", map[string]any{"name": "killst", "deploy": true, "compose": compose(0), "env": ""}, &created)
	t.Cleanup(func() { h.Job(t, "DELETE", "/stacks/"+created.Stack.ID+"?purge=true", nil) })
	h.WaitJob(t, created.JobID)
	n := 0
	h.killSteps(t, func() string {
		n++
		return h.start(t, "POST", "/stacks/"+created.Stack.ID+"/apply", stackApply(compose(n)))
	}, func() {
		h.Job(t, "POST", "/stacks/"+created.Stack.ID+"/apply", stackApply(compose(n)))
		if out := h.Run(t, "docker ps --format '{{.Names}}' | grep -c killst || true"); strings.TrimSpace(out) != "2" {
			t.Fatalf("containers after apply: %s", out)
		}
	})
}

func TestKillPanelDuringComposeDeploy(t *testing.T) {
	const site = "http://killcd.test.lan/"
	h := Shared(t)
	token := h.Forgejo(t)
	files := func(n int) map[string]string {
		return map[string]string{
			"Dockerfile":  appDockerfile,
			"index.html":  fmt.Sprintf("killcd-%d\n", n),
			"compose.yml": fmt.Sprintf("services:\n  web:\n    build: .\n  worker:\n    image: %s\n    command: sleep 60%d\n", testImage, n),
		}
	}
	h.NewRepo(t, token, "killcd", files(0))
	a := h.createApp(t, token, "killcd", "killcd.test.lan", map[string]any{"builder": "compose", "compose": "compose.yml"})
	h.eventually(t, site, "killcd-0")
	n := 0
	h.killSteps(t, func() string {
		n++
		h.Commit(t, "killcd", files(n), fmt.Sprintf("v%d", n))
		return h.start(t, "POST", "/apps/"+a.ID+"/deploy", map[string]any{})
	}, func() {
		h.Job(t, "POST", "/apps/"+a.ID+"/deploy", map[string]any{})
		h.eventually(t, site, fmt.Sprintf("killcd-%d", n))
		names := h.Run(t, "docker ps -a --format '{{.Names}} {{.State}}' | grep ingrest-app-killcd || true")
		lines := strings.Split(strings.TrimSpace(names), "\n")
		if len(lines) != 2 || strings.Contains(names, "_ingrest-app-killcd") || strings.Count(names, " running") != 2 {
			t.Fatalf("containers after deploy:\n%s", names)
		}
	})
}

func TestUpstreamDown(t *testing.T) {
	const site = "http://updown.test.lan/"
	h := Shared(t)
	token := h.Forgejo(t)
	h.NewRepo(t, token, "updown", map[string]string{"Dockerfile": appDockerfile, "index.html": "updown-0\n"})
	h.createApp(t, token, "updown", "updown.test.lan", map[string]any{"builder": "dockerfile"})
	h.eventually(t, site, "updown-0")
	name := strings.TrimSpace(h.Run(t, "docker ps --format '{{.Names}}' | grep updown | head -1"))
	t.Cleanup(func() { _, _ = h.Try("docker start " + name) })
	h.Run(t, "docker stop "+name)
	res := h.Outside(t, site)
	if res.Status < 500 || res.Body == "" {
		t.Fatalf("site with a stopped upstream: %d %q", res.Status, res.Body)
	}
	h.Run(t, "! systemctl is-active -q ingrest-edge-proxy || systemctl kill -s KILL ingrest-edge-proxy")
	h.Run(t, "docker start "+name)
	h.eventually(t, site, "updown-0")
}

func TestPitrCorruptBaseBackup(t *testing.T) {
	h := Shared(t)
	p, dir := h.pitrInstance(t, "corrb")
	h.archived(t, p, "insert into items values (2, 'kept')")
	h.Run(t, "f=$(find "+dir+" -path '*basebackups_005/*' -name '*.tar*' -size +1k | head -1); [ -n \"$f\" ] && dd if=/dev/urandom of=\"$f\" bs=1k count=8 conv=notrunc status=none")
	job := h.start(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "inplace"})
	h.waitFailed(t, job, 5*time.Minute)
	p.healthy(t, "select count(*) from items", "2")
}

func TestPitrMissingWALSegment(t *testing.T) {
	h := Shared(t)
	p, dir := h.pitrInstance(t, "gapw")
	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/backup", nil)
	h.archived(t, p, "insert into items values (2, 'in the lost segment')")
	wal := p.sql(t, "postgres", "select last_archived_wal from pg_stat_archiver")
	h.archived(t, p, "insert into items values (3, 'after the gap')")
	h.archived(t, p, "insert into items values (4, 'newest')")
	h.Run(t, "rm "+dir+"/pitr/*/wal_005/"+wal+".*")
	job := h.start(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "inplace"})
	h.waitFailed(t, job, 3*time.Minute)
	p.healthy(t, "select count(*) from items", "4")
}

func TestCorruptBackupRestore(t *testing.T) {
	h := Shared(t)
	h.Run(t, "mkdir -p /srv/corrdata && head -c 50000000 /dev/urandom > /srv/corrdata/a.bin")
	var storage, set struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/backups/storages", map[string]any{"name": "corr", "kind": "local", "path": "/srv/corr-repo"}, &storage)
	h.API(t, "POST", "/backups/sets", map[string]any{"name": "corr", "enabled": true, "spec": map[string]any{
		"sources":      []map[string]any{{"kind": "path", "path": "/srv/corrdata"}},
		"storages":     []string{storage.ID},
		"schedule":     "@daily",
		"keep":         map[string]int{"hourly": 0, "daily": 7, "weekly": 0, "monthly": 0, "yearly": 0},
		"check":        false,
		"test_restore": false,
		"notify":       false,
	}}, &set)
	t.Cleanup(func() {
		_, _ = h.Try("rm -rf /srv/corr-repo /srv/corrdata")
		h.API(t, "DELETE", "/backups/sets/"+set.ID, nil, nil)
		h.API(t, "DELETE", "/backups/storages/"+storage.ID, nil, nil)
	})
	h.Job(t, "POST", "/backups/sets/"+set.ID+"/run", map[string]string{"kind": "backup"})
	var snapshots struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	h.API(t, "GET", fmt.Sprintf("/backups/sets/%s/snapshots?storage=%s", set.ID, storage.ID), nil, &snapshots)
	var contents struct {
		Items []struct {
			Key  string `json:"key"`
			Kind string `json:"kind"`
		} `json:"items"`
	}
	h.API(t, "GET", fmt.Sprintf("/backups/sets/%s/snapshots/%s?storage=%s", set.ID, snapshots.Items[0].ID, storage.ID), nil, &contents)
	var items []string
	for _, it := range contents.Items {
		if it.Kind == "path" {
			items = append(items, it.Key)
		}
	}
	h.Run(t, "find /srv/corr-repo -path '*/data/*' -type f -size +10M | while read f; do chmod u+w \"$f\"; dd if=/dev/urandom of=\"$f\" bs=1k seek=4000 count=64 conv=notrunc status=none; done")
	h.Run(t, "head -c 3000000 /dev/urandom > /srv/corrdata/a.bin")
	job := h.start(t, "POST", "/backups/sets/"+set.ID+"/restore", map[string]any{"storage": storage.ID, "snapshot": snapshots.Items[0].ID, "items": items, "mode": "original"})
	w := h.waitFailed(t, job, 3*time.Minute)
	var log strings.Builder
	for _, l := range w.Lines {
		log.WriteString(l.Line + "\n")
	}
	if !strings.Contains(log.String(), "safety snapshot") {
		t.Errorf("the job does not say where the previous state is:\n%s", log.String())
	}
}

func TestKillPanelDuringBackupRestore(t *testing.T) {
	h := Shared(t)
	h.Run(t, "mkdir -p /srv/killdata && head -c 200000000 /dev/urandom > /srv/killdata/a.bin && md5sum /srv/killdata/a.bin > /root/kill.sum")
	var storage, set struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/backups/storages", map[string]any{"name": "killbk", "kind": "local", "path": "/srv/kill-repo"}, &storage)
	h.API(t, "POST", "/backups/sets", map[string]any{"name": "killbk", "enabled": true, "spec": map[string]any{
		"sources":      []map[string]any{{"kind": "path", "path": "/srv/killdata"}},
		"storages":     []string{storage.ID},
		"schedule":     "@daily",
		"keep":         map[string]int{"hourly": 0, "daily": 7, "weekly": 0, "monthly": 0, "yearly": 0},
		"check":        false,
		"test_restore": false,
		"notify":       false,
	}}, &set)
	t.Cleanup(func() {
		_, _ = h.Try("rm -rf /srv/kill-repo /srv/killdata /root/kill.sum")
		h.API(t, "DELETE", "/backups/sets/"+set.ID, nil, nil)
		h.API(t, "DELETE", "/backups/storages/"+storage.ID, nil, nil)
	})
	h.Job(t, "POST", "/backups/sets/"+set.ID+"/run", map[string]string{"kind": "backup"})
	var snapshots struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	h.API(t, "GET", fmt.Sprintf("/backups/sets/%s/snapshots?storage=%s", set.ID, storage.ID), nil, &snapshots)
	var contents struct {
		Items []struct {
			Key  string `json:"key"`
			Kind string `json:"kind"`
		} `json:"items"`
	}
	h.API(t, "GET", fmt.Sprintf("/backups/sets/%s/snapshots/%s?storage=%s", set.ID, snapshots.Items[0].ID, storage.ID), nil, &contents)
	var items []string
	for _, it := range contents.Items {
		if it.Kind == "path" {
			items = append(items, it.Key)
		}
	}
	body := map[string]any{"storage": storage.ID, "snapshot": snapshots.Items[0].ID, "items": items, "mode": "original"}
	h.killSteps(t, func() string {
		h.Run(t, "head -c 1000 /dev/urandom > /srv/killdata/a.bin")
		return h.start(t, "POST", "/backups/sets/"+set.ID+"/restore", body)
	}, func() {
		h.Run(t, "head -c 1000 /dev/urandom > /srv/killdata/other")
	})
	h.Run(t, "rm -f /srv/killdata/other")
	h.Job(t, "POST", "/backups/sets/"+set.ID+"/restore", body)
	h.Run(t, "md5sum -c /root/kill.sum")
	if out := h.Run(t, "ls -A /srv/killdata"); strings.TrimSpace(out) != "a.bin" {
		t.Fatalf("after a clean restore: %s", out)
	}
	h.Run(t, "test -z \"$(pgrep -x restic)\"")
	h.Job(t, "POST", "/backups/sets/"+set.ID+"/run", map[string]string{"kind": "backup"})
}

func TestAcmeDown(t *testing.T) {
	h := failureHost(t)
	var created struct {
		Certificate struct {
			ID string `json:"id"`
		} `json:"certificate"`
		JobID string `json:"job_id"`
	}
	h.API(t, "POST", "/certificates", map[string]any{"name": "acmedown", "source": "acme", "spec": map[string]any{
		"domains": []string{"failure.test.lan"}, "ca": "custom", "directory_url": "https://localhost:14999/dir", "challenge": "http",
	}}, &created)
	t.Cleanup(func() { h.API(t, "DELETE", "/certificates/"+created.Certificate.ID, nil, nil) })
	if created.JobID != "" {
		h.waitFailed(t, created.JobID, 3*time.Minute)
	}
	h.siteServes(t)
}

func TestToolDamaged(t *testing.T) {
	h := Shared(t)
	p, _ := h.pitrInstance(t, "toold")
	h.archived(t, p, "insert into items values (2, 'before')")
	h.Run(t, "for f in /opt/ingrest/data/tools/wal-g-*; do case $f in *.sum) ;; *) head -c 100 /dev/urandom > \"$f\" ;; esac; done")
	h.killPanel(t)
	h.startPanel(t)
	h.archived(t, p, "insert into items values (3, 'after')")
	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/backup", nil)
}

type dockerCall struct {
	method, path string
	body         any
}

func (h *Host) callsAnswer(t *testing.T, limit time.Duration, calls []dockerCall) {
	t.Helper()
	var wg sync.WaitGroup
	for _, c := range calls {
		wg.Go(func() {
			done := make(chan struct{})
			started := time.Now()
			go func() {
				defer close(done)
				status, data, err := h.Request(c.method, c.path, c.body)
				t.Logf("%s %s: %d %v in %s %.120s", c.method, c.path, status, err, time.Since(started).Round(100*time.Millisecond), data)
			}()
			select {
			case <-done:
			case <-time.After(limit):
				t.Errorf("%s %s did not answer in %s", c.method, c.path, limit)
			}
		})
	}
	wg.Wait()
}

func TestDockerMutationsHung(t *testing.T) {
	h := failureHost(t)
	h.Run(t, "docker run -d --name mutant "+testImage+" sleep 86400 >/dev/null; docker run -d --name mutant2 "+testImage+" sleep 86400 >/dev/null; docker network create mutnet >/dev/null; docker volume create mutvol >/dev/null")
	t.Cleanup(func() {
		_, _ = h.Try("docker rm -f mutant mutant2 >/dev/null 2>&1; docker network rm mutnet mutnew >/dev/null 2>&1; docker volume rm mutvol mutnew >/dev/null 2>&1")
	})
	id := strings.TrimSpace(h.Run(t, "docker inspect -f '{{.Id}}' mutant"))
	other := strings.TrimSpace(h.Run(t, "docker inspect -f '{{.Id}}' mutant2"))
	resume := "kill -CONT $(pidof containerd)"
	t.Cleanup(func() { _, _ = h.Try(resume) })
	h.Run(t, "kill -STOP $(pidof containerd)")
	h.siteServes(t)
	h.callsAnswer(t, 150*time.Second, []dockerCall{
		{"POST", "/containers/" + id + "/stop", nil},
		{"POST", "/containers/" + other + "/pause", nil},
		{"DELETE", "/containers/" + other, nil},
		{"POST", "/networks", map[string]any{"name": "mutnew", "runtime": "docker"}},
		{"POST", "/volumes", map[string]any{"name": "mutnew", "runtime": "docker"}},
		{"DELETE", "/networks/mutnet?runtime=docker", nil},
		{"DELETE", "/volumes/mutvol?runtime=docker", nil},
		{"POST", "/prune", map[string]any{"categories": []string{"dangling", "networks"}}},
	})
	h.answers(t, 30*time.Second, "/containers", "/images")
	h.Run(t, resume+"; docker ps -q > /dev/null")
	h.API(t, "POST", "/containers/"+id+"/start", nil, nil)
	h.Run(t, "test \"$(docker inspect -f '{{.State.Running}}' mutant)\" = true")
	h.answers(t, 20*time.Second, "/containers", "/images", "/networks", "/volumes")
	h.siteServes(t)
	h.Run(t, "ingrest doctor")
}

func TestCancelDeployOnFrozenContainers(t *testing.T) {
	const site = "http://frozen.test.lan/"
	h := Shared(t)
	token := h.Forgejo(t)
	h.NewRepo(t, token, "frozen", map[string]string{"Dockerfile": appDockerfile, "index.html": "frozen-0\n"})
	a := h.createApp(t, token, "frozen", "frozen.test.lan", map[string]any{"builder": "dockerfile"})
	h.eventually(t, site, "frozen-0")
	h.Commit(t, "frozen", map[string]string{"index.html": "frozen-1\n"}, "next")
	resume := "kill -CONT $(pidof containerd)"
	t.Cleanup(func() { _, _ = h.Try(resume) })
	job := h.start(t, "POST", "/apps/"+a.ID+"/deploy", map[string]any{})
	h.untilLine(t, job, "Starting", 3*time.Minute)
	h.Run(t, "kill -STOP $(pidof containerd)")
	time.Sleep(2 * time.Second)
	within(t, 7*time.Minute, "cancel on frozen containerd", func() { h.cancelJob(t, job, 6*time.Minute) })
	h.Run(t, resume+"; docker ps -q > /dev/null")
	h.WaitJob(t, h.start(t, "POST", "/apps/"+a.ID+"/deploy", map[string]any{}))
	h.eventually(t, site, "frozen-1")
}

func stackApply(compose string) map[string]any {
	return map[string]any{"files": []map[string]string{{"path": "compose.yml", "kind": "compose", "content": compose}, {"path": ".env", "kind": "env", "content": ""}}}
}

func TestKillPanelDuringAptInstall(t *testing.T) {
	h := Shared(t)
	t.Cleanup(func() { _, _ = h.Try("systemctl start ingrest") })
	auto := map[string]any{"enabled": true, "scope": "security", "reboot": false, "reboot_time": "04:00", "remove_unused": false}
	h.Run(t, "DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=300 purge -y -q unattended-upgrades >/dev/null")
	job := h.start(t, "PUT", "/system/updates/auto", auto)
	h.Run(t, "for i in $(seq 1200); do pgrep -x dpkg >/dev/null && break; sleep 0.1; done; pgrep -x dpkg")
	h.killPanel(t)
	t.Log("apt finishes without the panel")
	h.Run(t, "for i in $(seq 300); do pgrep -x apt-get >/dev/null || break; sleep 1; done; ! pgrep -x apt-get")
	if out := h.Run(t, "dpkg --audit; dpkg-query -W -f '${db:Status-Abbrev}' unattended-upgrades"); strings.TrimSpace(out) != "ii" {
		t.Fatalf("dpkg after the panel died mid-install:\n%s", out)
	}
	h.startPanel(t)
	h.jobResult(t, job)
	h.Job(t, "PUT", "/system/updates/auto", auto)
}
