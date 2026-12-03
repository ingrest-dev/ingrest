package hostsys

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type rig struct {
	t       *testing.T
	root    string
	calls   []string
	fs      string
	inLXC   bool
	refuse  map[string]bool
	failCmd string
	partial string
	host    string
	svc     *Service
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, root: t.TempDir(), fs: "ext4", host: "vm", refuse: map[string]bool{}}
	for _, d := range []string{"/proc/sys/net/ipv4", "/proc/sys/net/core", "/proc/sys/vm", "/proc/sys/net/netfilter", swapUnitDir, "/etc/sysctl.d", "/etc/modules-load.d"} {
		if err := os.MkdirAll(r.at(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.write("/proc/swaps", "Filename Type Size Used Priority\n")
	r.memory(2048, 1024, 0, 0)
	r.sysctl("net.ipv4.tcp_congestion_control", "cubic")
	r.sysctl("net.ipv4.tcp_available_congestion_control", "reno cubic bbr")
	r.sysctl("net.core.default_qdisc", "fq_codel")
	r.sysctl("vm.swappiness", "60")
	r.sysctl("net.ipv4.tcp_slow_start_after_idle", "1")
	r.sysctl("net.ipv4.tcp_mtu_probing", "0")
	r.sysctl("net.netfilter.nf_conntrack_max", "40000")
	r.sysctl("net.netfilter.nf_conntrack_count", "100")
	r.sysctl("net.netfilter.nf_conntrack_tcp_timeout_time_wait", "120")
	r.sysctl("net.core.rmem_max", "212992")
	r.sysctl("net.core.wmem_max", "212992")
	r.svc = New(Deps{Root: r.root, Hostname: func() string { return r.host }, Exec: r.exec})
	return r
}

func (r *rig) at(p string) string { return filepath.Join(r.root, p) }

func (r *rig) write(p, v string) {
	r.t.Helper()
	if err := os.WriteFile(r.at(p), []byte(v), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) sysctl(name, v string) {
	r.t.Helper()
	r.write("/proc/sys/"+strings.ReplaceAll(name, ".", "/"), v+"\n")
}

func (r *rig) memory(total, avail, swap, swapUsed int64) {
	r.t.Helper()
	r.write("/proc/meminfo", fmt.Sprintf("MemTotal: %d kB\nMemAvailable: %d kB\nSwapTotal: %d kB\nSwapFree: %d kB\n", total<<10, avail<<10, swap<<10, (swap-swapUsed)<<10))
}

func (r *rig) exec(_ context.Context, name string, args ...string) ([]byte, error) {
	call := name + " " + strings.Join(args, " ")
	r.calls = append(r.calls, strings.ReplaceAll(call, r.root, ""))
	if r.failCmd != "" && strings.HasPrefix(call, r.failCmd) {
		if r.partial != "" && name == "hostnamectl" {
			r.host = args[1]
			if r.partial == "saved" {
				r.write(HostnamePath, args[1]+"\n")
			}
		}
		return nil, errors.New("failed: " + name)
	}
	switch name {
	case "systemd-detect-virt":
		if r.inLXC {
			return []byte("lxc\n"), nil
		}
		return nil, errors.New("none")
	case "hostnamectl":
		r.host = args[1]
		if r.has("/etc") {
			r.write(HostnamePath, args[1]+"\n")
		}
	case "findmnt":
		return []byte(r.fs + "\n"), nil
	case "fallocate":
		return nil, os.WriteFile(args[2], []byte(args[1]), 0o600)
	case "sysctl":
		if args[0] == "-w" {
			k, v, _ := strings.Cut(args[1], "=")
			r.sysctl(k, v)
			return nil, nil
		}
		raw, err := os.ReadFile(args[1])
		if err != nil {
			return nil, err
		}
		for k, v := range parseTuning(string(raw)).values {
			if !r.refuse[k] {
				r.sysctl(k, v)
			}
		}
	}
	return nil, nil
}

func (r *rig) item(key string) TuningItem {
	r.t.Helper()
	for _, it := range r.svc.Tuning(r.t.Context()).Items {
		if it.Key == key {
			return it
		}
	}
	r.t.Fatalf("no item %s", key)
	return TuningItem{}
}

func (r *rig) live(name string) string {
	r.t.Helper()
	v, _ := r.svc.kernel(name)
	return v
}

func (r *rig) has(p string) bool {
	_, err := os.Stat(r.at(p))
	return err == nil
}

func (r *rig) swapFile() string {
	r.t.Helper()
	raw, err := os.ReadFile(r.at(SwapPath))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(raw)
}

func (r *rig) noLeftovers(step string) {
	r.t.Helper()
	if r.has(SwapPath + ".new") {
		r.t.Fatalf("%s: the new file was left behind", step)
	}
}

func TestSwapSequence(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if st := r.svc.Swap(ctx); !st.Supported || st.Managed || st.Filesystem != "ext4" {
		t.Fatalf("fresh host: %+v", st)
	}
	if err := r.svc.SetSwap(ctx, io.Discard, SwapInput{SizeMB: 256}); err != nil {
		t.Fatal(err)
	}
	if !r.svc.swapManaged() || r.swapFile() != "256M" {
		t.Fatalf("create: managed %v, file %q", r.svc.swapManaged(), r.swapFile())
	}
	raw, _ := os.ReadFile(r.at(swapUnitDir + "/" + SwapUnit))
	if !strings.Contains(string(raw), "What="+SwapPath) || !strings.Contains(string(raw), "TimeoutSec=") {
		t.Fatalf("unit: %s", raw)
	}
	if !slices.Contains(r.calls, "systemctl enable --now "+SwapUnit) {
		t.Fatalf("not enabled: %v", r.calls)
	}

	r.calls = nil
	if err := r.svc.SetSwap(ctx, io.Discard, SwapInput{SizeMB: 512}); err != nil {
		t.Fatal(err)
	}
	created, stopped := slices.IndexFunc(r.calls, func(c string) bool { return strings.HasPrefix(c, "fallocate") }), slices.Index(r.calls, "systemctl stop "+SwapUnit)
	if created < 0 || stopped < created {
		t.Fatalf("the new file must exist before the old one stops: %v", r.calls)
	}
	if r.swapFile() != "512M" {
		t.Fatalf("resize: %q", r.swapFile())
	}

	r.failCmd = "mkswap"
	if err := r.svc.SetSwap(ctx, io.Discard, SwapInput{SizeMB: 1024}); err == nil {
		t.Fatal("a failed mkswap must fail the job")
	}
	r.noLeftovers("failed mkswap")
	if r.swapFile() != "512M" {
		t.Fatalf("failed resize touched the file: %q", r.swapFile())
	}

	r.failCmd = "systemctl stop"
	if err := r.svc.SetSwap(ctx, io.Discard, SwapInput{SizeMB: 1024}); err == nil {
		t.Fatal("a failed swapoff must fail the job")
	}
	r.noLeftovers("failed swapoff")
	if r.swapFile() != "512M" {
		t.Fatalf("failed swapoff touched the file: %q", r.swapFile())
	}
	r.failCmd = ""

	r.write("/proc/swaps", fmt.Sprintf("Filename Type Size Used Priority\n%s file 524288 400000 -2\n", SwapPath))
	r.memory(2048, 100, 512, 390)
	if err := r.svc.SetSwap(ctx, io.Discard, SwapInput{SizeMB: 1024}); !errors.Is(err, ErrSwapBusy) {
		t.Fatalf("pages do not fit: %v", err)
	}
	r.noLeftovers("busy")
	if err := r.svc.RemoveSwap(ctx, io.Discard); !errors.Is(err, ErrSwapBusy) {
		t.Fatalf("pages do not fit: %v", err)
	}
	if !r.svc.swapManaged() || !r.has(SwapPath) {
		t.Fatal("a refused removal changed the host")
	}

	r.memory(2048, 1500, 512, 390)
	if err := r.svc.RemoveSwap(ctx, io.Discard); err != nil {
		t.Fatal(err)
	}
	if r.svc.swapManaged() || r.has(SwapPath) {
		t.Fatal("removal left files")
	}
	if err := r.svc.RemoveSwap(ctx, io.Discard); !errors.Is(err, ErrSwapNone) {
		t.Fatalf("second removal: %v", err)
	}
}

func TestSwapJobLogsEndWithTheResult(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	var out bytes.Buffer
	if err := r.svc.SetSwap(ctx, &out, SwapInput{SizeMB: 256}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(out.String(), "Swap file active: 256 MiB\n") {
		t.Fatalf("set: %q", out.String())
	}
	out.Reset()
	if err := r.svc.RemoveSwap(ctx, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(out.String(), "Swap file removed\n") {
		t.Fatalf("remove: %q", out.String())
	}
}

func TestSwapRefused(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if err := r.svc.CheckSwap(ctx, 64); err == nil {
		t.Fatal("too small")
	}
	if err := r.svc.CheckSwap(ctx, MaxSwapMB+1); err == nil {
		t.Fatal("too big")
	}
	free := r.svc.diskFree(r.root) >> 20
	if free < MaxSwapMB {
		if err := r.svc.CheckSwap(ctx, int(free)); !errors.Is(err, ErrSwapDisk) {
			t.Fatalf("no disk: %v", err)
		}
	}
	r.fs = "zfs"
	if st := r.svc.Swap(ctx); st.Supported || st.Reason != "filesystem" {
		t.Fatalf("zfs: %+v", st)
	}
	r.fs = "btrfs"
	if err := r.svc.CheckSwap(ctx, 128); err != nil {
		t.Fatal(err)
	}
	r.inLXC = true
	if st := r.svc.Swap(ctx); st.Supported || st.Reason != "container" {
		t.Fatalf("lxc: %+v", st)
	}
	if err := r.svc.SetSwap(ctx, io.Discard, SwapInput{SizeMB: 128}); err == nil {
		t.Fatal("lxc must refuse")
	}
}

func TestSwapDevicesAreReported(t *testing.T) {
	r := newRig(t)
	r.write("/proc/swaps", "Filename Type Size Used Priority\n/dev/sda2 partition 1024 512 -2\n/dev/zram0 partition 2048 0 100\n/swap\\040file file 4096 0 -3\n")
	got := r.svc.Swap(t.Context()).Devices
	want := []SwapDevice{{"/dev/sda2", "partition", 1 << 20, 512 << 10}, {"/dev/zram0", "zram", 2 << 20, 0}, {"/swap file", "file", 4 << 20, 0}}
	if !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
}

func TestTuningSequence(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.svc.SetTuning(ctx, "bbr", true); err != nil {
		t.Fatal(err)
	}
	if r.live("net.ipv4.tcp_congestion_control") != "bbr" || r.live("net.core.default_qdisc") != "fq" {
		t.Fatal("bbr is not applied")
	}
	if !slices.Contains(r.calls, "modprobe tcp_bbr") || !r.has(ModulesFile) {
		t.Fatalf("module: %v", r.calls)
	}
	it := r.item("bbr")
	if !it.On || it.Mismatch || it.Previous != "cubic · fq_codel" || it.Current != "bbr · fq" {
		t.Fatalf("after on: %+v", it)
	}
	if _, err := r.svc.SetTuning(ctx, "bbr", true); err != nil {
		t.Fatal(err)
	}
	if it := r.item("bbr"); it.Previous != "cubic · fq_codel" {
		t.Fatalf("a repeated turn on must keep the first value: %+v", it)
	}
	if _, err := r.svc.SetTuning(ctx, "mtu_probing", true); err != nil {
		t.Fatal(err)
	}
	r.sysctl("net.ipv4.tcp_mtu_probing", "2")
	if it := r.item("mtu_probing"); !it.On || !it.Mismatch {
		t.Fatalf("override not shown: %+v", it)
	}
	if _, err := r.svc.SetTuning(ctx, "bbr", false); err != nil {
		t.Fatal(err)
	}
	if r.live("net.ipv4.tcp_congestion_control") != "cubic" || r.live("net.core.default_qdisc") != "fq_codel" {
		t.Fatal("previous values are not restored")
	}
	if r.has(ModulesFile) || !r.has(TuningFile) {
		t.Fatal("files after turning off one of two settings")
	}
	if it := r.item("mtu_probing"); !it.On || it.Previous != "0" {
		t.Fatalf("the other setting changed: %+v", it)
	}
	if _, err := r.svc.SetTuning(ctx, "mtu_probing", false); err != nil {
		t.Fatal(err)
	}
	if r.has(TuningFile) || r.live("net.ipv4.tcp_mtu_probing") != "0" {
		t.Fatal("last setting off")
	}
	if _, err := r.svc.SetTuning(ctx, "bbr", false); err != nil {
		t.Fatalf("turning off twice: %v", err)
	}
	if _, err := r.svc.SetTuning(ctx, "ghost", true); !errors.Is(err, ErrTuningKey) {
		t.Fatalf("unknown key: %v", err)
	}
}

func TestTuningRefusedValueIsUndone(t *testing.T) {
	r := newRig(t)
	r.refuse["net.core.default_qdisc"] = true
	if _, err := r.svc.SetTuning(t.Context(), "bbr", true); err == nil {
		t.Fatal("a refused value must fail")
	}
	if r.has(TuningFile) || r.has(ModulesFile) {
		t.Fatal("files left after a refused value")
	}
	if r.live("net.ipv4.tcp_congestion_control") != "cubic" {
		t.Fatal("the applied half was not undone")
	}
	if r.item("bbr").On {
		t.Fatal("reported as on")
	}
}

func TestTuningAvailability(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if it := r.item("swappiness"); it.Available || it.Reason != "no_swap" {
		t.Fatalf("no swap: %+v", it)
	}
	if _, err := r.svc.SetTuning(ctx, "swappiness", true); !errors.Is(err, ErrTuningUnavailable) {
		t.Fatalf("no swap: %v", err)
	}
	r.memory(2048, 1024, 512, 0)
	if it := r.item("swappiness"); !it.Available {
		t.Fatalf("with swap: %+v", it)
	}
	if _, err := r.svc.SetTuning(ctx, "swappiness", true); err != nil {
		t.Fatal(err)
	}
	r.memory(2048, 1024, 0, 0)
	if it := r.item("swappiness"); !it.Available || !it.On {
		t.Fatalf("a setting that is on must stay switchable: %+v", it)
	}

	if it := r.item("conntrack"); !it.Available || it.Recommended != "131072 · 60" {
		t.Fatalf("an empty table must be tunable before it fills: %+v", it)
	}

	r.sysctl("net.ipv4.tcp_available_congestion_control", "reno cubic")
	r.failCmd = "modinfo"
	if it := r.item("bbr"); it.Available || it.Reason != "no_module" {
		t.Fatalf("no module: %+v", it)
	}
	r.failCmd = ""
	r.inLXC = true
	if it := r.item("bbr"); it.Available || it.Reason != "container" {
		t.Fatalf("lxc: %+v", it)
	}
	if err := os.Remove(r.at("/proc/sys/net/core/default_qdisc")); err != nil {
		t.Fatal(err)
	}
	r.inLXC = false
	if it := r.item("bbr"); it.Available || it.Reason != "missing" {
		t.Fatalf("missing sysctl: %+v", it)
	}
}

func TestConntrackTuningSequence(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	check := func(step, limit, wait string, on bool) {
		t.Helper()
		if got := r.live(conntrackLimit); got != limit {
			t.Fatalf("%s: nf_conntrack_max %s, want %s", step, got, limit)
		}
		if got := r.live(conntrackTW); got != wait {
			t.Fatalf("%s: time_wait %s, want %s", step, got, wait)
		}
		if it := r.item("conntrack"); it.On != on || !it.Available || it.Mismatch {
			t.Fatalf("%s: %+v", step, it)
		}
	}
	check("fresh", "40000", "120", false)
	if _, err := r.svc.SetTuning(ctx, "conntrack", true); err != nil {
		t.Fatal(err)
	}
	check("on", "131072", "60", true)
	if _, err := r.svc.SetTuning(ctx, "conntrack", false); err != nil {
		t.Fatal(err)
	}
	check("off", "40000", "120", false)
	if r.has(TuningFile) {
		t.Fatal("tuning file left after turning the only item off")
	}

	r.sysctl(conntrackLimit, "500000")
	r.sysctl(conntrackTW, "30")
	if it := r.item("conntrack"); it.Recommended != "500000 · 30" {
		t.Fatalf("recommended must never lower the live values: %+v", it)
	}
	if _, err := r.svc.SetTuning(ctx, "conntrack", true); err != nil {
		t.Fatal(err)
	}
	check("on over larger live values", "500000", "30", true)
	if _, err := r.svc.SetTuning(ctx, "conntrack", false); err != nil {
		t.Fatal(err)
	}
	check("off again", "500000", "30", false)
}

func TestUpgradeTuningAddsNewValues(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.write(TuningFile, prevMark+conntrackLimit+" 40000\n"+conntrackLimit+" = 131072\nvm.swappiness = 10\n")
	r.sysctl(conntrackLimit, "131072")
	if it := r.item("conntrack"); it.On {
		t.Fatalf("an item with a missing value is not on: %+v", it)
	}
	if err := r.svc.UpgradeTuning(ctx); err != nil {
		t.Fatal(err)
	}
	if it := r.item("conntrack"); !it.On || it.Mismatch || it.Previous != "40000 · 120" {
		t.Fatalf("after upgrade: %+v", it)
	}
	if r.live(conntrackTW) != "60" {
		t.Fatalf("time_wait %s", r.live(conntrackTW))
	}
	f := r.svc.readTuning()
	if f.values["vm.swappiness"] != "10" || f.values[conntrackLimit] != "131072" {
		t.Fatalf("other values changed: %v", f.values)
	}
	before := r.calls
	if err := r.svc.UpgradeTuning(ctx); err != nil {
		t.Fatal(err)
	}
	if applied(r.calls[len(before):]) {
		t.Fatalf("a complete file must not be applied again: %v", r.calls[len(before):])
	}
	if _, err := r.svc.SetTuning(ctx, "conntrack", false); err != nil {
		t.Fatal(err)
	}
	if r.live(conntrackLimit) != "40000" || r.live(conntrackTW) != "120" {
		t.Fatalf("turning off must restore both: %s %s", r.live(conntrackLimit), r.live(conntrackTW))
	}
}

func TestConntrackTuningSurvivesReboot(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.svc.SetTuning(ctx, "conntrack", true); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(r.at(ModulesFile))
	if err != nil || !strings.Contains(string(raw), "nf_conntrack") {
		t.Fatalf("nf_conntrack must load before sysctl at boot: %q %v", raw, err)
	}
	r.sysctl(conntrackLimit, "262144")
	r.sysctl(conntrackTW, "120")
	if it := r.item("conntrack"); !it.Mismatch {
		t.Fatalf("lost values after a reboot must show: %+v", it)
	}
	if err := r.svc.UpgradeTuning(ctx); err != nil {
		t.Fatal(err)
	}
	if r.live(conntrackLimit) != "131072" || r.live(conntrackTW) != "60" {
		t.Fatalf("panel start must reapply: %s %s", r.live(conntrackLimit), r.live(conntrackTW))
	}
	if it := r.item("conntrack"); !it.On || it.Mismatch {
		t.Fatalf("after reapply: %+v", it)
	}

	if err := os.Remove(r.at(ModulesFile)); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.UpgradeTuning(ctx); err != nil {
		t.Fatal(err)
	}
	if !r.has(ModulesFile) {
		t.Fatal("an install that turned it on before must get the module file at panel start")
	}
	before := len(r.calls)
	if err := r.svc.UpgradeTuning(ctx); err != nil {
		t.Fatal(err)
	}
	if applied(r.calls[before:]) {
		t.Fatalf("nothing to do must run nothing: %v", r.calls[before:])
	}
	if _, err := r.svc.SetTuning(ctx, "conntrack", false); err != nil {
		t.Fatal(err)
	}
	if r.has(ModulesFile) || r.has(TuningFile) {
		t.Fatal("files left after turning it off")
	}

	r.inLXC = true
	r.write(TuningFile, conntrackLimit+" = 131072\n"+conntrackTW+" = 60\n")
	before = len(r.calls)
	if err := r.svc.UpgradeTuning(ctx); err != nil {
		t.Fatal(err)
	}
	if applied(r.calls[before:]) {
		t.Fatalf("no sysctl in a container: %v", r.calls[before:])
	}
}

func applied(calls []string) bool {
	return slices.ContainsFunc(calls, func(c string) bool {
		return strings.HasPrefix(c, "sysctl") || strings.HasPrefix(c, "modprobe")
	})
}

func TestUDPBuffersSequence(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.sysctl("net.core.rmem_max", "212992")
	r.sysctl("net.core.wmem_max", "212992")
	if it := r.item("udp_buffers"); !it.Available || it.On || it.Recommended != "7340032 · 7340032" {
		t.Fatalf("fresh: %+v", it)
	}
	if _, err := r.svc.SetTuning(ctx, "udp_buffers", true); err != nil {
		t.Fatal(err)
	}
	if r.live("net.core.rmem_max") != "7340032" || r.live("net.core.wmem_max") != "7340032" {
		t.Fatal("not applied")
	}
	if _, err := r.svc.SetTuning(ctx, "udp_buffers", false); err != nil {
		t.Fatal(err)
	}
	if r.live("net.core.rmem_max") != "212992" || r.has(TuningFile) {
		t.Fatal("turning off must restore and clean up")
	}
	r.sysctl("net.core.rmem_max", "16777216")
	if it := r.item("udp_buffers"); it.Recommended != "16777216 · 7340032" {
		t.Fatalf("must never lower a larger live value: %+v", it)
	}
}
