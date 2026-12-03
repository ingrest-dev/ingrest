package firewall

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/drift"
)

const onlyKeepShare = 0.5

func onlySet(src string) bool {
	return strings.HasPrefix(src, countryPrefix) || strings.HasPrefix(src, asnPrefix) || strings.HasPrefix(src, listPrefix)
}

func (c Config) onlySources() []string {
	var out []string
	for _, r := range c.Rules {
		if r.Disabled || r.Action != "only" {
			continue
		}
		for _, src := range r.Sources {
			if onlySet(src) && !slices.Contains(out, src) {
				out = append(out, src)
			}
		}
	}
	for _, r := range c.Outbound {
		if r.Disabled || r.Action != "only" {
			continue
		}
		for _, dst := range r.Destinations {
			if onlySet(dst) && !slices.Contains(out, dst) {
				out = append(out, dst)
			}
		}
	}
	for _, a := range c.Access {
		for _, src := range a.Sources {
			if onlySet(src) && !slices.Contains(out, src) {
				out = append(out, src)
			}
		}
	}
	return out
}

func (in renderInput) sourcePrefixes(src string) []netip.Prefix {
	if code, ok := strings.CutPrefix(src, countryPrefix); ok {
		return in.Countries[code]
	}
	if id, ok := strings.CutPrefix(src, listPrefix); ok {
		return in.Lists[id]
	}
	n, _ := strconv.ParseUint(strings.TrimPrefix(src, asnPrefix), 10, 32)
	return in.ASNs[uint32(n)]
}

func (in *renderInput) setSource(src string, list []netip.Prefix) {
	if code, ok := strings.CutPrefix(src, countryPrefix); ok {
		in.Countries = withKey(in.Countries, code, list)
		return
	}
	if id, ok := strings.CutPrefix(src, listPrefix); ok {
		in.Lists = withKey(in.Lists, id, list)
		return
	}
	n, _ := strconv.ParseUint(strings.TrimPrefix(src, asnPrefix), 10, 32)
	in.ASNs = withKey(in.ASNs, uint32(n), list)
}

func withKey[K comparable](m map[K][]netip.Prefix, key K, list []netip.Prefix) map[K][]netip.Prefix {
	if m == nil {
		m = map[K][]netip.Prefix{}
	}
	m[key] = list
	return m
}

func sourceName(cfg Config, src string) string {
	id, ok := strings.CutPrefix(src, listPrefix)
	if !ok {
		return strings.TrimPrefix(src, "@")
	}
	if i := slices.IndexFunc(cfg.Lists, func(l IPList) bool { return l.ID == id }); i >= 0 {
		return cfg.Lists[i].Name
	}
	return id
}

func addressShare(list []netip.Prefix) (v4, v6 float64) {
	for _, p := range list {
		if p.Addr().Is4() {
			v4 += math.Pow(2, float64(32-p.Bits()))
		} else {
			v6 += math.Pow(2, float64(max(64-p.Bits(), 0)))
		}
	}
	return v4, v6
}

func (s *Service) protected(ctx context.Context) []netip.Addr {
	if s.env.Protected == nil {
		return nil
	}
	out := s.env.Protected(ctx)
	for i, ip := range out {
		out[i] = ip.WithZone("")
	}
	return out
}

func shrunk(list, kept []netip.Prefix) bool {
	l4, l6 := addressShare(list)
	k4, k6 := addressShare(kept)
	return l4 < k4*onlyKeepShare || l6 < k6*onlyKeepShare
}

func (s *Service) onlyPath(src string) string {
	name := strings.NewReplacer("@", "", ":", "_").Replace(src)
	return filepath.Join(s.env.ListsDir, "only", name+".json")
}

func (s *Service) readOnly(src string) []netip.Prefix {
	data, err := os.ReadFile(s.onlyPath(src))
	if err != nil {
		return nil
	}
	var out []netip.Prefix
	if err := json.Unmarshal(data, &out); err != nil {
		slog.Warn("firewall snapshot", "source", src, "err", err)
		return nil
	}
	return out
}

func (s *Service) holdOnly(cfg Config, in *renderInput) {
	if s.env.ListsDir == "" || s.acceptData.Load() {
		return
	}
	held := []string{}
	for _, src := range cfg.onlySources() {
		kept := s.readOnly(src)
		if shrunk(in.sourcePrefixes(src), kept) {
			in.setSource(src, kept)
			held = append(held, sourceName(cfg, src))
		}
	}
	s.reportHeld(held)
}

func (s *Service) reportHeld(held []string) {
	s.held.Store(&held)
	if s.env.Drift == nil {
		return
	}
	if len(held) == 0 {
		s.env.Drift.Clear("firewall.only_shrunk")
		return
	}
	s.env.Drift.Set(drift.Item{Key: "firewall.only_shrunk", Code: "only_shrunk", Args: []string{strings.Join(held, ", ")}, Link: "/firewall"})
}

func (s *Service) saveOnly(ctx context.Context, cfg Config) error {
	sources := cfg.onlySources()
	if s.env.ListsDir == "" || len(sources) == 0 {
		return nil
	}
	in := s.freshData(ctx, cfg)
	if err := os.MkdirAll(filepath.Dir(s.onlyPath(sources[0])), 0o700); err != nil {
		return err
	}
	var errs []error
	for _, src := range sources {
		list := in.sourcePrefixes(src)
		if kept := s.readOnly(src); !s.acceptData.Load() && shrunk(list, kept) {
			continue
		}
		data, err := json.Marshal(list)
		if err == nil {
			err = os.WriteFile(s.onlyPath(src), data, 0o600)
		}
		errs = append(errs, err)
	}
	if s.acceptData.Load() {
		s.reportHeld(nil)
	}
	return errors.Join(errs...)
}

func (s *Service) freshData(ctx context.Context, cfg Config) renderInput {
	countries, err := s.countries(cfg)
	if err != nil {
		slog.Warn("firewall country sets are empty", "err", err)
	}
	asns, err := s.asns(cfg)
	if err != nil {
		slog.Warn("firewall ASN sets are empty", "err", err)
	}
	return renderInput{Config: cfg, Countries: countries, ASNs: asns, Lists: s.listPrefixes(ctx, cfg)}
}

func (in renderInput) holdsNothing(r Rule, list []string) bool {
	return !slices.ContainsFunc(list, func(src string) bool {
		return !onlySet(src) || slices.ContainsFunc(in.sourcePrefixes(src), func(p netip.Prefix) bool { return r.matchesFamily(p.Addr().Is6()) })
	})
}

func (s *Service) checkOnly(ctx context.Context, cfg Config) error {
	in := s.freshData(ctx, cfg)
	for i, r := range cfg.Rules {
		if !r.Disabled && r.Action == "only" && in.holdsNothing(r, r.Sources) {
			return invalid(fmt.Sprintf("rules[%d].sources", i), "these sources hold no addresses yet, so the rule would drop everyone; load the data first")
		}
	}
	for i, r := range cfg.Outbound {
		if !r.Disabled && r.Action == "only" && in.holdsNothing(Rule{}, r.Destinations) {
			return invalid(fmt.Sprintf("outbound[%d].destinations", i), "these destinations hold no addresses yet, so the rule would drop everything; load the data first")
		}
	}
	for i, a := range cfg.Access {
		for j, src := range a.Sources {
			if onlySet(src) && len(in.sourcePrefixes(src)) == 0 {
				return invalid(fmt.Sprintf("access[%d].sources[%d]", i, j), "%s holds no addresses yet: check the number or name, or load the data first", sourceName(cfg, src))
			}
		}
	}
	return nil
}

func onlyOnEssential(cfg, before Config, ess []Port) error {
	for i, r := range cfg.Rules {
		if r.Disabled || r.Action != "only" || keptOnly(before, r) {
			continue
		}
		for _, p := range ess {
			if portMatches(r, p.Protocol, p.Port) {
				return invalid(fmt.Sprintf("rules[%d].ports", i), "%d/%s is an essential port (%s); restrict it in its own row instead", p.Port, p.Protocol, p.Reason)
			}
		}
	}
	return nil
}

func keptOnly(before Config, r Rule) bool {
	return r.ID != "" && slices.ContainsFunc(before.Rules, func(b Rule) bool {
		return b.ID == r.ID && !b.Disabled && b.Action == r.Action && cmp.Or(b.Protocol, "tcp") == r.Protocol && samePorts(b.Ports, r.Ports) && b.Interface == r.Interface && cmp.Or(b.Family, FamilyAny) == r.Family
	})
}

func samePorts(stored, ports string) bool {
	p, err := parsePorts(stored)
	return err == nil && joinPorts(p) == ports
}

func (s *Service) AcceptData(ctx context.Context) (*Change, error) {
	s.mu.Lock()
	confirmed, pending, err := s.load(ctx)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.acceptData.Store(true)
	s.mu.Unlock()
	ch, err := s.Apply(ctx, effective(confirmed, pending), false)
	if err != nil {
		s.mu.Lock()
		s.acceptData.Store(false)
		s.mu.Unlock()
	}
	return ch, err
}
