//go:build vm

package vm

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	internetDrop  = `ip daddr != { 127.0.0.0/8, 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16 } drop`
	internet6Drop = `ip6 daddr != { ::1, fc00::/7, fe80::/10, ff00::/8 } drop`
)

func internetCut(chains ...string) []string {
	var rules []string
	for _, c := range chains {
		rules = append(rules, c+" "+internetDrop, c+" meta l4proto ipv6-icmp accept", c+" "+internet6Drop)
	}
	return rules
}

func (h *Host) blackhole(t *testing.T, rules ...string) (lift func()) {
	t.Helper()
	h.Arm(t, 20*time.Minute)
	script := `nft add table inet vmlock
nft 'add chain inet vmlock in { type filter hook input priority -10; }'
nft 'add chain inet vmlock out { type filter hook output priority -10; }'
nft 'add chain inet vmlock pass { type filter hook forward priority -10; }'
`
	for _, r := range rules {
		script += "nft add rule inet vmlock " + r + "\n"
	}
	h.Run(t, script)
	lifted := false
	lift = func() {
		if !lifted {
			lifted = true
			h.Run(t, "nft delete table inet vmlock")
		}
	}
	t.Cleanup(func() {
		if !lifted {
			_, _ = h.Try("nft delete table inet vmlock")
		}
	})
	return lift
}

func within(t *testing.T, limit time.Duration, what string, run func()) {
	t.Helper()
	done := make(chan struct{})
	started := time.Now()
	go func() {
		defer close(done)
		run()
	}()
	select {
	case <-done:
		t.Logf("%s took %s", what, time.Since(started).Round(100*time.Millisecond))
	case <-time.After(limit):
		t.Fatalf("%s did not end in %s", what, limit)
	}
}

func (h *Host) cancelJob(t *testing.T, job string, limit time.Duration) {
	t.Helper()
	h.API(t, "POST", "/jobs/"+job+"/cancel", nil, nil)
	end := time.Now().Add(limit)
	for {
		var state struct {
			Status string `json:"status"`
		}
		h.API(t, "GET", "/jobs/"+job, nil, &state)
		if state.Status != "queued" && state.Status != "running" {
			if state.Status != "canceled" {
				t.Fatalf("job %s ended %s", job, state.Status)
			}
			return
		}
		if time.Now().After(end) {
			t.Fatalf("canceled job %s still runs after %s", job, limit)
		}
		time.Sleep(time.Second)
	}
}

func TestGitSilent(t *testing.T) {
	const site = "http://gitsilent.test.lan/"
	h := Shared(t)
	token := h.Forgejo(t)
	h.NewRepo(t, token, "gitsilent", map[string]string{"Dockerfile": appDockerfile, "index.html": "gitsilent-0\n"})
	a := h.createApp(t, token, "gitsilent", "gitsilent.test.lan", map[string]any{"builder": "dockerfile"})
	h.eventually(t, site, "gitsilent-0")
	var key struct {
		KeyID string `json:"key_id"`
	}
	h.API(t, "POST", "/apps/keys", nil, &key)
	check := map[string]any{"key_id": key.KeyID, "source": map[string]any{"url": forgejoSSH + "gitsilent.git", "branch": "main", "provider": "gitea", "auth": "key", "trigger": "branch"}}

	for _, tc := range []struct{ name, rule string }{
		{"dropped syn", "in tcp dport 2222 drop"},
		{"handshake stalls", "in tcp dport 2222 tcp flags \\& syn == 0 drop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lift := h.blackhole(t, tc.rule)
			defer lift()
			within(t, 40*time.Second, "source check", func() {
				status, data, err := h.Request("POST", "/apps/source/check", check)
				t.Logf("source check: %d %v %s", status, err, data)
			})
			job := h.start(t, "POST", "/apps/"+a.ID+"/deploy", map[string]any{})
			time.Sleep(3 * time.Second)
			h.cancelJob(t, job, 20*time.Second)
			if res := h.Outside(t, site); res.Status != http.StatusOK || !strings.Contains(res.Body, "gitsilent-0") {
				t.Fatalf("live release: %d %q", res.Status, res.Body)
			}
			lift()
			h.Job(t, "POST", "/apps/"+a.ID+"/deploy", map[string]any{})
		})
	}
}

func TestToolDownloadSilent(t *testing.T) {
	h := Shared(t)
	p, _ := h.pitrInstance(t, "tools")
	h.Run(t, "mkdir -p /srv/tooldata && echo data > /srv/tooldata/a.txt")
	var storage, set struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/backups/storages", map[string]any{"name": "toolrepo", "kind": "local", "path": "/srv/tool-repo"}, &storage)
	h.API(t, "POST", "/backups/sets", map[string]any{"name": "toolset", "enabled": true, "spec": map[string]any{
		"sources":      []map[string]any{{"kind": "path", "path": "/srv/tooldata"}},
		"storages":     []string{storage.ID},
		"schedule":     "@daily",
		"keep":         map[string]int{"hourly": 0, "daily": 7, "weekly": 0, "monthly": 0, "yearly": 0},
		"check":        false,
		"test_restore": false,
		"notify":       false,
	}}, &set)
	t.Cleanup(func() {
		_, _ = h.Try("rm -rf /srv/tool-repo /srv/tooldata")
		h.API(t, "DELETE", "/backups/sets/"+set.ID, nil, nil)
		h.API(t, "DELETE", "/backups/storages/"+storage.ID, nil, nil)
	})
	h.Job(t, "POST", "/backups/sets/"+set.ID+"/run", map[string]string{"kind": "backup"})
	lift := h.blackhole(t, append(internetCut("out"), h.cacheBlock(t, "drop")...)...)
	defer lift()
	h.Run(t, "rm -f /opt/ingrest/data/tools/wal-g-*")
	job := h.start(t, "POST", "/postgres/"+p.ID+"/pitr/backup", nil)
	time.Sleep(3 * time.Second)
	within(t, time.Minute, "restic backup next to a stuck download", func() {
		h.Job(t, "POST", "/backups/sets/"+set.ID+"/run", map[string]string{"kind": "backup"})
	})
	h.cancelJob(t, job, 20*time.Second)
	lift()
	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/backup", nil)
}

func TestRegistrySilent(t *testing.T) {
	h := failureHost(t)
	unblock := "sed -i '/^192.0.2.1 /d' /etc/hosts"
	t.Cleanup(func() { _, _ = h.Try(unblock) })
	lift := h.blackhole(t, append([]string{"out ip daddr 192.0.2.1 drop", "pass ip daddr 192.0.2.1 drop"}, h.cacheBlock(t, "drop")...)...)
	defer lift()
	h.Run(t, "for n in registry-1.docker.io auth.docker.io production.cloudflare.docker.com; do echo \"192.0.2.1 $n\" >> /etc/hosts; done; docker rmi busybox:1.36.0 >/dev/null 2>&1 || true")
	var created struct {
		JobID string `json:"job_id"`
		Stack struct {
			ID string `json:"id"`
		} `json:"stack"`
	}
	const compose = "services:\n  app:\n    image: busybox:1.36.0\n    command: sleep 600\n    init: true\n    stop_grace_period: 1s\n"
	h.API(t, "POST", "/stacks", map[string]any{"name": "regsilent", "deploy": true, "compose": compose, "env": ""}, &created)
	t.Cleanup(func() { h.Job(t, "DELETE", "/stacks/"+created.Stack.ID+"?purge=true", nil) })
	time.Sleep(3 * time.Second)
	h.cancelJob(t, created.JobID, 30*time.Second)
	h.siteServes(t)
	job := h.start(t, "POST", "/stacks/"+created.Stack.ID+"/apply", stackApply(compose))
	h.waitFailed(t, job, 5*time.Minute)
	lift()
	h.Run(t, unblock+"; sleep 6")
	h.Job(t, "POST", "/stacks/"+created.Stack.ID+"/apply", stackApply(compose))
}

func (h *Host) sftpTarget(t *testing.T, name string) (storage string) {
	t.Helper()
	h.Run(t, `id bkp >/dev/null 2>&1 || useradd -m -s /bin/sh bkp
mkdir -p /run/sshd /home/bkp/.ssh
systemctl is-active -q vm-sshd2 || systemd-run --unit=vm-sshd2 /usr/sbin/sshd -D -p 2022
sleep 0.5`)
	t.Cleanup(func() { _, _ = h.Try("systemctl stop vm-sshd2; rm -rf /home/bkp/*") })
	var created struct {
		ID        string `json:"id"`
		PublicKey string `json:"public_key"`
	}
	h.API(t, "POST", "/backups/storages", map[string]any{"name": name, "kind": "sftp", "host": "127.0.0.1", "port": 2022, "user": "bkp", "path": "/home/bkp/" + name}, &created)
	t.Cleanup(func() { _, _, _ = h.Request("DELETE", "/backups/storages/"+created.ID, nil) })
	h.WriteFile(t, "/home/bkp/.ssh/authorized_keys", created.PublicKey+"\n")
	h.Run(t, "chown -R bkp:bkp /home/bkp; chmod 700 /home/bkp/.ssh; chmod 600 /home/bkp/.ssh/authorized_keys")
	return created.ID
}

func TestBackupStorageSilent(t *testing.T) {
	h := Shared(t)
	storage := h.sftpTarget(t, "silent")
	h.Run(t, "mkdir -p /srv/silentdata && head -c 400000000 /dev/urandom > /srv/silentdata/a.bin")
	t.Cleanup(func() { _, _ = h.Try("rm -rf /srv/silentdata") })
	var set struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/backups/sets", map[string]any{"name": "silent", "enabled": true, "spec": map[string]any{
		"sources":      []map[string]any{{"kind": "path", "path": "/srv/silentdata"}},
		"storages":     []string{storage},
		"schedule":     "@daily",
		"keep":         map[string]int{"hourly": 0, "daily": 7, "weekly": 0, "monthly": 0, "yearly": 0},
		"check":        false,
		"test_restore": false,
		"notify":       false,
	}}, &set)
	t.Cleanup(func() { h.API(t, "DELETE", "/backups/sets/"+set.ID, nil, nil) })

	job := h.start(t, "POST", "/backups/sets/"+set.ID+"/run", map[string]string{"kind": "backup"})
	end := time.Now().Add(2 * time.Minute)
	for {
		if _, err := h.Try("test \"$(du -sm /home/bkp/silent | cut -f1)\" -ge 20"); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("nothing reached the storage")
		}
		time.Sleep(200 * time.Millisecond)
	}
	lift := h.blackhole(t, "in tcp dport 2022 drop")
	defer lift()
	h.waitFailed(t, job, 2*time.Minute)
	h.answers(t, 5*time.Second, "/backups", "/backups/storages")
	lift()
	h.Job(t, "POST", "/backups/sets/"+set.ID+"/run", map[string]string{"kind": "backup"})
	var snapshots struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	h.API(t, "GET", fmt.Sprintf("/backups/sets/%s/snapshots?storage=%s", set.ID, storage), nil, &snapshots)
	if len(snapshots.Items) == 0 {
		t.Fatal("no snapshot after the link came back")
	}
}

func TestWalArchiveSilent(t *testing.T) {
	h := Shared(t)
	storage := h.sftpTarget(t, "walsilent")
	p := h.newPg(t, "walsilent", 0)
	var set map[string]any
	h.API(t, "PUT", "/postgres/"+p.ID+"/pitr", map[string]any{"enabled": true, "storage": storage}, &set)
	if id, _ := set["job_id"].(string); id != "" {
		h.WaitJob(t, id)
	}
	p.sql(t, "postgres", "create database shop")
	p.sql(t, "shop", "create table items(id int primary key, title text); insert into items values (1, 'first');")
	h.archived(t, p, "insert into items values (2, 'online')")
	lift := h.blackhole(t, "in tcp dport 2022 drop")
	defer lift()
	p.sql(t, "shop", "insert into items values (3, 'offline'); select pg_switch_wal()")
	time.Sleep(45 * time.Second)
	p.sql(t, "shop", "insert into items values (4, 'still writing')")
	h.answers(t, 5*time.Second, "/postgres", "/postgres/"+p.ID)
	lift()
	within(t, 11*time.Minute, "archive catch-up", func() {
		h.archived(t, p, "insert into items values (5, 'back')")
	})
	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/backup", nil)
}

func TestNetworkSilent(t *testing.T) {
	h := failureHost(t)
	paths := readPaths(t)
	caches := h.cacheBlock(t, "drop")
	h.Run(t, "cp -P /etc/resolv.conf /root/resolv.silent; rm -f /etc/resolv.conf; echo 'nameserver 127.0.0.2' > /etc/resolv.conf")
	t.Cleanup(func() { _, _ = h.Try("mv -f /root/resolv.silent /etc/resolv.conf; sed -i '/^192.0.2.1 /d' /etc/hosts") })
	lift := h.blackhole(t, slices.Concat(internetCut("out", "pass"), []string{"in ip daddr 127.0.0.2 drop"}, caches)...)
	defer lift()

	h.answers(t, 30*time.Second, paths...)

	var channel struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/alerts/channels", map[string]any{"name": "silent", "service": "generic", "enabled": true, "fields": map[string]string{"url": "https://192.0.2.1/hook"}}, &channel)
	t.Cleanup(func() { _, _, _ = h.Request("DELETE", "/alerts/channels/"+channel.ID, nil) })
	within(t, 30*time.Second, "alert channel test", func() {
		if _, _, err := h.Request("POST", "/alerts/channels/"+channel.ID+"/test", nil); err != nil {
			t.Error(err)
		}
	})

	var tasks struct {
		Items []map[string]any `json:"items"`
	}
	h.API(t, "GET", "/cron/system", nil, &tasks)
	for _, task := range tasks.Items {
		key, _ := task["key"].(string)
		if status, data, err := h.Request("POST", "/cron/system/"+key+"/run", nil); err != nil || status >= 300 {
			t.Logf("run %s: %d %v %s", key, status, err, data)
		}
	}
	end := time.Now().Add(6 * time.Minute)
	var running []string
	for {
		running = running[:0]
		h.API(t, "GET", "/cron/system", nil, &tasks)
		for _, task := range tasks.Items {
			if busy, _ := task["running"].(bool); busy {
				key, _ := task["key"].(string)
				running = append(running, key)
			}
		}
		if len(running) == 0 || time.Now().After(end) {
			break
		}
		time.Sleep(5 * time.Second)
	}
	slices.Sort(running)
	if len(running) != 0 {
		t.Errorf("tasks stuck on a silent network: %v", running)
	}
	h.answers(t, 30*time.Second, paths...)
	lift()
	h.siteServes(t)
}
