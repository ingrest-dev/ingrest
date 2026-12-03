package metrics

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/edge"
)

type EdgeSource interface {
	Stats(ctx context.Context, stream bool) (*edge.Stats, error)
	Usage(ctx context.Context) edge.EdgeUsage
}

func (s *Service) SetEdge(e EdgeSource) { s.edge = e }

type promWriter struct {
	b     strings.Builder
	typed map[string]bool
}

func (p *promWriter) metric(name, kind, help string, v float64, labels ...string) {
	if p.typed == nil {
		p.typed = map[string]bool{}
	}
	if !p.typed[name] {
		p.typed[name] = true
		fmt.Fprintf(&p.b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
	}
	p.b.WriteString(name)
	for i := 0; i+1 < len(labels); i += 2 {
		sep := ","
		if i == 0 {
			sep = "{"
		}
		fmt.Fprintf(&p.b, "%s%s=%q", sep, labels[i], labels[i+1])
	}
	if len(labels) > 1 {
		p.b.WriteByte('}')
	}
	fmt.Fprintf(&p.b, " %s\n", strconv.FormatFloat(v, 'g', -1, 64))
}

type peerFamily struct {
	name, kind, help, field string
	scale                   float64
}

var peerFamilies = []peerFamily{
	{"ingrest_upstream_requests_total", "counter", "Requests sent to an upstream server.", "req", 1},
	{"ingrest_upstream_failures_total", "counter", "Failed attempts (connection errors, 502 and 504).", "fails", 1},
	{"ingrest_upstream_response_seconds_sum", "counter", "Sum of upstream response times (connect time for streams).", "rt", 0.001},
	{"ingrest_upstream_response_seconds_count", "counter", "Number of timed upstream responses.", "rtn", 1},
	{"ingrest_upstream_sent_bytes_total", "counter", "Bytes sent to an upstream server.", "sent", 1},
	{"ingrest_upstream_received_bytes_total", "counter", "Bytes received from an upstream server.", "recv", 1},
	{"ingrest_upstream_active", "gauge", "Requests in flight to an upstream server (Lua balancer only).", "active", 1},
}

func (s *Service) writeEdge(ctx context.Context, p *promWriter) {
	if s.edge == nil {
		return
	}
	u := s.edge.Usage(ctx)
	if u.Error != "" {
		return
	}
	if c := u.Connections; c != nil {
		p.metric("ingrest_edge_connections_accepted_total", "counter", "Client connections accepted by the web server.", float64(c.Accepted))
		p.metric("ingrest_edge_connections_dropped_total", "counter", "Client connections dropped by the web server.", float64(c.Dropped))
		p.metric("ingrest_edge_connections", "gauge", "Open client connections by state.", float64(c.Active-c.Idle), "state", "active")
		p.metric("ingrest_edge_connections", "gauge", "Open client connections by state.", float64(c.Idle), "state", "idle")
	}
	for _, z := range u.Zones {
		p.metric("ingrest_edge_shm_used_bytes", "gauge", "Used bytes of a web server shared memory zone.", float64(z.Used), "zone", z.Name)
	}
	type peer struct {
		subsystem, upstream, server string
		c                           map[string]int64
	}
	var peers []peer
	cache := map[string]map[string]int64{}
	for _, stream := range []bool{false, true} {
		st, err := s.edge.Stats(ctx, stream)
		if err != nil {
			continue
		}
		sub := "http"
		if stream {
			sub = "stream"
		}
		for name, servers := range st.Peers {
			for addr, c := range servers {
				peers = append(peers, peer{sub, name, addr, c})
			}
		}
		if !stream {
			cache = st.Cache
		}
	}
	slices.SortFunc(peers, func(a, b peer) int {
		return strings.Compare(a.subsystem+a.upstream+"|"+a.server, b.subsystem+b.upstream+"|"+b.server)
	})
	labels := func(pe peer, extra ...string) []string {
		return append([]string{"subsystem", pe.subsystem, "upstream", pe.upstream, "server", pe.server}, extra...)
	}
	for _, f := range peerFamilies {
		for _, pe := range peers {
			v := float64(pe.c[f.field]) * f.scale
			if f.field == "active" {
				v = max(v, 0)
			}
			p.metric(f.name, f.kind, f.help, v, labels(pe)...)
		}
	}
	for _, pe := range peers {
		for _, class := range []string{"1xx", "2xx", "3xx", "4xx", "5xx"} {
			if n := pe.c[class]; n > 0 {
				p.metric("ingrest_upstream_responses_total", "counter", "Upstream responses by status class.", float64(n), labels(pe, "class", class)...)
			}
		}
	}
	for _, pe := range peers {
		up := 1.0
		if pe.c["unhealthy"] > 0 || pe.c["down"] > 0 {
			up = 0
		}
		p.metric("ingrest_upstream_up", "gauge", "0 while a server fails active health checks or is marked down after errors.", up, labels(pe)...)
	}
	for _, site := range slices.Sorted(maps.Keys(cache)) {
		for _, status := range slices.Sorted(maps.Keys(cache[site])) {
			p.metric("ingrest_cache_requests_total", "counter", "Proxy cache lookups by status.", float64(cache[site][status]), "site", site, "status", status)
		}
	}
}
