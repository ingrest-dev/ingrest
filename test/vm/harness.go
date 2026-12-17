//go:build vm

package vm

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const marker = "/etc/ingrest-test-target"

type Host struct {
	Addr    string
	IP      string
	control string
	socket  string
	tunnel  *exec.Cmd
	client  *http.Client

	resetCmd string
	node     string
	apiBase  string
	admin    *adminLogin

	xuiSlowStream bool
	xuiKeys       realityKeys
}

func env(t *testing.T, key string) string {
	t.Helper()
	v := os.Getenv(key)
	if v == "" {
		t.Fatalf("%s is not set, run through make vmtest", key)
	}
	return v
}

var shared *Host

func Fresh(t *testing.T) *Host {
	t.Helper()
	return resetTo(t, "clean")
}

func Ready(t *testing.T) *Host {
	t.Helper()
	return resetTo(t, "ready")
}

func Shared(t *testing.T) *Host {
	t.Helper()
	var since *trafficSample
	if shared == nil {
		h := open(t)
		h.reset(t, "ready")
		since = h.trafficStart()
		h.Install(t)
		h.Job(t, "POST", "/webserver/deploy", nil)
		shared = h
	} else {
		since = shared.trafficStart()
	}
	h := shared
	t.Cleanup(func() {
		if t.Failed() && shared == h {
			h.collect(t)
			h.pullCover(nextSharedName())
			h.close()
			shared = nil
		}
	})
	h.meterFrom(t, since)
	return h
}

func resetTo(t *testing.T, snapshot string) *Host {
	t.Helper()
	h := open(t)
	t.Cleanup(func() {
		h.collect(t)
		h.pullCover(t.Name())
		h.close()
	})
	h.reset(t, snapshot)
	h.meter(t)
	return h
}

func open(t *testing.T) *Host {
	t.Helper()
	return openAt(t, env(t, "VM_HOST"), env(t, "VM_RESET"))
}

func openAt(t *testing.T, addr, resetCmd string) *Host {
	t.Helper()
	dir, err := os.MkdirTemp("", "iv")
	if err != nil {
		t.Fatal(err)
	}
	return &Host{resetCmd: resetCmd, Addr: addr, IP: addr[strings.LastIndex(addr, "@")+1:], control: filepath.Join(dir, "c"), socket: filepath.Join(dir, "s")}
}

func (h *Host) reset(t *testing.T, snapshot string) {
	t.Helper()
	if shared != nil && h.Addr == shared.Addr {
		shared.pullCover(nextSharedName())
		shared.close()
		shared = nil
	}
	h.guard(t)
	h.closeControl()
	cmd := exec.CommandContext(t.Context(), "sh", "-c", h.resetCmd)
	cmd.Env = append(os.Environ(), "VM_SNAPSHOT="+snapshot)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("reset: %v\n%s", err, out)
	}
	h.waitSSH(t, 3*time.Minute)
	h.guard(t)
	if snapshot == "ready" {
		h.checkPrepared(t)
	}
}

func (h *Host) guard(t *testing.T) {
	t.Helper()
	h.waitSSH(t, 3*time.Minute)
	if _, err := h.Try("test -f " + marker); err != nil {
		t.Fatalf("%s has no %s, refusing to touch it", h.Addr, marker)
	}
}

func (h *Host) waitSSH(t *testing.T, limit time.Duration) {
	t.Helper()
	end := time.Now().Add(limit)
	for {
		_, err := h.Try("true")
		if err == nil {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("ssh to %s: %v", h.Addr, err)
		}
		time.Sleep(2 * time.Second)
	}
}

func (h *Host) sshArgs() []string {
	return []string{
		"-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "-o", "StrictHostKeyChecking=accept-new",
		"-o", "ControlMaster=auto", "-o", "ControlPath=" + h.control, "-o", "ControlPersist=120",
		"-o", "ServerAliveInterval=5", "-o", "ServerAliveCountMax=3",
	}
}

func (h *Host) Try(command string) (string, error) {
	cmd := exec.CommandContext(context.Background(), "ssh", append(h.sshArgs(), h.Addr, coverPrefix()+command)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return string(out) + stderr.String(), err
	}
	return string(out), nil
}

func (h *Host) Run(t *testing.T, command string) string {
	t.Helper()
	out, err := h.Try(command)
	if err != nil {
		t.Fatalf("%s: %v\n%s", command, err, out)
	}
	return out
}

func (h *Host) Put(t *testing.T, local, remote string) {
	t.Helper()
	args := append(h.sshArgs(), "-q", local, h.Addr+":"+remote)
	if out, err := exec.CommandContext(t.Context(), "scp", args...).CombinedOutput(); err != nil {
		t.Fatalf("scp %s: %v\n%s", local, err, out)
	}
}

func (h *Host) Get(t *testing.T, remote, local string) {
	t.Helper()
	args := append(h.sshArgs(), "-q", h.Addr+":"+remote, local)
	if out, err := exec.CommandContext(t.Context(), "scp", args...).CombinedOutput(); err != nil {
		t.Fatalf("scp %s: %v\n%s", remote, err, out)
	}
}

func (h *Host) WriteFile(t *testing.T, path, content string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "ssh", append(h.sshArgs(), h.Addr, "mkdir -p \"$(dirname "+path+")\" && cat >"+path)...)
	cmd.Stdin = strings.NewReader(content)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("write %s: %v\n%s", path, err, out)
	}
}

func (h *Host) Install(t *testing.T) {
	t.Helper()
	h.InstallBinary(t, env(t, "VM_BINARY"))
	h.devSetup(t)
	h.pinLocalEdge(t)
}

func (h *Host) swapBinary(t *testing.T, binary string) {
	t.Helper()
	h.Put(t, binary, "/root/ingrest")
	h.Run(t, "install -m755 /root/ingrest /opt/ingrest/bin/ingrest && systemctl restart ingrest")
	h.waitAPI(t, 2*time.Minute)
}

func (h *Host) afterUpgrade(t *testing.T) {
	t.Helper()
	if ref := h.pinLocalEdge(t); ref != "" {
		h.Job(t, "POST", "/webserver/image/update", nil)
		var img struct {
			Current string `json:"current"`
		}
		h.API(t, "GET", "/webserver/image", nil, &img)
		running := strings.TrimSpace(h.Run(t, "docker inspect -f '{{.Config.Image}}' ingrest-edge"))
		if img.Current != ref || running != ref {
			t.Fatalf("web server after the image update: state %q, container %q, want the pinned %s", img.Current, running, ref)
		}
	}
	h.Job(t, "POST", "/webserver/deploy", nil)
}

var devConfig = [][2]string{
	{"firewall_confirm", "5s"},
	{"outbound_flush", "5s"},
	{"alerts_eval", "5s"},
	{"drift_every", "10s"},
	{"replica_down_wait", "30s"},
	{"reboot_lead_unit", "20s"},
	{"reboot_return", "30s"},
	{"storage_timeout", "5s"},
	{"backup_retry", "3s"},
	{"acme_timeout", "10s"},
	{"update_guard", "5s"},
	{"docker_remove_wait", "30s"},
	{"recover_every", "10s"},
	{"git_timeout", "15s"},
	{"firewall_tick", "3s"},
	{"wal_settle", walSettleDev.String()},
	{"restore_fast_fail", "true"},
	{"vulns_db_keep", "true"},
}

const walSettleDev = 5 * time.Second

func devScript(c string) string {
	block := "dev:\\n"
	for _, kv := range devConfig {
		block += "  " + kv[0] + ": " + kv[1] + "\\n"
	}
	return "set -e; umask 077; c=" + c + "; awk '/^dev:/ {skip=1; next} skip && (/^[ \\t]/ || /^$/) {next} {skip=0; print}' $c > $c.dev; printf '" + block + "' >> $c.dev; cat $c.dev > $c; rm $c.dev"
}

func (h *Host) devSetup(t *testing.T) {
	t.Helper()
	h.Run(t, linkData(""))
	h.Run(t, restoreBuilders())
	h.Run(t, devScript("/opt/ingrest/etc/config.yaml")+"; systemctl restart ingrest")
	h.waitAPI(t, time.Minute)
}

func (h *Host) pinLocalEdge(t *testing.T) string {
	t.Helper()
	archive := os.Getenv("VM_EDGE")
	if archive == "" {
		return ""
	}
	h.Put(t, archive, "/root/edge-local.tar")
	ref := strings.TrimSpace(h.Run(t, `name=$(docker load -q -i /root/edge-local.tar | sed -n 's/^Loaded image: //p' | head -n 1); rm -f /root/edge-local.tar; test -n "$name" && docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$name" | grep '^ghcr.io/ingrest-dev/edge@sha256:' | head -n 1 || true`))
	if !strings.HasPrefix(ref, "ghcr.io/ingrest-dev/edge@sha256:") {
		t.Fatalf("VM_EDGE must hold an image tagged ghcr.io/ingrest-dev/edge:<tag>, got %q", ref)
	}
	h.API(t, "PUT", "/webserver/image/pin", map[string]string{"image": ref}, nil)
	return ref
}

func (h *Host) InstallBinary(t *testing.T, binary string) {
	t.Helper()
	h.Put(t, binary, "/root/ingrest")
	h.Put(t, "../../scripts/install.sh", "/root/install.sh")
	if err := h.prepareCover(); err != nil {
		t.Fatal(err)
	}
	h.Run(t, `INGREST_UPGRADE=0 INGREST_BINARY=/root/ingrest sh /root/install.sh`)
	h.openTunnel(t)
	h.waitAPI(t, 2*time.Minute)
}

func (h *Host) openTunnel(t *testing.T) {
	t.Helper()
	os.Remove(h.socket)
	h.tunnel = exec.CommandContext(context.Background(), "ssh", append([]string{"-o", "ControlPath=none"}, append(h.sshArgs(), "-N", "-o", "ExitOnForwardFailure=yes", "-o", "ControlMaster=no", "-o", "ControlPath=none",
		"-L", h.socket+":/run/ingrest/ingrest.sock", h.Addr)...)...)
	if err := h.tunnel.Start(); err != nil {
		t.Fatal(err)
	}
	h.client = &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", h.socket)
		},
	}}
}

func (h *Host) waitAPI(t *testing.T, limit time.Duration) {
	t.Helper()
	end := time.Now().Add(limit)
	for {
		status, _, err := h.Request("GET", "/auth/status", nil)
		if err == nil && status == http.StatusOK {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("panel did not answer: status %d, %v", status, err)
		}
		time.Sleep(time.Second)
	}
}

func (h *Host) Request(method, path string, body any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(data)
	}
	base := h.apiBase
	if base == "" {
		base = "http://panel/api/v1"
	}
	req, err := http.NewRequestWithContext(context.Background(), method, base+path, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if h.node != "" {
		req.Header.Set("X-Ingrest-Node", h.node)
	}
	res, err := h.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	return res.StatusCode, data, err
}

func (h *Host) API(t *testing.T, method, path string, body, out any) {
	t.Helper()
	status, data, err := h.Request(method, path, body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	if status >= 300 {
		t.Fatalf("%s %s: %d\n%s", method, path, status, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s %s: %v\n%s", method, path, err, data)
		}
	}
}

func (h *Host) Job(t *testing.T, method, path string, body any) {
	t.Helper()
	var started struct {
		JobID string `json:"job_id"`
	}
	h.API(t, method, path, body, &started)
	h.WaitJob(t, started.JobID)
}

func (h *Host) WaitJob(t *testing.T, id string) {
	t.Helper()
	if status, errText, log := h.JobResult(t, id); status != "succeeded" {
		t.Fatalf("job %s %s: %s\n%s", id, status, errText, log)
	}
}

func (h *Host) JobResult(t *testing.T, id string) (status, errText, output string) {
	t.Helper()
	var after int64
	var log strings.Builder
	end := time.Now().Add(30 * time.Minute)
	for time.Now().Before(end) {
		var w struct {
			Done bool `json:"done"`
			Job  struct {
				Status string `json:"status"`
				Error  string `json:"error"`
			} `json:"job"`
			Lines []struct {
				Line string `json:"line"`
			} `json:"lines"`
			NextAfter int64 `json:"next_after"`
		}
		h.API(t, "GET", fmt.Sprintf("/jobs/%s/wait?timeout_s=30&after=%d", id, after), nil, &w)
		for _, l := range w.Lines {
			log.WriteString(l.Line + "\n")
		}
		after = w.NextAfter
		if w.Done {
			return w.Job.Status, w.Job.Error, log.String()
		}
	}
	t.Fatalf("job %s did not finish\n%s", id, log.String())
	return "", "", ""
}

type Response struct {
	Status int
	Body   string
	Header http.Header
}

func (h *Host) Outside(t *testing.T, rawURL string) Response {
	t.Helper()
	res, err := h.TryOutside(rawURL)
	if err != nil {
		t.Fatalf("outside %s: %v", rawURL, err)
	}
	return res
}

func (h *Host) TryOutside(rawURL string) (Response, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return Response{}, err
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	client := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			DisableKeepAlives: true,
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true, ServerName: u.Hostname()},
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(h.IP, port))
			},
		},
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, rawURL, nil)
	if err != nil {
		return Response{}, err
	}
	res, err := client.Do(req)
	if err != nil {
		return Response{}, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	return Response{Status: res.StatusCode, Body: string(data), Header: res.Header}, err
}

func (h *Host) Reboot(t *testing.T) {
	t.Helper()
	h.rebootHost(t)
	h.openTunnel(t)
	h.waitAPI(t, 3*time.Minute)
}

func (h *Host) rebootHost(t *testing.T) {
	t.Helper()
	const bootID = "cat /proc/sys/kernel/random/boot_id"
	boot := strings.TrimSpace(h.Run(t, bootID))
	h.stopTunnel()
	_, _ = h.Try("systemctl reboot")
	end := time.Now().Add(3 * time.Minute)
	for {
		h.closeControl()
		time.Sleep(5 * time.Second)
		h.waitSSH(t, time.Until(end))
		if id, err := h.Try(bootID); err == nil && strings.TrimSpace(id) != boot {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%s did not reboot", h.Addr)
		}
	}
}

func (h *Host) collect(t *testing.T) {
	if !t.Failed() {
		return
	}
	dir := filepath.Join("../../.vmtest", strings.ReplaceAll(t.Name(), "/", "_"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Log(err)
		return
	}
	for name, command := range map[string]string{
		"panel.log":  "journalctl -u ingrest --no-pager -n 2000",
		"doctor.txt": "ingrest doctor",
		"docker.txt": "docker ps -a",
		"nft.txt":    "nft list ruleset",
	} {
		out, _ := h.Try(command)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(out), 0o600); err != nil {
			t.Log(err)
		}
	}
}

func (h *Host) closeControl() {
	_ = exec.CommandContext(context.Background(), "ssh", "-o", "ControlPath="+h.control, "-O", "exit", h.Addr).Run()
}

func (h *Host) stopTunnel() {
	if h.tunnel != nil && h.tunnel.Process != nil {
		_ = h.tunnel.Process.Kill()
		_ = h.tunnel.Wait()
	}
	h.tunnel = nil
}

func (h *Host) close() {
	h.stopTunnel()
	h.closeControl()
}

func (h *Host) publicBase(t *testing.T) string {
	t.Helper()
	var access struct {
		PublicURL string `json:"public_url"`
	}
	h.API(t, "GET", "/panel/access", nil, &access)
	if access.PublicURL == "" {
		t.Fatal("no public address: a fresh install turns it on")
	}
	return strings.TrimRight(access.PublicURL, "/")
}
