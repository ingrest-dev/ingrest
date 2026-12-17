//go:build vm

package vm

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/apps"
	"github.com/ingrest-dev/ingrest/internal/guard"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/vulns"
)

const (
	whoamiImage  = "traefik/whoami:v1.11.0"
	libForgejo   = "codeberg.org/forgejo/forgejo:17.0.3@sha256:7bf5cf75fd7041545a81f44581a2cc4683d8ecd71e9600c95cdc9294185306b8"
	prepareSum   = "/root/cache/prepare.sum"
	prepareCache = "/root/cache"
)

type download struct {
	url, sha256, path string
}

func (d download) cached() string {
	dir := os.Getenv("VM_CACHE")
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, path.Base(d.path))
}

func fileSum(name string) string {
	f, err := os.Open(name)
	if err != nil {
		return ""
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return ""
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func (h *Host) seedDownloads(t *testing.T, ds ...download) {
	t.Helper()
	for _, d := range ds {
		if local := d.cached(); local != "" && fileSum(local) == d.sha256 {
			h.Run(t, "mkdir -p "+path.Dir(d.path))
			h.Put(t, local, d.path)
		}
	}
}

func (h *Host) keepDownloads(t *testing.T, ds ...download) {
	t.Helper()
	for _, d := range ds {
		local := d.cached()
		if local == "" || fileSum(local) == d.sha256 {
			continue
		}
		tmp := local + ".part"
		if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
			t.Logf("download cache: %v", err)
			continue
		}
		args := append(h.sshArgs(), "-q", h.Addr+":"+d.path, tmp)
		if out, err := exec.CommandContext(t.Context(), "scp", args...).CombinedOutput(); err != nil {
			t.Logf("download cache: scp %s: %v %s", d.path, err, out)
		}
		if fileSum(tmp) != d.sha256 {
			os.Remove(tmp)
			continue
		}
		if err := os.Rename(tmp, local); err != nil {
			t.Logf("download cache: %v", err)
		}
	}
}

func (d download) fetch() string {
	check := "echo '" + d.sha256 + "  " + d.path + "' | sha256sum -c --status"
	return check + " 2>/dev/null || { curl -fsSL --retry 3 -o '" + d.path + "' '" + d.url + "' && " + check + "; } || exit 1"
}

var prepareImages = append([]string{
	testImage, postgresImage, xuiImage, registryImage, fpmImage, whoamiImage, libForgejo,
	apps.BuildkitImage, apps.RailpackFrontend, vulns.TrivyImage, guard.Image, postgres.PoolerImage,
}, slices.Sorted(maps.Values(postgres.Images))...)

var absentImages = []string{"busybox:1.36.0"}

var forgejoDownload = download{forgejoURL, forgejoSHA256, prepareCache + "/forgejo"}

var prepareDownloads = []download{
	forgejoDownload,
	{xuiURL, xuiSHA256, prepareCache + "/x-ui.tar.gz"},
	{pebbleURL, pebbleSHA256, pebbleTar},
	{challtestURL, challtestSHA256, challtestTar},
}

var (
	preparePackages     = []string{"git", "sqlite3", "socat", "python3-venv"}
	prepareDownloadOnly = []string{"nginx-light", "fail2ban", "python3-systemd"}
	preparePip          = map[string]string{"/root/st": "schemathesis==" + schemathesis}
)

const mergeMirror = `python3 -I -c 'import json, os, sys
p = "/etc/docker/daemon.json"
d = json.load(open(p)) if os.path.exists(p) and os.path.getsize(p) else {}
d["registry-mirrors"] = [sys.argv[1]]
d["insecure-registries"] = sorted(set(d.get("insecure-registries", [])) | {sys.argv[2]})
json.dump(d, open(p, "w"), indent=2)' `

func dockerMirror() (string, string) {
	u, err := url.Parse(os.Getenv("VM_MIRROR"))
	if err != nil || u.Host == "" {
		return "", ""
	}
	return u.String(), u.Host
}

var aptProxyRe = regexp.MustCompile(`Acquire::http::Proxy "(https?://[^"]+)"`)

func (h *Host) cacheBlock(t *testing.T, verdict string) []string {
	t.Helper()
	var endpoints []string
	if raw := strings.TrimSpace(h.Run(t, "cat /etc/docker/daemon.json 2>/dev/null || true")); raw != "" {
		var daemon struct {
			Mirrors []string `json:"registry-mirrors"`
		}
		if err := json.Unmarshal([]byte(raw), &daemon); err != nil {
			t.Fatalf("daemon.json: %v", err)
		}
		endpoints = append(endpoints, daemon.Mirrors...)
	}
	if m := aptProxyRe.FindStringSubmatch(h.Run(t, "apt-config dump Acquire::http::Proxy")); m != nil {
		endpoints = append(endpoints, m[1])
	}
	var rules []string
	for _, e := range endpoints {
		u, err := url.Parse(e)
		if err != nil || u.Hostname() == "" {
			t.Fatalf("cache endpoint %q cannot be blocked", e)
		}
		port := cmp.Or(u.Port(), map[string]string{"http": "80", "https": "443"}[u.Scheme])
		if port == "" {
			t.Fatalf("cache endpoint %q has no port", e)
		}
		addrs := []string{u.Hostname()}
		if net.ParseIP(u.Hostname()) == nil {
			addrs = strings.Fields(h.Run(t, "getent ahosts '"+u.Hostname()+"' | awk '{print $1}' | sort -u"))
			if len(addrs) == 0 {
				t.Fatalf("cache endpoint %q does not resolve", e)
			}
		}
		for _, a := range addrs {
			family := "ip"
			if strings.Contains(a, ":") {
				family = "ip6"
			}
			rules = append(rules, "out "+family+" daddr "+a+" tcp dport "+port+" "+verdict)
		}
	}
	return rules
}

func prepareDigest() string {
	var b strings.Builder
	mirror, _ := dockerMirror()
	b.WriteString(mirror + " " + os.Getenv("VM_APT_PROXY") + "\n" + strings.Join(slices.Sorted(maps.Keys(builderVolumes)), " ") + "\n" + dataCache + " " + builderCache + "\n")
	for _, list := range [][]string{prepareImages, absentImages, preparePackages, prepareDownloadOnly} {
		b.WriteString(strings.Join(list, "\n"))
		b.WriteString("\n--\n")
	}
	for _, d := range prepareDownloads {
		b.WriteString(d.url + " " + d.sha256 + " " + d.path + "\n")
	}
	for _, venv := range slices.Sorted(maps.Keys(preparePip)) {
		b.WriteString(venv + " " + preparePip[venv] + "\n")
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}

func aptProxy() string {
	if proxy := os.Getenv("VM_APT_PROXY"); proxy != "" {
		return "printf 'Acquire::http::Proxy \"%s\";\\n' '" + strings.ReplaceAll(proxy, "'", `'\''`) + "' > /etc/apt/apt.conf.d/01vmcache"
	}
	return "rm -f /etc/apt/apt.conf.d/01vmcache"
}

func prepareScript() string {
	var s []string
	s = append(s, "set -e", "mkdir -p "+prepareCache)
	s = append(s, aptProxy())
	if mirror, hostport := dockerMirror(); mirror != "" {
		s = append(s, mergeMirror+"'"+mirror+"' '"+hostport+"'", "systemctl restart docker")
	}
	for _, img := range prepareImages {
		s = append(s, "for i in 1 2 3 4; do docker pull -q '"+img+"' >/dev/null && break; sleep 10; done; docker image inspect '"+img+"' >/dev/null")
	}
	for _, img := range absentImages {
		s = append(s, "docker image rm -f '"+img+"' >/dev/null 2>&1 || true")
	}
	for _, d := range prepareDownloads {
		s = append(s, d.fetch())
	}
	apt := "DEBIAN_FRONTEND=noninteractive apt-get -y -qq"
	s = append(s, "apt-get update -qq",
		apt+" install "+strings.Join(preparePackages, " ")+" >/dev/null",
		apt+" install --download-only "+strings.Join(prepareDownloadOnly, " ")+" >/dev/null")
	for _, venv := range slices.Sorted(maps.Keys(preparePip)) {
		s = append(s, "python3 -m venv "+venv+" && "+venv+"/bin/pip install -q '"+preparePip[venv]+"' || exit 1")
	}
	s = append(s, "echo "+prepareDigest()+" > "+prepareSum)
	return strings.Join(s, "\n")
}

var staleWarned sync.Map

func (h *Host) checkPrepared(t *testing.T) {
	t.Helper()
	if _, seen := staleWarned.LoadOrStore(h.Addr, true); seen {
		return
	}
	have, _ := h.Try("cat " + prepareSum + " 2>/dev/null")
	if want := prepareDigest(); strings.TrimSpace(have) != want {
		t.Logf("%s: the ready snapshot does not match the dependency manifest (have %q, want %s): run make vmready, until then tests download what is missing", h.Addr, strings.TrimSpace(have), want)
	}
}

func TestPrepareManifest(t *testing.T) {
	sha := regexp.MustCompile(`^[0-9a-f]{64}$`)
	seen := map[string]bool{}
	for _, img := range prepareImages {
		name, digest, pinned := strings.Cut(img, "@sha256:")
		_, tag, tagged := strings.Cut(name[strings.LastIndex(name, "/")+1:], ":")
		if !tagged || tag == "latest" || (pinned && !sha.MatchString(digest)) {
			t.Errorf("image %q is not pinned to a version", img)
		}
		if seen[img] {
			t.Errorf("image %q is listed twice", img)
		}
		seen[img] = true
	}
	for _, img := range absentImages {
		if seen[img] {
			t.Errorf("image %q must stay absent but is prepared", img)
		}
	}
	for _, d := range prepareDownloads {
		if !sha.MatchString(d.sha256) || !strings.HasPrefix(d.url, "https://") || !strings.HasPrefix(d.path, prepareCache+"/") {
			t.Errorf("download %+v: want an https URL, a sha256 and a path under %s", d, prepareCache)
		}
	}
	script := prepareScript()
	for _, sh := range []string{script, restoreBuilders(), linkData(""), linkData("vulns/cache")} {
		if out, err := exec.CommandContext(t.Context(), "sh", "-n", "-c", sh).CombinedOutput(); err != nil {
			t.Errorf("shell syntax: %v %s\n%s", err, out, sh)
		}
	}
	for _, want := range append(slices.Clone(prepareImages), prepareDigest(), prepareSum, "--download-only nginx-light") {
		if !strings.Contains(script, want) {
			t.Errorf("prepare script lacks %q", want)
		}
	}
	if app, err := os.ReadFile("../../internal/library/builtin/forgejo/app.yaml"); err != nil || !strings.Contains(string(app), "image: "+libForgejo+"\n") {
		t.Errorf("the builtin Forgejo app no longer uses %s: %v", libForgejo, err)
	}
	if d := prepareDigest(); len(d) != 16 {
		t.Errorf("digest %q is not 16 hex chars", d)
	}
}
