package firewall

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
)

const (
	BootUnit     = "ingrest-firewall.service"
	BootMark     = "/run/ingrest-firewall.boot"
	bootUnitPath = "/etc/systemd/system/" + BootUnit
	bootNft      = "boot.nft"
	bootDelay    = 10 * time.Second
)

const bootUnitText = `[Unit]
Description=Ingrest firewall rules at boot
DefaultDependencies=no
Wants=network-pre.target
Before=network-pre.target shutdown.target
Conflicts=shutdown.target
RequiresMountsFor=%[1]s %[2]s
ConditionPathExists=%[2]s/` + bootNft + `

[Service]
Type=oneshot
RemainAfterExit=yes
TimeoutStartSec=%[3]d
ExecStart=%[1]s firewall restore --dir %[2]s

[Install]
WantedBy=sysinit.target
`

func scriptSum(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func bootScript(rs *ruleset, rest string, entries []entry, now time.Time) string {
	var b strings.Builder
	b.WriteString(resetScript())
	b.WriteString("table inet " + Table + " {\n")
	for _, o := range rs.objs {
		switch {
		case o.kind == "chain" && o.name == chainEarly:
			continue
		case o.name == setACME:
			o.lines = withElements(o.lines, nil)
		case o.name == SetAllow+"4", o.name == SetBlock+"4":
			o.lines = withElements(o.lines, setElements(entries, strings.TrimSuffix(o.name, "4"), false, now))
		case o.name == SetAllow+"6", o.name == SetBlock+"6":
			o.lines = withElements(o.lines, setElements(entries, strings.TrimSuffix(o.name, "6"), true, now))
		}
		o.write(&b)
	}
	b.WriteString("}\n")
	b.WriteString(rest)
	return b.String()
}

func withElements(lines, elems []string) []string {
	out := make([]string, 0, len(lines)+1)
	indent := ""
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if indent == "" {
			indent = l[:len(l)-len(strings.TrimLeft(l, " "))]
		}
		if !strings.HasPrefix(t, "elements = { ") {
			out = append(out, l)
		}
	}
	if len(elems) > 0 {
		out = append(out, indent+"elements = { "+strings.Join(elems, ", ")+" }")
	}
	return out
}

func (s *Service) loaded(ctx context.Context, next *ruleset, rest string, parsed bool) {
	s.bootKnown, s.bootRS, s.bootRest = true, nil, ""
	if parsed && next != nil {
		s.bootRS, s.bootRest = next, rest
	}
	if s.trial {
		return
	}
	if _, pending, err := s.load(ctx); err == nil && pending == nil {
		s.syncBoot(ctx)
	}
}

func (s *Service) entriesToBoot(ctx context.Context, err *error) {
	if *err != nil {
		return
	}
	if s.bootDelay <= 0 {
		s.flushBoot(ctx)
		return
	}
	if s.bootTimer == nil {
		s.bootTimer = time.AfterFunc(s.bootDelay, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.flushBootNow()
		})
	}
}

func (s *Service) flushBootNow() {
	if s.bootTimer == nil {
		return
	}
	s.bootTimer.Stop()
	s.bootTimer = nil
	ctx, cancel := context.WithTimeout(context.Background(), nftTimeout)
	defer cancel()
	s.flushBoot(ctx)
}

func (s *Service) flushBoot(ctx context.Context) {
	if _, pending, err := s.load(ctx); err == nil && pending == nil {
		s.syncBoot(ctx)
	}
}

func (s *Service) syncBoot(ctx context.Context) {
	if s.env.BootDir == "" || !s.bootKnown {
		return
	}
	if s.bootRS == nil {
		if err := s.removeBoot(ctx); err != nil {
			slog.Warn("remove firewall boot rules", "err", err)
		}
		return
	}
	now := s.now()
	entries, err := s.activeEntries(ctx, now)
	if err == nil {
		err = s.writeBoot(ctx, bootScript(s.bootRS, s.bootRest, entries, now))
	}
	if err != nil {
		slog.Warn("save firewall boot rules", "err", err)
	}
}

func (s *Service) writeBoot(ctx context.Context, script string) error {
	file := filepath.Join(s.env.BootDir, bootNft)
	if s.bootSum == "" {
		if data, err := os.ReadFile(file); err == nil {
			s.bootSum = scriptSum(data)
		}
	}
	if sum := scriptSum([]byte(script)); sum != s.bootSum {
		if err := os.MkdirAll(s.env.BootDir, 0o700); err != nil {
			return err
		}
		if err := fsutil.WriteFileAtomic(file, []byte(script), 0o600); err != nil {
			return err
		}
		s.bootSum = sum
	}
	if s.env.Cmd == nil {
		return nil
	}
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	text := fmt.Sprintf(bootUnitText, bin, s.env.BootDir, int(loadTimeout.Seconds()))
	changed, err := fsutil.WriteIfChanged(s.path(bootUnitPath), []byte(text), 0o644)
	if err != nil {
		return err
	}
	if !changed && s.bootUnit {
		return nil
	}
	if changed {
		if out, err := s.env.Cmd(ctx, "systemctl", "daemon-reload"); err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	if out, err := s.env.Cmd(ctx, "systemctl", "enable", BootUnit); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	s.bootUnit = true
	return nil
}

func (s *Service) removeBoot(ctx context.Context) error {
	s.bootSum, s.bootUnit = "", false
	err := removeBootFile(s.env.BootDir)
	unit := s.path(bootUnitPath)
	if _, serr := os.Stat(unit); errors.Is(serr, os.ErrNotExist) || s.env.Cmd == nil {
		return err
	}
	_, derr := s.env.Cmd(ctx, "systemctl", "disable", BootUnit)
	rerr := os.Remove(unit)
	_, lerr := s.env.Cmd(ctx, "systemctl", "daemon-reload")
	return errors.Join(err, derr, rerr, lerr)
}

func HasBoot(dir string) bool {
	for _, f := range []string{bootUnitPath, filepath.Join(dir, bootNft)} {
		if _, err := os.Stat(f); err == nil {
			return true
		}
	}
	return false
}

func RemoveBoot(ctx context.Context, dir string, run CmdFunc) error {
	s := &Service{env: Env{BootDir: dir, Cmd: run}}
	return s.removeBoot(ctx)
}

func removeBootFile(dir string) error {
	if dir == "" {
		return nil
	}
	if err := os.Remove(filepath.Join(dir, bootNft)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *Service) adoptBoot(ctx context.Context) {
	if s.env.BootDir == "" {
		return
	}
	mark := s.path(BootMark)
	want, err := os.ReadFile(mark)
	if err != nil {
		return
	}
	if err := os.Remove(mark); err != nil {
		slog.Warn("firewall boot mark", "err", err)
	}
	data, err := os.ReadFile(filepath.Join(s.env.BootDir, bootNft))
	if err != nil || scriptSum(data) != string(want) || !s.active(ctx) {
		return
	}
	rs, _, ok := parseScript(string(data))
	if !ok || rs == nil {
		return
	}
	for _, name := range []string{SetAllow + "4", SetAllow + "6", SetBlock + "4", SetBlock + "6", setACME} {
		rs.dirty(name)
	}
	s.live, s.liveAt, s.bootSum = rs, s.now(), string(want)
	slog.Info("firewall rules restored at boot, applying changes since then")
}

func RestoreBoot(ctx context.Context, dir string, nft NFT) error {
	return restoreBoot(ctx, dir, BootMark, nft)
}

func restoreBoot(ctx context.Context, dir, mark string, nft NFT) error {
	file := filepath.Join(dir, bootNft)
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	info, err := os.Stat(file)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, loadTimeout)
	defer cancel()
	if _, err := nft.Run(ctx, agedScript(string(data), time.Since(info.ModTime())), "-f", "-"); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(mark, []byte(scriptSum(data)), 0o600)
}

func agedScript(script string, age time.Duration) string {
	rs, rest, ok := parseScript(script)
	if !ok || rs == nil || age < time.Second {
		return script
	}
	for i, o := range rs.objs {
		if !strings.Contains(o.elems, " timeout ") {
			continue
		}
		var keep []string
		for e := range strings.SplitSeq(o.elems, ", ") {
			addr, ttl, timed := strings.Cut(e, " timeout ")
			if !timed {
				keep = append(keep, e)
				continue
			}
			secs, err := strconv.Atoi(strings.TrimSuffix(ttl, "s"))
			if left := time.Duration(secs)*time.Second - age; err == nil && left >= time.Second {
				keep = append(keep, fmt.Sprintf("%s timeout %ds", addr, int(left.Seconds())))
			}
		}
		rs.objs[i].lines = withElements(o.lines, keep)
	}
	return rs.String() + rest
}
