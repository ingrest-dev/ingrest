package firewall

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
)

const (
	guardEvery = 30 * time.Second
	guardSSH   = 4
	guardChain = 4
	netRetry   = 10 * time.Minute
	driftNote  = time.Hour
)

type nftObjects struct {
	Nftables []map[string]json.RawMessage `json:"nftables"`
}

type nftChain struct {
	Family string `json:"family"`
	Table  string `json:"table"`
	Name   string `json:"name"`
	Hook   string `json:"hook"`
	Policy string `json:"policy"`
}

func (s *Service) guard(ctx context.Context, tick int) {
	if !s.mu.TryLock() {
		return
	}
	repair := s.guardLocked(ctx, tick)
	s.mu.Unlock()
	for _, kind := range repair {
		slog.Warn("container network rules were removed outside the panel", "runtime", kind)
		if err := s.env.RepairNetwork(ctx, kind); err != nil {
			slog.Error("recreate container network rules", "runtime", kind, "err", err)
			continue
		}
		s.mu.Lock()
		s.netFixed[kind] = true
		s.mu.Unlock()
	}
}

func (s *Service) guardLocked(ctx context.Context, tick int) []string {
	if !s.nft.Available() {
		return nil
	}
	confirmed, pending, err := s.load(ctx)
	if err != nil {
		return nil
	}
	cfg := effective(confirmed, pending)
	s.guardForwards(ctx, cfg)
	s.refreshWorkloadsLocked(ctx, cfg)
	if !cfg.Enabled {
		return s.guardOff(ctx, cfg, tick)
	}
	if up := s.earlyUplinks(ctx); ctx.Err() == nil && !slices.Equal(up, s.renderedUplinks) {
		slog.Info("firewall uplinks changed, reloading the early drop stage", "uplinks", up)
		s.live = nil
		if err := s.installConfig(ctx, cfg); err != nil {
			slog.Error("reload firewall for new uplinks", "err", err)
		}
		return nil
	}
	code := ""
	if n, err := s.ruleCount(ctx); err != nil {
		code = "firewall_removed"
	} else if s.rules < 0 {
		s.rules = n
	} else if s.rules > 0 && n != s.rules {
		code = "firewall_changed"
	}
	var args []string
	if code == "" && tick%guardSSH == 0 && s.env.SSHPorts != nil && s.lastSSH != nil {
		if ports, err := s.env.SSHPorts(ctx); err == nil && !slices.Equal(ports, s.lastSSH) {
			code = "firewall_ssh"
			for _, p := range ports {
				args = append(args, strconv.Itoa(p))
			}
			args = []string{strings.Join(args, ", ")}
		}
	}
	if code != "" {
		slog.Warn("firewall changed outside the panel, restoring", "change", code)
		if code != "firewall_ssh" {
			s.live = nil
		}
		err := s.installConfig(ctx, cfg)
		if err != nil {
			slog.Error("restore firewall", "err", err)
		}
		if rulesLoaded(err) {
			s.env.Drift.Note(drift.Item{Key: "firewall." + code, Code: code, Args: args, Link: "/firewall"}, driftNote)
		}
	}
	if code == "" && (s.setsStale || s.live != nil && s.now().Sub(s.liveAt) >= ListRefresh) {
		s.resyncSets(ctx, cfg)
	}
	if code != "" || tick%guardChain == 0 {
		return s.checkChains(ctx, true)
	}
	return nil
}

func (s *Service) guardOff(ctx context.Context, cfg Config, tick int) []string {
	s.env.Drift.Clear("firewall.other")
	if _, err := s.ruleCount(ctx); err == nil {
		slog.Warn("firewall is off but its table is loaded, removing it")
		if err := s.installConfig(ctx, cfg); err != nil {
			slog.Error("remove firewall table", "err", err)
		}
	}
	if tick%guardChain != 0 {
		return nil
	}
	return s.checkChains(ctx, false)
}

func (s *Service) ruleCount(ctx context.Context) (int, error) {
	out, err := s.nft.Run(ctx, "", "-j", "-t", "list", "table", "inet", Table)
	if err != nil {
		return 0, err
	}
	var doc nftObjects
	if len(out) == 0 {
		return 0, nil
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return 0, err
	}
	n := 0
	for _, o := range doc.Nftables {
		if _, ok := o["rule"]; ok {
			n++
		}
	}
	return n, nil
}

func (s *Service) checkChains(ctx context.Context, enabled bool) []string {
	out, err := s.nft.Run(ctx, "", "-j", "list", "chains")
	if err != nil || len(out) == 0 {
		return nil
	}
	var doc nftObjects
	if json.Unmarshal(out, &doc) != nil {
		return nil
	}
	if name := otherFirewall(doc); name != "" && enabled {
		s.env.Drift.Set(drift.Item{Key: "firewall.other", Code: "firewall_other", Args: []string{name}, Link: "/firewall"})
	} else {
		s.env.Drift.Clear("firewall.other")
	}
	if s.env.RepairNetwork == nil {
		return nil
	}
	var repair []string
	for kind, present := range networkRules(doc) {
		switch {
		case present:
			s.netSeen[kind] = true
			delete(s.netRepaired, kind)
			delete(s.netFixed, kind)
			s.env.Drift.Clear("network." + kind)
		case s.netFixed[kind]:
		case (s.netSeen[kind] || s.env.NetworkExpected != nil && s.env.NetworkExpected(ctx, kind)) && s.now().Sub(s.netRepaired[kind]) > netRetry:
			s.netRepaired[kind] = s.now()
			repair = append(repair, kind)
		}
	}
	slices.Sort(repair)
	return repair
}

func networkRules(doc nftObjects) map[string]bool {
	out := map[string]bool{"docker": false}
	for _, o := range doc.Nftables {
		raw, ok := o["chain"]
		if !ok {
			continue
		}
		var c nftChain
		if json.Unmarshal(raw, &c) != nil {
			continue
		}
		if c.Family == "ip" && c.Name == "DOCKER" || c.Table == "docker-bridges" {
			out["docker"] = true
		}
	}
	return out
}

func otherFirewall(doc nftObjects) string {
	ufw, drop := false, ""
	for _, o := range doc.Nftables {
		raw, ok := o["chain"]
		if !ok {
			continue
		}
		var c nftChain
		if json.Unmarshal(raw, &c) != nil || c.Table == Table && c.Family == "inet" {
			continue
		}
		if c.Table == "firewalld" {
			return "firewalld"
		}
		ufw = ufw || strings.HasPrefix(c.Name, "ufw-") || strings.HasPrefix(c.Name, "ufw6-")
		if c.Hook == "input" && c.Policy == "drop" && drop == "" {
			drop = "nftables " + c.Family + " " + c.Table
		}
	}
	if drop != "" && ufw {
		return "ufw"
	}
	return drop
}
