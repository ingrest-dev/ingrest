//go:build vm && dast

package vm

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/danielgtaylor/huma/v2"
	"github.com/ingrest-dev/ingrest/internal/auth/authtest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pquerna/otp/totp"
)

const (
	zapPort    = 18089
	zapImage   = "zaproxy/zap-stable:2.17.1@sha256:d0fa70b1d435b883ed66ab97f8b50a5406dc75e9fbaeef80a8884293c8f9437c"
	zapDir     = "/root/zap"
	zapMinutes = 20
	zapHook    = `def zap_pre_shutdown(zap):
    for s in zap.ascan.scans:
        print('ZAPSCAN %s %s %s' % (s['progress'], s['reqCount'], s['state']))
    n = int(zap.core.number_of_messages())
    with open('/zap/wrk/msgs.tsv', 'w') as f:
        for start in range(1, n + 1, 500):
            for m in zap.core.messages(start=start, count=500):
                req = m['requestHeader'].split('\r\n', 1)[0].split(' ')
                res = m['responseHeader'].split('\r\n', 1)[0].split(' ')
                body = m['responseBody'][:160].replace('\t', ' ').replace('\n', ' ').replace('\r', ' ')
                sent = m['requestBody'][:200].replace('\t', ' ').replace('\n', ' ').replace('\r', ' ')
                f.write('%s\t%s\t%s\t%s\t%s\n' % (req[0], req[1] if len(req) > 1 else '', res[1] if len(res) > 1 else '0', body, sent))
`
)

type zapAccept struct {
	plugin   string
	name     string
	path     *regexp.Regexp
	evidence *regexp.Regexp
	why      string
}

var (
	zapAnyPath   = regexp.MustCompile(`^/`)
	zapAPI       = regexp.MustCompile(`^/api/v1(/|$)`)
	zapWS        = regexp.MustCompile(`^/api/v1/ws$`)
	zapRoot      = regexp.MustCompile(`^/?$`)
	zapPrivate   = "the panel shows its own server's interfaces, containers and networks to the signed-in administrator"
	zapNeedsCode = "every probe was refused: it needs a current one-time code from the admin's authenticator app, which the scanner does not hold"
	zapNeedsKey  = "every probe was refused: it needs a signature from the admin's passkey for a challenge the panel issued, which the scanner cannot make"
	zapNeverWhy  = map[string]string{
		"login":                     "every probe was refused: ZAP sends its own guesses, not the admin password",
		"loginTOTP":                 zapNeedsCode,
		"loginRecovery":             "every probe was refused: it needs a login challenge from a correct password and one of the admin's recovery codes",
		"sudoTOTP":                  zapNeedsCode,
		"finishPasskeyLogin":        zapNeedsKey,
		"finishPasskeyRegistration": zapNeedsKey,
		"finishPasskeySudo":         zapNeedsKey,
	}
	zapAccepted = []zapAccept{
		{plugin: "10096", name: "Timestamp Disclosure - Unix", path: zapAPI, why: "metrics, jobs and logs carry Unix times by design; only signed-in callers get them"},
		{plugin: "2", name: "Private IP Disclosure", path: zapAPI, why: zapPrivate},
		{plugin: "2", name: "Private IP Disclosure", path: regexp.MustCompile(`^/assets/[^/]+\.js$`), evidence: regexp.MustCompile(`^172\.30\.0\.0$`), why: "the Docker networks form shows 172.30.0.0/16 as an example subnet"},
		{plugin: "2", name: "Private IP Disclosure", path: regexp.MustCompile(`^/assets/fw-[^/]+\.js$`), evidence: regexp.MustCompile(`^10\.0\.0\.0$`), why: "the outbound firewall's \"private networks\" preset lists the private ranges it blocks, 10.0.0.0/8 first"},
		{plugin: "10062", name: "PII Disclosure", path: regexp.MustCompile(`^/api/v1/(networks|containers|images|volumes)(/|$)`), evidence: regexp.MustCompile(`^[0-9]+$`), why: "the digits are a run inside a 64-character hex Docker id (here the fixture network `znet`, id `c29bd74133ed2dea9ec9d565381536590a31…`), not a card number"},
		{plugin: "110006", name: "Private IP Disclosure via WebSocket", path: zapWS, why: "the realtime channel of a signed-in session carries the same container, process and network data as the API: " + zapPrivate},
		{plugin: "40018", name: "SQL Injection", path: regexp.MustCompile(`^/api/v1/upstreams/check$`), why: "the check reads no database: it dials each address and reports `latency_ms`, left out under 1 ms, so two answers differ by timing alone"},
		{plugin: "6", name: "Path Traversal", path: regexp.MustCompile(`^/api/v1/upstreams/check$`), why: "ZAP sent the URL's last segment `check` as the upstream `name` and got 200, while its 38-character probe name was refused by the 30-character limit on upstream names (422); the reply carries the name and the dial result, no file"},
		{plugin: "6", name: "Path Traversal", path: regexp.MustCompile(`^/api/v1/files$`), why: "the file manager browses the server's own filesystem for its administrator by design: `path` is an absolute host path, and reads outside site folders need sudo"},
		{plugin: "40018", name: "SQL Injection - PostgreSQL", path: regexp.MustCompile(`^/api/v1/postgres/[^/]+/databases/[^/]+/query$`), why: "the panel's SQL console runs the SQL the signed-in administrator sends (sudo required): a PostgreSQL syntax error is its answer to that SQL"},
		{plugin: "100000", name: "A Server Error response code was returned by the server", path: regexp.MustCompile(`^/api/v1/replication/(promote|remove)$`), why: "the fixture node `zapnode` has no agent connected (it exists so node-bound paths resolve): the controller answers 502 `node_unreachable` for it, as its node proxy does for any offline node"},
		{plugin: "100000", name: "A Server Error response code was returned by the server", path: zapAPI, evidence: regexp.MustCompile(`^503$`), why: "the destructive pass also stops and restarts Docker through `controlRuntime`; while it is down, operations that need it answer 503 `docker_down` (\"Docker is not responding; check the docker service and try again\")"},
		{plugin: "100000", name: "A Client Error response code was returned by the server", path: zapAPI, why: "4xx answers to the scanner's own requests: unknown paths, no session or scope, invalid bodies, objects an earlier probe deleted"},
		{plugin: "100001", name: "Unexpected Content-Type was returned", path: zapRoot, why: "the API scan also requests the server root, which is the panel's HTML page, not an API path"},
		{plugin: "100001", name: "Unexpected Content-Type was returned", path: regexp.MustCompile(`^/api/v1/terminal/recordings/[^/]+$`), why: "a terminal recording downloads in asciinema format (`application/x-asciicast`), as the API declares"},
		{plugin: "10111", name: "Authentication Request Identified", path: regexp.MustCompile(`^/api/v1/(auth/(login|setup)|postgres/[^/]+/standby/seed)$`), why: "detection only: sign-in, first setup and the standby seed (the primary's admin login) carry a user name and password"},
		{plugin: "10015", name: "Re-examine Cache-control Directives", path: zapAnyPath, why: "ZAP wants `no-store, no-cache, must-revalidate` on every text answer: API answers send `no-store`, which keeps them out of every cache on its own; the UI page sends `no-cache` so a new build loads at once and carries no data (that comes from the API); the web manifest is public"},
		{plugin: "10109", name: "Modern Web Application", path: zapAnyPath, why: "detection only: the panel UI is a single-page app"},
		{plugin: "10027", name: "Information Disclosure - Suspicious Comments", path: regexp.MustCompile(`^/api/v1/registries$`), why: "false positive: ZAP matched the word USERNAME in the JSON field `username` (the registry login); JSON has no comments"},
		{plugin: "110002", name: "Base64 Disclosure in WebSocket message", path: zapWS, evidence: regexp.MustCompile(`^[A-Za-z]+=$`), why: "false positive: every match is a word followed by `=` in a process command line or container option of a realtime frame (`seccomp=`, `propagation=`), not Base64 data"},
		{plugin: "120000", name: "Information Disclosure - Information in Browser localStorage", path: zapAnyPath, why: "the UI keeps the server summary and the account settings (no tokens, no secrets) to draw the first screen; they are removed at sign-out, when the panel reports the session ended, and on a new build"},
		{plugin: "120000", name: "Information Disclosure - Information in Browser sessionStorage", path: zapAnyPath, why: "the router keeps scroll positions of the pages visited in this tab"},
		{plugin: "10024", name: "Information Disclosure - Sensitive Information in URL", path: regexp.MustCompile(`^/api/v1/terminal/ws$`), why: "browsers send no headers on a WebSocket, so the terminal takes a ticket in the URL: valid for 30 seconds, bound to the session, spent on first use"},
		{plugin: "10104", name: "User Agent Fuzzer", path: regexp.MustCompile(`^(/?|/api/v1/terminal)$`), why: "ZAP compares body hashes, and each answer carries a fresh random value (the UI page its CSP nonce, `POST /api/v1/terminal` a new one-time ticket): status and content match for every User-Agent"},
	}
)

func (a zapAlert) accepted() (string, bool) {
	if a.checked != "" {
		return a.checked, true
	}
	if len(a.Instances) == 0 {
		return "", false
	}
	var why []string
	for _, in := range a.Instances {
		u, err := url.Parse(in.URI)
		if err != nil {
			return "", false
		}
		i := slices.IndexFunc(zapAccepted, func(acc zapAccept) bool {
			return acc.plugin == a.PluginID && acc.name == a.Name && acc.path.MatchString(u.Path) && (acc.evidence == nil || acc.evidence.MatchString(in.Evidence))
		})
		if i < 0 {
			return "", false
		}
		if !slices.Contains(why, zapAccepted[i].why) {
			why = append(why, zapAccepted[i].why)
		}
	}
	return strings.Join(why, "; "), true
}

type zapAlert struct {
	PluginID   string        `json:"pluginid"`
	Name       string        `json:"name"`
	RiskCode   string        `json:"riskcode"`
	Confidence string        `json:"confidence"`
	Count      string        `json:"count"`
	Instances  []zapInstance `json:"instances"`
	checked    string
}

type zapInstance struct {
	URI      string `json:"uri"`
	Method   string `json:"method"`
	Param    string `json:"param"`
	Attack   string `json:"attack"`
	Evidence string `json:"evidence"`
	Other    string `json:"otherinfo"`
}

func (a zapAlert) risk() int {
	n, _ := strconv.Atoi(a.RiskCode)
	return n
}

var zapRisks = []string{"Informational", "Low", "Medium", "High"}

type zapPass struct {
	name, script, target, auth string
	header                     [2]string
	extra                      [][2]string
	block                      []string
	spec                       zapSpecInfo
	cover                      zapCover
	scan                       string
	alerts                     []zapAlert
	took                       time.Duration
}

func TestZAPPanel(t *testing.T) {
	h := Shared(t)
	scanner := secondBare(t)
	t.Cleanup(func() { h.dropShared(t) })

	entry := regexp.MustCompile(`https://` + regexp.QuoteMeta(h.IP) + `:\d+/\S+`).FindString(h.Run(t, "ingrest url"))
	if entry == "" {
		t.Fatal("no panel URL")
	}
	main := entry[:strings.LastIndex(entry, "/")]
	h.zapNoLimits(t, scanner.IP)
	public := h.publicBase(t)
	read := h.zapToken(t, "zap-read", []string{"*:read"})
	write := h.zapToken(t, "zap-write", []string{"*"})
	crashes := h.crashIDs(t)

	scanner.Run(t, fmt.Sprintf("rm -rf %[1]s && mkdir -p %[1]s && chmod 777 %[1]s", zapDir))
	scanner.zapLoadImage(t)
	scanner.WriteFile(t, zapDir+"/hook.py", zapHook)
	cookie := strings.TrimSpace(scanner.Run(t, fmt.Sprintf(`curl -sk -o /dev/null -D - '%s' | sed -n 's/^set-cookie: *\(__Host-ingrest_entry=[^;]*\).*/\1/Ip'`, entry)))
	if cookie == "" {
		t.Fatal("entry path set no cookie")
	}
	fx := h.zapSeed(t)
	h.zapSeedNodes(t, scanner)
	h.zapSeedSession(t, h.adminSession(t), fx)
	h.zapSleeper(t)
	z := h.zapResolve(t, h.admin.browser, zapPaths(t), fx)
	anon := scanner.zapSpec(t, "main.json", main+"/api/v1", z, nil, nil)
	tokens := scanner.zapSpec(t, "public.json", public+"/api/v1", z, nil, nil)
	writable := scanner.zapSpec(t, "write.json", public+"/api/v1", z, nil, func(method string, op map[string]any) bool {
		d, _ := op["x-ingrest-destructive"].(bool)
		return d || method != "delete"
	})
	b := h.adminSession(t)
	b.want(t, http.StatusOK, "PUT", "/api/v1/account/session-timeouts", map[string]int{"idle_timeout": 4 * 3600, "absolute_timeout": 24 * 3600, "sudo_timeout": 4 * 3600}, nil)
	b = h.adminSession(t)
	var jar []string
	for _, c := range b.client.Jar.Cookies(must(url.Parse(b.base + "/"))) {
		jar = append(jar, c.Name+"="+c.Value)
	}
	session := scanner.zapSpec(t, "session.json", b.base+"/api/v1", z, zapExcluded, func(method string, op map[string]any) bool { return !zapDestroys(method, op) })
	destroy := scanner.zapSpec(t, "destroy.json", b.base+"/api/v1", z, zapExcluded, zapDestroys)
	jarHeaders := [][2]string{{"Cookie", strings.Join(jar, ";")}, {"X-CSRF-Token", b.csrf}}
	apiOnly := []string{`^https?://[^/]+/(?!api/).*`}

	passes := []*zapPass{
		{name: "spa", script: "zap-baseline.py -t " + main + "/", target: "main listener, SPA from the entry path", auth: "entry cookie", header: [2]string{"Cookie", cookie}},
		{name: "api-anon", script: "zap-api-scan.py -f openapi -t /zap/wrk/main.json", target: "main listener API", auth: "entry cookie, no session", header: [2]string{"Cookie", cookie}, spec: anon},
		{name: "api-read", script: "zap-api-scan.py -f openapi -t /zap/wrk/public.json", target: "public port API", auth: "token `*:read`", header: [2]string{"Authorization", "Bearer " + read}, spec: tokens},
		{name: "api-write", script: "zap-api-scan.py -f openapi -t /zap/wrk/write.json", target: "public port API, DELETEs without the destructive flag left to api-destroy", auth: "token `*` (no sudo)", header: [2]string{"Authorization", "Bearer " + write}, spec: writable},
		{name: "api-session", script: "zap-api-scan.py -f openapi -t /zap/wrk/session.json", target: "main listener API, all but destructive operations and DELETEs", auth: "signed-in session + CSRF token, sudo on", extra: jarHeaders, spec: session, block: zapBlocked(t, b.base)},
		{name: "ui-session", script: "zap-full-scan.py -t " + b.base + "/ -j -m 10", target: "main listener, UI crawled by the ajax spider", auth: "signed-in session + CSRF token, sudo on", extra: jarHeaders, block: zapBlocked(t, b.base)},
		{name: "api-destroy", script: "zap-api-scan.py -f openapi -t /zap/wrk/destroy.json", target: "main listener API, destructive operations and DELETEs, run last", auth: "signed-in session + CSRF token, sudo on", extra: jarHeaders, spec: destroy, block: zapBlocked(t, b.base)},
	}
	for _, p := range passes {
		if strings.HasPrefix(p.name, "api-") {
			p.block = append(p.block, apiOnly...)
		}
	}
	for _, p := range passes {
		scanner.zap(t, p)
		h.waitAPI(t, time.Minute)
		for _, op := range p.spec.list {
			n := len(p.cover.passed[op.id])
			switch {
			case n == 0:
			case p.name == "api-anon" && op.scope != "":
				t.Errorf("%s: %s answered without a session: %v", p.name, op.id, p.cover.passed[op.id])
			case p.name == "api-read" && !op.readOnly:
				t.Errorf("%s: %s ran with a read-only token: %v", p.name, op.id, p.cover.passed[op.id])
			case p.name == "api-write" && (op.sudo || op.destructive):
				t.Errorf("%s: %s ran without sudo: %v", p.name, op.id, p.cover.passed[op.id])
			}
		}
		for i := range p.alerts {
			p.alerts[i].checked = cmp.Or(h.zapStoredAsText(t, p.alerts[i]), zapFloatDigits(p.alerts[i]))
		}
		for _, a := range p.alerts {
			if _, ok := a.accepted(); !ok {
				t.Errorf("%s: %s %s (%s): %s instances %v", p.name, zapRisks[a.risk()], a.Name, a.PluginID, a.Count, a.Instances[:min(len(a.Instances), 2)])
			}
		}
	}
	if added := slices.DeleteFunc(h.crashIDs(t), func(id string) bool { return slices.Contains(crashes, id) }); len(added) > 0 {
		t.Errorf("panel recorded crashes during the scan: %v", added)
	}
	writeReport(t, "ZAP_REPORT", zapMarkdown(passes), h, scanner)
}

func (h *Host) zapNoLimits(t *testing.T, scanners ...string) {
	t.Helper()
	runner := strings.Fields(h.Run(t, `echo $SSH_CLIENT`))
	if len(runner) == 0 {
		t.Fatal("no SSH_CLIENT on the panel host")
	}
	list := strings.Join(append(runner[:1], scanners...), ", ")
	h.Run(t, fmt.Sprintf(`c=/opt/ingrest/etc/config.yaml; sed -i '/^  \(no_rate_limit\|rate_limit_exempt\):/d' $c; grep -q '^dev:' $c || echo 'dev:' >> $c; sed -i 's/^dev:$/dev:\n  rate_limit_exempt: [%s]/' $c && systemctl restart ingrest`, list))
	h.waitAPI(t, time.Minute)
}

func (h *Host) dropShared(t *testing.T) {
	if shared == h {
		h.collect(t)
		h.pullCover(nextSharedName())
		h.close()
		shared = nil
	}
}

func (h *Host) zapToken(t *testing.T, name string, scopes []string) string {
	t.Helper()
	var created struct {
		Token string `json:"token"`
	}
	h.adminSession(t).want(t, http.StatusCreated, "POST", "/api/v1/tokens", map[string]any{"name": name, "scopes": scopes}, &created)
	return created.Token
}

func (h *Host) crashIDs(t *testing.T) []string {
	t.Helper()
	var list struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	h.API(t, "GET", "/panel/crashes", nil, &list)
	var ids []string
	for _, c := range list.Items {
		ids = append(ids, c.ID)
	}
	return ids
}

var zapExcluded = map[string]string{
	"logout":                    "ends the scan's own session",
	"revokeSession":             "can revoke the scan's own session",
	"setSessionTimeouts":        "can shorten the scan's own session to a minute",
	"changePassword":            "changes the credentials the scan signed in with",
	"changeUsername":            "changes the credentials the scan signed in with",
	"disableTOTP":               "changes the second factor the scan uses for sudo",
	"finishTOTPReplace":         "changes the second factor the scan uses for sudo",
	"restartPanel":              "restarts the panel under test",
	"stopPanel":                 "stops the panel under test",
	"applyPanelUpdate":          "replaces the build under test",
	"rollbackPanelUpdate":       "replaces the build under test",
	"updatePanelUpdateSettings": "can turn on auto-update, which replaces the build under test",
	"updateUpdatePolicy":        "can turn on auto-update, which replaces the build under test",
	"updatePanelAccess":         "moves the panel port and entry path away from the scanner",
	"confirmPanelAccess":        "moves the panel port and entry path away from the scanner",
	"applyFirewall":             "can close the panel and SSH ports to the scanner",
	"confirmFirewall":           "can close the panel and SSH ports to the scanner",
	"updateSSH":                 "moves the SSH port the test harness uses",
	"confirmSSHPort":            "moves the SSH port the test harness uses",
	"rebootHost":                "reboots the host under test",
	"runOSAutoUpdates":          "runs a full OS upgrade on the host under test",
	"updateOSAutoUpdates":       "can schedule OS upgrades with reboots during the scan",
}

type zapOp struct {
	method, path, tmpl, id, scope string
	sudo, readOnly, destructive   bool
}

type zapSpecInfo struct {
	list       []zapOp
	ops        int
	concrete   int
	unresolved map[string]string
	excluded   []string
}

func zapDestroys(method string, op map[string]any) bool {
	d, _ := op["x-ingrest-destructive"].(bool)
	return d || method == "delete"
}

func (s *Host) zapSpec(t *testing.T, name, server string, z *zapIDs, exclude map[string]string, keep func(string, map[string]any) bool) zapSpecInfo {
	t.Helper()
	data, err := os.ReadFile("../../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Rest  map[string]json.RawMessage
		Paths map[string]map[string]map[string]any
	}
	if err := json.Unmarshal(data, &spec.Rest); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(spec.Rest["paths"], &spec.Paths); err != nil {
		t.Fatal(err)
	}
	info := zapSpecInfo{unresolved: map[string]string{}}
	out := map[string]map[string]any{}
	g := zapGen{schemas: zapSchemas(t, spec.Rest), now: time.Now()}
	for _, tmpl := range slices.Sorted(maps.Keys(spec.Paths)) {
		item := spec.Paths[tmpl]
		kept := map[string]any{}
		for method, op := range item {
			if strings.Contains(fmt.Sprint(op["responses"]), "text/event-stream") || keep != nil && !keep(method, op) {
				continue
			}
			if why, ok := exclude[fmt.Sprint(op["operationId"])]; ok {
				info.excluded = append(info.excluded, fmt.Sprintf("`%s %s` (%s): %s", strings.ToUpper(method), tmpl, op["operationId"], why))
				continue
			}
			if mt, v := zapBody(g, op); mt != nil {
				mt["example"] = string(must(json.Marshal(v)))
			}
			qparams, _ := op["parameters"].([]any)
			for _, p := range qparams {
				m, _ := p.(map[string]any)
				if sch, ok := m["schema"].(map[string]any); ok && m["in"] == "query" && sch["format"] == "date-time" && sch["default"] == nil {
					sch["default"] = g.now.Add(-time.Hour).UTC().Format(time.RFC3339)
				}
			}
			if z != nil {
				params, _ := op["parameters"].([]any)
				for _, p := range params {
					m, _ := p.(map[string]any)
					if v, ok := z.fx.query[fmt.Sprint(m["name"])]; ok && m["in"] == "query" {
						if sch, ok := m["schema"].(map[string]any); ok {
							if sch["type"] == "integer" {
								sch["default"] = must(strconv.Atoi(v))
							} else {
								sch["default"] = v
							}
							m["example"] = sch["default"]
						}
					}
				}
			}
			kept[method] = op
			info.ops++
		}
		if len(kept) == 0 {
			continue
		}
		concrete := []string{tmpl}
		if strings.Contains(tmpl, "{") {
			if z == nil || len(z.paths[tmpl]) == 0 {
				if z != nil {
					info.unresolved[tmpl] = z.miss[tmpl]
				}
			} else {
				concrete = z.paths[tmpl]
				info.concrete += len(kept)
				for _, op := range kept {
					params, _ := op.(map[string]any)["parameters"].([]any)
					op.(map[string]any)["parameters"] = slices.DeleteFunc(slices.Clone(params), func(p any) bool {
						m, _ := p.(map[string]any)
						return m["in"] == "path"
					})
				}
			}
		}
		for _, c := range concrete {
			out[c] = kept
			for method, op := range kept {
				m := op.(map[string]any)
				sudo, _ := m["x-ingrest-sudo"].(bool)
				ro, _ := m["x-ingrest-read-only"].(bool)
				destr, _ := m["x-ingrest-destructive"].(bool)
				scope, _ := m["x-ingrest-scope"].(string)
				info.list = append(info.list, zapOp{method: strings.ToUpper(method), path: c, tmpl: tmpl, id: fmt.Sprint(m["operationId"]), scope: scope, sudo: sudo, readOnly: ro, destructive: destr})
			}
		}
	}
	slices.Sort(info.excluded)
	spec.Rest["paths"] = must(json.Marshal(out))
	spec.Rest["servers"] = must(json.Marshal([]map[string]string{{"url": server}}))
	local := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(local, must(json.Marshal(spec.Rest)), 0o644); err != nil {
		t.Fatal(err)
	}
	s.Put(t, local, zapDir+"/"+name)
	return info
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func (s *Host) zap(t *testing.T, p *zapPass) {
	t.Helper()
	env := ""
	if p.header[0] != "" {
		env = fmt.Sprintf("ZAP_AUTH_HEADER=%s\nZAP_AUTH_HEADER_VALUE=%s\n", p.header[0], p.header[1])
	}
	s.WriteFile(t, zapDir+"/"+p.name+".env", env)
	config := "-silent -notel -config scanner.maxScanDurationInMins=" + strconv.Itoa(zapMinutes)
	for i, h := range p.extra {
		r := fmt.Sprintf(" -config replacer.full_list(%d).", i)
		config += r + "description=h" + strconv.Itoa(i) + r + "enabled=true" + r + "matchtype=REQ_HEADER" + r + "matchstr=" + h[0] + r + "regex=false" + r + "replacement=" + h[1]
	}
	for i, re := range p.block {
		g := fmt.Sprintf(" -config globalexcludeurl.url_list.url(%d).", i)
		config += g + "regex=" + re + g + "description=b" + strconv.Itoa(i) + g + "enabled=true"
	}
	start := time.Now()
	out, err := s.Try(fmt.Sprintf("cd %[1]s && rm -f %[2]s.json && docker run --rm --network host --env-file %[2]s.env -v %[1]s:/zap/wrk:rw %[3]s %[4]s -P %[6]d -J %[2]s.json -r %[2]s.html -I --hook=/zap/wrk/hook.py -z %[5]s > %[2]s.log 2>&1; code=$?; tail -30 %[2]s.log; exit $code",
		zapDir, p.name, zapImage, p.script, shellQuote(config), zapPort))
	p.took = time.Since(start)
	if f := strings.Fields(s.Run(t, "grep -m1 '^ZAPSCAN ' "+zapDir+"/"+p.name+".log || true")); len(f) == 4 {
		p.scan = fmt.Sprintf("%s%% (%s requests, %s)", f[1], f[2], f[3])
	}
	t.Logf("%s (%s):\n%s", p.name, p.took.Round(time.Second), out)
	if err != nil {
		t.Fatalf("%s: %v", p.name, err)
	}
	var report struct {
		Site []struct {
			Name   string     `json:"@name"`
			Alerts []zapAlert `json:"alerts"`
		} `json:"site"`
	}
	if err := json.Unmarshal([]byte(s.Run(t, "cat "+zapDir+"/"+p.name+".json")), &report); err != nil {
		t.Fatalf("%s report: %v", p.name, err)
	}
	for _, site := range report.Site {
		p.alerts = append(p.alerts, site.Alerts...)
	}
	slices.SortStableFunc(p.alerts, func(a, b zapAlert) int { return b.risk() - a.risk() })
	if len(p.spec.list) > 0 {
		local := filepath.Join(t.TempDir(), p.name+".tsv")
		s.Run(t, "mv "+zapDir+"/msgs.tsv "+zapDir+"/"+p.name+".tsv")
		s.Get(t, zapDir+"/"+p.name+".tsv", local)
		p.cover = zapCoverage(t, p.spec.list, must(os.ReadFile(local)))
	}
}

type zapCover struct {
	requests int
	reached  map[string]int
	refused  map[string]int
	passed   map[string][]string
	never    map[string]string
}

func zapCoverage(t *testing.T, ops []zapOp, tsv []byte) zapCover {
	t.Helper()
	byKey := map[string]zapOp{}
	for _, op := range ops {
		byKey[op.method+" /api/v1"+op.path] = op
	}
	c := zapCover{reached: map[string]int{}, refused: map[string]int{}, passed: map[string][]string{}, never: map[string]string{}}
	why := map[string]map[string]int{}
	for line := range strings.SplitSeq(string(tsv), "\n") {
		f := strings.SplitN(line, "\t", 5)
		if len(f) < 4 {
			continue
		}
		u, err := url.Parse(f[1])
		if err != nil {
			continue
		}
		p := u.Path
		if i := strings.Index(p, "/api/v1/"); i >= 0 {
			p = p[i:]
		}
		op, ok := byKey[f[0]+" "+p]
		if !ok {
			continue
		}
		c.requests++
		status, _ := strconv.Atoi(f[2])
		body := f[3]
		switch {
		case status == 0:
		case status == 401 || status == 403:
			c.refused[op.id]++
		case status >= 200 && status < 400:
			c.reached[op.id]++
			c.passed[op.id] = append(c.passed[op.id][:min(len(c.passed[op.id]), 2)], f[1])
		case strings.Contains(body, "validation failed") || status == 405 || status == 429 || (status == 404 && !strings.Contains(body, `"status":404`)):
		default:
			c.reached[op.id]++
		}
		if why[op.id] == nil {
			why[op.id] = map[string]int{}
		}
		why[op.id][f[2]+" "+textClip(body, 90)]++
	}
	for _, op := range ops {
		if c.reached[op.id] == 0 {
			top, n := "no request", 0
			for k, v := range why[op.id] {
				if v > n {
					top, n = k, v
				}
			}
			c.never[op.id] = top
		}
	}
	return c
}

func zapMarkdown(passes []*zapPass) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## OWASP ZAP scan of the panel\n\nStarted %s. ZAP 2.17.1 (`%s`), packaged scans, panel request limits and sign-in lockout off\n(`dev.rate_limit_exempt` for the scanner and test runner addresses, so answers do not turn into 429; both limits have their own tests),",
		time.Now().UTC().Format(time.RFC3339), zapImage)
	fmt.Fprintf(&b, " active scan capped at %d min. API passes import `docs/openapi.json` (SSE operations removed). Pass/fail: any alert, Informational included, without a written reason why it is not a finding.\n\n", zapMinutes)
	b.WriteString("| Pass | Target | Auth | Operations | Active scan | Took | Alerts (H/M/L/I) |\n|---|---|---|---:|---|---:|---|\n")
	for _, p := range passes {
		var n [4]int
		for _, a := range p.alerts {
			n[a.risk()]++
		}
		ops := "-"
		if p.spec.ops > 0 {
			ops = strconv.Itoa(p.spec.ops)
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s | %d/%d/%d/%d |\n", p.name, p.target, p.auth, ops, cmp.Or(p.scan, "-"), p.took.Round(time.Second), n[3], n[2], n[1], n[0])
	}
	for _, p := range passes {
		if len(p.spec.list) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n### Coverage: %s\n\n%d operations, %d of them on real objects. %d requests matched an operation; %d operations reached their handler, %d were refused (401/403).\n",
			p.name, p.spec.ops, p.spec.concrete, p.cover.requests, len(p.cover.reached), len(p.cover.refused))
		if p.name == "api-session" || p.name == "api-write" || p.name == "api-destroy" {
			if len(p.cover.never) > 0 {
				b.WriteString("\nNever reached their handler:\n\n")
				for _, id := range slices.Sorted(maps.Keys(p.cover.never)) {
					fmt.Fprintf(&b, "- `%s`: %s\n", id, strings.ReplaceAll(p.cover.never[id], "`", "'"))
					if why, ok := zapNeverWhy[id]; ok && p.name == "api-session" {
						fmt.Fprintf(&b, "  (%s)\n", why)
					}
				}
			}
		}
		if len(p.spec.excluded) > 0 {
			b.WriteString("\nLeft out of this pass because they would end the scan itself:\n\n")
			for _, e := range p.spec.excluded {
				fmt.Fprintf(&b, "- %s\n", e)
			}
		}
		if len(p.spec.unresolved) > 0 {
			b.WriteString("\nPaths scanned without a real object:\n\n")
			for _, k := range slices.Sorted(maps.Keys(p.spec.unresolved)) {
				fmt.Fprintf(&b, "- `%s`: %s\n", k, p.spec.unresolved[k])
			}
		}
	}
	for _, p := range passes {
		fmt.Fprintf(&b, "\n### %s\n\n", p.name)
		if len(p.alerts) == 0 {
			b.WriteString("No alerts.\n")
		}
		for _, a := range p.alerts {
			note := ""
			if why, ok := a.accepted(); ok {
				note = " (not a finding: " + why + ")"
			}
			fmt.Fprintf(&b, "- %s `%s` %s: %s instances%s\n", zapRisks[a.risk()], a.PluginID, a.Name, a.Count, note)
			for i, in := range a.Instances {
				if i == 3 {
					break
				}
				fmt.Fprintf(&b, "  - %s `%s`", in.Method, in.URI)
				if in.Param != "" {
					fmt.Fprintf(&b, " param `%s`", in.Param)
				}
				if in.Evidence != "" {
					fmt.Fprintf(&b, " evidence `%s`", strings.ReplaceAll(textClip(in.Evidence, 120), "`", "'"))
				}
				b.WriteString("\n")
			}
		}
	}
	return b.String()
}

func textClip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

type zapIDs struct {
	t     *testing.T
	b     *browser
	h     *Host
	fx    zapFixtures
	lists map[string]any
	paths map[string][]string
	miss  map[string]string
}

func (h *Host) zapResolve(t *testing.T, b *browser, spec map[string]map[string]json.RawMessage, fx zapFixtures) *zapIDs {
	t.Helper()
	z := &zapIDs{t: t, b: b, h: h, fx: fx, lists: map[string]any{}, paths: map[string][]string{}, miss: map[string]string{}}
	for _, tmpl := range slices.Sorted(maps.Keys(spec)) {
		if !strings.Contains(tmpl, "{") {
			continue
		}
		enums := map[string][]string{}
		for _, raw := range spec[tmpl] {
			var op struct {
				Parameters []struct {
					Name, In string
					Schema   struct {
						Enum []any `json:"enum"`
					}
				}
			}
			_ = json.Unmarshal(raw, &op)
			for _, p := range op.Parameters {
				if p.In == "path" && len(p.Schema.Enum) > 0 {
					for _, v := range p.Schema.Enum {
						enums[p.Name] = append(enums[p.Name], fmt.Sprint(v))
					}
				}
			}
		}
		out, why := z.expand("", strings.Split(strings.TrimPrefix(tmpl, "/"), "/"), enums)
		if len(out) == 0 {
			z.miss[tmpl] = why
			continue
		}
		z.paths[tmpl] = out
	}
	return z
}

func (z *zapIDs) expand(prefix string, segs []string, enums map[string][]string) ([]string, string) {
	if len(segs) == 0 {
		return []string{prefix}, ""
	}
	seg := segs[0]
	if !strings.HasPrefix(seg, "{") {
		return z.expand(prefix+"/"+seg, segs[1:], enums)
	}
	name := strings.Trim(seg, "{}")
	values := enums[name]
	if len(values) == 0 {
		v, why := z.value(prefix, name)
		if v == "" {
			return nil, why
		}
		values = []string{v}
	}
	var out []string
	var why string
	for _, v := range values {
		more, w := z.expand(prefix+"/"+url.PathEscape(v), segs[1:], enums)
		out = append(out, more...)
		why = cmp.Or(why, w)
	}
	return out, why
}

func (z *zapIDs) value(collection, name string) (string, string) {
	for suffix, v := range z.fx.fixed {
		if strings.HasSuffix(collection, suffix) {
			return v, ""
		}
	}
	if alias, ok := z.fx.alias[collection]; ok {
		if p, field, ok := strings.Cut(alias, "#"); ok {
			if obj, ok := z.get(p).(map[string]any); ok {
				if items, ok := obj[field].([]any); ok && len(items) > 0 {
					if v := pick(items, name); v != "" {
						return v, ""
					}
				}
			}
			return "", "no object under " + alias
		}
		collection = alias
	}
	if items := z.items(collection); len(items) > 0 {
		if v := pick(items, name); v != "" {
			return v, ""
		}
	}
	parent, field := path.Dir(collection), path.Base(collection)
	if obj, ok := z.get(parent).(map[string]any); ok {
		if items, ok := obj[field].([]any); ok && len(items) > 0 {
			if v := pick(items, name); v != "" {
				return v, ""
			}
		}
	}
	return "", "no object under " + collection
}

func pick(items []any, name string) string {
	for _, it := range items {
		switch x := it.(type) {
		case string:
			return x
		case map[string]any:
			for _, k := range []string{name, "id", "name", "key", "slug"} {
				if v, ok := x[k]; ok && v != nil && fmt.Sprint(v) != "" {
					if f, ok := v.(float64); ok {
						return strconv.FormatInt(int64(f), 10)
					}
					return fmt.Sprint(v)
				}
			}
		}
	}
	return ""
}

func (z *zapIDs) items(collection string) []any {
	switch v := z.get(collection).(type) {
	case []any:
		return v
	case map[string]any:
		for _, k := range []string{"items", path.Base(collection)} {
			if a, ok := v[k].([]any); ok {
				return a
			}
		}
		for _, k := range slices.Sorted(maps.Keys(v)) {
			if a, ok := v[k].([]any); ok && len(a) > 0 {
				if _, obj := a[0].(map[string]any); obj {
					return a
				}
			}
		}
	}
	return nil
}

func (z *zapIDs) get(p string) any {
	if v, ok := z.lists[p]; ok {
		return v
	}
	var v any
	if status, data, err := z.h.Request("GET", p, nil); err == nil && status == http.StatusOK {
		_ = json.Unmarshal(data, &v)
	}
	if empty(v) && z.b != nil {
		if status, data := z.b.do(z.t, "GET", "/api/v1"+p, nil); status == http.StatusOK {
			_ = json.Unmarshal(data, &v)
		}
	}
	z.lists[p] = v
	return v
}

func TestZAPIDs(t *testing.T) {
	h := Shared(t)
	scanner := secondBare(t)
	fx := h.zapSeed(t)
	h.zapSeedNodes(t, scanner)
	h.zapSeedSession(t, h.adminSession(t), fx)
	h.zapSleeper(t)
	z := h.zapResolve(t, h.admin.browser, zapPaths(t), fx)
	for _, k := range slices.Sorted(maps.Keys(z.miss)) {
		t.Logf("MISS %s: %s", k, z.miss[k])
	}
	t.Logf("resolved %d templates, missing %d", len(z.paths), len(z.miss))
}

type zapFixtures struct {
	fixed map[string]string
	alias map[string]string
	query map[string]string
}

func anyID(v any) string {
	switch x := v.(type) {
	case map[string]any:
		if id, ok := x["id"].(string); ok && id != "" {
			return id
		}
		for _, k := range slices.Sorted(maps.Keys(x)) {
			if id := anyID(x[k]); id != "" {
				return id
			}
		}
	}
	return ""
}

func (h *Host) zapSeedSession(t *testing.T, b *browser, f zapFixtures) {
	t.Helper()
	h.zapSeedPasskey(t, b)
	h.zapSeedTerminal(t, b)
	seed := func(method, p string, body any) map[string]any {
		t.Helper()
		status, data := b.do(t, method, p, body)
		var out map[string]any
		_ = json.Unmarshal(data, &out)
		if status >= 300 {
			t.Logf("SEED %s %s: %d %s", method, p, status, textClip(string(data), 300))
		}
		return out
	}
	seed("POST", "/api/v1/tokens", map[string]any{"name": "zap-seed", "scopes": []string{"sites:read"}})
	second := newBrowser(t, b.base)
	second.want(t, http.StatusOK, "GET", h.admin.entry, nil, nil)
	var login step
	second.want(t, http.StatusOK, "POST", "/api/v1/auth/login", map[string]string{"username": "admin", "password": adminPassword}, &login)
	for time.Now().Unix()/30+1 <= h.admin.step {
		time.Sleep(time.Second)
	}
	at := time.Now().Add(30 * time.Second)
	h.admin.step = at.Unix() / 30
	second.want(t, http.StatusOK, "POST", "/api/v1/auth/login/totp", map[string]any{"challenge": login.Challenge, "code": must(totp.GenerateCode(h.admin.secret, at)), "remember": true}, nil)
	seed("POST", "/api/v1/panel/crashes/ui", map[string]any{"message": "zap fixture", "route": "/"})
	settings := seed("GET", "/api/v1/mcp/settings", nil)
	delete(settings, "$schema")
	settings["confirm"] = true
	seed("PUT", "/api/v1/mcp/settings", settings)
	var sites struct {
		Items []struct{ ID, Name string } `json:"items"`
	}
	h.API(t, "GET", "/sites", nil, &sites)
	for _, st := range sites.Items {
		if st.Name == "zp" {
			s := h.MCP(t)
			plan, _ := tool(t, s, "sites_delete", map[string]any{"id": st.ID})
			out, _ := tool(t, s, "sites_delete", map[string]any{"id": st.ID, "plan_id": plan["plan_id"]})
			t.Logf("SEED mcp approval: %v", textClip(fmt.Sprint(out), 200))
		}
	}
	pub := h.publicBase(t) + strings.TrimSpace(h.Run(t, `sed -n 's/^public_path: *//p' /opt/ingrest/etc/config.yaml`))
	plain := newBrowser(t, pub)
	plain.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	reg := map[string]any{}
	status, data := plain.do(t, "POST", "/oauth/register", map[string]any{"client_name": "zap", "redirect_uris": []string{"http://127.0.0.1:9/cb"}})
	_ = json.Unmarshal(data, &reg)
	if status >= 300 {
		t.Logf("SEED oauth register: %d %s", status, textClip(string(data), 300))
		return
	}
	authorize := func() string {
		q := url.Values{
			"response_type": {"code"}, "client_id": {fmt.Sprint(reg["client_id"])}, "redirect_uri": {"http://127.0.0.1:9/cb"},
			"code_challenge": {zapChallenge}, "code_challenge_method": {"S256"}, "state": {"zap"}, "scope": {"sites:read"},
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, pub+"/oauth/authorize?"+q.Encode(), nil)
		if err != nil {
			t.Logf("SEED oauth authorize: %v", err)
			return ""
		}
		res, err := plain.client.Do(req)
		if err != nil {
			t.Logf("SEED oauth authorize: %v", err)
			return ""
		}
		res.Body.Close()
		id := must(url.Parse(res.Header.Get("Location"))).Query().Get("request")
		if id == "" {
			t.Logf("SEED oauth authorize: %d %s", res.StatusCode, res.Header.Get("Location"))
		}
		return id
	}
	if id := authorize(); id != "" {
		out := seed("POST", "/api/v1/oauth/requests/"+id+"/approve", map[string]any{"access": "read"})
		redirect := ""
		for _, v := range out {
			if s, ok := v.(string); ok && strings.Contains(s, "code=") {
				redirect = s
			}
		}
		if redirect != "" {
			code := must(url.Parse(redirect)).Query().Get("code")
			form := url.Values{
				"grant_type": {"authorization_code"}, "code": {code}, "client_id": {fmt.Sprint(reg["client_id"])},
				"redirect_uri": {"http://127.0.0.1:9/cb"}, "code_verifier": {zapVerifier},
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, pub+"/oauth/token", strings.NewReader(form.Encode()))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			res, err := plain.client.Do(req)
			if err != nil {
				t.Logf("SEED oauth token: %v", err)
			} else {
				body, _ := io.ReadAll(res.Body)
				res.Body.Close()
				if res.StatusCode != http.StatusOK {
					t.Logf("SEED oauth token: %d %s", res.StatusCode, body)
				}
			}
		} else {
			t.Logf("SEED oauth approve: %v", out)
		}
	}
	f.fixed["/oauth/requests"] = authorize()
}

func (h *Host) zapSeed(t *testing.T) zapFixtures {
	t.Helper()
	base := regexp.MustCompile(`https://[^/\s]+`).FindString(h.Run(t, "ingrest url"))
	h.Run(t, fmt.Sprintf(`sed -i 's|^origins: .*|origins: ["%s", "%s"]|' /opt/ingrest/etc/config.yaml && systemctl restart ingrest`, authtest.Origin, base))
	h.waitAPI(t, time.Minute)
	f := zapFixtures{fixed: map[string]string{}, alias: map[string]string{}, query: map[string]string{
		"repo": "example/app", "item": "/srv/zapdata/a.txt", "path": "/srv/zapdata", "q": "a", "address": "192.0.2.1", "port": "22",
		"ip": "192.0.2.1", "runtime": "docker", "workload": "container:zc", "major": "18",
	}}
	seed := func(method, p string, body any) map[string]any {
		t.Helper()
		status, data, err := h.Request(method, p, body)
		var out map[string]any
		_ = json.Unmarshal(data, &out)
		if err != nil || status >= 300 {
			t.Logf("SEED %s %s: %d %v %s", method, p, status, err, textClip(string(data), 300))
			return out
		}
		if id, _ := out["job_id"].(string); id != "" {
			if st, msg, _ := h.JobResult(t, id); st != "succeeded" {
				t.Logf("SEED %s %s: job %s %s", method, p, st, textClip(msg, 300))
			}
		}
		return out
	}
	find := func(list, name string) string {
		t.Helper()
		var out map[string]any
		h.API(t, "GET", list, nil, &out)
		for _, v := range out {
			items, _ := v.([]any)
			for _, it := range items {
				if m, ok := it.(map[string]any); ok && m["name"] == name {
					return fmt.Sprint(m["id"])
				}
			}
		}
		t.Logf("SEED %s: no %s", list, name)
		return ""
	}
	h.Run(t, "mkdir -p /srv/zapdata /srv/zap-repo && echo zap > /srv/zapdata/a.txt")
	seed("POST", "/webserver/deploy", nil)
	site := anyID(seed("POST", "/sites", map[string]any{"name": "zs", "type": "static", "spec": map[string]any{"domains": []string{"zs.test.lan"}, "root": "public"}}))
	f.fixed["/shield/waf/sites"] = site
	seed("POST", "/sites", map[string]any{"name": "zp", "type": "proxy", "spec": map[string]any{
		"domains": []string{"zp.test.lan"}, "upstreams": []map[string]any{{"name": "app", "servers": []map[string]any{{"address": "127.0.0.1:9"}}}},
		"proxy": map[string]any{"upstream": "app"},
	}})
	seed("POST", "/certificates", map[string]any{"name": "zcert", "source": "selfsigned", "spec": map[string]any{"domains": []string{"zs.test.lan"}}})
	storage := anyID(seed("POST", "/backups/storages", map[string]any{"name": "zlocal", "kind": "local", "path": "/srv/zap-repo"}))
	set := anyID(seed("POST", "/backups/sets", map[string]any{"name": "zset", "enabled": true, "spec": map[string]any{
		"sources": []map[string]any{{"kind": "path", "path": "/srv/zapdata"}}, "storages": []string{storage}, "schedule": "@daily",
		"keep": map[string]int{"hourly": 0, "daily": 7, "weekly": 0, "monthly": 0, "yearly": 0}, "check": false, "test_restore": false, "notify": false,
	}}))
	seed("POST", "/backups/sets/"+set+"/run", map[string]any{})
	f.alias["/backups/sets/"+set+"/snapshots"] = "/backups/sets/" + set + "/runs"
	f.query["storage"] = storage
	var runs struct {
		Items []struct {
			Snapshot string `json:"snapshot"`
		} `json:"items"`
	}
	h.API(t, "GET", "/backups/sets/"+set+"/runs", nil, &runs)
	if len(runs.Items) > 0 && runs.Items[0].Snapshot != "" {
		snap := runs.Items[0].Snapshot
		var contents struct {
			Items []struct {
				Key string `json:"key"`
			} `json:"items"`
		}
		h.API(t, "GET", "/backups/sets/"+set+"/snapshots/"+snap+"?storage="+storage, nil, &contents)
		if len(contents.Items) > 0 {
			seed("POST", "/backups/sets/"+set+"/restore", map[string]any{"storage": storage, "snapshot": snap, "items": []string{contents.Items[0].Key}, "mode": "original"})
		}
	} else {
		t.Logf("SEED backup run: no snapshot")
	}
	if step := seed("POST", "/backups/storages/connect", map[string]any{"name": "zconn", "kind": "rclone", "provider": "drive", "path": "zap", "options": map[string]string{"client_id": "zap"}, "secret_options": map[string]string{"client_secret": "zap"}}); step != nil {
		if id, _ := step["session"].(string); id != "" {
			f.fixed["/backups/storages/connect"] = id
		}
	}
	cron := anyID(seed("POST", "/cron", map[string]any{"name": "zcron", "spec": map[string]any{"kind": "shell", "command": "true", "schedule": "0 4 1 1 *"}}))
	seed("POST", "/cron/"+cron+"/run", nil)
	f.alias["/cron/runs"] = "/cron/" + cron + "/runs"
	seed("POST", "/dns-credentials", map[string]any{"name": "zdns", "provider": "httpreq", "values": map[string]string{"HTTPREQ_ENDPOINT": "http://127.0.0.1:9"}})
	seed("POST", "/networks", map[string]any{"name": "znet", "runtime": "docker"})
	seed("POST", "/volumes", map[string]any{"name": "zvol", "runtime": "docker"})
	seed("POST", "/containers", map[string]any{"name": "zc", "runtime": "docker", "image": testImage, "command": []string{"sleep", "1000000"}, "restart": "unless-stopped"})
	f.fixed["/containers"] = strings.TrimSpace(h.Run(t, "docker inspect -f '{{.Id}}' zc"))
	f.fixed["/images"] = strings.TrimSpace(h.Run(t, "docker image inspect -f '{{.Id}}' "+testImage))
	seed("POST", "/stacks", map[string]any{"name": "zstack", "deploy": true, "env": "", "compose": "services:\n  web:\n    image: " + testImage + "\n    command: [\"sleep\", \"1000000\"]\n"})
	seed("POST", "/processes", map[string]any{"name": "zproc", "start": true, "spec": map[string]any{"command": "/bin/sleep 1000000"}})
	seed("POST", "/postgres", map[string]any{"name": "zpg"})
	if pg := find("/postgres", "zpg"); pg != "" {
		seed("POST", "/postgres/"+pg+"/dumps", map[string]any{"database": "postgres"})
		f.fixed["/extensions"] = "pg_trgm"
		f.alias["/postgres/dumps"] = "/postgres/" + pg + "/dumps"
		f.alias["/postgres/"+pg+"/replicas"] = "/postgres/" + pg + "/replication#replicas"
	}
	seed("POST", "/registries", map[string]any{"name": "zreg", "host": "registry.test.lan", "username": "u", "password": "p"})
	seed("POST", "/shield/rules", map[string]any{"name": "zrule", "action": "block", "conditions": []map[string]any{{"field": "path", "op": "starts", "values": []string{"/zz-zap"}}}})
	seed("POST", "/terminal/users", map[string]any{"name": "zterm", "login": "password", "password": "Zap-term-pass-1234", "sudo": false})
	seed("PUT", "/terminal/settings", map[string]any{"root_shell": true})
	seed("POST", "/vulns/ignores", map[string]any{"vuln_id": "CVE-2024-0001", "reason": "zap fixture"})
	seed("POST", "/alerts/channels", map[string]any{"name": "zch", "service": "generic", "enabled": true, "fields": map[string]string{"url": "https://192.0.2.1/hook"}})
	seed("POST", "/alerts/rules", map[string]any{"kind": "metric", "severity": "info", "params": map[string]any{"metric": "mem", "op": ">", "threshold": 1, "window": 60}})
	seed("POST", "/ai/connections", map[string]any{"name": "zai", "protocol": "openai", "base_url": "http://127.0.0.1:9/v1", "api_key": "zap", "model": "m"})
	seed("POST", "/firewall/sets/allowlist/entries", map[string]any{"cidr": "192.0.2.10"})
	seed("POST", "/rootless/users", map[string]any{"name": "zrl", "create": true})
	seed("POST", "/outbound/dns/apply", map[string]any{"enable": true, "restart": true})
	seed("POST", "/runtime/agent/apply", map[string]any{"enable": true})
	seed("POST", "/outbound/connections/apply", map[string]any{"enable": true})
	seed("POST", "/outbound/rules", map[string]any{"workload": "container:zc", "name": "example.com", "action": "block", "enabled": true})
	h.Run(t, "docker exec zc sh -c 'cat /etc/shadow >/dev/null; wget -q -T 3 -O /dev/null http://example.com/ || true; nc -w 2 192.0.2.1 4444 </dev/null || true' || true")
	for range 24 {
		h.Run(t, "docker exec zc sh -c 'echo zap > /tmp/zap.php' || true")
		var found struct {
			Items []any `json:"items"`
		}
		h.API(t, "GET", "/runtime/findings", nil, &found)
		if len(found.Items) > 0 {
			break
		}
		time.Sleep(5 * time.Second)
	}
	seed("PUT", "/vulns/response", map[string]any{"max_sites": 3, "exempt": []string{}, "policies": []map[string]any{{
		"name": "Any", "enabled": true, "min_severity": "low", "min_cvss": 0, "signals": map[string]any{"kev": false, "epss": 0, "new_hours": 0},
		"roles": []string{"runtime", "build"}, "include_dev": false, "fix_available": false, "exposure": "any", "sites": []string{}, "packages": []string{},
		"action": "notify", "grace_minutes": 0, "auto_restore": false, "ai": "off", "ai_confidence": 0.8,
	}}})
	seed("POST", "/library/installs", map[string]any{"catalog": "builtin", "slug": "it-tools", "name": "ztools", "domain": "ztools.test.lan"})
	manifest := strings.Replace(strings.Replace(string(must(os.ReadFile("../../internal/library/builtin/it-tools/app.yaml"))), "slug: it-tools", "slug: zap-local", 1), "name: IT Tools", "name: Zap Local", 1)
	seed("POST", "/library/local", map[string]any{"manifest": manifest})
	if app := anyID(seed("POST", "/apps", map[string]any{
		"name": "zapp", "deploy": true,
		"spec": map[string]any{
			"source": map[string]any{"provider": "git", "auth": "none", "trigger": "webhook"},
			"build":  map[string]any{"builder": "image", "image": testImage},
			"run":    map[string]any{"port": 8080, "start": "httpd -f -p 8080 -h /tmp", "domain": "zapp.test.lan", "health_timeout": 60, "drain": 1},
		},
	})); app != "" {
		seed("POST", "/apps/"+app+"/deploy", nil)
	}
	f.fixed["/bans"] = "192.0.2.20"
	f.fixed["/library/local"] = "zap-local"
	if c := anyID(seed("POST", "/library/catalogs", map[string]any{"name": "zcat", "url": "https://git.test.lan/zap/catalog.git", "public_key": "RWRjzrUpILsuewiyHaOtSk94R2TK6TLOkvbnmSQVxRaYQhlhztqQq10f"})); c != "" {
		f.fixed["/library/catalogs"] = c
	}
	f.alias["/alerts/incidents"] = "/alerts#firing"
	seed("POST", "/fail2ban/install", nil)
	h.Run(t, "fail2ban-client set sshd banip 192.0.2.20 || true")
	seed("PUT", "/files/content", map[string]any{"path": "/srv/zapdata/trash.txt", "content": "zap", "create": true})
	seed("POST", "/files/delete", map[string]any{"paths": []string{"/srv/zapdata/trash.txt"}})
	f.fixed["/updates/components"] = "restic"
	ban := anyID(seed("POST", "/sites", map[string]any{"name": "zban", "type": "static", "spec": map[string]any{
		"domains": []string{"zban.test.lan"}, "root": "public", "real_ip": map[string]any{"source": "custom", "ranges": []string{"127.0.0.1"}},
	}}))
	seed("POST", "/shield/rules", map[string]any{"name": "zban", "action": "block", "ban": true, "conditions": []map[string]any{{"field": "path", "op": "starts", "values": []string{"/zz-zap-ban"}}}})
	var autoban map[string]any
	h.API(t, "GET", "/shield/autoban", nil, &autoban)
	delete(autoban, "$schema")
	autoban["enabled"] = true
	seed("PUT", "/shield/autoban", autoban)
	seed("PUT", "/shield/sites/"+ban, map[string]string{"mode": "on"})
	h.Run(t, "for i in $(seq 30); do curl -s -o /dev/null -m 5 -H 'Host: zban.test.lan' -H 'X-Forwarded-For: 198.51.100.7' http://127.0.0.1/zz-zap-ban; sleep 2; curl -s --unix-socket /run/ingrest/ingrest.sock http://panel/api/v1/shield/edge-bans | grep -q '\"id\"' && break; done; true")
	seed("POST", "/vulns/scan", nil)
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		var alerts map[string]any
		h.API(t, "GET", "/alerts", nil, &alerts)
		if items, _ := alerts["incidents"].([]any); len(items) > 0 {
			break
		}
		time.Sleep(10 * time.Second)
	}
	return f
}

func zapPaths(t *testing.T) map[string]map[string]json.RawMessage {
	t.Helper()
	var spec struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(must(os.ReadFile("../../docs/openapi.json")), &spec); err != nil {
		t.Fatal(err)
	}
	return spec.Paths
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func zapBlocked(t *testing.T, base string) []string {
	t.Helper()
	var out []string
	for p, item := range zapPaths(t) {
		for _, raw := range item {
			var op struct {
				OperationID string `json:"operationId"`
			}
			_ = json.Unmarshal(raw, &op)
			if _, ok := zapExcluded[op.OperationID]; ok {
				re := regexp.QuoteMeta(base+"/api/v1") + regexp.MustCompile(`\\\{[a-z_]+\\\}`).ReplaceAllString(regexp.QuoteMeta(p), `[^/?]+`) + `(\?.*)?$`
				if !slices.Contains(out, re) {
					out = append(out, re)
				}
			}
		}
	}
	slices.Sort(out)
	return out
}

func empty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case []any:
		return len(x) == 0
	case map[string]any:
		for _, val := range x {
			if a, ok := val.([]any); ok && len(a) > 0 {
				return false
			}
		}
		return true
	}
	return false
}

var zapChallenge = func() string {
	sum := sha256.Sum256([]byte(zapVerifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}()

const zapVerifier = "dBjftJeZ4CVP-mJ92K9WlRpWDGpDOM6wkuxqSmfX6Cg"

func (h *Host) zapSleeper(t *testing.T) {
	t.Helper()
	if _, err := h.Try("c=$(docker ps --format '{{.Names}}' | grep -m1 zpg) && docker exec -d -u postgres $c psql -c 'select pg_sleep(100000)' && sleep 2"); err != nil {
		t.Logf("SEED pg_sleep: no zpg container: %v", err)
	}
}

func (h *Host) zapSeedNodes(t *testing.T, scanner *Host) {
	t.Helper()
	scanner.Install(t)
	node := joinNode(t, h, scanner, "zapnode", true)
	var pgs struct {
		Items []struct{ ID, Name string } `json:"items"`
	}
	h.API(t, "GET", "/postgres", nil, &pgs)
	cfg := firewallConfig()
	cfg["policy"] = "accept"
	h.applyFirewall(t, cfg)
	for _, p := range pgs.Items {
		if p.Name != "zpg" {
			continue
		}
		h.API(t, "PUT", "/postgres/"+p.ID+"/hba", map[string]any{"preset": "private", "extra": []string{}}, nil)
		h.Job(t, "PUT", "/postgres/"+p.ID+"/replication/endpoint", map[string]any{"advertise": h.IP})
		var added struct {
			JobID string `json:"job_id"`
		}
		status, data, err := h.Request("POST", "/replication", map[string]any{"primary_node": "local", "primary_instance": p.ID, "replica_node": node, "name": "zrep"})
		_ = json.Unmarshal(data, &added)
		if err != nil || status >= 300 {
			t.Logf("SEED replication: %d %v %s", status, err, textClip(string(data), 300))
		} else if st, msg, _ := scanner.JobResult(t, added.JobID); st != "succeeded" {
			t.Logf("SEED replication job: %s %s", st, textClip(msg, 300))
		}
	}
	var ep map[string]any
	scanner.API(t, "PUT", "/nodes/endpoint", map[string]any{"enabled": true, "port": endpointPort}, &ep)
	var join struct {
		Code string `json:"code"`
	}
	scanner.API(t, "POST", "/nodes/join-codes", map[string]any{"name": "zaptarget"}, &join)
	if out, err := h.Try("ingrest node join " + join.Code); err != nil {
		t.Logf("SEED target joins the scanner: %v %s", err, textClip(out, 300))
	}
}

func (h *Host) zapSeedPasskey(t *testing.T, b *browser) {
	t.Helper()
	var begin struct {
		Challenge string `json:"challenge"`
		Options   struct {
			PublicKey struct {
				Challenge string `json:"challenge"`
				User      struct {
					ID string `json:"id"`
				} `json:"user"`
			} `json:"publicKey"`
		} `json:"options"`
	}
	status, data := b.do(t, "POST", "/api/v1/account/passkeys/begin", nil)
	if status != http.StatusOK || json.Unmarshal(data, &begin) != nil {
		t.Logf("SEED passkey begin: %d %s", status, textClip(string(data), 300))
		return
	}
	handle := must(base64.RawURLEncoding.DecodeString(begin.Options.PublicKey.User.ID))
	challenge := must(base64.RawURLEncoding.DecodeString(begin.Options.PublicKey.Challenge))
	key := authtest.NewKey(t, handle)
	if status, data := b.do(t, "POST", "/api/v1/account/passkeys/finish", map[string]any{"challenge": begin.Challenge, "name": "zap", "credential": key.CreateJSON(challenge)}); status >= 300 {
		t.Logf("SEED passkey finish: %d %s", status, textClip(string(data), 300))
	}
}

func (h *Host) zapSeedTerminal(t *testing.T, b *browser) {
	t.Helper()
	var open struct {
		Ticket string `json:"ticket"`
		Path   string `json:"path"`
	}
	status, data := b.do(t, "POST", "/api/v1/terminal", map[string]any{})
	if status != http.StatusOK || json.Unmarshal(data, &open) != nil {
		t.Logf("SEED terminal: %d %s", status, textClip(string(data), 300))
		return
	}
	u := strings.Replace(b.base, "https://", "wss://", 1) + open.Path + "?ticket=" + url.QueryEscape(open.Ticket) + "&cols=80&rows=24"
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	client := *b.client
	client.Timeout = 0
	c, res, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: &client})
	if res != nil && res.Body != nil {
		_ = res.Body.Close()
	}
	if err != nil {
		t.Logf("SEED terminal dial: %v", err)
		return
	}
	defer func() { _ = c.CloseNow() }()
	_ = c.Write(ctx, websocket.MessageBinary, []byte("echo zap; exit\n"))
	for {
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
	}
}

func (h *Host) mcpWith(t *testing.T, endpoint, token string) (*mcp.ClientSession, error) {
	t.Helper()
	base := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	var rt http.RoundTripper = base
	if token != "" {
		rt = bearerTransport{token: token, base: base}
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "zap", Version: "1"}, nil)
	s, err := c.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: rt}}, nil)
	if err == nil {
		t.Cleanup(func() { _ = s.Close() })
	}
	return s, err
}

func mcpTools(t *testing.T, s *mcp.ClientSession) map[string]*mcp.Tool {
	t.Helper()
	out := map[string]*mcp.Tool{}
	for tl, err := range s.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		out[tl.Name] = tl
	}
	return out
}

func mcpText(res *mcp.CallToolResult) string {
	if res == nil {
		return ""
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func mcpHasDryRun(tl *mcp.Tool) bool {
	b, _ := json.Marshal(tl.InputSchema)
	var sch struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	_ = json.Unmarshal(b, &sch)
	_, ok := sch.Properties["dry_run"]
	return ok
}

func TestZAPMCP(t *testing.T) {
	h := Shared(t)
	h.zapNoLimits(t)
	var all struct {
		Items []struct {
			Name, Kind, Scope string
		} `json:"items"`
	}
	h.adminSession(t).want(t, http.StatusOK, "GET", "/api/v1/mcp/tools", nil, &all)
	if len(all.Items) == 0 {
		t.Fatal("no MCP tools listed")
	}
	pub := h.publicBase(t) + strings.TrimSpace(h.Run(t, `sed -n 's/^public_path: *//p' /opt/ingrest/etc/config.yaml`)) + "/mcp?profile=full"
	if _, err := h.mcpWith(t, pub, ""); err == nil {
		t.Error("MCP answered without a token")
	}
	for _, c := range []struct {
		token  string
		allows func(kind string) bool
	}{
		{h.zapToken(t, "mcp-read", []string{"*:read"}), func(k string) bool { return k == "read" }},
		{h.zapToken(t, "mcp-write", []string{"*"}), func(k string) bool { return k != "destroy" }},
	} {
		s, err := h.mcpWith(t, pub, c.token)
		if err != nil {
			t.Fatal(err)
		}
		seen := mcpTools(t, s)
		hidden, called, previews := 0, 0, 0
		for _, tl := range all.Items {
			if vis := seen[tl.Name]; vis != nil {
				switch {
				case c.allows(tl.Kind):
				case tl.Kind == "destroy" && c.allows("write") && mcpHasDryRun(vis):
					previews++
					res, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: tl.Name, Arguments: map[string]any{}})
					if err == nil && (!res.IsError || !strings.Contains(mcpText(res), "mcp:destructive")) {
						t.Errorf("destructive tool %s ran without dry_run: %s", tl.Name, mcpText(res))
					}
				default:
					t.Errorf("token sees %s (%s)", tl.Name, tl.Kind)
				}
				continue
			}
			hidden++
			res, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: tl.Name, Arguments: map[string]any{}})
			called++
			if err == nil && !res.IsError {
				t.Errorf("hidden tool %s ran: %v", tl.Name, res.Content)
			}
		}
		t.Logf("%d tools, %d visible (%d destructive as dry-run preview only, refused without it), %d hidden and refused when called",
			len(all.Items), len(seen), previews, hidden)
	}
}

type zapGen struct {
	schemas map[string]any
	now     time.Time
}

var zapPatternTries = []string{"zap", "12:00", "0644", "123456", "docker", "v4.1.0"}

func (g zapGen) value(s map[string]any, depth int) any {
	if ref, ok := s["$ref"].(string); ok {
		next, _ := g.schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
		if depth > 12 || next == nil {
			return nil
		}
		return g.value(next, depth+1)
	}
	for _, k := range []string{"const", "default"} {
		if v, ok := s[k]; ok {
			return v
		}
	}
	if ex, ok := s["examples"].([]any); ok && len(ex) > 0 {
		return ex[0]
	}
	if e, ok := s["enum"].([]any); ok && len(e) > 0 {
		return e[0]
	}
	if one, ok := s["oneOf"].([]any); ok && len(one) > 0 {
		m, _ := one[0].(map[string]any)
		return g.value(m, depth+1)
	}
	typ := s["type"]
	if list, ok := typ.([]any); ok {
		typ = nil
		for _, x := range list {
			if x != "null" {
				typ = x
				break
			}
		}
	}
	num := func() float64 {
		lo, hasLo := s["minimum"].(float64)
		hi, hasHi := s["maximum"].(float64)
		v := 1.0
		if hasLo && lo > v {
			v = lo
		}
		if hasHi && hi < v {
			v = hi
		}
		return v
	}
	switch typ {
	case "object":
		out := map[string]any{}
		props, _ := s["properties"].(map[string]any)
		req, _ := s["required"].([]any)
		for _, r := range req {
			name := fmt.Sprint(r)
			if ps, ok := props[name].(map[string]any); ok && name != "$schema" {
				out[name] = g.value(ps, depth+1)
			}
		}
		return out
	case "array":
		items, _ := s["items"].(map[string]any)
		n, _ := s["minItems"].(float64)
		out := []any{}
		for i := 0; i < int(n); i++ {
			out = append(out, g.value(items, depth+1))
		}
		return out
	case "integer":
		return int(num())
	case "number":
		return num()
	case "boolean":
		return false
	case "string":
		switch s["format"] {
		case "date-time":
			return g.now.Add(-time.Hour).UTC().Format(time.RFC3339)
		case "uuid":
			return "01a00000-0000-7000-8000-000000000000"
		case "uri":
			return "https://example.com/"
		}
		v := "zap"
		if p, ok := s["pattern"].(string); ok {
			re := regexp.MustCompile(p)
			for _, try := range zapPatternTries {
				if re.MatchString(try) {
					v = try
					break
				}
			}
		}
		if n, ok := s["minLength"].(float64); ok && len(v) < int(n) {
			v += strings.Repeat("z", int(n)-len(v))
		}
		if n, ok := s["maxLength"].(float64); ok && len(v) > int(n) {
			v = v[:int(n)]
		}
		return v
	}
	return nil
}

func zapSchemas(t *testing.T, rest map[string]json.RawMessage) map[string]any {
	t.Helper()
	var comp struct {
		Schemas map[string]any `json:"schemas"`
	}
	if err := json.Unmarshal(rest["components"], &comp); err != nil {
		t.Fatal(err)
	}
	return comp.Schemas
}

func zapBody(g zapGen, op map[string]any) (map[string]any, any) {
	rb, _ := op["requestBody"].(map[string]any)
	content, _ := rb["content"].(map[string]any)
	mt, _ := content["application/json"].(map[string]any)
	sch, _ := mt["schema"].(map[string]any)
	if sch == nil {
		return nil, nil
	}
	return mt, g.value(sch, 0)
}

func TestZAPExamples(t *testing.T) {
	data := must(os.ReadFile("../../docs/openapi.json"))
	var rest map[string]json.RawMessage
	if err := json.Unmarshal(data, &rest); err != nil {
		t.Fatal(err)
	}
	var paths map[string]map[string]map[string]any
	if err := json.Unmarshal(rest["paths"], &paths); err != nil {
		t.Fatal(err)
	}
	schemas := zapSchemas(t, rest)
	reg := huma.NewMapRegistry("#/components/schemas/", huma.DefaultSchemaNamer)
	for name, s := range schemas {
		var hs huma.Schema
		if err := json.Unmarshal(must(json.Marshal(s)), &hs); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		reg.Map()[name] = &hs
	}
	g := zapGen{schemas: schemas, now: time.Now()}
	bad := 0
	for _, tmpl := range slices.Sorted(maps.Keys(paths)) {
		for method, op := range paths[tmpl] {
			mt, v := zapBody(g, op)
			if mt == nil {
				continue
			}
			var hs huma.Schema
			if err := json.Unmarshal(must(json.Marshal(mt["schema"])), &hs); err != nil {
				t.Fatal(err)
			}
			var round any
			if err := json.Unmarshal(must(json.Marshal(v)), &round); err != nil {
				t.Fatal(err)
			}
			res := &huma.ValidateResult{}
			huma.Validate(reg, &hs, huma.NewPathBuffer([]byte{}, 0), huma.ModeWriteToServer, round, res)
			if len(res.Errors) > 0 {
				bad++
				t.Errorf("%s %s (%s): %v\n%s", method, tmpl, op["operationId"], res.Errors, must(json.Marshal(v)))
			}
		}
	}
	t.Logf("%d bodies fail validation", bad)
}

func (s *Host) zapLoadImage(t *testing.T) {
	t.Helper()
	if _, err := s.Try("docker image inspect " + zapImage + " >/dev/null 2>&1"); err == nil {
		return
	}
	files, _ := filepath.Glob(filepath.Join(os.Getenv("VM_CACHE"), "zap-*.tar.zst"))
	for _, f := range files {
		s.Put(t, f, "/root/zap.tar.zst")
		if _, err := s.Try("zstd -dc /root/zap.tar.zst | docker load -q >/dev/null; rm -f /root/zap.tar.zst; docker image inspect " + zapImage + " >/dev/null"); err == nil {
			return
		}
	}
	s.Run(t, "docker pull -q "+zapImage+" >/dev/null")
}

func (h *Host) zapStoredAsText(t *testing.T, a zapAlert) string {
	t.Helper()
	if a.PluginID != "40018" || a.Name != "SQL Injection" || len(a.Instances) == 0 {
		return ""
	}
	var names []string
	for _, in := range a.Instances {
		u, err := url.Parse(in.URI)
		if err != nil || in.Method != http.MethodPost || in.Param != "name" || !strings.Contains(in.Attack, "1=1") {
			return ""
		}
		var list struct {
			Items []struct {
				Name string `json:"name"`
			} `json:"items"`
		}
		code, data := h.adminSession(t).do(t, http.MethodGet, u.Path, nil)
		if code != http.StatusOK || json.Unmarshal(data, &list) != nil {
			return ""
		}
		want := strings.TrimSpace(in.Attack)
		if !slices.ContainsFunc(list.Items, func(x struct {
			Name string `json:"name"`
		},
		) bool {
			return x.Name == want
		}) {
			return ""
		}
		names = append(names, fmt.Sprintf("`%s` in `%s`", want, u.Path))
	}
	return "false positive, checked after the pass: an earlier probe of the scan created " + strings.Join(names, ", ") +
		" with the probe text stored as a plain name; the `1=1` request then hit the duplicate name (409) while the `1=2` one was new (201)"
}

func zapFloatDigits(a zapAlert) string {
	if a.PluginID != "110005" || len(a.Instances) == 0 {
		return ""
	}
	for _, in := range a.Instances {
		if in.Evidence == "" || !regexp.MustCompile(`[0-9]\.`+regexp.QuoteMeta(in.Evidence)+`[,}]`).MatchString(in.Other) {
			return ""
		}
	}
	return "false positive, checked after the pass: every match is the fraction digits of a float in a metrics frame (cpu share, network rate) that passes the Luhn check by chance"
}
