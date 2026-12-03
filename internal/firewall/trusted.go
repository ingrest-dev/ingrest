package firewall

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/minisign"
)

const (
	TrustedBotsURL = minisign.TrustedBotsBase + "trusted-bots.txt"
	fireHOLBase    = "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/"

	trustedID  = "trusted-bots"
	setTrusted = "trusted_bots"
	KeyTrusted = "trusted_bots"
)

var signedLists = map[string]string{TrustedBotsURL: minisign.TrustedBotsKey}

var trustedList = IPList{ID: trustedID, Name: "Trusted bots", Use: listSource}

var movedLists = map[string]string{
	"https://www.spamhaus.org/drop/drop_v4.json":              fireHOLBase + "spamhaus_drop.netset",
	"https://iplists.firehol.org/files/firehol_level1.netset": fireHOLBase + "firehol_level1.netset",
	"https://check.torproject.org/torbulkexitlist":            fireHOLBase + "tor_exits.ipset",
}

func moveLists(c *Config) bool {
	moved := false
	for i, l := range c.Lists {
		to, ok := movedLists[l.URL]
		if !ok || slices.ContainsFunc(c.Lists, func(o IPList) bool { return o.URL == to }) {
			continue
		}
		c.Lists[i].URL = to
		moved = true
	}
	return moved
}

func dropTrustedRefs(c *Config) bool {
	changed := false
	for _, l := range slices.Clone(c.Lists) {
		if l.URL != TrustedBotsURL || !l.source() {
			continue
		}
		tag := listPrefix + l.ID
		isTag := func(e string) bool { return e == tag }
		if slices.Contains(c.Exceptions, tag) {
			c.Exceptions = slices.DeleteFunc(c.Exceptions, isTag)
			changed = true
		}
		for i, a := range c.Access {
			if c.TrustedBotsOff || !sitePort(a.Service) || !slices.Contains(a.Sources, tag) {
				continue
			}
			if rest := slices.DeleteFunc(slices.Clone(a.Sources), isTag); geoSources(rest) {
				c.Access[i].Sources = rest
				changed = true
			}
		}
		if !referenced(*c, tag) {
			c.Lists = slices.DeleteFunc(c.Lists, func(o IPList) bool { return o.ID == l.ID })
			changed = true
		}
	}
	if len(c.Exceptions) == 0 {
		c.Exceptions = nil
	}
	if len(c.Lists) == 0 {
		c.Lists = nil
	}
	return changed
}

func referenced(c Config, tag string) bool {
	has := func(srcs []string) bool { return slices.Contains(srcs, tag) }
	return has(c.Exceptions) ||
		slices.ContainsFunc(c.Rules, func(r Rule) bool { return has(r.Sources) }) ||
		slices.ContainsFunc(c.Outbound, func(r OutboundDeny) bool { return has(r.Destinations) }) ||
		slices.ContainsFunc(c.Access, func(a PortAccess) bool { return has(a.Sources) })
}

func trustedListRef(c *Config, src string) bool {
	id, ok := strings.CutPrefix(src, listPrefix)
	return ok && slices.ContainsFunc(c.Lists, func(l IPList) bool { return l.ID == id && l.URL == TrustedBotsURL })
}

func sitePort(service string) bool {
	return service == ServiceWeb || strings.HasPrefix(service, siteServicePfx)
}

func geoSources(sources []string) bool {
	return slices.ContainsFunc(sources, func(s string) bool {
		return strings.HasPrefix(s, countryPrefix) || strings.HasPrefix(s, asnPrefix)
	})
}

func (c Config) trustedNeeded() bool {
	if c.TrustedBotsOff {
		return false
	}
	if (renderInput{Config: c}).hasIntel() {
		return true
	}
	return slices.ContainsFunc(c.Access, func(a PortAccess) bool { return sitePort(a.Service) && geoSources(a.Sources) })
}

func (s *Service) fetchLists(c Config) []IPList {
	if s.trustedURL == "" || !c.trustedNeeded() {
		return c.Lists
	}
	l := trustedList
	l.URL = s.trustedURL
	return append(slices.Clone(c.Lists), l)
}

func (in renderInput) bots() []netip.Prefix {
	if !in.Config.trustedNeeded() {
		return nil
	}
	return in.Lists[trustedID]
}

func (in renderInput) sitePorts() (tcp, udp []int) {
	for _, p := range in.Essentials {
		if !sitePort(p.Service) {
			continue
		}
		if p.Protocol == "udp" {
			udp = append(udp, p.Port)
		} else {
			tcp = append(tcp, p.Port)
		}
	}
	return tcp, udp
}

func trustedSkip(w *writer, in renderInput, local bool) {
	if len(in.bots()) == 0 {
		return
	}
	tcp, udp := in.sitePorts()
	if len(tcp) == 0 && len(udp) == 0 {
		return
	}
	dst, verdict := "", "return"
	if local {
		dst, verdict = "fib daddr type local ", fmt.Sprintf("counter return comment %q", KeyTrusted)
	}
	w.field(KeyTrusted)
	if len(tcp) > 0 {
		sourceLines(w, in.Config, Rule{}, []string{"@" + setTrusted}, "tcp dport "+portSet(tcp)+" "+dst, verdict)
	}
	if len(udp) > 0 {
		sourceLines(w, in.Config, Rule{}, []string{"@" + setTrusted}, "udp dport "+portSet(udp)+" "+dst, verdict)
	}
}

func trustedAccess(w *writer, in renderInput, p Port, match string) {
	if len(in.bots()) > 0 && sitePort(p.Service) && geoSources(p.Sources) {
		sourceLines(w, in.Config, Rule{}, []string{"@" + setTrusted}, match, "accept")
	}
}

func (in accessInput) trustedBot() bool {
	if in.forward || !in.cfg.trustedNeeded() || !inAny(in.lists[trustedID], in.caller.IP) {
		return false
	}
	proto := protoOf(in.proto)
	return slices.ContainsFunc(in.ess, func(p Port) bool { return sitePort(p.Service) && p.Protocol == proto && p.Port == in.port })
}

type FirewallTrustedBots struct {
	URL       string     `json:"url"`
	Needed    bool       `json:"needed" doc:"Whether the list is in use: the setting is on and a country restriction, block list or site access by country or ASN exists"`
	Entries   int        `json:"entries" doc:"Prefixes in the loaded copy"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	SignedAt  *time.Time `json:"signed_at,omitempty" doc:"When the publisher signed the loaded copy"`
	Error     string     `json:"error,omitempty" doc:"Why the last download failed; a loaded copy stays in use"`
}

func (s *Service) trustedStatus(ctx context.Context, cfg Config) (FirewallTrustedBots, error) {
	out := FirewallTrustedBots{URL: TrustedBotsURL, Needed: cfg.trustedNeeded()}
	states, err := s.listStates(ctx)
	if err != nil {
		return out, err
	}
	st, ok := states[trustedID]
	if !ok {
		return out, nil
	}
	out.Entries, out.UpdatedAt, out.Error = st.Entries, st.UpdatedAt, st.Error
	if st.Signed > 0 {
		at := time.Unix(st.Signed, 0).UTC()
		out.SignedAt = &at
	}
	return out, nil
}

func (s *Service) TrustedBotsOn(ctx context.Context) bool {
	s.mu.Lock()
	cfg, _, err := s.load(ctx)
	s.mu.Unlock()
	return err == nil && !cfg.TrustedBotsOff
}
