//go:build vm

package vm

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	forgejoURL      = "https://codeberg.org/forgejo/forgejo/releases/download/v17.0.1/forgejo-17.0.1-linux-amd64"
	forgejoSHA256   = "51a8cdf4a1252e79f4b3855d7a7891af6c6635105420768c460e2f0690385d6f"
	forgejoPassword = "vm-forgejo-password-1"
	forgejoLocal    = "http://127.0.0.1:3000"
	forgejoSSH      = "ssh://git@127.0.0.1:2222/vm/"
	forgejoApp      = `APP_NAME = Forgejo
RUN_USER = git
WORK_PATH = /opt/forgejo
RUN_MODE = prod

[server]
HTTP_ADDR = 127.0.0.1
HTTP_PORT = 3000
DOMAIN = git.test.lan
ROOT_URL = http://git.test.lan/
START_SSH_SERVER = true
SSH_LISTEN_HOST = 127.0.0.1
SSH_LISTEN_PORT = 2222
SSH_PORT = 2222
SSH_DOMAIN = 127.0.0.1

[database]
DB_TYPE = sqlite3
PATH = /opt/forgejo/data/forgejo.db

[security]
INSTALL_LOCK = true

[service]
DISABLE_REGISTRATION = true

[webhook]
ALLOWED_HOST_LIST = *
SKIP_TLS_VERIFY = true
DELIVER_TIMEOUT = 10

[cron.update_checker]
ENABLED = false

[log]
LEVEL = Warn
`
	forgejoUnit = `[Unit]
Description=Forgejo
After=network.target

[Service]
User=git
Group=git
WorkingDirectory=/opt/forgejo
Environment=USER=git HOME=/opt/forgejo GITEA_WORK_DIR=/opt/forgejo
ExecStart=/opt/forgejo/bin/forgejo web --config /opt/forgejo/etc/app.ini
Restart=always

[Install]
WantedBy=multi-user.target
`
)

func (h *Host) Forgejo(t *testing.T) string {
	t.Helper()
	if out, err := h.Try("cat /opt/forgejo/etc/vm-token"); err == nil {
		return strings.TrimSpace(out)
	}
	h.Run(t, `id git >/dev/null 2>&1 || useradd --system --home-dir /opt/forgejo --shell /bin/bash git
mkdir -p /opt/forgejo/bin /opt/forgejo/etc /opt/forgejo/data
install -m755 /root/cache/forgejo /opt/forgejo/bin/forgejo`)
	h.WriteFile(t, "/opt/forgejo/etc/app.ini", forgejoApp)
	h.WriteFile(t, "/etc/systemd/system/forgejo.service", forgejoUnit)
	h.Run(t, "chown -R git:git /opt/forgejo && systemctl daemon-reload && systemctl enable --now forgejo")
	end := time.Now().Add(time.Minute)
	for {
		if _, err := h.Try("curl -fsS -o /dev/null " + forgejoLocal + "/api/v1/version"); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("forgejo did not start")
		}
		time.Sleep(time.Second)
	}
	admin := "su -s /bin/sh git -c '/opt/forgejo/bin/forgejo --config /opt/forgejo/etc/app.ini admin user "
	h.Run(t, admin+"create --admin --username vm --password "+forgejoPassword+" --email vm@test.lan --must-change-password=false'")
	token := strings.TrimSpace(h.Run(t, admin+"generate-access-token --username vm --scopes all --raw'"))
	h.WriteFile(t, "/opt/forgejo/etc/vm-token", token)
	return token
}

func (h *Host) gitea(t *testing.T, token, method, path, body string) string {
	t.Helper()
	return h.Run(t, fmt.Sprintf(`curl -fsS -X %s -H 'Authorization: token %s' -H 'Content-Type: application/json' -d '%s' %s/api/v1%s`, method, token, body, forgejoLocal, path))
}

func (h *Host) NewRepo(t *testing.T, token, name string, files map[string]string) {
	t.Helper()
	h.gitea(t, token, "POST", "/user/repos", fmt.Sprintf(`{"name":%q,"default_branch":"main"}`, name))
	dir := "/root/repos/" + name
	h.Run(t, "mkdir -p "+dir+" && git -C "+dir+" init -q -b main && git -C "+dir+" remote add origin http://vm:"+forgejoPassword+"@127.0.0.1:3000/vm/"+name+".git")
	h.Commit(t, name, files, "first")
}

func (h *Host) Commit(t *testing.T, name string, files map[string]string, message string) {
	t.Helper()
	dir := "/root/repos/" + name
	for path, content := range files {
		h.WriteFile(t, dir+"/"+path, content)
	}
	h.Run(t, "git -C "+dir+" add -A && git -C "+dir+" -c user.name=vm -c user.email=vm@test.lan commit -q --allow-empty -m '"+message+"' && git -C "+dir+" push -q origin main")
}
