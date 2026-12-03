//go:build vm

package vm

import (
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	registryImage = "registry:3.1.0"
	registryHost  = "172.17.0.1:5443"
)

func (h *Host) privateRegistry(t *testing.T, user, password string) {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	h.WriteFile(t, "/opt/vmreg/htpasswd", user+":"+string(hash)+"\n")
	h.Run(t, `set -e
cd /opt/vmreg
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 2 -subj /CN=vmreg -addext subjectAltName=IP:172.17.0.1 -keyout key.pem -out cert.pem 2>/dev/null
docker rm -f vmreg >/dev/null 2>&1 || true
docker run -d --name vmreg -p 172.17.0.1:5443:5000 -v /opt/vmreg:/certs:ro \
  -e REGISTRY_HTTP_TLS_CERTIFICATE=/certs/cert.pem -e REGISTRY_HTTP_TLS_KEY=/certs/key.pem \
  -e REGISTRY_AUTH=htpasswd -e REGISTRY_AUTH_HTPASSWD_REALM=vm -e REGISTRY_AUTH_HTPASSWD_PATH=/certs/htpasswd `+registryImage+` >/dev/null
mkdir -p /etc/docker/certs.d/`+registryHost+`
cp cert.pem /etc/docker/certs.d/`+registryHost+`/ca.crt
for i in $(seq 30); do curl -sk -o /dev/null https://`+registryHost+`/v2/ && break; sleep 0.5; done`)
	t.Cleanup(func() {
		_, _ = h.Try("docker rm -f vmreg >/dev/null 2>&1; rm -rf /opt/vmreg /etc/docker/certs.d/" + registryHost)
	})
	login := "printf %s '" + password + "' | docker login " + registryHost + " -u " + user + " --password-stdin >/dev/null 2>&1"
	h.Run(t, login+"; docker tag "+testImage+" "+registryHost+"/vm/base:1 && docker push -q "+registryHost+"/vm/base:1 >/dev/null; docker logout "+registryHost+" >/dev/null; docker rmi "+registryHost+"/vm/base:1 >/dev/null")
}

func TestPrivateRegistryBuild(t *testing.T) {
	const (
		site     = "http://regapp.test.lan/"
		user     = "vmuser"
		password = "vm-registry-password-1"
	)
	h := Shared(t)
	token := h.Forgejo(t)
	h.NewRepo(t, token, "regapp", map[string]string{"Dockerfile": appDockerfile, "index.html": "regapp-0\n"})
	a := h.createApp(t, token, "regapp", "regapp.test.lan", map[string]any{"builder": "dockerfile"})
	h.eventually(t, site, "regapp-0")
	h.privateRegistry(t, user, password)
	h.Run(t, "docker exec -i ingrest-buildkit sh -c 'cat >> /etc/ssl/certs/ca-certificates.crt' < /opt/vmreg/cert.pem && docker restart ingrest-buildkit >/dev/null")

	private := strings.Replace(appDockerfile, testImage, registryHost+"/vm/base:1", 1)
	h.Commit(t, "regapp", map[string]string{"Dockerfile": private, "index.html": "regapp-1\n"}, "private base")
	job := h.start(t, "POST", "/apps/"+a.ID+"/deploy", map[string]any{})
	w := h.waitFailed(t, job, 3*time.Minute)
	var log strings.Builder
	for _, l := range w.Lines {
		log.WriteString(l.Line + "\n")
	}
	if !strings.Contains(log.String(), "401") && !strings.Contains(log.String(), "unauthorized") && !strings.Contains(log.String(), "authorization") {
		t.Fatalf("failed for another reason:\n%s", log.String())
	}

	var reg struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/registries", map[string]any{"name": "vmreg", "host": registryHost, "username": user, "password": password}, &reg)
	t.Cleanup(func() { _, _, _ = h.Request("DELETE", "/registries/"+reg.ID, nil) })
	job = h.start(t, "POST", "/apps/"+a.ID+"/deploy", map[string]any{})
	h.WaitJob(t, job)
	h.eventually(t, site, "regapp-1")
	h.Run(t, "test -z \"$(ls -d /opt/ingrest/data/build-auth-* 2>/dev/null)\"")
	var after jobWait
	h.API(t, "GET", "/jobs/"+job+"/wait?timeout_s=1&after=0", nil, &after)
	for _, l := range after.Lines {
		if strings.Contains(l.Line, password) {
			t.Fatalf("password in the build log: %s", l.Line)
		}
	}
}
