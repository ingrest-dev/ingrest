//go:build vm

package vm

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStackSharedProject(t *testing.T) {
	h := Shared(t)
	const root = "/srv/vmshared"
	a, b := root+"/alpha/index", root+"/beta/index"
	alpha := func(n int) string {
		return fmt.Sprintf("# alpha\nservices:\n  one:\n    image: %s\n    command: sleep 60%d\n    volumes: [data:/data]\nvolumes:\n  data:\n", testImage, n)
	}
	h.Run(t, "mkdir -p "+a+" "+b)
	write := func(dir, content string) { h.Run(t, fmt.Sprintf("cat > %s/compose.yml <<'EOF'\n%sEOF", dir, content)) }
	write(a, alpha(0))
	write(b, fmt.Sprintf("services:\n  two:\n    image: %s\n    command: sleep 600\n", testImage))
	h.Run(t, "cd "+a+" && docker compose up -d 2>&1 && cd "+b+" && docker compose up -d 2>&1")
	var stackID string
	t.Cleanup(func() {
		if stackID != "" {
			_, _, _ = h.Request("DELETE", "/stacks/"+stackID+"?volumes=true", nil)
		}
		_, _ = h.Try("cd " + b + " && docker compose down -t 1 2>&1; cd " + a + " && docker compose down -t 1 -v 2>&1; docker compose -p index down -v 2>&1; rm -rf " + root)
	})
	ids := func(dir, project string) string {
		return strings.TrimSpace(h.Run(t, "docker ps -q --no-trunc --filter label=com.docker.compose.project="+project+" --filter label=com.docker.compose.project.working_dir="+dir))
	}
	before := ids(b, "index")
	if before == "" || ids(a, "index") == "" {
		t.Fatal("the compose projects did not start")
	}
	h.Run(t, "docker exec "+ids(a, "index")+" sh -c 'echo keep > /data/marker'")

	var list struct {
		Items []struct {
			ID         string   `json:"id"`
			Name       string   `json:"name"`
			Dir        string   `json:"dir"`
			SharedWith []string `json:"shared_with"`
		} `json:"items"`
	}
	h.API(t, "GET", "/stacks", nil, &list)
	found := 0
	for _, s := range list.Items {
		if s.Name == "index" && (s.Dir == a || s.Dir == b) {
			found++
			if s.ID != "" || len(s.SharedWith) != 1 {
				t.Fatalf("external entry %+v", s)
			}
		}
	}
	if found != 2 {
		t.Fatalf("external entries %+v", list.Items)
	}
	if status, data, _ := h.Request("POST", "/stacks/import", map[string]any{"name": "index", "runtime": "docker"}); status != 422 || !strings.Contains(string(data), "several directories") {
		t.Fatalf("import without a dir: %d %s", status, data)
	}
	var imported struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Project string `json:"project"`
		Shared  bool   `json:"shared"`
	}
	h.API(t, "POST", "/stacks/import", map[string]any{"name": "index", "runtime": "docker", "dir": a, "stack_name": "vmshared"}, &imported)
	stackID = imported.ID
	if imported.Name != "vmshared" || imported.Project != "index" || !imported.Shared {
		t.Fatalf("imported %+v", imported)
	}

	write(a, alpha(1))
	var versions struct {
		Items []struct {
			Actor  string `json:"actor"`
			Status string `json:"status"`
		} `json:"items"`
	}
	end := time.Now().Add(time.Minute)
	for {
		h.API(t, "GET", "/stacks/"+stackID+"/versions", nil, &versions)
		if len(versions.Items) > 0 && versions.Items[0].Actor == "disk" {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("hand edit not recorded: %+v", versions.Items)
		}
		time.Sleep(2 * time.Second)
	}
	var files struct {
		Files []map[string]any `json:"files"`
		Hash  string           `json:"hash"`
	}
	h.API(t, "GET", "/stacks/"+stackID+"/files", nil, &files)
	if status, data, _ := h.Request("POST", "/stacks/"+stackID+"/apply", map[string]any{"files": files.Files, "base": files.Hash}); status != 422 || !strings.Contains(string(data), "separate") {
		t.Fatalf("apply of a joint stack: %d %s", status, data)
	}
	if status, data, _ := h.Request("POST", "/stacks/"+stackID+"/down", nil); status != 422 {
		t.Fatalf("down of a joint stack: %d %s", status, data)
	}

	var sep struct {
		Name    string   `json:"name"`
		Diff    string   `json:"diff"`
		Volumes []string `json:"volumes"`
		Notes   []string `json:"notes"`
	}
	h.API(t, "GET", "/stacks/"+stackID+"/separation", nil, &sep)
	if sep.Name != "vmshared" || !slices.Equal(sep.Volumes, []string{"index_data"}) || !strings.Contains(sep.Diff, "+name: vmshared") {
		t.Fatalf("separation preview %+v", sep)
	}
	job := h.start(t, "POST", "/stacks/"+stackID+"/separate", nil)
	if status, errText, out := h.JobResult(t, job); status != "succeeded" {
		t.Fatalf("separate %s %s\n%s", status, errText, out)
	}
	own := ids(a, "vmshared")
	if own == "" || ids(a, "index") != "" {
		t.Fatalf("alpha after the separation: vmshared %q, index %q", own, ids(a, "index"))
	}
	if got := ids(b, "index"); got != before {
		t.Fatalf("beta changed by the separation: %q -> %q", before, got)
	}
	if marker := strings.TrimSpace(h.Run(t, "docker exec "+own+" cat /data/marker")); marker != "keep" {
		t.Fatalf("volume data after the separation: %q", marker)
	}
	if cmd := h.Run(t, "docker inspect -f '{{.Config.Cmd}}' "+own); !strings.Contains(cmd, "sleep 601") {
		t.Fatalf("the hand edit is not running: %s", cmd)
	}
	compose := h.Run(t, "cat "+a+"/compose.yml")
	if !strings.HasPrefix(compose, "# alpha\nname: vmshared\n") || !strings.Contains(compose, "    name: index_data\n") {
		t.Fatalf("compose file after the separation:\n%s", compose)
	}
	h.Run(t, "cd "+a+" && docker compose up -d 2>&1")
	if got := ids(a, "vmshared"); got != own {
		t.Fatalf("compose up by hand recreated the stack: %q -> %q", own, got)
	}

	h.API(t, "GET", "/stacks/"+stackID+"/files", nil, &files)
	job = h.start(t, "POST", "/stacks/"+stackID+"/apply", map[string]any{"files": files.Files, "base": files.Hash})
	if status, errText, out := h.JobResult(t, job); status != "succeeded" {
		t.Fatalf("apply after the separation %s %s\n%s", status, errText, out)
	}
	if got := ids(b, "index"); got != before {
		t.Fatalf("beta changed by the apply: %q -> %q", before, got)
	}
	h.Run(t, "docker network inspect index_default >/dev/null")
}
