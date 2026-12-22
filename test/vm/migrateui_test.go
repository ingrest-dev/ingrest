//go:build vm

package vm

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMigrateUI(t *testing.T) {
	a := Ready(t)
	a.Install(t)
	a.Job(t, "POST", "/webserver/deploy", nil)
	b := secondHost(t)
	session := b.adminEnroll(t)
	b.Run(t, `sed -i 's/^dev:$/dev:\n  insecure_skip_2fa: true/' /opt/ingrest/etc/config.yaml && systemctl restart ingrest`)
	b.waitAPI(t, time.Minute)

	var certOut struct {
		Certificate struct {
			ID string `json:"id"`
		} `json:"certificate"`
	}
	a.API(t, "POST", "/certificates", map[string]any{"name": "mvcert", "source": "selfsigned", "spec": map[string]any{"domains": []string{"mvsite.test.lan"}}}, &certOut)
	cert := certOut.Certificate
	var siteOut struct {
		Site struct {
			ID string `json:"id"`
		} `json:"site"`
	}
	a.API(t, "POST", "/sites", map[string]any{
		"name": "mvsite", "type": "static",
		"spec": map[string]any{"domains": []string{"mvsite.test.lan"}, "root": "public", "tls": map[string]any{"certificate": cert.ID}},
	}, &siteOut)
	site := siteOut.Site
	if cert.ID == "" || site.ID == "" {
		t.Fatalf("certificate %q or site %q without an id", cert.ID, site.ID)
	}
	a.Run(t, "mkdir -p /srv/sites/mvsite/public && echo moved-site > /srv/sites/mvsite/public/index.html")

	pg := a.newPg(t, "mvpg", 0)
	a.API(t, "POST", "/postgres/"+pg.ID+"/roles", map[string]any{"name": "shop", "login": true}, nil)
	a.API(t, "POST", "/postgres/"+pg.ID+"/databases", map[string]any{"name": "shop", "owner": "shop"}, nil)
	pg.sql(t, "shop", "SET ROLE shop; CREATE TABLE orders (id int); INSERT INTO orders VALUES (1), (2);")

	var app struct {
		App struct {
			ID string `json:"id"`
		} `json:"app"`
		JobID string `json:"job_id"`
	}
	a.API(t, "POST", "/apps", map[string]any{
		"name": "mvapp", "deploy": true,
		"env": []map[string]any{{"key": "SECRET", "value": "moved-env", "scope": "runtime", "secret": true}},
		"spec": map[string]any{
			"source": map[string]any{"provider": "git", "auth": "none", "trigger": "webhook"},
			"build":  map[string]any{"builder": "image", "image": whoamiImage},
			"run": map[string]any{
				"port": 80, "domain": "mvapp.test.lan", "health_timeout": 60, "drain": 1,
				"volumes": []map[string]any{{"name": "data", "path": "/data"}},
			},
		},
	}, &app)
	if app.JobID != "" {
		a.WaitJob(t, app.JobID)
	}
	a.Run(t, "docker run --rm -v ingrest-app-mvapp-data:/d "+testImage+" sh -c 'echo moved-volume > /d/v.txt'")

	var storage, panelSet, dataSet struct {
		ID string `json:"id"`
	}
	a.API(t, "POST", "/backups/storages", map[string]any{"name": "mvlocal", "kind": "local", "path": "/srv/mv-repo"}, &storage)
	newSet := func(name string, sources []map[string]any, out any) {
		a.API(t, "POST", "/backups/sets", map[string]any{"name": name, "enabled": true, "spec": map[string]any{
			"sources": sources, "storages": []string{storage.ID}, "schedule": "",
			"keep":  map[string]int{"hourly": 0, "daily": 7, "weekly": 0, "monthly": 0, "yearly": 0},
			"check": false, "test_restore": false, "notify": false,
		}}, out)
	}
	newSet("mvpanel", []map[string]any{{"kind": "panel"}}, &panelSet)
	newSet("mvdata", []map[string]any{
		{"kind": "path", "path": "/srv/sites"},
		{"kind": "volume", "runtime": "docker", "volume": "ingrest-app-mvapp-data"},
		{"kind": "pg", "instance": pg.ID, "database": "shop"},
	}, &dataSet)
	a.Job(t, "POST", "/backups/sets/"+dataSet.ID+"/run", map[string]string{"kind": "backup"})
	a.Job(t, "POST", "/backups/sets/"+panelSet.ID+"/run", map[string]string{"kind": "backup"})
	var export struct {
		Text     string `json:"text"`
		Complete bool   `json:"complete"`
	}
	a.API(t, "GET", "/backups/exports/keys", nil, &export)
	if !export.Complete {
		t.Fatalf("keys export: %+v", export)
	}
	certA := a.Run(t, "openssl x509 -noout -fingerprint -sha256 -in /opt/ingrest/edge/certs/"+cert.ID+"/fullchain.pem")

	dir := t.TempDir()
	tarball := filepath.Join(dir, "repo.tar")
	a.Run(t, "tar -C /srv/mv-repo -cf /root/repo.tar .")
	a.Get(t, "/root/repo.tar", tarball)
	b.Put(t, tarball, "/root/repo.tar")
	b.Run(t, "mkdir -p /srv/mv-repo && tar -C /srv/mv-repo -xf /root/repo.tar")
	keys := filepath.Join(dir, "keys.txt")
	if err := os.WriteFile(keys, []byte(export.Text), 0o600); err != nil {
		t.Fatal(err)
	}

	playwright(t, session, []string{"MV_KEYS=" + keys, "MV_SITE=mvsite", "MV_APP=mvapp", "MV_PG=mvpg"},
		"--project=flows", "--grep", "mv-ui:")

	var sites struct {
		Items []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"items"`
	}
	b.API(t, "GET", "/sites", nil, &sites)
	found := false
	for _, s := range sites.Items {
		found = found || s.Name == "mvsite" && s.ID == site.ID
	}
	if !found {
		t.Fatalf("site mvsite with id %s not on B: %+v", site.ID, sites)
	}
	if got := b.Run(t, "curl -sk --resolve mvsite.test.lan:443:127.0.0.1 https://mvsite.test.lan/"); strings.TrimSpace(got) != "moved-site" {
		t.Fatalf("mvsite on B: %q", got)
	}
	certB := b.Run(t, "openssl x509 -noout -fingerprint -sha256 -in /opt/ingrest/edge/certs/"+cert.ID+"/fullchain.pem")
	if certA != certB {
		t.Fatalf("certificate changed: %s vs %s", certA, certB)
	}
	if got := strings.TrimSpace(b.Run(t, "docker exec ingrest-pg-mvpg psql -tA -U postgres -d shop -c 'SELECT count(*) FROM orders'")); got != "2" {
		t.Fatalf("orders on B: %q", got)
	}
	if got := strings.TrimSpace(b.Run(t, "docker run --rm -v ingrest-app-mvapp-data:/d "+testImage+" cat /d/v.txt")); got != "moved-volume" {
		t.Fatalf("app volume on B: %q", got)
	}
	end := time.Now().Add(5 * time.Minute)
	for {
		status, body, err := b.Request("GET", "/apps/"+app.App.ID, nil)
		if err == nil && status == http.StatusOK && strings.Contains(string(body), `"current":{`) {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("app mvapp did not deploy on B: %d %v %s", status, err, body)
		}
		time.Sleep(3 * time.Second)
	}
	if got := b.Run(t, "curl -s --resolve mvapp.test.lan:80:127.0.0.1 http://mvapp.test.lan/"); !strings.Contains(got, "Hostname") {
		t.Fatalf("mvapp on B: %q", got)
	}
}
