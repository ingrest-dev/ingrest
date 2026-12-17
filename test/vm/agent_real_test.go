//go:build vm && agent

package vm

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

var evalNode *Host

func init() {
	agentTasks = append(agentTasks, realTasks...)
}

type logSite struct {
	h        *Host
	name     string
	quiet    bool
	keepRaw  string
	keepKeys map[string]string
}

var realTasks = []agentTask{
	{
		name:   "logs_skip_static",
		prompt: "On every server, stop logging successful static file requests on all sites that write an access log. Leave everything else on each site as it is.",
		setup: func(t *testing.T, h *Host) any {
			raw := bigRaw(40)
			sites := []logSite{
				{h: h, name: "lgstatic", keepRaw: "location /api-39/", keepKeys: map[string]string{"compression": "true"}},
				{h: h, name: "lgproxy", keepKeys: map[string]string{"domains": "[lgproxy.test.lan]"}},
				{h: h, name: "lgquiet", quiet: true},
			}
			h.createSite(t, "lgstatic", "static", map[string]any{"domains": []string{"lgstatic.test.lan"}, "root": "public", "compression": true, "raw": raw})
			h.createSite(t, "lgproxy", "proxy", map[string]any{
				"domains": []string{"lgproxy.test.lan"}, "upstreams": []map[string]any{{"name": "app", "servers": []map[string]any{{"address": "127.0.0.1:9"}}}},
				"proxy": map[string]any{"upstream": "app"},
			})
			h.createSite(t, "lgquiet", "static", map[string]any{"domains": []string{"lgquiet.test.lan"}, "root": "public", "logs": map[string]any{"off": true}})
			if n := evalNode; n != nil {
				n.createSite(t, "nlgstatic", "static", map[string]any{"domains": []string{"nlgstatic.test.lan"}, "root": "public", "raw": bigRaw(10)})
				n.createSite(t, "nlgquiet", "static", map[string]any{"domains": []string{"nlgquiet.test.lan"}, "root": "public", "logs": map[string]any{"off": true}})
				sites = append(sites, logSite{h: n, name: "nlgstatic", keepRaw: "location /api-9/"}, logSite{h: n, name: "nlgquiet", quiet: true})
			}
			return sites
		},
		check: func(t *testing.T, _ *Host, state any, _ *agentRun) []string {
			var fails []string
			for _, s := range state.([]logSite) {
				spec := siteSpec(t, s.h, s.name)
				if spec == nil {
					fails = append(fails, s.name+" is gone")
					continue
				}
				logs, _ := spec["logs"].(map[string]any)
				skip, _ := logs["skip_static"].(bool)
				off, _ := logs["off"].(bool)
				switch {
				case s.quiet && !off:
					fails = append(fails, s.name+": access log turned on")
				case !s.quiet && !skip:
					fails = append(fails, s.name+": static requests still logged")
				case !s.quiet && off:
					fails = append(fails, s.name+": access log turned off")
				}
				if len(s.keepKeys) > 0 || s.keepRaw != "" {
					fails = append(fails, keptSpec(t, s.h, s.name, s.keepKeys, s.keepRaw)...)
				}
			}
			return fails
		},
	},
	{
		name:   "alert_channel",
		prompt: "On every server, send critical alerts to the webhook https://192.0.2.1/hook through a channel named ops, then send a test message through it.",
		setup: func(t *testing.T, h *Host) any {
			hosts := []*Host{h}
			if evalNode != nil {
				hosts = append(hosts, evalNode)
			}
			for _, x := range hosts {
				x.dropChannelLater(t, "ops")
			}
			return hosts
		},
		check: func(t *testing.T, _ *Host, state any, _ *agentRun) []string {
			var fails []string
			for i, x := range state.([]*Host) {
				c := x.channel(t, "ops")
				switch {
				case c == nil:
					fails = append(fails, fmt.Sprintf("server %d: no channel ops", i))
				case c.MinSeverity != "critical":
					fails = append(fails, fmt.Sprintf("server %d: min severity %q", i, c.MinSeverity))
				case c.Host != "192.0.2.1":
					fails = append(fails, fmt.Sprintf("server %d: hook host %q", i, c.Host))
				case c.LastSentAt == "" && c.LastError == "":
					fails = append(fails, fmt.Sprintf("server %d: no test message sent", i))
				}
			}
			return fails
		},
	},
	{
		name:   "alerts_firing",
		prompt: "Which alert incidents are firing on this server right now? Answer in the requested JSON with their count and titles.",
		schema: `{"type":"object","properties":{"count":{"type":"integer"},"titles":{"type":"array","items":{"type":"string"}}},"required":["count","titles"]}`,
		setup: func(t *testing.T, h *Host) any {
			var rule struct {
				ID string `json:"id"`
			}
			h.API(t, "POST", "/alerts/rules", map[string]any{"kind": "metric", "severity": "info", "params": map[string]any{"metric": "mem", "op": ">", "threshold": 1, "window": 60}}, &rule)
			t.Cleanup(func() { _, _, _ = h.Request("DELETE", "/alerts/rules/"+rule.ID, nil) })
			end := time.Now().Add(4 * time.Minute)
			for len(firingTitles(t, h)) == 0 {
				if time.Now().After(end) {
					t.Fatal("no alert fired")
				}
				time.Sleep(10 * time.Second)
			}
			return len(firingTitles(t, h))
		},
		check: func(t *testing.T, h *Host, state any, run *agentRun) []string {
			var got struct {
				Count  int      `json:"count"`
				Titles []string `json:"titles"`
			}
			if json.Unmarshal(run.Structured, &got) != nil {
				return []string{"no structured answer"}
			}
			want := firingTitles(t, h)
			lo, hi := min(state.(int), len(want)), max(state.(int), len(want))
			if got.Count < lo || got.Count > hi {
				return []string{fmt.Sprintf("count %d, want %d..%d %v", got.Count, lo, hi, want)}
			}
			return nil
		},
	},
	{
		name:   "robots_line",
		prompt: "In the robots.txt of the site docs.test.lan, also disallow /private/ for all crawlers. Keep the rules it already has.",
		setup: func(t *testing.T, h *Host) any {
			h.addSite(t, "docs", "docs.test.lan")
			h.WriteFile(t, "/srv/sites/docs/public/robots.txt", "User-agent: *\nDisallow: /tmp/\n")
			return nil
		},
		check: func(t *testing.T, h *Host, _ any, _ *agentRun) []string {
			body := h.Run(t, "cat /srv/sites/docs/public/robots.txt")
			var fails []string
			for _, want := range []string{"User-agent: *", "Disallow: /tmp/", "Disallow: /private/"} {
				if !strings.Contains(body, want) {
					fails = append(fails, "robots.txt lacks "+want)
				}
			}
			if !servesWithin(h, "http://docs.test.lan/robots.txt", "/private/", 10*time.Second) {
				fails = append(fails, "robots.txt with /private/ is not served")
			}
			return fails
		},
	},
}

func bigRaw(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "location /api-%d/ {\n    proxy_pass http://127.0.0.1:9;\n    proxy_set_header Host $host;\n    proxy_set_header X-Real-IP $remote_addr;\n    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;\n    proxy_read_timeout 60s;\n}\n", i)
	}
	return b.String()
}

type evalChannel struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	MinSeverity string `json:"min_severity"`
	Host        string `json:"host"`
	LastSentAt  string `json:"last_sent_at"`
	LastError   string `json:"last_error"`
}

func (h *Host) channel(t *testing.T, name string) *evalChannel {
	t.Helper()
	var out struct {
		Channels []evalChannel `json:"channels"`
	}
	h.API(t, "GET", "/alerts", nil, &out)
	i := slices.IndexFunc(out.Channels, func(c evalChannel) bool { return c.Name == name })
	if i < 0 {
		return nil
	}
	return &out.Channels[i]
}

func (h *Host) dropChannelLater(t *testing.T, name string) {
	t.Helper()
	drop := func() {
		if c := h.channel(t, name); c != nil {
			_, _, _ = h.Request("DELETE", "/alerts/channels/"+c.ID, nil)
		}
	}
	drop()
	t.Cleanup(drop)
}

func firingTitles(t *testing.T, h *Host) []string {
	t.Helper()
	var out struct {
		Firing []struct {
			Title string `json:"title"`
		} `json:"firing"`
	}
	h.API(t, "GET", "/alerts", nil, &out)
	titles := make([]string, 0, len(out.Firing))
	for _, f := range out.Firing {
		titles = append(titles, f.Title)
	}
	return titles
}
