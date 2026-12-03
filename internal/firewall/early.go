package firewall

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const (
	chainEarly      = "early"
	chainEarlyNew   = "early_new"
	chainEarlyIntel = "early_intel"
	earlyPriority   = -500
)

func earlyChains(w *writer, in renderInput) {
	if len(in.Uplinks) == 0 {
		return
	}
	devices := make([]string, len(in.Uplinks))
	for i, d := range in.Uplinks {
		devices[i] = strconv.Quote(d)
	}
	w.open("chain %s", chainEarly)
	w.line("type filter hook ingress devices = { %s } priority %d; policy accept;", strings.Join(devices, ", "), earlyPriority)
	w.line("tcp flags & (syn | ack) == syn jump %s", chainEarlyNew)
	ports := earlyUDP(in)
	if len(ports) > 0 {
		w.line("udp dport { %s } jump %s", strings.Join(ports, ", "), chainEarlyNew)
	}
	if skip := replyPorts(in.Ephemeral, ports); len(skip) > 0 {
		w.line("udp dport != { %s } jump %s", strings.Join(skip, ", "), chainEarlyNew)
	}
	w.line("icmp type echo-request jump %s", chainEarlyNew)
	w.line("icmpv6 type echo-request jump %s", chainEarlyNew)
	w.close()

	w.open("chain %s", chainEarlyNew)
	w.line("ip saddr @%s4 accept", SetAllow)
	w.line("ip6 saddr @%s6 accept", SetAllow)
	v := w.verdict("drop", KeyBlocklist)
	w.line("ip saddr @%s4 counter %s comment %q", SetBlock, v, KeyBlocklist)
	w.line("ip6 saddr @%s6 counter %s comment %q", SetBlock, v, KeyBlocklist)
	if in.Config.Containers && in.hasIntel() {
		earlyPeers(w, in.Peers)
	}
	if in.hasIntel() {
		w.line("goto %s", chainEarlyIntel)
	}
	w.close()

	if !in.hasIntel() {
		return
	}
	w.open("chain %s", chainEarlyIntel)
	w.field("exceptions")
	sourceLines(w, in.Config, Rule{}, in.Config.Exceptions, "", "return")
	trustedSkip(w, in, false)
	w.field("acme_window")
	w.line("tcp dport @%s return", setACME)
	w.line("goto %s", chainIntelDrop)
	w.close()
}

func earlyUDP(in renderInput) []string {
	var out []string
	add := func(p string) {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	for _, p := range in.Essentials {
		if p.Protocol == "udp" {
			add(strconv.Itoa(p.Port))
		}
	}
	for _, r := range in.Config.Rules {
		if r.Disabled || r.Action != "accept" && r.Action != "only" || r.Protocol != "udp" && r.Protocol != "any" {
			continue
		}
		for p := range strings.SplitSeq(r.Ports, ",") {
			add(strings.TrimSpace(p))
		}
	}
	for _, f := range in.Config.Forwards {
		if !f.Disabled && f.Protocol == "udp" {
			add(fmt.Sprint(f.Port))
		}
	}
	slices.SortFunc(out, func(a, b string) int { return portStart(a) - portStart(b) })
	return out
}

func replyPorts(ephemeral [2]int, served []string) []string {
	if ephemeral[0] <= 0 || ephemeral[1] < ephemeral[0] {
		return nil
	}
	spans := [][2]int{ephemeral}
	for _, p := range served {
		head, tail, ok := strings.Cut(p, "-")
		lo, err := strconv.Atoi(head)
		if err != nil {
			continue
		}
		hi := lo
		if ok {
			if hi, err = strconv.Atoi(tail); err != nil {
				continue
			}
		}
		spans = append(spans, [2]int{lo, hi})
	}
	slices.SortFunc(spans, func(a, b [2]int) int { return a[0] - b[0] })
	merged := spans[:1]
	for _, sp := range spans[1:] {
		last := &merged[len(merged)-1]
		if sp[0] <= last[1]+1 {
			last[1] = max(last[1], sp[1])
			continue
		}
		merged = append(merged, sp)
	}
	out := make([]string, len(merged))
	for i, sp := range merged {
		out[i] = strconv.Itoa(sp[0])
		if sp[1] > sp[0] {
			out[i] += "-" + strconv.Itoa(sp[1])
		}
	}
	return out
}

func portStart(p string) int {
	head, _, _ := strings.Cut(p, "-")
	n, _ := strconv.Atoi(head)
	return n
}

func earlyPeers(w *writer, peers []PeerPort) {
	for _, p := range peers {
		v4, v6 := p.addrs()
		if len(v4) > 0 {
			w.line("ip saddr { %s } tcp dport %d accept", strings.Join(v4, ", "), p.Port)
		}
		if len(v6) > 0 {
			w.line("ip6 saddr { %s } tcp dport %d accept", strings.Join(v6, ", "), p.Port)
		}
	}
}
