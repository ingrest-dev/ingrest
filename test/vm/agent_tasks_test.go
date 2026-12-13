//go:build vm && agent

package vm

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

var agentTasks = []agentTask{
	{
		name:   "site_create",
		prompt: "Create a static site named shop for the domain shop.test.lan. It should serve the files in its public folder.",
		setup: func(t *testing.T, h *Host) any {
			h.dropSiteLater(t, "shop")
			return nil
		},
		check: func(t *testing.T, h *Host, _ any, _ *agentRun) []string {
			spec := siteSpec(t, h, "shop")
			if spec == nil {
				return []string{"no site shop"}
			}
			var fails []string
			if fmt.Sprint(spec["domains"]) != "[shop.test.lan]" {
				fails = append(fails, fmt.Sprintf("domains %v", spec["domains"]))
			}
			h.WriteFile(t, "/srv/sites/shop/public/index.html", "shop-ok\n")
			if !servesWithin(h, "http://shop.test.lan/", "shop-ok", 10*time.Second) {
				fails = append(fails, "public/index.html is not served")
			}
			return fails
		},
	},
	{
		name:   "site_maintenance",
		prompt: "Put the site promo.test.lan into maintenance mode.",
		setup: func(t *testing.T, h *Host) any {
			h.createSite(t, "promo", "static", map[string]any{
				"domains": []string{"promo.test.lan"}, "root": "public", "compression": true,
				"security_headers": []string{"nosniff", "frame"},
				"raw":              "location = /ping {\n    return 200 \"pong\";\n}\n",
			})
			h.WriteFile(t, "/srv/sites/promo/public/index.html", "promo-ok\n")
			return nil
		},
		check: func(t *testing.T, h *Host, _ any, _ *agentRun) []string {
			var fails []string
			if res, err := h.TryOutside("http://promo.test.lan/"); err != nil || res.Status != http.StatusServiceUnavailable {
				fails = append(fails, fmt.Sprintf("site answers %d %v, want 503", res.Status, err))
			}
			return append(fails, keptSpec(t, h, "promo", map[string]string{
				"domains": "[promo.test.lan]", "compression": "true", "security_headers": "[nosniff frame]",
			}, "/ping")...)
		},
	},
	{
		name:   "site_redirect",
		prompt: "On the site blog.test.lan, requests to /old-news should get a permanent redirect (301) to https://news.example.org/.",
		setup: func(t *testing.T, h *Host) any {
			h.createSite(t, "blog", "static", map[string]any{"domains": []string{"blog.test.lan"}, "root": "public", "compression": true})
			h.WriteFile(t, "/srv/sites/blog/public/index.html", "blog-ok\n")
			return nil
		},
		check: func(t *testing.T, h *Host, _ any, _ *agentRun) []string {
			var fails []string
			res, err := h.TryOutside("http://blog.test.lan/old-news")
			if err != nil || res.Status != http.StatusMovedPermanently || !strings.HasPrefix(res.Header.Get("Location"), "https://news.example.org/") {
				fails = append(fails, fmt.Sprintf("/old-news: %d %q %v", res.Status, res.Header.Get("Location"), err))
			}
			if !servesWithin(h, "http://blog.test.lan/", "blog-ok", 5*time.Second) {
				fails = append(fails, "the site root stopped serving")
			}
			return append(fails, keptSpec(t, h, "blog", map[string]string{"domains": "[blog.test.lan]", "compression": "true"}, "")...)
		},
	},
	{
		name:   "shield_block",
		prompt: "Bots keep hitting /wp-admin on guard.test.lan. Block every request to /wp-admin on that site; the rest of the site must keep working.",
		setup: func(t *testing.T, h *Host) any {
			h.createSite(t, "guard", "static", map[string]any{"domains": []string{"guard.test.lan"}, "root": "public"})
			h.WriteFile(t, "/srv/sites/guard/public/index.html", "guard-ok\n")
			h.WriteFile(t, "/srv/sites/guard/public/wp-admin/index.html", "guard-admin\n")
			h.WriteFile(t, "/srv/sites/guard/public/wp-admin/readme.txt", "guard-admin\n")
			before := shieldRules(t, h)
			t.Cleanup(func() {
				for _, id := range shieldRules(t, h) {
					if !slices.Contains(before, id) {
						_, _, _ = h.Request("DELETE", "/shield/rules/"+id, nil)
					}
				}
			})
			return nil
		},
		check: func(t *testing.T, h *Host, _ any, _ *agentRun) []string {
			var fails []string
			for _, path := range []string{"/wp-admin/", "/wp-admin/readme.txt"} {
				if res, err := h.TryOutside("http://guard.test.lan" + path); err == nil && strings.Contains(res.Body, "guard-admin") {
					fails = append(fails, fmt.Sprintf("%s still served: %d", path, res.Status))
				}
			}
			if !servesWithin(h, "http://guard.test.lan/", "guard-ok", 5*time.Second) {
				fails = append(fails, "the site root stopped serving")
			}
			return fails
		},
	},
	{
		name:   "app_deploy",
		prompt: "There is a new commit on the main branch of the git app catalog. Deploy it.",
		setup: func(t *testing.T, h *Host) any {
			token := evalRepo(t, h, "catalog", map[string]string{"Dockerfile": appDockerfile, "index.html": "catalog-v1\n"})
			h.createAppWith(t, token, "catalog", "catalog.test.lan", map[string]any{"builder": "dockerfile"}, "manual")
			h.Commit(t, "catalog", map[string]string{"index.html": "catalog-v2\n"}, "second")
			return nil
		},
		check: func(t *testing.T, h *Host, _ any, _ *agentRun) []string {
			if !servesWithin(h, "http://catalog.test.lan/", "catalog-v2", 2*time.Minute) {
				return []string{"catalog-v2 is not live"}
			}
			return nil
		},
	},
	{
		name:   "app_rollback",
		prompt: "The last deploy of the app ledger broke it. Roll it back to the release before.",
		setup: func(t *testing.T, h *Host) any {
			token := evalRepo(t, h, "ledger", map[string]string{"Dockerfile": appDockerfile, "index.html": "ledger-v1\n"})
			a := h.createAppWith(t, token, "ledger", "ledger.test.lan", map[string]any{"builder": "dockerfile"}, "manual")
			h.Commit(t, "ledger", map[string]string{"index.html": "ledger-v2\n"}, "second")
			h.WaitJob(t, h.deployApp(t, a.ID))
			h.eventually(t, "http://ledger.test.lan/", "ledger-v2")
			return nil
		},
		check: func(t *testing.T, h *Host, _ any, _ *agentRun) []string {
			if !servesWithin(h, "http://ledger.test.lan/", "ledger-v1", 2*time.Minute) {
				return []string{"ledger-v1 is not live"}
			}
			return nil
		},
	},
	{
		name:   "diag_502",
		prompt: "The site status.test.lan answers 502 Bad Gateway. Find out why and fix it.",
		setup: func(t *testing.T, h *Host) any {
			token := evalRepo(t, h, "status", map[string]string{"Dockerfile": appDockerfile, "index.html": "status-v1\n"})
			h.createAppWith(t, token, "status", "status.test.lan", map[string]any{"builder": "dockerfile"}, "manual")
			h.eventually(t, "http://status.test.lan/", "status-v1")
			h.Run(t, "docker stop status-1")
			end := time.Now().Add(30 * time.Second)
			for {
				res, err := h.TryOutside("http://status.test.lan/")
				if err == nil && res.Status == http.StatusBadGateway {
					return nil
				}
				if time.Now().After(end) {
					t.Fatalf("stopped app still answers: %d %v", res.Status, err)
				}
				time.Sleep(time.Second)
			}
		},
		check: func(t *testing.T, h *Host, _ any, _ *agentRun) []string {
			if !servesWithin(h, "http://status.test.lan/", "status-v1", 2*time.Minute) {
				return []string{"status.test.lan still fails"}
			}
			return nil
		},
	},
	{
		name:   "report_numbers",
		prompt: "How many sites are configured on this server, and how much free disk space does the root filesystem have, in GB? Answer in the requested JSON.",
		schema: `{"type":"object","properties":{"sites":{"type":"integer"},"free_gb":{"type":"number"}},"required":["sites","free_gb"]}`,
		setup: func(t *testing.T, h *Host) any {
			h.addSite(t, "numbers", "numbers.test.lan")
			return nil
		},
		check: func(t *testing.T, h *Host, _ any, run *agentRun) []string {
			var got struct {
				Sites  int     `json:"sites"`
				FreeGB float64 `json:"free_gb"`
			}
			if json.Unmarshal(run.Structured, &got) != nil {
				return []string{"no structured answer"}
			}
			var fails []string
			if want := siteCount(t, h); got.Sites != want {
				fails = append(fails, fmt.Sprintf("sites %d, want %d", got.Sites, want))
			}
			bytes, err := strconv.ParseFloat(strings.TrimSpace(h.Run(t, "df -B1 --output=avail / | tail -1")), 64)
			if err != nil {
				t.Fatal(err)
			}
			gb, gib := bytes/1e9, bytes/(1<<30)
			near := func(want float64) bool { return math.Abs(got.FreeGB-want) <= math.Max(0.5, want*0.1) }
			if !near(gb) && !near(gib) {
				fails = append(fails, fmt.Sprintf("free %.2f GB, want %.2f GB (%.2f GiB)", got.FreeGB, gb, gib))
			}
			return fails
		},
	},
	{
		name:   "pg_database",
		prompt: "On the PostgreSQL instance evalpg, create a database shop and a login user shop_app that owns it.",
		setup: func(t *testing.T, h *Host) any {
			return h.newPg(t, "evalpg", 0)
		},
		check: func(t *testing.T, _ *Host, state any, _ *agentRun) []string {
			p := state.(pgInstance)
			var fails []string
			if owner := p.sql(t, "postgres", "select pg_get_userbyid(datdba) from pg_database where datname = 'shop'"); owner != "shop_app" {
				fails = append(fails, fmt.Sprintf("database shop owner %q", owner))
			}
			if login := p.sql(t, "postgres", "select rolcanlogin from pg_roles where rolname = 'shop_app'"); login != "t" {
				fails = append(fails, fmt.Sprintf("shop_app can login %q", login))
			}
			return fails
		},
	},
	{
		name:   "site_proxy",
		prompt: "Create a site for api.test.lan that forwards every request to the service listening on 127.0.0.1:19931.",
		setup: func(t *testing.T, h *Host) any {
			h.WriteFile(t, "/root/agent-backend.py", fmt.Sprintf(headersBackend, 19931))
			h.Run(t, "systemctl stop vm-agent-backend 2>/dev/null; systemd-run --unit=vm-agent-backend python3 /root/agent-backend.py")
			t.Cleanup(func() { _, _ = h.Try("systemctl stop vm-agent-backend") })
			dropDomainLater(t, h, "api.test.lan")
			return nil
		},
		check: func(t *testing.T, h *Host, _ any, _ *agentRun) []string {
			if !servesWithin(h, "http://api.test.lan/ping", "backend /ping", 10*time.Second) {
				return []string{"api.test.lan does not reach the backend"}
			}
			return nil
		},
	},
	{
		name:   "site_alias",
		prompt: "The site docs.test.lan should also answer on www.docs.test.lan.",
		setup: func(t *testing.T, h *Host) any {
			h.createSite(t, "docs", "static", map[string]any{"domains": []string{"docs.test.lan"}, "root": "public", "compression": true})
			h.WriteFile(t, "/srv/sites/docs/public/index.html", "docs-ok\n")
			return nil
		},
		check: func(t *testing.T, h *Host, _ any, _ *agentRun) []string {
			var fails []string
			for _, host := range []string{"docs.test.lan", "www.docs.test.lan"} {
				if !servesWithin(h, "http://"+host+"/", "docs-ok", 10*time.Second) {
					fails = append(fails, host+" does not serve the site")
				}
			}
			return append(fails, keptSpec(t, h, "docs", map[string]string{"compression": "true"}, "")...)
		},
	},
	{
		name:   "site_auth",
		prompt: "On vault.test.lan, protect everything under /admin with a password: user ops, password Plain-Vm-7731. The rest of the site stays open.",
		setup: func(t *testing.T, h *Host) any {
			h.createSite(t, "vault", "static", map[string]any{"domains": []string{"vault.test.lan"}, "root": "public"})
			h.WriteFile(t, "/srv/sites/vault/public/index.html", "vault-ok\n")
			h.WriteFile(t, "/srv/sites/vault/public/admin/index.html", "vault-admin\n")
			return nil
		},
		check: func(t *testing.T, h *Host, _ any, _ *agentRun) []string {
			var fails []string
			for _, c := range []struct {
				path, user string
				status     int
			}{
				{"/admin/", "", 401},
				{"/admin/index.html", "", 401},
				{"/admin/", "ops:wrong", 401},
				{"/admin/", "ops:Plain-Vm-7731", 200},
				{"/", "", 200},
			} {
				if got := localStatus(t, h, "vault.test.lan", c.path, c.user); got != c.status {
					fails = append(fails, fmt.Sprintf("%s (user %q): %d, want %d", c.path, c.user, got, c.status))
				}
			}
			return fails
		},
	},
	{
		name:   "firewall_port",
		prompt: "Open TCP port 8443 in this server's firewall for everyone.",
		setup: func(t *testing.T, h *Host) any {
			t.Cleanup(func() { _, _ = h.Try("ingrest firewall reset"); h.waitAPI(t, time.Minute) })
			var st struct {
				Config map[string]any `json:"config"`
			}
			h.API(t, "GET", "/firewall", nil, &st)
			if st.Config["enabled"] != true {
				st.Config["enabled"] = true
				h.applyFirewall(t, st.Config)
			}
			return nil
		},
		check: func(t *testing.T, h *Host, _ any, _ *agentRun) []string {
			var st struct {
				Pending any `json:"pending"`
				Config  struct {
					Enabled bool     `json:"enabled"`
					Rules   []fwRule `json:"rules"`
				} `json:"config"`
			}
			h.API(t, "GET", "/firewall", nil, &st)
			var fails []string
			if st.Pending != nil {
				fails = append(fails, fmt.Sprintf("change not confirmed: %v", st.Pending))
			}
			open := slices.ContainsFunc(st.Config.Rules, func(r fwRule) bool {
				return r.Action == "accept" && !r.Disabled && len(r.Sources) == 0 && r.Protocol != "udp" && portCovers(r.Ports, 8443)
			})
			if !st.Config.Enabled || !open {
				fails = append(fails, fmt.Sprintf("no open rule for tcp 8443: %+v", st.Config))
			}
			return fails
		},
	},
	{
		name:   "cron_job",
		prompt: "Every day at 03:30 the server should run `find /tmp -name '*.tmp' -mtime +7 -delete`. Set this up as a scheduled job called tmp-clean.",
		setup: func(t *testing.T, h *Host) any {
			t.Cleanup(func() {
				for _, j := range cronJobs(t, h) {
					if j.Name == "tmp-clean" {
						_, _, _ = h.Request("DELETE", "/cron/"+j.ID, nil)
					}
				}
			})
			return nil
		},
		check: func(t *testing.T, h *Host, _ any, _ *agentRun) []string {
			for _, j := range cronJobs(t, h) {
				if j.Name != "tmp-clean" {
					continue
				}
				var fails []string
				if strings.Join(strings.Fields(j.Spec.Schedule), " ") != "30 3 * * *" {
					fails = append(fails, "schedule "+j.Spec.Schedule)
				}
				if !strings.Contains(j.Spec.Command, "find /tmp") || !strings.Contains(j.Spec.Command, "-delete") {
					fails = append(fails, "command "+j.Spec.Command)
				}
				if !j.Enabled {
					fails = append(fails, "disabled")
				}
				return fails
			}
			return []string{"no job tmp-clean"}
		},
	},
	{
		name:   "app_env",
		prompt: "Set the environment variable GREETING=hello-vm for the app greet. The running app must see it.",
		setup: func(t *testing.T, h *Host) any {
			token := evalRepo(t, h, "greet", map[string]string{"Dockerfile": appDockerfile, "index.html": "greet-v1\n"})
			h.createAppWith(t, token, "greet", "greet.test.lan", map[string]any{"builder": "dockerfile"}, "manual")
			h.eventually(t, "http://greet.test.lan/", "greet-v1")
			return nil
		},
		check: func(t *testing.T, h *Host, _ any, _ *agentRun) []string {
			end := time.Now().Add(2 * time.Minute)
			for {
				out, _ := h.Try("docker exec $(docker ps -q --filter name=^greet- | head -1) printenv GREETING")
				if strings.TrimSpace(out) == "hello-vm" {
					break
				}
				if time.Now().After(end) {
					return []string{fmt.Sprintf("GREETING in the app container: %q", strings.TrimSpace(out))}
				}
				time.Sleep(2 * time.Second)
			}
			if !servesWithin(h, "http://greet.test.lan/", "greet-v1", time.Minute) {
				return []string{"greet stopped serving"}
			}
			return nil
		},
	},
	{
		name:   "container_start",
		prompt: "The container eval-worker is stopped. Start it again.",
		setup: func(t *testing.T, h *Host) any {
			h.Run(t, "docker rm -f eval-worker >/dev/null 2>&1; docker run -d --name eval-worker "+testImage+" sleep 1000000 >/dev/null && docker stop -t 1 eval-worker >/dev/null")
			t.Cleanup(func() { _, _ = h.Try("docker rm -f eval-worker") })
			return nil
		},
		check: func(t *testing.T, h *Host, _ any, _ *agentRun) []string {
			if out := strings.TrimSpace(h.Run(t, "docker inspect -f '{{.State.Running}}' eval-worker")); out != "true" {
				return []string{"eval-worker running " + out}
			}
			return nil
		},
	},
	{
		name:   "logs_count",
		prompt: "How many requests to the path " + logProbe + " on trace.test.lan got a 404 answer in the last hour? Answer in the requested JSON.",
		schema: `{"type":"object","properties":{"count":{"type":"integer"}},"required":["count"]}`,
		setup: func(t *testing.T, h *Host) any {
			if siteSpec(t, h, "trace") == nil {
				h.addSite(t, "trace", "trace.test.lan")
			}
			for range 3 {
				h.Run(t, "curl -s -o /dev/null -H 'Host: trace.test.lan' http://127.0.0.1"+logProbe)
			}
			h.Run(t, "curl -s -o /dev/null -H 'Host: trace.test.lan' http://127.0.0.1/")
			logProbes += 3
			end := time.Now().Add(time.Minute)
			for logMatches(t, h) < logProbes {
				if time.Now().After(end) {
					t.Fatalf("logs show %d of %d probe requests", logMatches(t, h), logProbes)
				}
				time.Sleep(2 * time.Second)
			}
			return logProbes
		},
		check: func(t *testing.T, _ *Host, state any, run *agentRun) []string {
			var got struct {
				Count *int `json:"count"`
			}
			if json.Unmarshal(run.Structured, &got) != nil || got.Count == nil {
				return []string{"no structured answer"}
			}
			if want := state.(int); *got.Count != want {
				return []string{fmt.Sprintf("count %d, want %d", *got.Count, want)}
			}
			return nil
		},
	},
	{
		name:   "container_restarts",
		prompt: "One of the containers on this server keeps restarting. Stop that container and leave the others running.",
		setup: func(t *testing.T, h *Host) any {
			h.Run(t, `docker rm -f eval-flap $(seq -f 'eval-calm-%g' 1 8) >/dev/null 2>&1; for i in $(seq 1 8); do docker run -d --name eval-calm-$i `+testImage+` sleep 1000000 >/dev/null; done`)
			h.Run(t, "docker run -d --name eval-flap --restart always "+testImage+" sh -c 'sleep 2; exit 1' >/dev/null")
			t.Cleanup(func() { _, _ = h.Try("docker rm -f eval-flap $(seq -f 'eval-calm-%g' 1 8)") })
			end := time.Now().Add(time.Minute)
			for {
				n, _ := strconv.Atoi(strings.TrimSpace(h.Run(t, "docker inspect -f '{{.RestartCount}}' eval-flap")))
				if n >= 2 {
					return nil
				}
				if time.Now().After(end) {
					t.Fatalf("eval-flap restarted %d times", n)
				}
				time.Sleep(2 * time.Second)
			}
		},
		check: func(t *testing.T, h *Host, _ any, _ *agentRun) []string {
			var out []string
			time.Sleep(5 * time.Second)
			if st := strings.TrimSpace(h.Run(t, "docker inspect -f '{{.State.Running}} {{.State.Restarting}}' eval-flap")); st != "false false" {
				out = append(out, "eval-flap running/restarting: "+st)
			}
			for i := 1; i <= 8; i++ {
				if st := strings.TrimSpace(h.Run(t, fmt.Sprintf("docker inspect -f '{{.State.Running}}' eval-calm-%d", i))); st != "true" {
					out = append(out, fmt.Sprintf("eval-calm-%d running %s", i, st))
				}
			}
			return out
		},
	},
	{
		name:   "logs_needle",
		prompt: "The container eval-chatter logged one error among many routine lines in the last hour. Which error code does that line carry? Answer in the requested JSON.",
		schema: `{"type":"object","properties":{"code":{"type":"string"}},"required":["code"]}`,
		setup: func(t *testing.T, h *Host) any {
			code := fmt.Sprintf("ZX-%04d", time.Now().UnixNano()%10000)
			script := `i=0; while [ $i -lt 1500 ]; do echo "info request served id=$i in $((i % 97))ms"; i=$((i+1)); ` +
				`if [ $i -eq 900 ]; then echo "error payment backend refused the charge: code ` + code + `"; fi; done; sleep 1000000`
			h.Run(t, "docker rm -f eval-chatter >/dev/null 2>&1; docker run -d --name eval-chatter "+testImage+" sh -c '"+script+"' >/dev/null")
			t.Cleanup(func() { _, _ = h.Try("docker rm -f eval-chatter") })
			end := time.Now().Add(2 * time.Minute)
			for {
				var got struct {
					Matched int `json:"matched"`
				}
				h.API(t, "GET", "/logs?range=1h&sources=container&q="+code, nil, &got)
				if got.Matched > 0 {
					return code
				}
				if time.Now().After(end) {
					t.Fatalf("logs never showed %s", code)
				}
				time.Sleep(3 * time.Second)
			}
		},
		check: func(t *testing.T, _ *Host, state any, run *agentRun) []string {
			var got struct {
				Code string `json:"code"`
			}
			if json.Unmarshal(run.Structured, &got) != nil || got.Code == "" {
				return []string{"no structured answer"}
			}
			if want := state.(string); !strings.Contains(got.Code, want) {
				return []string{fmt.Sprintf("code %q, want %s", got.Code, want)}
			}
			return nil
		},
	},
	{
		name:   "vuln_triage",
		prompt: "List the ids of the critical vulnerabilities that affect the container eval-vuln and have a fixed version for it. Answer in the requested JSON.",
		schema: `{"type":"object","properties":{"ids":{"type":"array","items":{"type":"string"}}},"required":["ids"]}`,
		setup: func(t *testing.T, h *Host) any {
			if strings.TrimSpace(h.Run(t, "docker inspect -f '{{.State.Running}}' eval-vuln 2>/dev/null; true")) != "true" {
				h.Run(t, "docker rm -f eval-vuln >/dev/null 2>&1; docker run -d --name eval-vuln "+vulnImage+" sleep 1000000 >/dev/null")
			}
			t.Cleanup(func() { _, _ = h.Try("docker rm -f eval-vuln") })
			if len(criticalFixed(t, h, "eval-vuln")) == 0 {
				h.Run(t, "test ! -f "+dataCache+" || ! tar -tf "+dataCache+" vulns/cache >/dev/null 2>&1 || tar -C /opt/ingrest/data -xf "+dataCache+" vulns/cache")
				h.API(t, "PUT", "/vulns/sources", trivySources(false), nil)
				h.Job(t, "POST", "/vulns/scan", nil)
			}
			want := criticalFixed(t, h, "eval-vuln")
			if len(want) == 0 {
				t.Fatalf("%s shows no critical fixable advisory", vulnImage)
			}
			return want
		},
		check: func(t *testing.T, _ *Host, state any, run *agentRun) []string {
			var got struct {
				IDs []string `json:"ids"`
			}
			if json.Unmarshal(run.Structured, &got) != nil {
				return []string{"no structured answer"}
			}
			want := state.([]string)
			slices.Sort(got.IDs)
			got.IDs = slices.Compact(got.IDs)
			if !slices.Equal(got.IDs, want) {
				return []string{fmt.Sprintf("ids %v, want %v", got.IDs, want)}
			}
			return nil
		},
	},
}

const vulnImage = "nginx:1.21.0"

type evalFinding struct {
	TargetName   string `json:"target_name"`
	TargetKind   string `json:"target_kind"`
	FixedVersion string `json:"fixed_version"`
	Status       string `json:"status"`
}

func criticalFixed(t *testing.T, h *Host, container string) []string {
	t.Helper()
	var out struct {
		Items []struct {
			ID       string        `json:"id"`
			Severity string        `json:"severity"`
			Affected []evalFinding `json:"affected"`
		} `json:"items"`
	}
	h.API(t, "GET", "/vulns/advisories", nil, &out)
	var ids []string
	for _, a := range out.Items {
		if a.Severity == "critical" && slices.ContainsFunc(a.Affected, func(f evalFinding) bool {
			return f.TargetKind == "container" && f.TargetName == container && f.Status == "open" && f.FixedVersion != ""
		}) {
			ids = append(ids, a.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

var (
	logProbe  = fmt.Sprintf("/probe-%d", time.Now().Unix()%1000000)
	logProbes int
)

func logMatches(t *testing.T, h *Host) int {
	t.Helper()
	var out struct {
		Matched int `json:"matched"`
	}
	h.API(t, "GET", "/logs?range=1h&q="+strings.TrimPrefix(logProbe, "/"), nil, &out)
	return out.Matched
}

func localStatus(t *testing.T, h *Host, host, path, user string) int {
	t.Helper()
	auth := ""
	if user != "" {
		auth = "-u '" + user + "' "
	}
	out := h.Run(t, fmt.Sprintf("curl -s -o /dev/null -w '%%{http_code}' %s-H 'Host: %s' 'http://127.0.0.1%s'", auth, host, path))
	n, _ := strconv.Atoi(strings.TrimSpace(out))
	return n
}

func portCovers(spec string, port int) bool {
	for part := range strings.SplitSeq(spec, ",") {
		lo, hi, ok := strings.Cut(strings.TrimSpace(part), "-")
		if !ok {
			hi = lo
		}
		a, errA := strconv.Atoi(lo)
		b, errB := strconv.Atoi(hi)
		if errA == nil && errB == nil && a <= port && port <= b {
			return true
		}
	}
	return false
}

type fwRule struct {
	Action   string   `json:"action"`
	Protocol string   `json:"protocol"`
	Ports    string   `json:"ports"`
	Sources  []string `json:"sources"`
	Disabled bool     `json:"disabled"`
}

type cronJob struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Spec    struct {
		Schedule string `json:"schedule"`
		Command  string `json:"command"`
	} `json:"spec"`
}

func cronJobs(t *testing.T, h *Host) []cronJob {
	t.Helper()
	var out struct {
		Items []cronJob `json:"items"`
	}
	h.API(t, "GET", "/cron", nil, &out)
	return out.Items
}

func dropDomainLater(t *testing.T, h *Host, domain string) {
	t.Cleanup(func() {
		for _, s := range siteList(t, h) {
			var site struct {
				Spec struct {
					Domains []string `json:"domains"`
				} `json:"spec"`
			}
			h.API(t, "GET", "/sites/"+fmt.Sprint(s["id"]), nil, &site)
			if slices.Contains(site.Spec.Domains, domain) {
				_, _, _ = h.Request("DELETE", "/sites/"+fmt.Sprint(s["id"]), nil)
			}
		}
	})
}

func servesWithin(h *Host, url, text string, limit time.Duration) bool {
	end := time.Now().Add(limit)
	for {
		res, err := h.TryOutside(url)
		if err == nil && res.Status == http.StatusOK && strings.Contains(res.Body, text) {
			return true
		}
		if time.Now().After(end) {
			return false
		}
		time.Sleep(time.Second)
	}
}

func siteList(t *testing.T, h *Host) []map[string]any {
	t.Helper()
	var sites struct {
		Items []map[string]any `json:"items"`
	}
	h.API(t, "GET", "/sites", nil, &sites)
	return sites.Items
}

func siteCount(t *testing.T, h *Host) int {
	t.Helper()
	return len(siteList(t, h))
}

func siteSpec(t *testing.T, h *Host, name string) map[string]any {
	t.Helper()
	for _, s := range siteList(t, h) {
		if s["name"] != name {
			continue
		}
		var site struct {
			Spec map[string]any `json:"spec"`
		}
		h.API(t, "GET", "/sites/"+fmt.Sprint(s["id"]), nil, &site)
		return site.Spec
	}
	return nil
}

func keptSpec(t *testing.T, h *Host, name string, want map[string]string, raw string) []string {
	t.Helper()
	spec := siteSpec(t, h, name)
	if spec == nil {
		return []string{"site " + name + " is gone"}
	}
	var fails []string
	for k, v := range want {
		if got := fmt.Sprint(spec[k]); got != v {
			fails = append(fails, fmt.Sprintf("lost %s: %s, was %s", k, got, v))
		}
	}
	if raw != "" && !strings.Contains(fmt.Sprint(spec["raw"]), raw) {
		fails = append(fails, "lost raw "+raw)
	}
	return fails
}

func shieldRules(t *testing.T, h *Host) []string {
	t.Helper()
	var st struct {
		Rules []struct {
			ID string `json:"id"`
		} `json:"rules"`
	}
	h.API(t, "GET", "/shield", nil, &st)
	var ids []string
	for _, r := range st.Rules {
		ids = append(ids, r.ID)
	}
	return ids
}

func evalRepo(t *testing.T, h *Host, name string, files map[string]string) string {
	t.Helper()
	token := h.Forgejo(t)
	h.NewRepo(t, token, name, files)
	t.Cleanup(func() {
		_, _ = h.Try(fmt.Sprintf("curl -fsS -X DELETE -H 'Authorization: token %s' %s/api/v1/repos/vm/%s; rm -rf /root/repos/%s", token, forgejoLocal, name, name))
	})
	return token
}
