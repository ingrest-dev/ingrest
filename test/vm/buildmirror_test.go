//go:build vm

package vm

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const mirrorProbe = `python3 -I - <<'EOF'
import http.server, socketserver
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        with open("/root/mirror-probe.log", "a") as f:
            f.write(self.path + "\n")
        self.send_response(307)
        self.send_header("Location", "%s" + self.path)
        self.send_header("Content-Length", "0")
        self.end_headers()
    do_HEAD = do_GET
    def log_message(self, *a):
        pass
class S(socketserver.ThreadingMixIn, http.server.HTTPServer):
    daemon_threads = True
S(("0.0.0.0", 5999), H).serve_forever()
EOF`

func TestBuildUsesDockerMirrors(t *testing.T) {
	h := Shared(t)
	upstream, _ := dockerMirror()
	if upstream == "" {
		t.Skip("set VM_MIRROR to a Docker Hub mirror")
	}
	before := h.dockerSettings(t).Settings.RegistryMirrors
	gateway := strings.TrimSpace(h.Run(t, "docker network inspect bridge -f '{{(index .IPAM.Config 0).Gateway}}'"))
	h.WriteFile(t, "/root/mirror-probe.sh", fmt.Sprintf(mirrorProbe, strings.TrimSuffix(upstream, "/"))+"\n")
	h.Run(t, "rm -f /root/mirror-probe.log; systemd-run --quiet --unit=mirror-probe --collect sh /root/mirror-probe.sh")
	setMirrors := func(list ...string) {
		t.Helper()
		h.saveDocker(t, false, func(s *dockerSettings) { s.RegistryMirrors = list })
		deadline := time.Now().Add(15 * time.Second)
		for {
			_, live := h.dockerInfo(t)
			for i := range live {
				live[i] = strings.TrimSuffix(live[i], "/")
			}
			if slices.Equal(live, list) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("mirrors are %v, want %v", live, list)
			}
			time.Sleep(time.Second)
		}
	}
	t.Cleanup(func() {
		if len(before) > 0 {
			setMirrors(before...)
		}
		_, _ = h.Try("systemctl stop mirror-probe; rm -f /root/mirror-probe.*")
	})
	config := func() string {
		t.Helper()
		return h.Run(t, "docker exec ingrest-buildkit cat /etc/buildkit/buildkitd.toml")
	}
	created := func() string {
		t.Helper()
		return strings.TrimSpace(h.Run(t, "docker inspect -f '{{.Id}}' ingrest-buildkit"))
	}
	files := func(image, text string) map[string]string {
		return map[string]string{"Dockerfile": "FROM " + image + "\nRUN mkdir /www && echo " + text + " > /www/index.html\nCMD [\"httpd\", \"-f\", \"-p\", \"8080\", \"-h\", \"/www\"]\nEXPOSE 8080\n"}
	}
	token := h.Forgejo(t)

	probe := "http://" + gateway + ":5999"
	setMirrors(probe)
	h.NewRepo(t, token, "mirrored", files("busybox:1.37.0-musl", "one"))
	a := h.createAppWith(t, token, "mirrored", "mirrored.test.lan", map[string]any{"builder": "dockerfile"}, "manual")
	h.eventually(t, "http://mirrored.test.lan/", "one")
	if c := config(); !strings.Contains(c, gateway+":5999") || !strings.Contains(c, "http = true") {
		t.Fatalf("BuildKit config:\n%s", c)
	}
	if log := h.Run(t, "cat /root/mirror-probe.log 2>/dev/null || true"); !strings.Contains(log, "/v2/library/busybox/manifests/1.37.0-musl") {
		t.Fatalf("the build did not ask the mirror:\n%s", log)
	}

	first := created()
	h.Commit(t, "mirrored", files("busybox:1.37.0-musl", "two"), "two")
	h.WaitJob(t, h.deployApp(t, a.ID))
	h.eventually(t, "http://mirrored.test.lan/", "two")
	if created() != first {
		t.Fatal("BuildKit was created again without a change")
	}

	h.Run(t, "docker exec ingrest-buildkit rm /etc/buildkit/buildkitd.toml && docker stop ingrest-buildkit >/dev/null")
	h.Commit(t, "mirrored", files("busybox:1.37.0-musl", "again"), "again")
	h.WaitJob(t, h.deployApp(t, a.ID))
	if created() != first || !strings.Contains(config(), gateway+":5999") {
		t.Fatal("BuildKit started without its mirrors")
	}

	setMirrors("http://" + gateway + ":5998")
	h.Commit(t, "mirrored", files("busybox:1.37.0-glibc", "three"), "three")
	_, _, log := h.JobResult(t, h.deployApp(t, a.ID))
	h.eventually(t, "http://mirrored.test.lan/", "three")
	if created() == first || !strings.Contains(log, "The settings of BuildKit changed") || !strings.Contains(config(), gateway+":5998") {
		t.Fatalf("BuildKit kept the old mirror:\n%s", log)
	}
}
