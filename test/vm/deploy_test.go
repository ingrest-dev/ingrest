//go:build vm

package vm

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const appDockerfile = `FROM ` + testImage + `
COPY index.html /www/index.html
CMD ["httpd", "-f", "-v", "-p", "8080", "-h", "/www"]
`

type app struct {
	ID string `json:"id"`
}

func (h *Host) createApp(t *testing.T, token, name, domain string, build map[string]any) app {
	t.Helper()
	return h.createAppWith(t, token, name, domain, build, "branch")
}

func (h *Host) createAppWith(t *testing.T, token, name, domain string, build map[string]any, trigger string, runs ...map[string]any) app {
	t.Helper()
	var key struct {
		KeyID     string `json:"key_id"`
		PublicKey string `json:"public_key"`
	}
	h.API(t, "POST", "/apps/keys", nil, &key)
	deployKey, err := json.Marshal(map[string]any{"title": "panel", "key": key.PublicKey, "read_only": true})
	if err != nil {
		t.Fatal(err)
	}
	h.gitea(t, token, "POST", "/repos/vm/"+name+"/keys", string(deployKey))
	source := map[string]any{"url": forgejoSSH + name + ".git", "branch": "main", "provider": "gitea", "auth": "key", "trigger": trigger}
	var check struct {
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
		HostKey string `json:"host_key"`
	}
	h.API(t, "POST", "/apps/source/check", map[string]any{"source": source, "key_id": key.KeyID}, &check)
	if !check.OK {
		t.Fatalf("source check: %s", check.Error)
	}
	var out struct {
		App   app    `json:"app"`
		JobID string `json:"job_id"`
	}
	run := map[string]any{"port": 8080, "domain": domain, "health": "/", "health_timeout": 20, "drain": 1}
	if build["builder"] == "compose" {
		run["service"] = "web"
	}
	for _, r := range runs {
		maps.Copy(run, r)
	}
	h.API(t, "POST", "/apps", map[string]any{
		"name":     name,
		"deploy":   true,
		"key_id":   key.KeyID,
		"host_key": check.HostKey,
		"spec": map[string]any{
			"source": source,
			"build":  build,
			"run":    run,
		},
	}, &out)
	t.Cleanup(func() {
		if status, data, err := h.Request("DELETE", "/apps/"+out.App.ID, nil); err != nil || status >= 300 {
			t.Logf("delete app %s: %d %v %s", name, status, err, data)
		}
	})
	if out.JobID == "" {
		t.Fatalf("no deploy job for %s", name)
	}
	h.WaitJob(t, out.JobID)
	return out.App
}

func (h *Host) waitFile(t *testing.T, path, text string) {
	t.Helper()
	end := time.Now().Add(time.Minute)
	for time.Now().Before(end) {
		if out, err := h.Try("cat " + path); err == nil && strings.Contains(out, text) {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("%s has no %q", path, text)
}

func (h *Host) eventually(t *testing.T, url, text string) {
	t.Helper()
	end := time.Now().Add(90 * time.Second)
	for {
		res, err := h.TryOutside(url)
		if err == nil && res.Status == http.StatusOK && strings.Contains(res.Body, text) {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%s did not show %q: %+v %v", url, text, res, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

type release struct {
	ID      string `json:"id"`
	Seq     int    `json:"seq"`
	Status  string `json:"status"`
	Current bool   `json:"current"`
	JobID   string `json:"job_id"`
	Error   string `json:"error"`
	Trigger string `json:"trigger"`
}

func (h *Host) releases(t *testing.T, id string) []release {
	t.Helper()
	var out struct {
		Items []release `json:"items"`
	}
	h.API(t, "GET", "/apps/"+id+"/releases", nil, &out)
	return out.Items
}

func (h *Host) deployApp(t *testing.T, id string) string {
	t.Helper()
	var started struct {
		JobID string `json:"job_id"`
	}
	h.API(t, "POST", "/apps/"+id+"/deploy", map[string]any{}, &started)
	return started.JobID
}

func (h *Host) jobStatus(t *testing.T, id string) string {
	t.Helper()
	end := time.Now().Add(5 * time.Minute)
	for time.Now().Before(end) {
		var job struct {
			Status string `json:"status"`
		}
		h.API(t, "GET", "/jobs/"+id, nil, &job)
		if job.Status != "queued" && job.Status != "running" {
			return job.Status
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("job %s did not end", id)
	return ""
}

func TestForgejoBehindSite(t *testing.T) {
	h := Shared(t)
	token := h.Forgejo(t)
	h.NewRepo(t, token, "pages", map[string]string{"README.md": "pages\n"})
	h.API(t, "POST", "/sites", map[string]any{
		"name": "git",
		"type": "proxy",
		"spec": map[string]any{
			"domains":   []string{"git.test.lan"},
			"upstreams": []map[string]any{{"name": "forgejo", "servers": []map[string]any{{"address": "127.0.0.1:3000"}}}},
			"proxy":     map[string]any{"upstream": "forgejo"},
		},
	}, nil)
	h.dropSiteLater(t, "git")
	res := h.Outside(t, "http://git.test.lan/")
	if res.Status != http.StatusOK || !strings.Contains(res.Body, "Forgejo") {
		t.Fatalf("forgejo through the site: %d", res.Status)
	}
	refs := h.Outside(t, "http://git.test.lan/vm/pages.git/info/refs?service=git-upload-pack")
	if refs.Status != http.StatusOK && refs.Status != http.StatusUnauthorized {
		t.Fatalf("git over the site: %d", refs.Status)
	}
}

func TestDeployLifecycle(t *testing.T) {
	const site = "http://app.test.lan/"
	h := Shared(t)
	token := h.Forgejo(t)
	h.NewRepo(t, token, "app", map[string]string{"Dockerfile": appDockerfile, "index.html": "app-v1\n"})
	a := h.createApp(t, token, "app", "app.test.lan", map[string]any{"builder": "dockerfile"})
	h.eventually(t, site, "app-v1")

	var hook struct {
		URL    string `json:"url"`
		Secret string `json:"secret"`
	}
	h.API(t, "GET", "/apps/"+a.ID+"/webhook", nil, &hook)
	panel, err := url.Parse(h.publicBase(t))
	if err != nil {
		t.Fatal(err)
	}
	config, err := json.Marshal(map[string]any{"type": "forgejo", "active": true, "events": []string{"push"}, "config": map[string]string{"url": "https://" + panel.Host + hook.URL, "content_type": "json", "secret": hook.Secret}})
	if err != nil {
		t.Fatal(err)
	}
	h.gitea(t, token, "POST", "/repos/vm/app/hooks", string(config))

	var failures, probes atomic.Int64
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			res, err := h.TryOutside(site)
			probes.Add(1)
			if err != nil || res.Status != http.StatusOK {
				failures.Add(1)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	h.Commit(t, "app", map[string]string{"index.html": "app-v2\n"}, "second")
	h.eventually(t, site, "app-v2")
	close(stop)
	<-done
	t.Logf("switch: %d probes, %d failed", probes.Load(), failures.Load())
	if failures.Load() > 0 {
		t.Fatalf("zero-downtime switch dropped %d of %d requests", failures.Load(), probes.Load())
	}
	list := h.releases(t, a.ID)
	if list[0].Trigger == "manual" {
		t.Fatalf("second release was not started by the webhook: %+v", list[0])
	}

	h.API(t, "PUT", "/apps/"+a.ID+"/paused", map[string]bool{"paused": true}, nil)
	h.Commit(t, "app", map[string]string{"Dockerfile": "FROM nothing-here:0\n"}, "broken build")
	h.API(t, "PUT", "/apps/"+a.ID+"/paused", map[string]bool{"paused": false}, nil)
	if got := h.jobStatus(t, h.deployApp(t, a.ID)); got != "failed" {
		t.Fatalf("broken build: job %s", got)
	}
	h.eventually(t, site, "app-v2")

	h.API(t, "PUT", "/apps/"+a.ID+"/paused", map[string]bool{"paused": true}, nil)
	h.Commit(t, "app", map[string]string{
		"Dockerfile": strings.Replace(appDockerfile, `"8080"`, `"9090"`, 1),
		"index.html": "app-bad\n",
	}, "wrong port")
	if got := h.jobStatus(t, h.deployApp(t, a.ID)); got != "failed" {
		t.Fatalf("failing health check: job %s", got)
	}
	h.eventually(t, site, "app-v2")

	h.Commit(t, "app", map[string]string{
		"Dockerfile": appDockerfile + "RUN sleep 120\n",
		"index.html": "app-slow\n",
	}, "slow")
	job := h.deployApp(t, a.ID)
	time.Sleep(8 * time.Second)
	h.API(t, "POST", "/jobs/"+job+"/cancel", nil, nil)
	if got := h.jobStatus(t, job); got != "canceled" {
		t.Fatalf("canceled deploy: job %s", got)
	}
	h.eventually(t, site, "app-v2")

	var first release
	for _, r := range h.releases(t, a.ID) {
		if r.Seq == 1 {
			first = r
		}
	}
	h.Job(t, "POST", fmt.Sprintf("/apps/%s/releases/%s/rollback", a.ID, first.ID), nil)
	h.eventually(t, site, "app-v1")

	h.Commit(t, "app", map[string]string{"Dockerfile": appDockerfile, "index.html": "app-v3\n"}, "recovered")
	h.WaitJob(t, h.deployApp(t, a.ID))
	h.eventually(t, site, "app-v3")
	h.Run(t, "ingrest doctor")
}

func (h *Host) seedMise(t *testing.T) {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(os.Getenv("VM_CACHE"), "mise-*.gz"))
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".gz")
		h.Put(t, f, "/root/"+name+".gz")
		h.Run(t, "docker volume create ingrest-railpack-mise >/dev/null && d=$(docker volume inspect -f '{{.Mountpoint}}' ingrest-railpack-mise) && "+
			"gzip -dc /root/"+name+".gz > $d/"+name+" && chmod 755 $d/"+name+" && rm /root/"+name+".gz")
	}
}

func TestDeployBuilders(t *testing.T) {
	h := Shared(t)
	h.seedMise(t)
	token := h.Forgejo(t)

	h.NewRepo(t, token, "pagesite", map[string]string{"index.html": "static-ok\n"})
	h.createApp(t, token, "pagesite", "static.test.lan", map[string]any{
		"builder": "static", "image": testImage, "command": "mkdir -p dist && cp index.html dist/", "output": "dist",
	})
	h.eventually(t, "http://static.test.lan/", "static-ok")

	h.NewRepo(t, token, "nodeapp", map[string]string{
		"package.json": `{"name":"nodeapp","version":"1.0.0","scripts":{"start":"node server.js"}}` + "\n",
		"server.js":    `require("http").createServer((q,r)=>r.end("node-ok\n")).listen(8080)` + "\n",
	})
	h.createApp(t, token, "nodeapp", "node.test.lan", map[string]any{"builder": "railpack"})
	h.eventually(t, "http://node.test.lan/", "node-ok")
}

func TestLibraryForgejo(t *testing.T) {
	h := Shared(t)
	h.Job(t, "POST", "/postgres", map[string]any{"name": "lib"})
	var instances struct {
		Items []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"items"`
	}
	h.API(t, "GET", "/postgres", nil, &instances)
	var instance struct{ ID string }
	for _, i := range instances.Items {
		if i.Name == "lib" {
			instance.ID = i.ID
		}
	}
	t.Cleanup(func() {
		if status, data, err := h.Request("DELETE", "/postgres/"+instance.ID+"?volume=true", nil); err != nil || status >= 300 {
			t.Logf("delete instance: %d %v %s", status, err, data)
		}
	})
	const dir = "/srv/stacks/libgit"
	type install struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Status     string `json:"status"`
		Error      string `json:"error"`
		StackID    string `json:"stack_id"`
		PgDatabase string `json:"pg_database"`
	}
	find := func() *install {
		var list struct {
			Items []install `json:"items"`
		}
		h.API(t, "GET", "/library/installs", nil, &list)
		for _, i := range list.Items {
			if i.Name == "libgit" {
				return &i
			}
		}
		return nil
	}
	uninstall := func(query string) (string, string, string) {
		var started struct {
			JobID string `json:"job_id"`
		}
		h.API(t, "DELETE", "/library/installs/"+find().ID+query, nil, &started)
		return h.JobResult(t, started.JobID)
	}
	installApp := func() {
		var started struct {
			JobID string `json:"job_id"`
		}
		h.API(t, "POST", "/library/installs", map[string]any{
			"catalog": "builtin", "slug": "forgejo", "name": "libgit", "domain": "libgit.test.lan", "postgres": instance.ID,
			"params": map[string]any{"DISABLE_REGISTRATION": true},
		}, &started)
		h.WaitJob(t, started.JobID)
		h.eventually(t, "http://libgit.test.lan/", "Forgejo")
	}
	t.Cleanup(func() {
		if find() != nil {
			_, _, _ = uninstall("?volumes=true&database=true&backups=true")
		}
		_, _ = h.Try("rm -rf " + dir)
	})
	installApp()
	h.Run(t, "touch "+dir+"/vmtest-marker")

	h.API(t, "POST", "/postgres/"+instance.ID+"/action", map[string]any{"action": "stop"}, nil)
	if status, errText, log := uninstall("?database=true"); status != "failed" || !strings.Contains(errText, "database") {
		t.Fatalf("uninstall with the instance stopped: %s %s\n%s", status, errText, log)
	}
	if i := find(); i == nil || i.Status != "failed" || i.PgDatabase == "" || i.StackID == "" || !strings.Contains(i.Error, "not removed") {
		t.Fatalf("after a failed database drop: %+v", i)
	}
	h.API(t, "POST", "/postgres/"+instance.ID+"/action", map[string]any{"action": "start"}, nil)
	if status, errText, log := uninstall("?database=true"); status != "succeeded" {
		t.Fatalf("uninstall again: %s %s\n%s", status, errText, log)
	}
	if i := find(); i != nil {
		t.Fatalf("install row left: %+v", i)
	}
	h.Run(t, "test -f "+dir+"/vmtest-marker")
	if out := strings.TrimSpace(h.Run(t, "docker ps -aq --filter label=com.docker.compose.project=libgit")); out != "" {
		t.Fatalf("containers left: %s", out)
	}
	status, data, err := h.Request("POST", "/library/installs", map[string]any{
		"catalog": "builtin", "slug": "forgejo", "name": "libgit", "domain": "libgit.test.lan", "postgres": instance.ID,
	})
	if err != nil || status != http.StatusUnprocessableEntity || !strings.Contains(string(data), "kept from an earlier install") {
		t.Fatalf("reinstall over the kept directory: %d %v %s", status, err, data)
	}

	h.Run(t, "rm -rf "+dir)
	installApp()
	if status, errText, log := uninstall("?volumes=true&database=true"); status != "succeeded" {
		t.Fatalf("uninstall with volumes: %s %s\n%s", status, errText, log)
	}
	if out, err := h.Try("test -e " + dir + " && echo present"); err == nil && strings.Contains(out, "present") {
		t.Fatalf("%s kept after an uninstall with volumes", dir)
	}
}

const (
	outsideSite    = "http://outside.test.lan/"
	outsideCompose = `services:
  web:
    image: ` + testImage + `
    command: httpd -f -p 8080 -h /www
    networks: [default, shared]
    volumes: ["data:/www"]
volumes:
  data:
    external: true
    name: %s
networks:
  shared:
    external: true
    name: outside-net
`
)

func (h *Host) outsideApp(t *testing.T, named bool) string {
	t.Helper()
	t.Cleanup(func() {
		_, _ = h.Try("docker volume rm outside-data outside-secret; docker network rm outside-net")
	})
	h.Run(t, "docker network create outside-net >/dev/null; for v in data secret; do docker run --rm -v outside-$v:/v "+testImage+" sh -c \"echo outside-$v > /v/index.html\"; done")
	token := h.Forgejo(t)
	h.NewRepo(t, token, "outside", map[string]string{"compose.yml": fmt.Sprintf(outsideCompose, "outside-data")})
	run := map[string]any{}
	if named {
		run["external_volumes"], run["external_networks"] = []string{"outside-data"}, []string{"outside-net"}
	}
	a := h.createAppWith(t, token, "outside", "outside.test.lan", map[string]any{"builder": "compose", "compose": "compose.yml"}, "manual", run)
	h.eventually(t, outsideSite, "outside-data")
	return a.ID
}

func (h *Host) checkOutsideApp(t *testing.T, id string) {
	t.Helper()
	var a struct {
		Name string         `json:"name"`
		Spec map[string]any `json:"spec"`
	}
	run := func() map[string]any {
		t.Helper()
		h.API(t, "GET", "/apps/"+id, nil, &a)
		return a.Spec["run"].(map[string]any)
	}
	allow := func(volumes, networks []string) {
		t.Helper()
		r := run()
		r["external_volumes"], r["external_networks"] = volumes, networks
		h.API(t, "PUT", "/apps/"+id, map[string]any{"name": a.Name, "spec": a.Spec}, nil)
	}
	refused := func(name string) {
		t.Helper()
		if w := h.waitFailed(t, h.deployApp(t, id), 3*time.Minute); !strings.Contains(w.Job.Error, name) || !strings.Contains(w.Job.Error, "outside the app") {
			t.Fatalf("the refusal does not name %s: %s", name, w.Job.Error)
		}
		h.eventually(t, outsideSite, "outside-data")
	}
	if r := run(); fmt.Sprint(r["external_volumes"], r["external_networks"]) != "[outside-data] [outside-net]" {
		t.Fatalf("the upgrade kept volumes %v networks %v", r["external_volumes"], r["external_networks"])
	}
	h.eventually(t, outsideSite, "outside-data")
	h.WaitJob(t, h.deployApp(t, id))
	h.eventually(t, outsideSite, "outside-data")

	h.Commit(t, "outside", map[string]string{"compose.yml": fmt.Sprintf(outsideCompose, "outside-secret")}, "another volume")
	refused("outside-secret")
	allow([]string{"outside-secret"}, []string{})
	refused("outside-net")
	allow([]string{"outside-secret"}, []string{"outside-net"})
	h.WaitJob(t, h.deployApp(t, id))
	h.eventually(t, outsideSite, "outside-secret")
}
