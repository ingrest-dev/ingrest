//go:build vm

package vm

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

type ctrUpdateItem struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Image     string   `json:"image"`
	Status    string   `json:"status"`
	Kind      string   `json:"kind"`
	Tag       string   `json:"tag"`
	TargetTag string   `json:"target_tag"`
	NewestTag string   `json:"newest_tag"`
	Skipped   []string `json:"skipped"`
	TagsError string   `json:"tags_error"`
	Error     string   `json:"error"`
	Reason    string   `json:"reason"`
}

func (h *Host) ctrUpdates(t *testing.T) map[string]ctrUpdateItem {
	t.Helper()
	var ov struct {
		Items []ctrUpdateItem `json:"items"`
	}
	h.API(t, "GET", "/containers/updates", nil, &ov)
	out := map[string]ctrUpdateItem{}
	for _, it := range ov.Items {
		out[it.Name] = it
	}
	return out
}

func (h *Host) pushVersions(t *testing.T, user, password, repo string, tags map[string]bool) {
	t.Helper()
	var script strings.Builder
	fmt.Fprintf(&script, "set -e\nprintf %%s '%s' | docker login %s -u %s --password-stdin >/dev/null 2>&1\nmkdir -p /opt/vmreg/build\ncd /opt/vmreg/build\n", password, registryHost, user)
	for tag, healthy := range tags {
		ok := "RUN touch /ok"
		if !healthy {
			ok = ""
		}
		fmt.Fprintf(&script, `cat > Dockerfile <<'EOF'
FROM %s
%s
LABEL version=%s
HEALTHCHECK --interval=1s --timeout=1s --start-period=1s --retries=2 CMD test -f /ok
STOPSIGNAL SIGKILL
CMD ["sleep", "3600"]
EOF
docker build -q -t %s/%s:%s . >/dev/null
docker push -q %s/%s:%s >/dev/null
docker rmi %s/%s:%s >/dev/null
`, testImage, ok, tag, registryHost, repo, tag, registryHost, repo, tag, registryHost, repo, tag)
	}
	script.WriteString("docker logout " + registryHost + " >/dev/null\n")
	h.Run(t, script.String())
}

func TestContainerUpdates(t *testing.T) {
	const (
		user     = "vmupd"
		password = "vm-update-password-1"
		repo     = "vm/app"
	)
	h := Shared(t)
	h.privateRegistry(t, user, password)
	h.Run(t, "cp /opt/vmreg/cert.pem /usr/local/share/ca-certificates/vmreg.crt && update-ca-certificates >/dev/null 2>&1")
	t.Cleanup(func() {
		_, _ = h.Try("rm -f /usr/local/share/ca-certificates/vmreg.crt && update-ca-certificates --fresh >/dev/null 2>&1")
		h.restartPanel(t)
	})
	h.restartPanel(t)
	var reg struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/registries", map[string]any{"name": "vmupd", "host": registryHost, "username": user, "password": password}, &reg)
	t.Cleanup(func() { _, _, _ = h.Request("DELETE", "/registries/"+reg.ID, nil) })
	h.pushVersions(t, user, password, repo, map[string]bool{"1.0.0": true, "1.0.1": false, "1.0.2": true, "1.0.3-rc1": true, "1.1.0": true, "2.0.0": true})

	image := registryHost + "/" + repo
	login := "printf %s '" + password + "' | docker login " + registryHost + " -u " + user + " --password-stdin >/dev/null 2>&1; "
	logout := "; docker logout " + registryHost + " >/dev/null"
	h.Run(t, login+"docker rm -f upd >/dev/null 2>&1; docker run -d --name upd --restart unless-stopped "+image+":1.0.0 >/dev/null"+logout)
	t.Cleanup(func() { _, _ = h.Try("docker rm -f upd >/dev/null 2>&1") })
	var stack struct {
		JobID string `json:"job_id"`
		Stack struct {
			ID string `json:"id"`
		} `json:"stack"`
	}
	compose := "# update test\nservices:\n  web:\n    image: " + image + ":1.0.0 # pinned by hand\n  side:\n    image: " + image + ":1.0.0\n"
	h.API(t, "POST", "/stacks", map[string]any{"name": "updst", "deploy": true, "compose": compose, "env": ""}, &stack)
	t.Cleanup(func() { h.Job(t, "DELETE", "/stacks/"+stack.Stack.ID+"?purge=true", nil) })
	h.WaitJob(t, stack.JobID)

	check := func(step string) map[string]ctrUpdateItem {
		t.Helper()
		h.Job(t, "POST", "/containers/updates/check", nil)
		items := h.ctrUpdates(t)
		for _, name := range []string{"upd", "updst-web-1", "updst-side-1"} {
			it, ok := items[name]
			if !ok {
				t.Fatalf("%s: no update item for %s", step, name)
			}
			if it.Error != "" || it.TagsError != "" {
				t.Fatalf("%s: %s check failed: %+v", step, name, it)
			}
			if it.TargetTag == "2.0.0" || it.NewestTag == "2.0.0" || it.TargetTag == "1.0.3-rc1" {
				t.Fatalf("%s: %s offers a major or a pre-release: %+v", step, name, it)
			}
		}
		return items
	}
	runs := func(step, name, tag string) {
		t.Helper()
		got := h.Run(t, "docker inspect -f '{{.Config.Image}} {{.State.Running}}' "+name)
		if strings.TrimSpace(got) != image+":"+tag+" true" {
			t.Fatalf("%s: %s runs %q, want %s", step, name, got, tag)
		}
		if n := strings.TrimSpace(h.Run(t, "docker ps -a --format '{{.Names}}' | grep -c -- '-ingrest-old-' || true")); n != "0" {
			t.Fatalf("%s: %s backup containers left", step, n)
		}
	}
	policy := func(name, follow string) {
		t.Helper()
		id := h.ctrUpdates(t)[name].ID
		h.API(t, "PUT", "/containers/"+id+"/update-policy", map[string]any{"when": "notify", "follow": follow}, nil)
	}
	update := func(name string, tag ...string) (string, bool) {
		t.Helper()
		id := h.ctrUpdates(t)[name].ID
		body := map[string]any{"snapshot": false}
		if len(tag) > 0 {
			body["tag"] = tag[0]
		}
		job := h.start(t, "POST", "/containers/"+id+"/update", body)
		var w jobWait
		for {
			h.API(t, "GET", "/jobs/"+job+"/wait?timeout_s=10&after=0", nil, &w)
			if w.Done {
				return w.Job.Error, w.Job.Status == "succeeded"
			}
		}
	}

	items := check("digest policy")
	if it := items["upd"]; it.Kind == "tag" || it.Status != "current" {
		t.Fatalf("digest policy offers a tag: %+v", it)
	}

	policy("upd", "patch")
	items = check("patch")
	if it := items["upd"]; it.Kind != "tag" || it.TargetTag != "1.0.2" || it.NewestTag != "1.1.0" {
		t.Fatalf("patch offer: %+v", it)
	}
	if msg, ok := update("upd"); !ok {
		t.Fatalf("patch update: %s", msg)
	}
	runs("patch applied", "upd", "1.0.2")

	h.Run(t, login+"docker rm -f upd >/dev/null && docker run -d --name upd "+image+":1.0.0 >/dev/null"+logout)
	check("recreated at 1.0.0")
	if msg, ok := update("upd", "1.0.1"); ok || !strings.Contains(msg, "unhealthy") {
		t.Fatalf("unhealthy update: ok %v %s", ok, msg)
	}
	runs("unhealthy rolled back", "upd", "1.0.0")
	items = check("after the failure")
	if it := items["upd"]; !slices.Contains(it.Skipped, "1.0.1") || it.TargetTag != "1.0.2" {
		t.Fatalf("skip: %+v", it)
	}

	policy("updst-web-1", "minor")
	items = check("stack minor")
	if it := items["updst-web-1"]; it.TargetTag != "1.1.0" {
		t.Fatalf("stack offer: %+v", it)
	}
	if msg, ok := update("updst-web-1"); !ok {
		t.Fatalf("stack update: %s", msg)
	}
	runs("stack applied", "updst-web-1", "1.1.0")
	runs("other service untouched", "updst-side-1", "1.0.0")
	got := h.Run(t, "cat /srv/stacks/updst/compose.yml")
	want := strings.Replace(compose, image+":1.0.0 # pinned", image+":1.1.0 # pinned", 1)
	if got != want {
		t.Fatalf("compose after the update:\n%s\nwant\n%s", got, want)
	}

	h.pushVersions(t, user, password, repo, map[string]bool{"1.2.0": false})
	items = check("unhealthy minor")
	if it := items["updst-web-1"]; it.TargetTag != "1.2.0" {
		t.Fatalf("stack offer 1.2.0: %+v", it)
	}
	if msg, ok := update("updst-web-1"); ok || !strings.Contains(msg, "unhealthy") {
		t.Fatalf("unhealthy stack update: ok %v %s", ok, msg)
	}
	runs("stack rolled back", "updst-web-1", "1.1.0")
	if got := h.Run(t, "cat /srv/stacks/updst/compose.yml"); got != want {
		t.Fatalf("compose after the rollback:\n%s", got)
	}
	var versions struct {
		Items []struct {
			Note string `json:"note"`
		} `json:"items"`
	}
	h.API(t, "GET", "/stacks/"+stack.Stack.ID+"/versions", nil, &versions)
	if len(versions.Items) < 3 || !strings.Contains(versions.Items[0].Note, "restore web") {
		t.Fatalf("stack versions: %+v", versions)
	}
	items = check("after the stack failure")
	if it := items["updst-web-1"]; !slices.Contains(it.Skipped, "1.2.0") || it.Kind == "tag" {
		t.Fatalf("stack skip: %+v", it)
	}
}
