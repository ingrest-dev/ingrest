package hostsys

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/hostres"
)

const (
	TuningFile  = "/etc/sysctl.d/60-ingrest-tuning.conf"
	ModulesFile = "/etc/modules-load.d/ingrest-tuning.conf"
	prevMark    = "# previous "

	conntrackEntry = 16384
	conntrackMin   = 65536
	conntrackMax   = 2097152
	conntrackWait  = 60
	conntrackLimit = "net.netfilter.nf_conntrack_max"
	conntrackTW    = "net.netfilter.nf_conntrack_tcp_timeout_time_wait"
	udpBuffer      = 7340032
)

var (
	ErrTuningKey         = errors.New("unknown setting")
	ErrTuningUnavailable = errors.New("this setting is not available on this host")
)

type sysctl struct {
	name  string
	value string
}

type tunable struct {
	key    string
	values []sysctl
	module string
}

var tunables = []tunable{
	{key: "bbr", module: "tcp_bbr", values: []sysctl{{"net.ipv4.tcp_congestion_control", "bbr"}, {"net.core.default_qdisc", "fq"}}},
	{key: "swappiness", values: []sysctl{{"vm.swappiness", "10"}}},
	{key: "slow_start", values: []sysctl{{"net.ipv4.tcp_slow_start_after_idle", "0"}}},
	{key: "mtu_probing", values: []sysctl{{"net.ipv4.tcp_mtu_probing", "1"}}},
	{key: "conntrack", module: "nf_conntrack", values: []sysctl{{conntrackLimit, ""}, {conntrackTW, ""}}},
	{key: "udp_buffers", values: []sysctl{{"net.core.rmem_max", ""}, {"net.core.wmem_max", ""}}},
}

type TuningItem struct {
	Key         string `json:"key" enum:"bbr,swappiness,slow_start,mtu_probing,conntrack,udp_buffers"`
	On          bool   `json:"on" doc:"The panel keeps this setting in its sysctl file"`
	Available   bool   `json:"available"`
	Reason      string `json:"reason,omitempty" enum:"container,missing,no_module,no_swap" doc:"Why the setting cannot be turned on"`
	Current     string `json:"current"`
	Recommended string `json:"recommended"`
	Previous    string `json:"previous,omitempty" doc:"Restored when the setting is turned off"`
	Mismatch    bool   `json:"mismatch" doc:"Turned on, but the kernel has another value: another sysctl file overrides it"`
}

type HostTuning struct {
	File  string       `json:"file"`
	Items []TuningItem `json:"items"`
}

type TuningInput struct {
	On bool `json:"on"`
}

type tuningFile struct {
	values   map[string]string
	previous map[string]string
}

func parseTuning(raw string) tuningFile {
	f := tuningFile{values: map[string]string{}, previous: map[string]string{}}
	sc := bufio.NewScanner(strings.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if rest, ok := strings.CutPrefix(line, prevMark); ok {
			if k, v, ok := strings.Cut(rest, " "); ok {
				f.previous[k] = v
			}
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(line, "#") {
			f.values[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return f
}

func (f tuningFile) render() string {
	keys := make([]string, 0, len(f.values))
	for k := range f.values {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, k := range keys {
		if p, ok := f.previous[k]; ok {
			fmt.Fprintf(&b, "%s%s %s\n", prevMark, k, p)
		}
		fmt.Fprintf(&b, "%s = %s\n", k, f.values[k])
	}
	return b.String()
}

func (s *Service) readTuning() tuningFile {
	raw, err := os.ReadFile(s.path(TuningFile))
	if err != nil {
		return parseTuning("")
	}
	return parseTuning(string(raw))
}

func (s *Service) kernel(name string) (string, bool) {
	raw, err := os.ReadFile(s.path("/proc/sys/" + strings.ReplaceAll(name, ".", "/")))
	if err != nil {
		return "", false
	}
	return strings.Join(strings.Fields(string(raw)), " "), true
}

func (s *Service) liveInt(name string) int64 {
	raw, _ := s.kernel(name)
	n, _ := strconv.ParseInt(raw, 10, 64)
	return n
}

func (s *Service) conntrackValue(name string) string {
	if name == conntrackTW {
		if live := s.liveInt(name); live > 0 && live < conntrackWait {
			return strconv.FormatInt(live, 10)
		}
		return strconv.Itoa(conntrackWait)
	}
	raw, err := os.ReadFile(s.path("/proc/meminfo"))
	if err != nil {
		return ""
	}
	v := min(max(hostres.ParseMeminfo(string(raw))["MemTotal"]/conntrackEntry, conntrackMin), conntrackMax)
	return strconv.FormatInt(max(v, s.liveInt(name)), 10)
}

func (s *Service) wanted(t tunable, v sysctl, f tuningFile) string {
	if set, ok := f.values[v.name]; ok {
		return set
	}
	switch t.key {
	case "conntrack":
		return s.conntrackValue(v.name)
	case "udp_buffers":
		return strconv.FormatInt(max(udpBuffer, s.liveInt(v.name)), 10)
	}
	return v.value
}

func (s *Service) blocked(ctx context.Context, t tunable, container bool) string {
	if container {
		return "container"
	}
	for _, v := range t.values {
		if _, ok := s.kernel(v.name); !ok {
			return "missing"
		}
	}
	switch t.key {
	case "bbr":
		avail, _ := s.kernel("net.ipv4.tcp_available_congestion_control")
		if slices.Contains(strings.Fields(avail), "bbr") {
			return ""
		}
		if _, err := s.d.Exec(ctx, "modinfo", t.module); err != nil {
			return "no_module"
		}
	case "swappiness":
		raw, _ := os.ReadFile(s.path("/proc/meminfo"))
		if hostres.ParseMeminfo(string(raw))["SwapTotal"] == 0 {
			return "no_swap"
		}
	}
	return ""
}

func (s *Service) Tuning(ctx context.Context) *HostTuning {
	out := &HostTuning{File: TuningFile, Items: []TuningItem{}}
	f := s.readTuning()
	container := s.inContainer(ctx)
	for _, t := range tunables {
		it := TuningItem{Key: t.key, On: true}
		var cur, rec, prev []string
		for _, v := range t.values {
			want := s.wanted(t, v, f)
			live, _ := s.kernel(v.name)
			cur, rec = append(cur, live), append(rec, want)
			if _, ok := f.values[v.name]; !ok {
				it.On = false
			}
			if p, ok := f.previous[v.name]; ok {
				prev = append(prev, p)
			}
			if live != want {
				it.Mismatch = true
			}
		}
		it.Current, it.Recommended, it.Previous = strings.Join(cur, " · "), strings.Join(rec, " · "), strings.Join(prev, " · ")
		it.Mismatch = it.Mismatch && it.On
		it.Reason = s.blocked(ctx, t, container)
		it.Available = it.Reason == "" || it.On
		if it.On {
			it.Reason = ""
		}
		out.Items = append(out.Items, it)
	}
	return out
}

func (s *Service) UpgradeTuning(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.readTuning()
	var errs []error
	for _, t := range tunables {
		set := 0
		for _, v := range t.values {
			if _, ok := f.values[v.name]; ok {
				set++
			}
		}
		if set == 0 || set == len(t.values) {
			continue
		}
		if err := s.turnOn(ctx, t, f); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", t.key, err))
		}
		f = s.readTuning()
	}
	if len(f.values) == 0 || s.inContainer(ctx) {
		return errors.Join(errs...)
	}
	errs = append(errs, s.writeModules(f))
	for k, v := range f.values {
		if live, ok := s.kernel(k); ok && live != v {
			_, err := s.d.Exec(ctx, "sysctl", "-p", s.path(TuningFile))
			errs = append(errs, err)
			break
		}
	}
	return errors.Join(errs...)
}

func (s *Service) writeTuning(f tuningFile) error {
	if len(f.values) == 0 {
		err := os.Remove(s.path(TuningFile))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	return fsutil.WriteFileAtomic(s.path(TuningFile), []byte(f.render()), 0o644)
}

func (s *Service) writeModules(f tuningFile) error {
	var lines []string
	for _, t := range tunables {
		if t.module == "" {
			continue
		}
		if _, ok := f.values[t.values[0].name]; ok {
			lines = append(lines, t.module)
		}
	}
	if len(lines) == 0 {
		err := os.Remove(s.path(ModulesFile))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	return fsutil.WriteFileAtomic(s.path(ModulesFile), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

func (s *Service) SetTuning(ctx context.Context, key string, on bool) (*HostTuning, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.changed("setHostTuning")
	i := slices.IndexFunc(tunables, func(t tunable) bool { return t.key == key })
	if i < 0 {
		return nil, ErrTuningKey
	}
	t := tunables[i]
	f := s.readTuning()
	if on {
		if err := s.turnOn(ctx, t, f); err != nil {
			return nil, err
		}
	} else if err := s.turnOff(ctx, t, f); err != nil {
		return nil, err
	}
	return s.Tuning(ctx), nil
}

func (s *Service) turnOn(ctx context.Context, t tunable, f tuningFile) error {
	if r := s.blocked(ctx, t, s.inContainer(ctx)); r != "" {
		return fmt.Errorf("%w: %s", ErrTuningUnavailable, r)
	}
	if t.module != "" {
		if _, err := s.d.Exec(ctx, "modprobe", t.module); err != nil {
			return err
		}
	}
	var applied []sysctl
	for _, v := range t.values {
		want := s.wanted(t, v, f)
		if _, ok := f.values[v.name]; !ok {
			if live, ok := s.kernel(v.name); ok {
				f.previous[v.name] = live
			}
		}
		f.values[v.name] = want
		applied = append(applied, sysctl{v.name, want})
	}
	if err := s.writeTuning(f); err != nil {
		return err
	}
	_, err := s.d.Exec(ctx, "sysctl", "-p", s.path(TuningFile))
	if err == nil {
		for _, v := range applied {
			if live, _ := s.kernel(v.name); live != v.value {
				err = fmt.Errorf("%s is %q after applying %q", v.name, live, v.value)
				break
			}
		}
	}
	if err != nil {
		return errors.Join(err, s.turnOff(ctx, t, f))
	}
	return s.writeModules(f)
}

func (s *Service) turnOff(ctx context.Context, t tunable, f tuningFile) error {
	var errs []error
	for _, v := range t.values {
		if p, ok := f.previous[v.name]; ok {
			if _, err := s.d.Exec(ctx, "sysctl", "-w", v.name+"="+p); err != nil {
				errs = append(errs, err)
			}
		}
		delete(f.values, v.name)
		delete(f.previous, v.name)
	}
	errs = append(errs, s.writeTuning(f), s.writeModules(f))
	return errors.Join(errs...)
}
