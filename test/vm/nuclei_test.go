//go:build vm && dast

package vm

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	nucleiVersion  = "3.11.1"
	nucleiURL      = "https://github.com/projectdiscovery/nuclei/releases/download/v" + nucleiVersion + "/nuclei_" + nucleiVersion + "_linux_amd64.zip"
	nucleiSHA256   = "ea63d4ae232808cd7c6bc00d0142428e231fab59dae01042246097d195835ab6"
	composerImage  = "composer:2.11.3@sha256:5b2137f112f939a92788ceb5e55f54859d9dbf467a44037cf7760bdda949f365"
	laravelVersion = "13.11.0"
	nucleiFPMPort  = 19901
	browserUA      = "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0"
	nucleiDir      = "/root/nu"
	frontRaw       = "index index.php index.html;\nlocation / {\n    try_files $uri $uri/ /index.php?$query_string;\n}\n"
)

type nucleiSite struct {
	name, root, raw string
	php, project    bool
}

func (s nucleiSite) domain() string { return s.name + ".test.lan" }

var nucleiSites = []nucleiSite{
	{name: "nu-root", root: "app", php: true, project: true},
	{name: "nu-public", root: "app/public", php: true},
	{name: "nu-front", root: "app/public", raw: frontRaw, php: true},
	{name: "nu-spa", root: "app", project: true},
}

var nucleiAccepted = map[string]string{}

const (
	nucleiTemplates  = "v10.5.4"
	nucleiTplSHA256  = "403b5f3f23386ff59f044f374206125f75d8f777af844c53af12e498a8dc88e2"
	nucleiAppHeaders = "depends on what the site loads, so a default would break sites: the site form has presets for Content-Security-Policy and Permissions-Policy, the others go in as own headers"
	nucleiDetect     = "detection only: the template names software or a service it recognized"
	nucleiWPCore     = "WordPress core, not the panel: "
)

var nucleiInfoWhy = map[string]string{
	"http-missing-security-headers:content-security-policy":           nucleiAppHeaders,
	"http-missing-security-headers:cross-origin-embedder-policy":      nucleiAppHeaders,
	"http-missing-security-headers:cross-origin-opener-policy":        nucleiAppHeaders,
	"http-missing-security-headers:cross-origin-resource-policy":      nucleiAppHeaders,
	"http-missing-security-headers:permissions-policy":                nucleiAppHeaders,
	"http-missing-security-headers:strict-transport-security":         "HSTS is an HTTPS option of each site and browsers ignore it over plain HTTP; the HTTPS pass turns it on and must not see this",
	"http-missing-security-headers:x-permitted-cross-domain-policies": "only Flash and old Acrobat read it; a site can still send it as its own header",
	"cookies-without-httponly":                                        "the Laravel app's own cookie: `XSRF-TOKEN` stays readable by script for Laravel's JavaScript clients; the web server passes an app's cookies unchanged",
	"cookies-without-secure":                                          "the Laravel app's own cookies (`XSRF-TOKEN`, `laravel-session`): Laravel marks them Secure only over HTTPS, and these test sites are plain HTTP",
	"missing-cookie-samesite-strict":                                  "the Laravel app's own cookies use Laravel's default SameSite=Lax",
	"tech-detect":                                                     nucleiDetect,
	"waf-detect":                                                      nucleiDetect,
	"php-detect":                                                      nucleiDetect,
	"s3-detect":                                                       nucleiDetect,
	"metatag-cms":                                                     nucleiDetect,
	"wordpress-detect":                                                nucleiDetect,
	"wordpress-passive-detection":                                     nucleiDetect,
	"wordpress-theme-detect":                                          nucleiDetect,
	"wordpress-akismet":                                               nucleiDetect,
	"wordpress-login":                                                 nucleiDetect,
	"robots-txt":                                                      "detection only: the app ships a robots.txt",
	"robots-txt-endpoint":                                             "detection only: the app ships a robots.txt",
	"wordpress-readme-file":                                           nucleiWPCore + "WordPress ships readme.html and license.txt; the `docs` group of the hidden list hides them, off by default",
	"wp-license-file":                                                 nucleiWPCore + "WordPress ships readme.html and license.txt; the `docs` group of the hidden list hides them, off by default",
	"wordpress-xmlrpc-detect":                                         nucleiWPCore + "its XML-RPC endpoint is on by default; WordPress settings or a plugin turn it off",
	"wordpress-xmlrpc-listmethods":                                    nucleiWPCore + "its XML-RPC endpoint is on by default; WordPress settings or a plugin turn it off",
	"wordpress-user-enum":                                             nucleiWPCore + "author archives and feeds name the authors of published posts",
	"wordpress-rdf-user-enum":                                         nucleiWPCore + "author archives and feeds name the authors of published posts",
	"missing-sri":                                                     "the script comes from the scanned site itself, which already serves the page; integrity hashes guard scripts from other hosts such as CDNs",
	"tls-version":                                                     "detection: the sites offer TLS 1.2 and 1.3 only, the default intermediate profile (modern is 1.3 only)",
	"ssl-issuer":                                                      "detection: the issuer of the test certificate",
	"ssl-dns-names":                                                   "detection: the names the test certificate covers",
	"wp-links-opml":                                                   nucleiWPCore + "wp-links-opml.php lists the site's links",
}

var nucleiInfoCheck = map[string]func(f nucleiFinding, v string) bool{
	"cookies-without-httponly": func(_ nucleiFinding, v string) bool { return v == "XSRF-TOKEN" },
	"cookies-without-secure":   func(_ nucleiFinding, v string) bool { return v == "XSRF-TOKEN" || v == "laravel-session" },
	"missing-cookie-samesite-strict": func(_ nucleiFinding, v string) bool {
		return strings.Contains(strings.ToLower(v), "samesite=lax")
	},
	"tls-version": func(_ nucleiFinding, v string) bool { return v == "tls12" || v == "tls13" },
	"ssl-issuer":  func(_ nucleiFinding, v string) bool { return v == "Ingrest self-signed" },
	"missing-sri": func(f nucleiFinding, v string) bool {
		host := strings.TrimPrefix(strings.TrimPrefix(f.Host, "http://"), "https://")
		host, _, _ = strings.Cut(host, "/")
		return slices.ContainsFunc([]string{"http://", "https://", "//"}, func(p string) bool { return strings.HasPrefix(v, p+host+"/") })
	},
}

func nucleiInfo(f nucleiFinding) (string, bool) {
	if check, ok := nucleiInfoCheck[f.ID]; ok && (len(f.Extracted) == 0 || slices.ContainsFunc(f.Extracted, func(v string) bool { return !check(f, v) })) {
		return "", false
	}
	if (f.Matcher == "strict-transport-security" || f.ID == "cookies-without-secure") && strings.HasPrefix(f.Host, "https://") {
		return "", false
	}
	if why, ok := nucleiInfoWhy[f.ID+":"+f.Matcher]; ok && f.Matcher != "" {
		return why, true
	}
	if why, ok := nucleiInfoWhy[f.ID]; ok && !strings.HasPrefix(f.ID, "http-missing-security-headers") {
		return why, true
	}
	return "", false
}

type nucleiFinding struct {
	ID        string   `json:"template-id"`
	Host      string   `json:"host"`
	Matched   string   `json:"matched-at"`
	Matcher   string   `json:"matcher-name"`
	Template  string   `json:"template-path"`
	Extracted []string `json:"extracted-results"`
	Info      struct {
		Name     string `json:"name"`
		Severity string `json:"severity"`
	} `json:"info"`
}

func (f nucleiFinding) key() string {
	if f.Matcher != "" {
		return f.ID + ":" + f.Matcher
	}
	return f.ID
}

func (f nucleiFinding) site() string {
	host := f.Host
	if _, rest, ok := strings.Cut(host, "://"); ok {
		host = rest
	}
	host, _, _ = strings.Cut(host, "/")
	return strings.TrimSuffix(host, ".test.lan")
}

type nucleiStats struct {
	Requests string `json:"requests"`
	Errors   string `json:"errors"`
	Duration string `json:"duration"`
}

type nucleiPass struct {
	mode     string
	ua       string
	stats    nucleiStats
	findings []nucleiFinding
	ban      string
	took     time.Duration
}

func TestNucleiScan(t *testing.T) {
	h := Shared(t)
	scanner := secondBare(t)
	var hosts []string
	for _, s := range nucleiSites {
		hosts = append(hosts, s.domain())
	}
	tag, tplSHA := scanner.nucleiInstall(t, h, hosts)
	ids := h.nucleiTargets(t)
	framework := regexp.MustCompile(`"version": "v?([^"]+)"`).FindStringSubmatch(h.Run(t, `sed -n '/"name": "laravel\/framework"/{n;p;q}' /srv/nu/laravel/composer.lock`))
	if len(framework) < 2 {
		t.Fatal("no laravel/framework in composer.lock")
	}
	report := nucleiReport{started: time.Now(), tag: tag, tplSHA: tplSHA, setup: nucleiSetup(framework[1]), accepted: nucleiLaravelAccepted}
	report.crs = h.nucleiRestore(t, ids)
	report.passes = h.nucleiModes(t, scanner, ids, "nu-front.test.lan", []string{"generic", "wordpress-probes", "api"}, nucleiLaravelAccepted, nil)
	report.passes = append(report.passes, h.nucleiHTTPS(t, scanner, ids, hosts))
	writeReport(t, "NUCLEI_REPORT", report.markdown(), h, scanner)
}

func nucleiLaravelAccepted(f nucleiFinding) (string, bool) {
	if f.ID == "self-signed-ssl" {
		return "the HTTPS pass uses a self-signed certificate on purpose: the test domains have no public DNS, so ACME cannot issue one; for public names the panel issues ACME certificates", true
	}
	why, ok := nucleiAccepted[f.ID]
	return why, ok && nucleiProject(f.site())
}

func (s *Host) nucleiInstall(t *testing.T, target *Host, hosts []string) (string, string) {
	t.Helper()
	tag := os.Getenv("NUCLEI_TEMPLATES")
	if tag == "" {
		tag = nucleiTemplates
	}
	if !strings.HasPrefix(tag, "v") {
		t.Fatalf("templates tag %q", tag)
	}
	s.Run(t, "apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq unzip >/dev/null")
	s.Run(t, fmt.Sprintf("rm -rf %[1]s && mkdir -p %[1]s/tpl && cd %[1]s && curl -fsSL -o nuclei.zip %[2]s && echo '%[3]s  nuclei.zip' | sha256sum -c - >/dev/null && unzip -q nuclei.zip nuclei",
		nucleiDir, nucleiURL, nucleiSHA256))
	tplSHA := strings.Fields(s.Run(t, fmt.Sprintf("cd %[1]s && curl -fsSL -o tpl.tar.gz https://github.com/projectdiscovery/nuclei-templates/archive/refs/tags/%[2]s.tar.gz && sha256sum tpl.tar.gz", nucleiDir, tag)))[0]
	if tag == nucleiTemplates && tplSHA != nucleiTplSHA256 {
		t.Fatalf("templates %s: sha256 %s, want %s", tag, tplSHA, nucleiTplSHA256)
	}
	s.Run(t, fmt.Sprintf("cd %s && tar -C tpl --strip-components=1 -xzf tpl.tar.gz", nucleiDir))
	s.Run(t, fmt.Sprintf("echo '%s %s' >> /etc/hosts", target.IP, strings.Join(hosts, " ")))
	var targets strings.Builder
	for _, h := range hosts {
		fmt.Fprintf(&targets, "http://%s\n", h)
	}
	s.WriteFile(t, nucleiDir+"/targets.txt", targets.String())
	s.WriteFile(t, nucleiDir+"/targets-https.txt", strings.ReplaceAll(targets.String(), "http://", "https://"))
	return tag, tplSHA
}

func (h *Host) nucleiHTTPS(t *testing.T, scanner *Host, ids, hosts []string) nucleiPass {
	t.Helper()
	for _, id := range ids {
		h.API(t, "PUT", "/shield/waf/sites/"+id, map[string]any{"exclusions": []any{}}, nil)
	}
	var created struct {
		Certificate struct {
			ID string `json:"id"`
		} `json:"certificate"`
	}
	h.API(t, "POST", "/certificates", map[string]any{"name": "nu-tls", "source": "selfsigned", "spec": map[string]any{"domains": hosts}}, &created)
	for _, id := range ids {
		var site map[string]any
		h.API(t, "GET", "/sites/"+id, nil, &site)
		spec := site["spec"].(map[string]any)
		spec["tls"] = map[string]any{"certificate": created.Certificate.ID, "hsts": true}
		h.API(t, "PUT", "/sites/"+id, map[string]any{"name": site["name"], "type": site["type"], "enabled": true, "spec": spec}, nil)
	}
	scanner.Run(t, "for i in $(seq 90); do curl -sfk -o /dev/null https://nu-front.test.lan/up && exit 0; sleep 1; done; curl -sSk -o /dev/null https://nu-front.test.lan/up")
	start := h.clock(t)
	p := scanner.nuclei(t, "HTTPS, HSTS on, Shield off", "", "targets-https.txt", "tpl/http", "tpl/ssl")
	p.took = h.clock(t).Sub(start)
	h.shieldIdle(t)
	p.ban = h.banDelay(t, scanner.IP, start)
	h.unban(t, scanner.IP)
	nucleiCheck(t, p, nucleiLaravelAccepted)
	return p
}

func (h *Host) nucleiModes(t *testing.T, scanner *Host, ids []string, wafHost string, presets []string, accepted func(nucleiFinding) (string, bool), alive func(t *testing.T, mode string)) []nucleiPass {
	t.Helper()
	var passes []nucleiPass
	t.Cleanup(func() { h.unban(t, scanner.IP) })
	autoban := func(on bool) {
		t.Helper()
		h.API(t, "PUT", "/shield/autoban", map[string]any{"enabled": on, "ban_ttl": 3600, "window": 600, "blocks": 10, "limited": 30, "errors": 100, "escalate": false}, nil)
	}
	autoban(false)
	h.unban(t, scanner.IP)

	pass := func(mode, ua string) {
		t.Helper()
		start := h.clock(t)
		p := scanner.nuclei(t, mode, ua, "targets.txt", "tpl/http")
		p.took = h.clock(t).Sub(start)
		h.shieldIdle(t)
		p.ban = h.banDelay(t, scanner.IP, start)
		h.unban(t, scanner.IP)
		passes = append(passes, p)
		nucleiCheck(t, p, accepted)
		if alive != nil {
			alive(t, mode)
		}
	}

	pass("Shield off", "")

	for _, key := range presets {
		h.API(t, "PUT", "/shield/presets/"+key, map[string]any{"enabled": true, "sites": ids}, nil)
	}
	autoban(true)
	for _, id := range ids {
		h.API(t, "PUT", "/shield/sites/"+id, map[string]any{"mode": "on"}, nil)
	}
	time.Sleep(5 * time.Second)
	pass("Shield presets, browser UA", browserUA)
	if p := passes[len(passes)-1]; p.ban == "" {
		t.Errorf("Shield presets: the scanner %s was never banned", scanner.IP)
	}
	autoban(false)

	for _, key := range presets {
		h.API(t, "PUT", "/shield/presets/"+key, map[string]any{"enabled": false}, nil)
	}
	for _, id := range ids {
		h.API(t, "PUT", "/shield/sites/"+id, map[string]any{"mode": "off"}, nil)
	}
	h.wafOn(t, ids, wafHost)
	pass("WAF block, browser UA", browserUA)
	return passes
}

func nucleiCheck(t *testing.T, p nucleiPass, accepted func(nucleiFinding) (string, bool)) {
	t.Helper()
	mode := p.mode
	t.Logf("%s: %s requests, %s errors, %d findings, ban %s", mode, p.stats.Requests, p.stats.Errors, len(p.findings), cmp.Or(p.ban, "none"))
	var bare []string
	for _, f := range p.findings {
		if f.Info.Severity == "info" {
			if _, ok := nucleiInfo(f); !ok && !slices.Contains(bare, f.key()) {
				bare = append(bare, f.key())
				t.Logf("%s: %s at %s extracted %q", mode, f.key(), f.Matched, f.Extracted)
			}
			continue
		}
		if why, ok := accepted(f); ok {
			t.Logf("%s: not a finding, %s on %s (%s): %s", mode, f.ID, f.Matched, f.Info.Severity, why)
			continue
		}
		t.Errorf("%s: %s %s (%s) at %s", mode, f.Info.Severity, f.ID, f.Info.Name, f.Matched)
	}
	if len(bare) > 0 {
		t.Errorf("%s: info findings with no reason why they are not findings: %s", mode, strings.Join(bare, " "))
	}
}

func nucleiProject(site string) bool {
	i := slices.IndexFunc(nucleiSites, func(s nucleiSite) bool { return s.name == site })
	return i >= 0 && nucleiSites[i].project
}

func (h *Host) nucleiTargets(t *testing.T) []string {
	t.Helper()
	h.Run(t, fmt.Sprintf("rm -rf /srv/nu && mkdir -p /srv/nu && docker run --rm -e COMPOSER_POLICY_ADVISORIES_BLOCK=0 -v /srv/nu:/work -w /work %s create-project --no-interaction --no-progress laravel/laravel laravel %s >/dev/null 2>&1", composerImage, laravelVersion))
	h.Run(t, "cd /srv/nu/laravel && sed -i 's/^APP_DEBUG=.*/APP_DEBUG=true/; s/^APP_ENV=.*/APP_ENV=local/' .env && chmod -R a+rwX storage bootstrap/cache database")
	t.Cleanup(func() { _, _ = h.Try("docker rm -f nu-fpm; rm -rf /srv/nu") })
	var mounts []string
	for _, s := range nucleiSites {
		dir := "/srv/sites/" + s.name
		if s.php {
			h.Run(t, fmt.Sprintf("rm -rf %[1]s && mkdir -p %[1]s && cp -a /srv/nu/laravel %[1]s/app", dir))
			mounts = append(mounts, fmt.Sprintf("-v %[1]s:%[1]s", dir))
		} else {
			h.Run(t, baitScript(dir+"/app", "spa", spaBaits))
		}
	}
	h.Run(t, fmt.Sprintf("docker rm -f nu-fpm >/dev/null 2>&1; docker run -d --name nu-fpm -p 127.0.0.1:%d:9000 %s %s >/dev/null", nucleiFPMPort, strings.Join(mounts, " "), fpmImage))

	var ids []string
	for _, s := range nucleiSites {
		spec := map[string]any{"domains": []string{s.domain()}, "root": s.root}
		if s.raw != "" {
			spec["raw"] = s.raw
		}
		if s.php {
			spec["upstreams"] = []map[string]any{{"name": "fpm", "servers": []map[string]any{{"address": fmt.Sprintf("127.0.0.1:%d", nucleiFPMPort)}}}}
			spec["locations"] = []map[string]any{{"path": `\.php$`, "match": "regex", "action": "fastcgi", "upstream": "fpm", "script_root": "/srv/sites/" + s.name + "/" + s.root}}
		}
		var created struct {
			Site struct {
				ID string `json:"id"`
			} `json:"site"`
		}
		h.API(t, "POST", "/sites", map[string]any{"name": s.name, "type": "static", "spec": spec}, &created)
		h.dropSiteLater(t, s.name)
		h.API(t, "PUT", "/shield/sites/"+created.Site.ID, map[string]any{"mode": "off"}, nil)
		ids = append(ids, created.Site.ID)
	}
	h.waitBody(t, "nu-front.test.lan", "/up", "Laravel")
	h.waitBody(t, "nu-root.test.lan", "/public/index.php", "Laravel")
	return ids
}

type presetRule struct {
	Managed string   `json:"managed"`
	Sites   []string `json:"sites"`
}

func (h *Host) nucleiRestore(t *testing.T, ids []string) string {
	t.Helper()
	var autoban map[string]any
	h.API(t, "GET", "/shield/autoban", nil, &autoban)
	var web struct {
		Settings struct {
			Runtime string   `json:"runtime"`
			Modules []string `json:"modules"`
		} `json:"settings"`
	}
	h.API(t, "GET", "/webserver", nil, &web)
	var shield struct {
		Presets []struct {
			Key     string `json:"key"`
			Enabled bool   `json:"enabled"`
		} `json:"presets"`
		Rules []presetRule `json:"rules"`
		WAF   struct {
			CRS struct {
				Version string `json:"version"`
			} `json:"crs"`
		} `json:"waf"`
	}
	h.API(t, "GET", "/shield", nil, &shield)
	t.Cleanup(func() {
		for _, id := range ids {
			h.API(t, "PUT", "/shield/waf/sites/"+id, map[string]any{"exclusions": []any{}}, nil)
		}
		h.API(t, "PUT", "/shield/autoban", autoban, nil)
		h.API(t, "PUT", "/webserver/settings", web.Settings, nil)
		for _, p := range shield.Presets {
			body := map[string]any{"enabled": p.Enabled}
			if p.Enabled {
				i := slices.IndexFunc(shield.Rules, func(r presetRule) bool { return strings.HasPrefix(r.Managed, p.Key+"/") })
				if i < 0 || len(shield.Rules[i].Sites) == 0 {
					body["all"] = true
				} else {
					body["sites"] = shield.Rules[i].Sites
				}
			}
			h.API(t, "PUT", "/shield/presets/"+p.Key, body, nil)
		}
	})
	return shield.WAF.CRS.Version
}

func (h *Host) wafOn(t *testing.T, ids []string, host string) {
	t.Helper()
	var web struct {
		Settings struct {
			Runtime string   `json:"runtime"`
			Modules []string `json:"modules"`
		} `json:"settings"`
	}
	h.API(t, "GET", "/webserver", nil, &web)
	if !slices.Contains(web.Settings.Modules, "modsecurity") {
		h.API(t, "PUT", "/webserver/settings", map[string]any{"runtime": web.Settings.Runtime, "modules": append(slices.Clone(web.Settings.Modules), "modsecurity")}, nil)
	}
	for _, id := range ids {
		h.API(t, "PUT", "/shield/waf/sites/"+id, map[string]any{"profile": map[string]any{"mode": "block", "paranoia": 1, "inbound": 5, "outbound": 4}, "exclusions": []any{}}, nil)
	}
	h.waitStatus(t, host, "/?q=%3Cscript%3Ealert(1)%3C%2Fscript%3E", 403)
}

func (h *Host) waitStatus(t *testing.T, host, target string, want int) {
	t.Helper()
	end := time.Now().Add(90 * time.Second)
	for {
		status, _, err := rawGet(t.Context(), h.IP, host, target)
		if err == nil && status == want {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%s%s: %d %v, want %d", host, target, status, err, want)
		}
		time.Sleep(time.Second)
	}
}

type blockEntry struct {
	ID      string    `json:"id"`
	CIDR    string    `json:"cidr"`
	Comment string    `json:"comment"`
	Created time.Time `json:"created_at"`
}

func (h *Host) blockEntries(t *testing.T, ip string) []blockEntry {
	t.Helper()
	var list struct {
		Items []blockEntry `json:"items"`
	}
	h.API(t, "GET", "/firewall/sets/blocklist/entries", nil, &list)
	return slices.DeleteFunc(list.Items, func(e blockEntry) bool { return strings.TrimSuffix(e.CIDR, "/32") != ip })
}

func (h *Host) banDelay(t *testing.T, ip string, start time.Time) string {
	t.Helper()
	entries := slices.DeleteFunc(h.blockEntries(t, ip), func(e blockEntry) bool { return e.Created.Before(start.Truncate(time.Second)) })
	if len(entries) == 0 {
		return ""
	}
	first := slices.MinFunc(entries, func(a, b blockEntry) int { return a.Created.Compare(b.Created) })
	return fmt.Sprintf("after %s (%s)", max(first.Created.Sub(start), 0).Round(time.Second), first.Comment)
}

func (h *Host) shieldIdle(t *testing.T) {
	t.Helper()
	read := func() int64 {
		var o struct {
			Totals struct {
				Requests int64 `json:"requests"`
			} `json:"totals"`
		}
		h.API(t, "GET", "/shield/overview", nil, &o)
		return o.Totals.Requests
	}
	end := time.Now().Add(2 * time.Minute)
	for last := read(); ; {
		time.Sleep(3 * time.Second)
		n := read()
		if n == last {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("Shield still reads the access log: %d requests", n)
		}
		last = n
	}
}

func (h *Host) clock(t *testing.T) time.Time {
	t.Helper()
	ns, err := strconv.ParseInt(strings.TrimSpace(h.Run(t, "date +%s%N")), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return time.Unix(0, ns)
}

func (h *Host) unban(t *testing.T, ip string) {
	t.Helper()
	for _, e := range h.blockEntries(t, ip) {
		h.API(t, "DELETE", "/firewall/sets/blocklist/entries/"+e.ID, nil, nil)
	}
}

func (h *Host) nuclei(t *testing.T, mode, ua, targets string, tpls ...string) nucleiPass {
	t.Helper()
	name := strings.NewReplacer(" ", "-", ",", "").Replace(strings.ToLower(mode))
	exclude := []string{"fuzzing", "osint", "credential-stuffing", "token-spray"}
	for i, d := range exclude {
		exclude[i] = "tpl/http/" + d
	}
	args := []string{
		"-duc", "-ni", "-nc", "-silent", "-l", targets, "-t", strings.Join(tpls, ","), "-ud", nucleiDir + "/tpl",
		"-etags", "dos,fuzz,intrusive", "-exclude-templates", strings.Join(exclude, ","),
		"-rl", "400", "-c", "50", "-bs", "50", "-timeout", "5", "-retries", "0", "-or", "-ot",
		"-jsonl", "-o", name + ".jsonl", "-stats", "-sj", "-si", "600",
	}
	if ua != "" {
		args = append(args, "-H", "'User-Agent: "+ua+"'")
	}
	h.Run(t, fmt.Sprintf("cd %s && DISABLE_NUCLEI_TEMPLATES_PUBLIC_DOWNLOAD=true ./nuclei %s >/dev/null 2>%s.err", nucleiDir, strings.Join(args, " "), name))
	p := nucleiPass{mode: mode, ua: cmp.Or(ua, "nuclei default")}
	lines := strings.Split(strings.TrimSpace(h.Run(t, fmt.Sprintf("cd %s && tail -n 1 %s.err", nucleiDir, name))), "\n")
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &p.stats); err != nil {
		t.Fatalf("%s: stats %v: %q", mode, err, lines)
	}
	sc := bufio.NewScanner(strings.NewReader(h.Run(t, fmt.Sprintf("cat %s/%s.jsonl 2>/dev/null || true", nucleiDir, name))))
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var f nucleiFinding
		if err := json.Unmarshal(sc.Bytes(), &f); err != nil {
			t.Fatalf("%s: finding %v: %.300s", mode, err, sc.Text())
		}
		p.findings = append(p.findings, f)
	}
	return p
}

type nucleiReport struct {
	started     time.Time
	tag, tplSHA string
	crs         string
	setup       string
	accepted    func(nucleiFinding) (string, bool)
	passes      []nucleiPass
}

func nucleiSetup(framework string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "laravel/laravel %s with laravel/framework %s and `APP_DEBUG=true` on `%s`.\n\n", laravelVersion, framework, fpmImage)
	b.WriteString("| Site | Root | Setup |\n|---|---|---|\n")
	for _, s := range nucleiSites {
		setup := "Laravel, `\\.php$` fastcgi route"
		switch {
		case !s.php:
			setup = "SPA project tree with secrets and agent files"
		case s.raw != "":
			setup += ", raw `try_files` front controller"
		}
		if s.project {
			setup += " (web root on the project folder)"
		}
		fmt.Fprintf(&b, "| %s | `%s` | %s |\n", s.name, s.root, setup)
	}
	return b.String()
}

func (r nucleiReport) markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "## nuclei scan\n\nStarted %s. nuclei v%s (sha256 `%s`), templates %s (tarball sha256 `%s`), all `http/` templates except\n",
		r.started.UTC().Format(time.RFC3339), nucleiVersion, nucleiSHA256, r.tag, r.tplSHA)
	fmt.Fprintf(&b, "fuzzing, osint, credential-stuffing, token-spray and tags dos, fuzz, intrusive; 400 rps, no interactsh. CRS %s.\n", cmp.Or(r.crs, "?"))
	if slices.ContainsFunc(r.passes, func(p nucleiPass) bool { return strings.HasPrefix(p.mode, "HTTPS") }) {
		b.WriteString("The HTTPS pass adds the `ssl/` templates; its certificate is self-signed, as the test domains have no public DNS for ACME.\n")
	}
	b.WriteString("Pass/fail: any finding, info included, without a written reason why it is not one.\n\n")
	b.WriteString(r.setup)
	b.WriteString("\n| Mode | User-Agent | Requests | Errors | Took | Ban | Above info | Open |\n|---|---|---:|---:|---:|---|---:|---:|\n")
	for _, p := range r.passes {
		above, open := 0, 0
		for _, f := range p.findings {
			_, explained := nucleiInfo(f)
			if f.Info.Severity != "info" {
				above++
				_, explained = r.accepted(f)
			}
			if !explained {
				open++
			}
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s | %d | %d |\n", p.mode, p.ua, p.stats.Requests, p.stats.Errors, p.took.Round(time.Second), cmp.Or(p.ban, "none"), above, open)
	}
	for _, p := range r.passes {
		fmt.Fprintf(&b, "\n### %s\n\n", p.mode)
		info := map[string]map[string]map[string]bool{}
		for _, f := range p.findings {
			if f.Info.Severity != "info" {
				note := " (no reason written)"
				if why, ok := r.accepted(f); ok {
					note = " (not a finding: " + why + ")"
				}
				fmt.Fprintf(&b, "- %s `%s` %s at `%s`%s\n", f.Info.Severity, f.ID, f.Info.Name, f.Matched, note)
				continue
			}
			why, ok := nucleiInfo(f)
			if !ok {
				why = "no reason written"
			}
			if info[why] == nil {
				info[why] = map[string]map[string]bool{}
			}
			if info[why][f.key()] == nil {
				info[why][f.key()] = map[string]bool{}
			}
			info[why][f.key()][f.site()] = true
		}
		for _, why := range slices.Sorted(maps.Keys(info)) {
			fmt.Fprintf(&b, "- info, not findings (%s):", why)
			for _, k := range slices.Sorted(maps.Keys(info[why])) {
				fmt.Fprintf(&b, " `%s` (%s);", k, strings.Join(slices.Sorted(maps.Keys(info[why][k])), ", "))
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}
