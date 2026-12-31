package apps

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func loadPolicyProject(t *testing.T, compose string) (*deployRun, string, string) {
	t.Helper()
	code := filepath.Join(t.TempDir(), "code")
	if err := os.MkdirAll(filepath.Join(code, "conf"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"compose.yml", "conf/app.env", "conf/token"} {
		body := "A=1\n"
		if f == "compose.yml" {
			body = compose
		}
		if err := os.WriteFile(filepath.Join(code, f), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &deployRun{spec: AppSpec{Run: AppRun{Service: "web", Port: 80}}}, code, filepath.Join(code, "compose.yml")
}

func TestRepoComposeNeedsHostAccess(t *testing.T) {
	t.Parallel()
	ok := []string{
		"services:\n  web:\n    image: nginx:1.29\n    volumes: [\"./conf:/etc/app:ro\", \"data:/data\"]\n    env_file: conf/app.env\nvolumes:\n  data: {}\n",
		"services:\n  web:\n    image: nginx:1.29\n    volumes: [\".:/app\", \"./data:/data\"]\n    env_file: conf/app.env\n",
		"services:\n  web:\n    image: nginx:1.29\n    secrets: [token]\nsecrets:\n  token:\n    file: conf/token\n",
		"services:\n  web:\n    image: nginx:1.29\n    post_start:\n      - command: [\"true\"]\n",
		"services:\n  web:\n    image: nginx:1.29\n    volumes: [\"t:/tmp\"]\nvolumes:\n  t:\n    driver_opts: {type: tmpfs, device: tmpfs, o: \"size=64m\"}\n",
		"services:\n  web:\n    image: nginx:1.29\n    networks: [n]\nnetworks:\n  n:\n    driver: bridge\n    internal: true\n    driver_opts:\n      com.docker.network.bridge.name: shop0\n",
	}
	bad := map[string]string{
		"privileged":        "    privileged: true\n",
		"pid host":          "    pid: host\n",
		"network host":      "    network_mode: host\n",
		"edge netns":        "    network_mode: container:ingrest-edge\n",
		"userns host":       "    userns_mode: host\n",
		"cap_add":           "    cap_add: [SYS_ADMIN]\n",
		"devices":           "    devices: [\"/dev/sda:/dev/sda\"]\n",
		"volumes_from":      "    volumes_from: [\"container:ingrest-edge\"]\n",
		"api socket":        "    use_api_socket: true\n",
		"discovery label":   "    labels:\n      ingrest.http.upstreams.shop_app.port: \"80\"\n",
		"pre_start":         "    pre_start:\n      - image: alpine:3.22\n        privileged: true\n        command: [\"true\"]\n",
		"privileged hook":   "    post_start:\n      - command: [\"true\"]\n        privileged: true\n",
		"apparmor":          "    security_opt: [\"apparmor:unconfined\"]\n",
		"seccomp":           "    security_opt: [\"seccomp=unconfined\"]\n",
		"label disable":     "    security_opt: [\"label:disable\"]\n",
		"host root":         "    volumes: [\"/:/host\"]\n",
		"docker socket":     "    volumes: [\"/var/run/docker.sock:/var/run/docker.sock\"]\n",
		"parent dir":        "    volumes: [\"..:/up\"]\n",
		"env_file out":      "    env_file: /etc/shadow\n",
		"label_file out":    "    label_file: /etc/shadow\n",
		"label under rw":    "    volumes: [\".:/app\"]\n    label_file: conf/app.env\n",
		"label is rw":       "    volumes: [\"./compose.yml:/c.yml\"]\n    label_file: compose.yml\n",
		"under rw code":     "    volumes: [\".:/app\", \"./conf/x:/host:ro\"]\n",
		"secret out":        "    secrets: [key]\nsecrets:\n  key:\n    file: /root/.ssh/id_ed25519\n",
		"secret under rw":   "    volumes: [\".:/app\"]\n    secrets: [key]\nsecrets:\n  key:\n    file: conf/token\n",
		"config out":        "    configs: [c]\nconfigs:\n  c:\n    file: /etc/shadow\n",
		"device volume":     "    volumes: [\"root:/host\"]\nvolumes:\n  root:\n    driver_opts: {type: none, o: bind, device: /}\n",
		"host network":      "    networks: [h]\nnetworks:\n  h:\n    name: host\n    external: true\n",
		"macvlan":           "    networks: [lan]\nnetworks:\n  lan:\n    driver: macvlan\n    driver_opts: {parent: eth0}\n",
		"ipvlan":            "    networks: [lan]\nnetworks:\n  lan:\n    driver: ipvlan\n",
		"default macvlan":   "networks:\n  default:\n    driver: macvlan\n",
		"network plugin":    "    networks: [n]\nnetworks:\n  n:\n    driver: example/plugin\n",
		"nested shared":     "    volumes: [\"./data:/data\", \"./data/sub:/sub\"]\n",
		"overlay volume":    "    volumes: [\"ov:/x\"]\nvolumes:\n  ov:\n    driver_opts: {type: overlay, device: overlay, o: \"lowerdir=/etc\"}\n",
		"volume driver":     "    volumes: [\"v:/x\"]\nvolumes:\n  v:\n    driver: example/plugin\n",
		"gpus":              "    gpus: all\n",
		"under bind volume": "    volumes: [\"v:/v\", \"./conf/token:/t:ro\"]\nvolumes:\n  v:\n    driver: local\n    driver_opts: {type: none, o: bind, device: ./conf}\n",
		"device request":    "    deploy:\n      resources:\n        reservations:\n          devices: [{capabilities: [gpu]}]\n",
		"oci runtime":       "    runtime: nvidia\n",
		"annotations":       "    annotations:\n      com.example.team: shop\n",
		"seccomp profile":   "    security_opt: [\"seccomp=./allow.json\"]\n",
		"apparmor profile":  "    security_opt: [\"apparmor=other\"]\n",
		"selinux type":      "    security_opt: [\"label:type:spc_t\"]\n",
	}
	for i, c := range ok {
		d, code, file := loadPolicyProject(t, c)
		p, err := loadComposeAt(t.Context(), "shop", code, code, "compose.yml", nil, nil, nil)
		if err != nil {
			t.Fatalf("ok %d: %v", i, err)
		}
		if err := d.checkHostReach(p, code, code, file); err != nil {
			t.Fatalf("ok %d: %v", i, err)
		}
	}
	for name, field := range bad {
		t.Run(name, func(t *testing.T) {
			d, code, file := loadPolicyProject(t, "services:\n  web:\n    image: nginx:1.29\n"+field)
			p, err := loadComposeAt(t.Context(), "shop", code, code, "compose.yml", nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := d.checkHostReach(p, code, code, file); err == nil {
				t.Fatal("passed without host access")
			}
			d.spec.Run.HostAccess = true
			if err := d.checkHostReach(p, code, code, file); err != nil {
				t.Fatalf("host access: %v", err)
			}
			d.preview = &PreviewInfo{Number: 7}
			if err := d.checkHostReach(p, code, code, file); err == nil {
				t.Fatal("preview got host access")
			}
		})
	}
}

func TestRepoComposeSymlinkIntoWritableMount(t *testing.T) {
	t.Parallel()
	code := filepath.Join(t.TempDir(), "code")
	deploy := filepath.Join(code, "deploy")
	if err := os.MkdirAll(filepath.Join(deploy, "conf"), 0o700); err != nil {
		t.Fatal(err)
	}
	compose := "services:\n  web:\n    image: nginx:1.29\n    volumes: [\".:/app\", \"../link:/l:ro\"]\n"
	if err := os.WriteFile(filepath.Join(deploy, "compose.yml"), []byte(compose), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("deploy/conf", filepath.Join(code, "link")); err != nil {
		t.Fatal(err)
	}
	p, err := loadComposeAt(t.Context(), "shop", code, deploy, "compose.yml", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	d := &deployRun{spec: AppSpec{Run: AppRun{Service: "web", Port: 80}}}
	if err := d.checkHostReach(p, code, code, filepath.Join(deploy, "compose.yml")); err == nil {
		t.Fatal("a symlink into the writable mount passed")
	}
}

func TestPreviewComposeStaysInItsProject(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]string{
		"external volume":  "    volumes: [\"v:/x\"]\nvolumes:\n  v:\n    external: true\n    name: ingrest-app-shop-data\n",
		"foreign volume":   "    volumes: [\"v:/x\"]\nvolumes:\n  v:\n    name: ingrest-app-shop-data\n",
		"external network": "    networks: [pg]\nnetworks:\n  pg:\n    external: true\n    name: ingrest-pg-main\n",
		"network mode":     "    network_mode: ingrest-pg-main\n",
	} {
		t.Run(name, func(t *testing.T) {
			d, code, file := loadPolicyProject(t, "services:\n  web:\n    image: nginx:1.29\n"+c)
			p, err := loadComposeAt(t.Context(), "shop-pr-7", code, code, "compose.yml", nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := d.checkHostReach(p, code, code, file); err == nil {
				t.Fatal("app reached outside its project")
			}
			d.spec.Run.ExtVolumes, d.spec.Run.ExtNetworks = []string{"ingrest-app-shop-data"}, []string{"ingrest-pg-main"}
			if err := d.checkHostReach(p, code, code, file); err != nil {
				t.Fatalf("allowed names: %v", err)
			}
			d.preview = &PreviewInfo{Number: 7}
			if err := d.checkHostReach(p, code, code, file); err == nil {
				t.Fatal("preview reached outside its project")
			}
		})
	}
	d, code, file := loadPolicyProject(t, "services:\n  web:\n    image: nginx:1.29\n    volumes: [\"data:/data\"]\nvolumes:\n  data: {}\n")
	p, err := loadComposeAt(t.Context(), "shop-pr-7", code, code, "compose.yml", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	d.preview = &PreviewInfo{Number: 7}
	if err := d.checkHostReach(p, code, code, file); err != nil {
		t.Fatalf("own volume: %v", err)
	}
}

func TestRepoComposeDanglingSymlink(t *testing.T) {
	t.Parallel()
	d, code, file := loadPolicyProject(t, "services:\n  web:\n    image: nginx:1.29\n    volumes: [\"./later:/l:ro\", \"./conf/later/x:/x:ro\"]\n")
	for _, l := range []string{filepath.Join(code, "later"), filepath.Join(code, "conf", "later")} {
		if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), l); err != nil {
			t.Fatal(err)
		}
	}
	p, err := loadComposeAt(t.Context(), "shop", code, code, "compose.yml", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.checkHostReach(p, code, code, file); err == nil {
		t.Fatal("a dangling symlink passed")
	}
}

func TestReloadEnvFileFromTheSnapshot(t *testing.T) {
	t.Parallel()
	compose := "services:\n  web:\n    image: nginx:1.29\n    volumes: [\".:/app\"]\n    env_file: conf/app.env\n"
	d, source, file := loadPolicyProject(t, compose)
	_, release, _ := loadPolicyProject(t, compose)
	if err := os.Remove(filepath.Join(release, "conf", "app.env")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hostname", filepath.Join(release, "conf", "app.env")); err != nil {
		t.Fatal(err)
	}
	p, err := loadComposeAt(t.Context(), "shop", source, source, "compose.yml", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.checkHostReach(p, source, release, file); err != nil {
		t.Fatalf("the env file comes from the snapshot: %v", err)
	}
}

func TestDeviceVolumeLastModeWins(t *testing.T) {
	t.Parallel()
	for o, ro := range map[string]bool{"": false, "bind": false, "bind,ro": true, "bind,ro,rw": false, "rw,ro": true, "rbind,rw": false} {
		if got := readOnlyOpts(o); got != ro {
			t.Fatalf("%q: read-only %v, want %v", o, got, ro)
		}
	}
}

func TestLabelFileDiscoveryLabels(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, body string
		fifo, ok   bool
	}{
		{"plain labels", "com.example.team=web\n", false, true},
		{"discovery label after a BOM", "\xEF\xBB\xBFingrest.http.upstreams.shop_app.port=80\n", false, false},
		{"labels after a BOM", "\xEF\xBB\xBFcom.example.team=web\n", false, true},
		{"discovery label", "com.example.team=web\ningrest.http.upstreams.shop_app.port=80\n", false, false},
		{"exported discovery label", "export ingrest.http.upstreams.shop_app.port=80\n", false, false},
		{"larger than the cap", "a=" + strings.Repeat("x", maxLabelFile) + "\n", false, false},
		{"fifo", "", true, false},
		{"unterminated quote", "a=1\nb=\"hunter2-secret\nc=3\n", false, false},
		{"bad name", "a=1\nhunter2@secret=1\n", false, false},
	} {
		d, code, file := loadPolicyProject(t, "services:\n  web:\n    image: nginx:1.29\n    label_file: conf/labels\n")
		labels := filepath.Join(code, "conf", "labels")
		var err error
		if c.fifo {
			err = syscall.Mkfifo(labels, 0o600)
		} else {
			err = os.WriteFile(labels, []byte(c.body), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		p, err := loadComposeAt(t.Context(), "shop", code, code, "compose.yml", nil, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		done := make(chan error, 1)
		go func() { done <- d.checkHostReach(p, code, code, file) }()
		select {
		case err = <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the check hangs", c.name)
		}
		if (err == nil) != c.ok {
			t.Fatalf("%s: %v, want accepted %v", c.name, err, c.ok)
		}
		if err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Fatalf("%s: the error repeats the file: %v", c.name, err)
		}
	}
}
