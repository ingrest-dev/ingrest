//go:build vm

package vm

import (
	"strings"
	"testing"
	"time"
)

func TestRestoreUI(t *testing.T) {
	h := Ready(t)
	h.Install(t)
	h.Job(t, "POST", "/webserver/deploy", nil)
	session := h.adminEnroll(t)
	h.Run(t, `sed -i 's/^dev:$/dev:\n  insecure_skip_2fa: true/' /opt/ingrest/etc/config.yaml && systemctl restart ingrest`)
	h.waitAPI(t, time.Minute)

	pg := h.newPg(t, "rsmain", 0)
	h.API(t, "POST", "/postgres/"+pg.ID+"/roles", map[string]any{"name": "shop", "login": true}, nil)
	h.API(t, "POST", "/postgres/"+pg.ID+"/databases", map[string]any{"name": "shop", "owner": "shop"}, nil)
	pg.sql(t, "shop", "SET ROLE shop; CREATE TABLE orders (id int); INSERT INTO orders VALUES (1), (2);")
	h.API(t, "POST", "/sites", map[string]any{
		"name": "rssite", "type": "static",
		"spec": map[string]any{"domains": []string{"rssite.test.lan"}, "root": "public"},
	}, nil)
	h.Run(t, `mkdir -p /srv/rs-data/sub /srv/sites/rssite/public
echo one > /srv/rs-data/a.txt
echo keep > /srv/rs-data/keep.txt
echo x > /srv/rs-data/sub/x.txt
echo site > /srv/sites/rssite/public/index.html
docker volume create rsvol >/dev/null
docker run --rm -v rsvol:/d `+testImage+` sh -c 'echo vol > /d/v.txt'
docker run -d --name rsbox -v rsvol:/d `+testImage+` sleep 1d >/dev/null`)

	var storage, set struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/backups/storages", map[string]any{"name": "rslocal", "kind": "local", "path": "/srv/rs-repo"}, &storage)
	h.API(t, "POST", "/backups/sets", map[string]any{"name": "rs", "enabled": true, "spec": map[string]any{
		"sources": []map[string]any{
			{"kind": "path", "path": "/srv/rs-data"},
			{"kind": "path", "path": "/srv/sites/rssite"},
			{"kind": "volume", "runtime": "docker", "volume": "rsvol"},
			{"kind": "pg", "instance": pg.ID, "database": "shop"},
		},
		"storages":     []string{storage.ID},
		"schedule":     "",
		"keep":         map[string]int{"hourly": 0, "daily": 7, "weekly": 0, "monthly": 0, "yearly": 0},
		"check":        false,
		"test_restore": false,
		"notify":       false,
	}}, &set)
	h.Job(t, "POST", "/backups/sets/"+set.ID+"/run", map[string]string{"kind": "backup"})
	pg.sql(t, "shop", "INSERT INTO orders VALUES (3);")
	time.Sleep(time.Second)
	h.Job(t, "POST", "/backups/sets/"+set.ID+"/run", map[string]string{"kind": "backup"})

	h.Run(t, `echo damaged > /srv/rs-data/a.txt
echo changed > /srv/rs-data/keep.txt
echo damaged > /srv/rs-data/sub/x.txt
echo extra > /srv/rs-data/sub/extra.txt
docker exec rsbox sh -c 'echo changed > /d/v.txt'`)
	pg.sql(t, "shop", "DELETE FROM orders;")

	playwright(t, session, []string{"RS_SET=rs", "RS_DATA=/srv/rs-data", "RS_PG=rsmain", "RS_SITE=rssite", "RS_VOL=rsvol"},
		"--project=flows", "--grep", "rs-ui:")

	if got := strings.TrimSpace(h.Run(t, "docker inspect -f '{{.State.Running}}' rsbox")); got != "true" {
		t.Fatalf("rsbox after the volume restore: %s", got)
	}
}
