package firewall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
)

const (
	ForwardTable = "ingrest-forward"
	ForwardUnit  = "ingrest-forward.service"

	maxForwards     = 100
	dockerUserChain = "DOCKER-USER"
	dockerDaemon    = "/etc/docker/daemon.json"
	dockerNftTable  = "docker-bridges"
	dockerRuleTag   = "ingrest-forward-"
	forwardNft      = "forward.nft"
	forwardRules    = "forward.json"
	forwardSysctl   = "/etc/sysctl.d/60-ingrest-forward.conf"
	forwardUnitPath = "/etc/systemd/system/" + ForwardUnit
	ipv4Forward     = "net.ipv4.ip_forward"
	ipv6Forward     = "net.ipv6.conf.all.forwarding"
	previousMark    = "# previous "
)

type Forward struct {
	ID         string `json:"id,omitempty" doc:"Assigned on save"`
	Disabled   bool   `json:"disabled,omitempty"`
	Comment    string `json:"comment,omitempty" maxLength:"128"`
	Interface  string `json:"interface,omitempty" maxLength:"15" example:"eth0" doc:"Match only traffic arriving on this interface; empty matches every interface"`
	Protocol   string `json:"protocol" enum:"tcp,udp"`
	Port       int    `json:"port" minimum:"1" maximum:"65535" doc:"Port on this server"`
	TargetAddr string `json:"target_addr,omitempty" maxLength:"64" doc:"Address to forward to; empty keeps the traffic on this server"`
	TargetPort int    `json:"target_port" minimum:"1" maximum:"65535"`
}

type CmdFunc func(ctx context.Context, name string, args ...string) ([]byte, error)

func OSCmd(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func (f Forward) remote() bool { return f.TargetAddr != "" }

func activeForwards(list []Forward) []Forward {
	return slices.DeleteFunc(slices.Clone(list), func(f Forward) bool { return f.Disabled })
}

func normalizeForwards(c *Config) error {
	if len(c.Forwards) > maxForwards {
		return invalid("forwards", "at most %d forwards", maxForwards)
	}
	seen := map[string]bool{}
	for i := range c.Forwards {
		r := &c.Forwards[i]
		f := fmt.Sprintf("forwards[%d]", i)
		if err := normalizeEntry(f, seen, &r.ID, &r.Comment, r.Interface); err != nil {
			return err
		}
		if r.Protocol == "" {
			r.Protocol = "tcp"
		}
		if r.Protocol != "tcp" && r.Protocol != "udp" {
			return invalid(f+".protocol", "must be tcp or udp")
		}
		if r.Port < 1 || r.Port > 65535 {
			return invalid(f+".port", "must be between 1 and 65535")
		}
		if r.TargetPort < 1 || r.TargetPort > 65535 {
			return invalid(f+".target_port", "must be between 1 and 65535")
		}
		if r.TargetAddr = strings.TrimSpace(r.TargetAddr); r.TargetAddr != "" {
			a, err := netip.ParseAddr(r.TargetAddr)
			if err != nil || a.Zone() != "" {
				return invalid(f+".target_addr", "%q is not an IP address", r.TargetAddr)
			}
			a = a.Unmap()
			if a.IsLoopback() {
				return invalid(f+".target_addr", "a loopback address cannot be reached: leave the address empty to forward to a local port")
			}
			if a.IsUnspecified() || a.IsMulticast() {
				return invalid(f+".target_addr", "must be a host address")
			}
			r.TargetAddr = a.String()
		} else if r.TargetPort == r.Port {
			return invalid(f+".target_port", "a local forward needs a different port")
		}
		if r.Disabled {
			continue
		}
		for j := range i {
			o := c.Forwards[j]
			if o.Disabled || o.Protocol != r.Protocol || o.Port != r.Port {
				continue
			}
			if o.Interface == "" || r.Interface == "" || o.Interface == r.Interface {
				return invalid(f+".port", "%s %d is already forwarded", r.Protocol, r.Port)
			}
		}
	}
	if len(c.Forwards) == 0 {
		c.Forwards = nil
	}
	return nil
}

func forwardKey(f Forward) string {
	return fmt.Sprintf("%s/%d/%s", f.Protocol, f.Port, f.Interface)
}

func (s *Service) checkForwards(ctx context.Context, cfg, old Config) error {
	known := map[string]bool{}
	for _, f := range activeForwards(old.Forwards) {
		known[forwardKey(f)+"/"+f.TargetAddr+"/"+strconv.Itoa(f.TargetPort)] = true
	}
	var used []Exposure
	listed := false
	for i, f := range cfg.Forwards {
		if f.Disabled || known[forwardKey(f)+"/"+f.TargetAddr+"/"+strconv.Itoa(f.TargetPort)] {
			continue
		}
		name := fmt.Sprintf("forwards[%d]", i)
		if !listed {
			var err error
			if used, err = s.Exposure(ctx); err != nil {
				return err
			}
			listed = true
		}
		for _, e := range used {
			if e.Protocol != f.Protocol {
				continue
			}
			if e.Port == f.Port && e.Status != StatusLocal {
				return invalid(name+".port", "%s %d is already in use by %s", f.Protocol, f.Port, exposureOwner(e))
			}
			if !f.remote() && e.Port == f.TargetPort && e.Status == StatusLocal {
				return invalid(name+".target_port", "%s listens only on loopback, which a forward cannot reach", exposureOwner(e))
			}
		}
		if f.remote() && netip.MustParseAddr(f.TargetAddr).Is6() && !s.sysctlOn(ctx, ipv6Forward) {
			return invalid(name+".target_addr", "IPv6 forwarding is off on this server; turning it on breaks router advertisements, so enable it yourself first")
		}
	}
	return nil
}

func exposureOwner(e Exposure) string {
	switch {
	case e.Container != "":
		return "container " + e.Container
	case e.Process != "":
		return e.Process
	}
	return "another service"
}

func (s *Service) sysctlOn(ctx context.Context, key string) bool {
	if s.env.Cmd == nil {
		return false
	}
	out, err := s.env.Cmd(ctx, "sysctl", "-n", key)
	return err == nil && strings.TrimSpace(string(out)) == "1"
}

func forwardReset() string {
	return "table inet " + ForwardTable + "\ndelete table inet " + ForwardTable + "\n"
}

func forwardMatch(f Forward) string {
	iif := ""
	if f.Interface != "" {
		iif = fmt.Sprintf("iifname %q ", f.Interface)
	}
	return fmt.Sprintf("%sfib daddr type local %s dport %d", iif, f.Protocol, f.Port)
}

func forwardFamily(f Forward) (nfproto, addr, nat string) {
	if a := netip.MustParseAddr(f.TargetAddr); a.Is6() {
		return "ipv6", "ip6", fmt.Sprintf("[%s]:%d", f.TargetAddr, f.TargetPort)
	}
	return "ipv4", "ip", fmt.Sprintf("%s:%d", f.TargetAddr, f.TargetPort)
}

func renderForwards(list []Forward) string {
	var w writer
	w.b.WriteString(forwardReset())
	w.open("table inet %s", ForwardTable)
	w.open("chain prerouting")
	w.line("type nat hook prerouting priority dstnat - 5; policy accept;")
	for i, f := range list {
		if f.Disabled {
			continue
		}
		w.field(fmt.Sprintf("forwards[%d]", i))
		if !f.remote() {
			w.line("%s redirect to :%d comment %q", forwardMatch(f), f.TargetPort, f.ID)
			continue
		}
		proto, fam, nat := forwardFamily(f)
		w.line("meta nfproto %s %s dnat %s to %s comment %q", proto, forwardMatch(f), fam, nat, f.ID)
	}
	w.close()
	w.open("chain postrouting")
	w.line("type nat hook postrouting priority srcnat - 5; policy accept;")
	for i, f := range list {
		if f.Disabled || !f.remote() {
			continue
		}
		_, fam, _ := forwardFamily(f)
		w.field(fmt.Sprintf("forwards[%d]", i))
		w.line("ct status dnat %s daddr %s %s dport %d masquerade comment %q", fam, f.TargetAddr, f.Protocol, f.TargetPort, f.ID)
	}
	w.close()
	w.close()
	return w.b.String()
}

func forwardAccepts(w *writer, list []Forward, remote bool, ess []Port) {
	for i, f := range list {
		if f.Disabled || f.remote() != remote || limitedTarget(f, ess) {
			continue
		}
		iif := ""
		if f.Interface != "" {
			iif = fmt.Sprintf("iifname %q ", f.Interface)
		}
		w.field(fmt.Sprintf("forwards[%d]", i))
		w.line("%sct status dnat meta l4proto %s ct original proto-dst %d accept", iif, f.Protocol, f.Port)
	}
}

func limitedTarget(f Forward, ess []Port) bool {
	return !f.remote() && slices.ContainsFunc(ess, func(p Port) bool {
		return p.limited() && p.Protocol == f.Protocol && p.Port == f.TargetPort
	})
}

func (s *Service) forwardScript(ctx context.Context, cfg Config) string {
	list := activeForwards(cfg.Forwards)
	s.renderedForwards = list
	if len(list) > 0 {
		return renderForwards(cfg.Forwards)
	}
	if s.forwardTable(ctx) {
		return forwardReset()
	}
	return ""
}

func (s *Service) forwardTable(ctx context.Context) bool {
	if !s.nft.Available() {
		return false
	}
	_, err := s.nft.Run(ctx, "", "list", "table", "inet", ForwardTable)
	return err == nil
}

func dockerRuleTagFor(f Forward) string {
	return fmt.Sprintf("%s%s-%d-%s-%d", dockerRuleTag, f.Protocol, f.Port, f.TargetAddr, f.TargetPort)
}

func dockerRuleArgs(f Forward) []string {
	return []string{
		"-p", f.Protocol, "-m", "conntrack", "--ctstate", "DNAT", "--ctorigdstport", strconv.Itoa(f.Port),
		"-m", "comment", "--comment", dockerRuleTagFor(f), "-j", "ACCEPT",
	}
}

func commentOf(line []string) string {
	if i := slices.Index(line, "--comment"); i >= 0 && i+1 < len(line) {
		return strings.Trim(line[i+1], `"`)
	}
	return ""
}

func (s *Service) dockerNftables(ctx context.Context) bool {
	file := dockerDaemon
	if s.env.DaemonFile != nil {
		if f := s.env.DaemonFile(ctx); f != "" {
			file = f
		}
	}
	if raw, err := os.ReadFile(s.path(file)); err == nil {
		var doc struct {
			Backend string `json:"firewall-backend"`
		}
		if json.Unmarshal(raw, &doc) == nil && doc.Backend == "nftables" {
			return true
		}
	}
	if !s.nft.Available() {
		return false
	}
	_, err := s.nft.Run(ctx, "", "list", "table", "ip", dockerNftTable)
	return err == nil
}

func syncDockerUser(ctx context.Context, run CmdFunc, list []Forward) (bool, error) {
	if run == nil {
		return false, nil
	}
	changed := false
	var errs []error
	for bin, v6 := range map[string]bool{"iptables": false, "ip6tables": true} {
		out, err := run(ctx, bin, "-w", "5", "-S", dockerUserChain)
		if err != nil {
			continue
		}
		wanted := map[string]Forward{}
		for _, f := range list {
			if f.remote() && netip.MustParseAddr(f.TargetAddr).Is6() == v6 {
				wanted[dockerRuleTagFor(f)] = f
			}
		}
		for line := range strings.Lines(string(out)) {
			fields := strings.Fields(line)
			tag := commentOf(fields)
			if !strings.HasPrefix(tag, dockerRuleTag) || len(fields) < 2 || fields[0] != "-A" {
				continue
			}
			if _, keep := wanted[tag]; keep {
				delete(wanted, tag)
				continue
			}
			args := []string{"-w", "5", "-D"}
			for _, field := range fields[1:] {
				args = append(args, strings.Trim(field, `"`))
			}
			if out, err := run(ctx, bin, args...); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w: %s", bin, err, bytes.TrimSpace(out)))
			}
			changed = true
		}
		for _, f := range wanted {
			args := slices.Concat([]string{"-w", "5", "-I", dockerUserChain}, dockerRuleArgs(f))
			if out, err := run(ctx, bin, args...); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w: %s", bin, err, bytes.TrimSpace(out)))
			}
			changed = true
		}
	}
	return changed, errors.Join(errs...)
}

func (s *Service) path(p string) string { return s.env.Root + p }

func (s *Service) syncSysctl(ctx context.Context, list []Forward) error {
	if s.env.Cmd == nil {
		return nil
	}
	file := s.path(forwardSysctl)
	need := slices.ContainsFunc(list, func(f Forward) bool {
		return f.remote() && netip.MustParseAddr(f.TargetAddr).Is4()
	})
	raw, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if need {
		return s.ipForwardOn(ctx, file, raw)
	}
	if len(raw) == 0 || s.dockerNftables(ctx) {
		return nil
	}
	return s.ipForwardBack(ctx, file, raw)
}

func (s *Service) ipForwardOn(ctx context.Context, file string, raw []byte) error {
	out, err := s.env.Cmd(ctx, "sysctl", "-n", ipv4Forward)
	if err != nil {
		return fmt.Errorf("read %s: %w", ipv4Forward, err)
	}
	cur := strings.TrimSpace(string(out))
	if len(raw) == 0 {
		text := fmt.Sprintf("%s%s\n%s = 1\n", previousMark, cur, ipv4Forward)
		if err := fsutil.WriteFileAtomic(file, []byte(text), 0o644); err != nil {
			return err
		}
	}
	if cur == "1" {
		return nil
	}
	if out, err := s.env.Cmd(ctx, "sysctl", "-w", ipv4Forward+"=1"); err != nil {
		return fmt.Errorf("%w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

func (s *Service) ipForwardBack(ctx context.Context, file string, raw []byte) error {
	line, _, _ := strings.Cut(string(raw), "\n")
	prev := strings.TrimSpace(strings.TrimPrefix(line, previousMark))
	if prev != "0" {
		return os.Remove(file)
	}
	if _, err := s.env.Cmd(ctx, "iptables", "-w", "5", "-S", dockerUserChain); err != nil {
		if out, err := s.env.Cmd(ctx, "sysctl", "-w", ipv4Forward+"="+prev); err != nil {
			return fmt.Errorf("%w: %s", err, bytes.TrimSpace(out))
		}
	}
	return os.Remove(file)
}

func (s *Service) syncForwardHost(ctx context.Context) error {
	_, err := syncDockerUser(ctx, s.env.Cmd, s.renderedForwards)
	return errors.Join(err, s.syncSysctl(ctx, s.renderedForwards))
}

const forwardUnitText = `[Unit]
Description=Ingrest port forwards
After=network-pre.target docker.service
Wants=network-pre.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=%s firewall restore-forwards --dir %s

[Install]
WantedBy=multi-user.target
`

func (s *Service) persistForwards(ctx context.Context, cfg Config) error {
	if s.env.ForwardDir == "" || s.env.Cmd == nil {
		return nil
	}
	unit := s.path(forwardUnitPath)
	list := activeForwards(cfg.Forwards)
	if len(list) == 0 {
		if _, err := os.Stat(unit); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		_, derr := s.env.Cmd(ctx, "systemctl", "disable", ForwardUnit)
		_, rerr := s.env.Cmd(ctx, "systemctl", "daemon-reload")
		return errors.Join(derr,
			os.Remove(unit),
			os.Remove(filepath.Join(s.env.ForwardDir, forwardNft)),
			os.Remove(filepath.Join(s.env.ForwardDir, forwardRules)),
			rerr)
	}
	if err := os.MkdirAll(s.env.ForwardDir, 0o700); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(s.env.ForwardDir, forwardNft), []byte(renderForwards(cfg.Forwards)), 0o600); err != nil {
		return err
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(s.env.ForwardDir, forwardRules), raw, 0o600); err != nil {
		return err
	}
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	text := fmt.Sprintf(forwardUnitText, bin, s.env.ForwardDir)
	changed, err := fsutil.WriteIfChanged(unit, []byte(text), 0o644)
	if err != nil {
		return err
	}
	if changed {
		if out, err := s.env.Cmd(ctx, "systemctl", "daemon-reload"); err != nil {
			return fmt.Errorf("%w: %s", err, bytes.TrimSpace(out))
		}
	}
	if out, err := s.env.Cmd(ctx, "systemctl", "enable", ForwardUnit); err != nil {
		return fmt.Errorf("%w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

func RestoreForwards(ctx context.Context, dir string, nft NFT, run CmdFunc) error {
	raw, err := os.ReadFile(filepath.Join(dir, forwardRules))
	if err != nil {
		return err
	}
	var list []Forward
	if err := json.Unmarshal(raw, &list); err != nil {
		return err
	}
	if out, err := nft.Run(ctx, "", "-f", filepath.Join(dir, forwardNft)); err != nil {
		return fmt.Errorf("%w: %s", err, bytes.TrimSpace(out))
	}
	_, err = syncDockerUser(ctx, run, list)
	return err
}

func (s *Service) guardForwards(ctx context.Context, cfg Config) {
	list := activeForwards(cfg.Forwards)
	if len(list) == 0 {
		return
	}
	removed := !s.forwardTable(ctx)
	if removed {
		slog.Warn("port forwards were removed outside the panel, restoring")
		if out, err := s.nft.Run(ctx, renderForwards(cfg.Forwards), "-f", "-"); err != nil {
			slog.Error("restore port forwards", "err", err, "out", string(out))
			return
		}
	}
	changed, err := syncDockerUser(ctx, s.env.Cmd, list)
	if err != nil {
		slog.Warn("sync DOCKER-USER", "err", err)
	}
	if removed || changed {
		s.env.Drift.Note(drift.Item{Key: "firewall.forward_removed", Code: "forward_removed", Link: "/firewall#forwarding"}, driftNote)
	}
}
