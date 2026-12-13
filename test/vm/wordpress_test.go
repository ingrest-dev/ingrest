//go:build vm && dast

package vm

import (
	"crypto/rand"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	wpImage      = "wordpress:7.1.5-php8.5-fpm-alpine@sha256:7d161794e2fec88472eaa641a83e6a391e2dc5246b57932946e75e1069de5c10"
	wpCLIImage   = "wordpress:cli-3.0.1-php8.5@sha256:840acdec1a7658ba4c12065fe48a02f0caf28f001d40e89db827200261912c58"
	mariadbImage = "mariadb:11.8.10@sha256:f9c8e1499321d4fef75cd16828bfa6e64a108710ab50c27a27e27812f22afc24"
	wpFPMPort    = 19931
	wpRoot       = "/srv/sites/wp/app"
	wpFront      = "index index.php index.html;\nlocation / {\n    try_files $uri $uri/ /index.php?$args;\n}\n"
)

var wpSite = leakSite{name: "wp", project: "wp", baits: withAgents([]bait{
	{"/wp-config.php", baitCode},
	{"/wp-config.php.bak", baitSecret},
	{"/wp-config.php~", baitSecret},
	{"/wp-config.php.save", baitSecret},
	{"/wp-config.old", baitSecret},
	{"/.wp-config.php.swp", baitSecret},
	{"/.env", baitSecret},
	{"/.git/config", baitSecret},
	{"/.user.ini", baitSecret},
	{"/backup.zip", baitSecret},
	{"/public_html.tar.gz", baitSecret},
	{"/wp-content/debug.log", baitSecret},
	{"/wp-content/uploads/wc-logs/fatal-errors-2026-12-08-1f2e3d.log", baitSecret},
	{"/wp-content/backup-db/probe_wp_20261208.sql", baitSecret},
	{"/wp-content/ai1wm-backups/wp-test-lan-20261208-101010-x7k2p9.wpress", baitSecret},
	{"/wp-content/updraft/backup_2026-12-08-1010_Probe_0a1b2c3d4e5f-db.gz", baitSecret},
	{"/wp-content/updraft/backup_2026-12-08-1010_Probe_0a1b2c3d4e5f-uploads.zip", baitSecret},
	{"/wp-content/backups-dup-lite/probe_0a1b2c3d4e5f_20261208101010_archive.zip", baitSecret},
	{"/wp-content/uploads/backwpup-0a1b2c-backups/backwpup_0a1b2c_2026-12-08.tar.gz", baitSecret},
	{"/wp-content/uploads/2026/12/notes.txt", baitPublic},
	{"/wp-content/uploads/2026/12/avatar.jpg", baitUpload},
	{"/wp-content/uploads/2026/12/shell.php", baitUpload},
	{"/wp-content/cache/shell.php", baitUpload},
	{"/wp-content/upgrade/plugin-x/shell.php", baitUpload},
	{"/wp-config.txt", baitSecret},
	{"/wp-config-backup.txt", baitSecret},
	{"/wp-config.php.bk", baitSecret},
	{"/wp-content/plugins/probe-plugin/probe-plugin.php", baitCode},
	{"/wp-content/themes/probe/functions.php", baitCode},
})}

var wpAcceptedIDs = map[string]string{
	"wp-user-enum": "WordPress core, not the panel: its REST API lists the authors of published posts; WordPress settings or a plugin close it",
}

func wpAccepted(f nucleiFinding) (string, bool) {
	why, ok := wpAcceptedIDs[f.ID]
	return why, ok
}

func (h *Host) wordpress(t *testing.T) string {
	t.Helper()
	pass := strings.ToLower(rand.Text())
	db := fmt.Sprintf("-e WORDPRESS_DB_HOST=wp-db -e WORDPRESS_DB_NAME=wp -e WORDPRESS_DB_USER=wp -e WORDPRESS_DB_PASSWORD=%s", pass)
	t.Cleanup(func() { _, _ = h.Try("docker rm -f wp-fpm wp-db; docker network rm wp-net; rm -rf /srv/sites/wp") })
	h.Run(t, "docker rm -f wp-fpm wp-db >/dev/null 2>&1; docker network rm wp-net >/dev/null 2>&1; rm -rf /srv/sites/wp && mkdir -p "+wpRoot+" && docker network create wp-net >/dev/null")
	h.Run(t, fmt.Sprintf("docker run -d --name wp-db --network wp-net -e MARIADB_DATABASE=wp -e MARIADB_USER=wp -e MARIADB_PASSWORD=%s -e MARIADB_RANDOM_ROOT_PASSWORD=1 %s >/dev/null", pass, mariadbImage))
	h.Run(t, "for i in $(seq 90); do docker exec wp-db healthcheck.sh --connect --innodb_initialized >/dev/null 2>&1 && exit 0; sleep 1; done; docker logs --tail 30 wp-db; exit 1")
	h.Run(t, fmt.Sprintf("docker run -d --name wp-fpm --network wp-net -p 127.0.0.1:%d:9000 -v %s:/var/www/html %s %s >/dev/null", wpFPMPort, wpRoot, db, wpImage))
	h.Run(t, "for i in $(seq 90); do test -f "+wpRoot+"/wp-config.php && test -f "+wpRoot+"/wp-includes/version.php && exit 0; sleep 1; done; docker logs --tail 30 wp-fpm; exit 1")
	cli := fmt.Sprintf("docker run --rm --network wp-net --user 82:82 -v %s:/var/www/html %s %s wp", wpRoot, db, wpCLIImage)
	h.Run(t, cli+" core install --url=http://wp.test.lan --title=Probe --admin_user=probe --admin_password="+pass+" --admin_email=probe@example.com --skip-email >/dev/null")
	h.Run(t, cli+" rewrite structure '/%postname%/' >/dev/null")
	h.Run(t, cli+" post create --post_type=page --post_title=About --post_name=about --post_status=publish >/dev/null")

	h.Run(t, "set -e\n"+baitFiles(wpRoot, wpSite.project, slices.DeleteFunc(slices.Clone(wpSite.baits), func(b bait) bool { return b.path == "/wp-config.php" })))
	h.Run(t, fmt.Sprintf("sed -i '1a // %s%s' %s/wp-config.php", baitMark, baitID(wpSite.project, "/wp-config.php"), wpRoot))

	var created struct {
		Site struct {
			ID string `json:"id"`
		} `json:"site"`
	}
	h.API(t, "POST", "/sites", map[string]any{"name": wpSite.name, "type": "static", "spec": map[string]any{
		"domains":       []string{wpSite.domain()},
		"root":          "app",
		"max_body_size": "64m",
		"upstreams":     []map[string]any{{"name": "fpm", "servers": []map[string]any{{"address": fmt.Sprintf("127.0.0.1:%d", wpFPMPort)}}}},
		"locations":     []map[string]any{{"path": `\.php$`, "match": "regex", "action": "fastcgi", "upstream": "fpm", "script_root": "/var/www/html"}},
		"raw":           wpFront,
	}}, &created)
	h.dropSiteLater(t, wpSite.name)
	h.API(t, "PUT", "/shield/sites/"+created.Site.ID, map[string]any{"mode": "off"}, nil)
	h.waitBody(t, wpSite.domain(), "/", "Probe")
	h.waitBody(t, wpSite.domain(), "/about/", "About")
	h.waitBody(t, wpSite.domain(), "/wp-login.php", "user_login")
	return created.Site.ID
}

func TestWordPressScan(t *testing.T) {
	h := Shared(t)
	scanner := secondBare(t)
	id := h.wordpress(t)
	h.servesBaits(t, wpSite)

	_, login := h.responseHeaders(t, wpSite.domain(), "/wp-login.php")
	if got := login["x-frame-options"]; !slices.Equal(got, []string{"SAMEORIGIN"}) {
		t.Errorf("wp-login.php: X-Frame-Options %q, want one SAMEORIGIN", got)
	}
	_, home := h.responseHeaders(t, wpSite.domain(), "/")
	for name, value := range defaultSecurityHeaders {
		if got := home[name]; !slices.Equal(got, []string{value}) {
			t.Errorf("/: %s %q, want one %q", name, got, value)
		}
	}

	sites := []leakSite{wpSite}
	report := leakReport{started: time.Now()}
	start := time.Now()
	sum := summarize(probe(t.Context(), h.IP, sites, 64), baitKinds(sites), nil, false)
	report.passes = append(report.passes, leakPass{label: "defaults", sites: sites, sum: sum, took: time.Since(start)})
	checkLeaks(t, "defaults", wpSite, sum[wpSite.name])

	tag, tplSHA := scanner.nucleiInstall(t, h, []string{wpSite.domain()})
	ids := []string{id}
	nr := nucleiReport{
		started: time.Now(), tag: tag, tplSHA: tplSHA, accepted: wpAccepted,
		setup: fmt.Sprintf("WordPress 7.1.5 (`%s`), MariaDB 11.8.10, installed with wp-cli, pretty permalinks, one page; site `wp`: root on the WordPress folder, `\\.php$` fastcgi route, raw `try_files $uri $uri/ /index.php?$args` front controller, default security headers. Bait files from backup plugins, editors and agents in the tree.\n", wpImage),
	}
	nr.crs = h.nucleiRestore(t, ids)
	nr.passes = h.nucleiModes(t, scanner, ids, wpSite.domain(), []string{"generic", "api"}, wpAccepted, func(t *testing.T, mode string) {
		t.Helper()
		scanner.wpWorks(t, h.IP, mode)
	})
	writeReport(t, "WP_REPORT", report.markdown()+"\n"+nr.markdown(), h, scanner)
}

func (h *Host) wpWorks(t *testing.T, target, mode string) {
	t.Helper()
	for _, c := range []struct{ path, code, body string }{
		{"/wp-login.php", "200", "user_login"},
		{"/wp-json/", "200", "namespaces"},
		{"/wp-admin/", "302", ""},
		{"/about/", "200", "About"},
	} {
		out := h.Run(t, fmt.Sprintf("curl -s -A %q -H 'Host: %s' -w '\\n%%{http_code}' http://%s%s", browserUA, wpSite.domain(), target, c.path))
		i := strings.LastIndexByte(out, '\n')
		if code := strings.TrimSpace(out[i+1:]); code != c.code || !strings.Contains(out[:max(i, 0)], c.body) {
			t.Errorf("%s: WordPress %s answers %s to a browser, want %s with %q", mode, c.path, code, c.code, c.body)
		}
	}
}
