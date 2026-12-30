//go:build vm

package vm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/agent"
	"github.com/ingrest-dev/ingrest/internal/geoip/mmdbtest"
	"github.com/ingrest-dev/ingrest/internal/store"
)

func buildAt(t *testing.T, commit string) string {
	t.Helper()
	dir := t.TempDir()
	run := func(where, name string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), name, args...)
		cmd.Dir = where
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
	}
	run("../..", "sh", "-c", "git archive "+commit+" | tar -x -C "+dir)
	run("../..", "cp", "-r", "web/dist/.", filepath.Join(dir, "web/dist"))
	binary := filepath.Join(dir, "ingrest-base")
	run(dir, "go", "build", "-o", binary, "./cmd/ingrest")
	return binary
}

func lastTag(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", "../..", "describe", "--tags", "--abbrev=0", "--match", "v[0-9]*"}, append(args, "HEAD^")...)...).Output()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && (strings.Contains(string(exit.Stderr), "No tags can describe") || strings.Contains(string(exit.Stderr), "No names found")) {
		t.Skipf("no earlier release to upgrade from: %s", strings.TrimSpace(string(exit.Stderr)))
	}
	if err != nil {
		t.Fatalf("git describe: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func lastStable(t *testing.T) string { return lastTag(t, "--exclude", "v*-*") }

var apiLevelLine = regexp.MustCompile(`(?m)^\s*APILevel\s*=\s*(\d+)`)

func lastReleaseBehind(t *testing.T) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "git", "-C", "../..", "tag", "--sort=-v:refname", "--merged", "HEAD^", "v[0-9]*").Output()
	if err != nil {
		t.Fatalf("git tag: %v", err)
	}
	for tag := range strings.FieldsSeq(string(out)) {
		src, err := exec.CommandContext(t.Context(), "git", "-C", "../..", "show", tag+":internal/agent/compat.go").Output()
		level := 0
		if err == nil {
			m := apiLevelLine.FindSubmatch(src)
			if m == nil {
				t.Fatalf("%s: no APILevel in internal/agent/compat.go", tag)
			}
			level, _ = strconv.Atoi(string(m[1]))
		}
		if level < agent.APILevel {
			return tag
		}
	}
	t.Skipf("no release below API level %d", agent.APILevel)
	return ""
}

func knowsOutsideNames(t *testing.T, commit string) bool {
	t.Helper()
	spec, err := exec.CommandContext(t.Context(), "git", "-C", "../..", "show", commit+":docs/openapi.json").Output()
	if err != nil {
		t.Fatalf("git show %s: %v", commit, err)
	}
	return bytes.Contains(spec, []byte(`"external_volumes"`))
}

func TestUpgrade(t *testing.T) {
	const site = "http://upgrade.test.lan/"
	commit := os.Getenv("VM_BASE_COMMIT")
	if commit == "" {
		commit = lastStable(t)
	}
	base := buildAt(t, commit)
	h := Ready(t)
	h.InstallBinary(t, base)
	h.Job(t, "POST", "/webserver/deploy", nil)
	var created struct {
		Site struct {
			ID string `json:"id"`
		} `json:"site"`
	}
	h.API(t, "POST", "/sites", map[string]any{
		"name": "upgrade",
		"type": "static",
		"spec": map[string]any{"domains": []string{"upgrade.test.lan"}, "root": "public"},
	}, &created)
	h.WriteFile(t, "/srv/sites/upgrade/public/index.html", "upgrade-ok\n")
	var paused struct {
		Site struct {
			ID string `json:"id"`
		} `json:"site"`
	}
	h.API(t, "POST", "/sites", map[string]any{
		"name": "paused",
		"type": "static",
		"spec": map[string]any{"domains": []string{"paused.test.lan"}, "root": "public", "maintenance": true},
	}, &paused)

	check := func() {
		t.Helper()
		res := h.Outside(t, site)
		if res.Status != http.StatusOK || !strings.Contains(res.Body, "upgrade-ok") {
			t.Fatalf("site: %d %q", res.Status, res.Body)
		}
		missing := h.Outside(t, site+"zz-missing")
		if missing.Status != http.StatusNotFound {
			t.Fatalf("missing page: %d", missing.Status)
		}
		stopped := h.Outside(t, "http://paused.test.lan/")
		if stopped.Status != http.StatusServiceUnavailable || stopped.Body == "" {
			t.Fatalf("maintenance page: %d %q", stopped.Status, stopped.Body)
		}
	}
	check()
	stub := h.Outside(t, site+"zz-missing").Body
	phpID, oldGen := h.upgradePHP(t)
	outside := h.outsideApp(t, knowsOutsideNames(t, commit))

	fw := h.upgradeFirewall(t)

	h.swapBinary(t, env(t, "VM_BINARY"))
	check()
	h.checkUpgradeFirewall(t, fw)

	want := "0"
	for _, v := range store.Migrations() {
		want += "," + strconv.FormatInt(v, 10)
	}
	if out := h.Run(t, "command -v sqlite3 >/dev/null || { apt-get update -q >/dev/null && DEBIAN_FRONTEND=noninteractive apt-get install -y -q sqlite3 >/dev/null; } && sqlite3 /opt/ingrest/data/ingrest.db 'SELECT group_concat(version_id ORDER BY version_id) FROM goose_db_version'"); strings.TrimSpace(out) != want {
		t.Fatalf("goose versions after the upgrade: %q, want %q", out, want)
	}

	h.afterUpgrade(t)
	check()
	h.checkUpgradePHP(t, phpID, oldGen)
	h.checkOutsideApp(t, outside)
	after := h.Outside(t, site+"zz-missing")
	if after.Body == "" || (stub != "" && !strings.Contains(after.Body, "404")) {
		t.Fatalf("stub page after the upgrade: %q", after.Body)
	}

	h.API(t, "PUT", "/shield/sites/"+created.Site.ID, map[string]string{"mode": "on"}, nil)
	check()
	h.Run(t, "ingrest doctor")
}

func (h *Host) firewallState(t *testing.T) string {
	t.Helper()
	var st struct {
		Config map[string]any `json:"config"`
		Active bool           `json:"active"`
	}
	h.API(t, "GET", "/firewall", nil, &st)
	raw, err := json.Marshal(st.Config)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Active {
		t.Fatalf("the firewall is not loaded: %s", raw)
	}
	return string(raw)
}

func (h *Host) upgradeFirewall(t *testing.T) string {
	t.Helper()
	h.Arm(t, 20*time.Minute)
	t.Cleanup(func() { _, _ = h.Try("ingrest firewall reset") })
	h.Run(t, "mkdir -p "+geoDir)
	h.installGeoDB(t, "country.mmdb", mmdbtest.Country(map[string]string{"198.18.0.0/24": "AQ"}))
	h.installGeoDB(t, "asn.mmdb", mmdbtest.ASN(map[string]mmdbtest.AS{"198.18.1.0/24": {Number: 64500, Org: "test"}}))
	h.restartPanel(t)
	cfg := firewallConfig(sourceRule("accept", 18200, "@asn:64500"))
	cfg["geo_block"] = []string{"AQ"}
	cfg["exceptions"] = []string{"198.18.0.7"}
	h.applyFirewall(t, cfg)
	return h.firewallState(t)
}

func (h *Host) checkUpgradeFirewall(t *testing.T, before string) {
	t.Helper()
	if after := h.firewallState(t); after != before {
		t.Fatalf("firewall settings changed in the upgrade:\n%s\n%s", before, after)
	}
	wantBlocked := func(country, asn bool) {
		t.Helper()
		out := h.Run(t, "nft list map inet ingrest intel4")
		if strings.Contains(out, "intel_geo_aq") != country || strings.Contains(out, "198.18.1.0/24 : goto intel_asn_64500") != asn {
			t.Fatalf("blocked country %v, blocked ASN %v expected:\n%s", country, asn, out)
		}
	}
	wantBlocked(true, false)
	var cfg map[string]any
	if err := json.Unmarshal([]byte(before), &cfg); err != nil {
		t.Fatal(err)
	}
	h.applyFirewall(t, cfg)
	if again := h.firewallState(t); again != before {
		t.Fatalf("the settings of the old version do not save back:\n%s\n%s", before, again)
	}
	cfg["asn_block"] = []uint32{64500}
	h.applyFirewall(t, cfg)
	wantBlocked(true, true)
	delete(cfg, "asn_block")
	h.applyFirewall(t, cfg)
	wantBlocked(true, false)
}

const (
	fpmImage       = "php:8.6.1-fpm-alpine@sha256:c4b07d9447585a52c9a8436ef86b416be68c9ba69cc6cfc174ad5a274be76499"
	upgradePHPHost = "upphp.test.lan"
	upgradePHPConf = "/opt/ingrest/edge/conf/current/http.d/upphp.conf"
	upgradeOwnPHP  = "\n    location = /api.php {\n        fastcgi_pass upphp_fpm;\n        fastcgi_keep_conn on;\n" +
		"        fastcgi_param SCRIPT_FILENAME /var/www/html/index.php;\n        fastcgi_param REQUEST_METHOD $request_method;\n    }\n"
)

func (h *Host) upgradePHP(t *testing.T) (string, bool) {
	t.Helper()
	h.WriteFile(t, "/srv/sites/upphp/public/index.php", "<?php echo \"php-ok\\n\";\n")
	h.WriteFile(t, "/srv/sites/upphp/public/uploads/shell.php", "<?php echo \"shell-ran\\n\";\n")
	h.Run(t, "docker rm -f up-fpm >/dev/null 2>&1; docker run -d --name up-fpm -p 127.0.0.1:19902:9000 -v /srv/sites/upphp/public:/var/www/html:ro "+fpmImage+" >/dev/null")
	t.Cleanup(func() { _, _ = h.Try("docker rm -f up-fpm") })
	var created struct {
		Site struct {
			ID string `json:"id"`
		} `json:"site"`
	}
	h.API(t, "POST", "/sites", map[string]any{
		"name": "upphp", "type": "static",
		"spec": map[string]any{
			"domains":   []string{upgradePHPHost},
			"root":      "public",
			"upstreams": []map[string]any{{"name": "fpm", "servers": []map[string]any{{"address": "127.0.0.1:19902"}}}},
			"locations": []map[string]any{{"path": `\.php$`, "match": "regex", "action": "fastcgi", "upstream": "fpm", "script_root": "/var/www/html"}},
		},
	}, &created)
	id := created.Site.ID
	h.API(t, "PUT", "/shield/sites/"+id, map[string]any{"mode": "off"}, nil)
	conf, updated, _ := h.siteConf(t, id)
	at := strings.LastIndex(conf, "}")
	h.API(t, "PUT", "/sites/"+id+"/conf", map[string]any{"conf": conf[:at] + upgradeOwnPHP + conf[at:], "base_updated_at": updated}, nil)
	h.waitBody(t, upgradePHPHost, "/index.php", "php-ok")
	h.waitBody(t, upgradePHPHost, "/api.php", "php-ok")
	if strings.TrimSpace(h.Run(t, "grep -c 'uploads?|images?' "+upgradePHPConf+" || true")) == "0" {
		h.waitBody(t, upgradePHPHost, "/uploads/shell.php", "shell-ran")
	}
	switch n := strings.TrimSpace(h.Run(t, "grep -c 'fastcgi_keep_conn on;' "+upgradePHPConf)); n {
	case "2":
		return id, true
	case "1":
		return id, false
	default:
		t.Fatalf("before the upgrade: %s keep_conn lines, want the own one and maybe a generated one\n%s", n, h.Run(t, "cat "+upgradePHPConf))
		return "", false
	}
}

func (h *Host) checkUpgradePHP(t *testing.T, id string, oldGen bool) {
	t.Helper()
	var config struct {
		Drift           []string `json:"drift"`
		GeneratorUpdate bool     `json:"generator_update"`
	}
	keepConn := func() string {
		return strings.TrimSpace(h.Run(t, "grep -c 'fastcgi_keep_conn on;' "+upgradePHPConf+" || true"))
	}
	h.API(t, "GET", "/sites/"+id+"/config", nil, &config)
	if config.GeneratorUpdate != oldGen || len(config.Drift) > 0 {
		t.Fatalf("after the upgrade: generator update %v drift %v, want update offered %v", config.GeneratorUpdate, config.Drift, oldGen)
	}
	h.checkUploadGuard(t, "after the upgrade")
	if oldGen {
		if n := keepConn(); n != "2" {
			t.Fatalf("the upgrade changed keep_conn lines before the generator update: %s\n%s", n, h.Run(t, "cat "+upgradePHPConf))
		}
		h.API(t, "POST", "/sites/"+id+"/generator-update", nil, nil)
	}
	end := time.Now().Add(time.Minute)
	for keepConn() != "1" {
		if time.Now().After(end) {
			t.Fatalf("after the generator update the generated keep_conn stays:\n%s", h.Run(t, "cat "+upgradePHPConf))
		}
		time.Sleep(time.Second)
	}
	if own := h.Run(t, "grep -A2 'location = /api.php' "+upgradePHPConf); !strings.Contains(own, "fastcgi_keep_conn on;") {
		t.Fatalf("own location lost keep_conn:\n%s", h.Run(t, "cat "+upgradePHPConf))
	}
	h.API(t, "GET", "/sites/"+id+"/config", nil, &config)
	if config.GeneratorUpdate || len(config.Drift) > 0 {
		t.Fatalf("after the generator update: pending %v drift %v", config.GeneratorUpdate, config.Drift)
	}
	h.waitBody(t, upgradePHPHost, "/api.php", "php-ok")
	h.checkUploadGuard(t, "after the generator update")

	var mu sync.Mutex
	var failed []string
	var slowest time.Duration
	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() {
			for range 40 {
				start := time.Now()
				status, body, err := rawGet(t.Context(), h.IP, upgradePHPHost, "/index.php")
				took := time.Since(start)
				mu.Lock()
				slowest = max(slowest, took)
				if err != nil || status != http.StatusOK || !strings.Contains(body, "php-ok") {
					failed = append(failed, fmt.Sprintf("%d %v", status, err))
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	t.Logf("PHP under 64 parallel clients: 2560 requests, %d failed, slowest %s", len(failed), slowest.Round(time.Millisecond))
	if len(failed) > 0 || slowest > 5*time.Second {
		t.Fatalf("PHP stalls after the upgrade: %d failed (%v), slowest %s", len(failed), failed[:min(len(failed), 5)], slowest)
	}
}

func (h *Host) checkUploadGuard(t *testing.T, step string) {
	t.Helper()
	if n := strings.TrimSpace(h.Run(t, "grep -c 'uploads?|images?' "+upgradePHPConf+" || true")); n != "1" {
		t.Fatalf("%s: %s upload guards, want one in the generated route\n%s", step, n, h.Run(t, "cat "+upgradePHPConf))
	}
	if own := h.Run(t, "sed -n '/location = \\/api.php/,/^    }/p' "+upgradePHPConf); !strings.Contains(own, "fastcgi_pass") || strings.Contains(own, "uploads?") {
		t.Fatalf("%s: own location got the upload guard:\n%s", step, own)
	}
	get := func() (int, string, error) {
		return rawGet(t.Context(), h.IP, upgradePHPHost, "/uploads/shell.php")
	}
	end := time.Now().Add(30 * time.Second)
	for {
		status, body, err := get()
		if err == nil && status == http.StatusNotFound {
			break
		}
		if ctxErr := t.Context().Err(); ctxErr != nil {
			t.Fatalf("%s: uploaded PHP check stopped: %v", step, ctxErr)
		}
		if time.Now().After(end) {
			t.Fatalf("%s: uploaded PHP after 30 s: %d %v %.200q", step, status, err, body)
		}
		time.Sleep(time.Second)
	}
	for range 5 {
		if status, body, err := get(); err != nil || status != http.StatusNotFound {
			t.Fatalf("%s: uploaded PHP after the guard answered 404: %d %v %.200q", step, status, err, body)
		}
	}
}
