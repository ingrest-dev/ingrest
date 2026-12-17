package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

type lane struct {
	Name  string
	Tests []string
	Env   map[string]string
}

type laneRun struct {
	lane
	Log     string
	Elapsed time.Duration
	Err     error
	Results []result
}

func main() {
	run := flag.String("run", ".", "regexp of top-level tests to run")
	out := flag.String("out", ".dev/vmpar", "directory for logs, reports and durations")
	seed := flag.String("seed", ".dev/full-run/vm-suite.log", "go test -v log to take durations from when none are stored")
	vms := flag.String("vms", "", "Proxmox VM ids to start first and shut down at the end, space separated")
	plan := flag.Bool("plan", false, "print the lanes and exit")
	timeout := flag.Duration("timeout", 120*time.Minute, "timeout of each go test process")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := do(ctx, *run, *out, *seed, *vms, *plan, *timeout); err != nil {
		fmt.Fprintln(os.Stderr, "vmpar:", err)
		os.Exit(1)
	}
}

func do(ctx context.Context, pattern, out, seed, vms string, planOnly bool, timeout time.Duration) error {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return err
	}
	all, err := discover("test/vm")
	if err != nil {
		return err
	}
	durationsFile := filepath.Join(out, "durations.json")
	durations := loadDurations(durationsFile, seed)
	phases := plan(all, re, durations, hosts())
	printPlan(os.Stdout, phases, durations)
	if planOnly {
		return nil
	}
	if vms != "" {
		defer func() {
			if err := proxmox(vms, "qm shutdown %s --timeout 60"); err != nil {
				fmt.Fprintln(os.Stderr, "vmpar:", err)
			}
		}()
		if err := proxmox(vms, "qm start %s || true"); err != nil {
			return err
		}
		if err := waitHosts(ctx, phases, 5*time.Minute); err != nil {
			return err
		}
	}
	runDir := filepath.Join(out, time.Now().Format("2006-01-02-1504"))
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return err
	}
	binary, err := filepath.Abs(filepath.Join(runDir, "vm.test"))
	if err != nil {
		return err
	}
	build := exec.CommandContext(ctx, "go", "test", "-tags", "vm", "-c", "-o", binary, "./test/vm")
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		return fmt.Errorf("build test binary: %w", err)
	}
	start := time.Now()
	var runs []laneRun
	for _, phase := range phases {
		runs = append(runs, runPhase(ctx, binary, runDir, phase, timeout)...)
		if ctx.Err() != nil {
			break
		}
	}
	for _, r := range runs {
		for _, res := range r.Results {
			if res.Status == "PASS" {
				durations[res.Name] = res.Seconds
			}
		}
	}
	if err := saveDurations(durationsFile, durations); err != nil {
		fmt.Fprintln(os.Stderr, "vmpar: durations:", err)
	}
	report := filepath.Join(runDir, "report.md")
	failed := writeReport(report, runs, time.Since(start))
	fmt.Printf("\nreport: %s\n", report)
	if failed {
		return errors.New("some tests failed")
	}
	return ctx.Err()
}

type hostSet struct {
	host, reset, host2, reset2, tiny, resetTiny string
}

func hosts() hostSet {
	return hostSet{
		host: os.Getenv("VM_HOST"), reset: os.Getenv("VM_RESET"),
		host2: os.Getenv("VM_HOST2"), reset2: os.Getenv("VM_RESET2"),
		tiny: os.Getenv("VM_TINY"), resetTiny: os.Getenv("VM_RESET_TINY"),
	}
}

func plan(all []vmTest, re *regexp.Regexp, durations map[string]float64, h hostSet) [][]lane {
	var singles, pairs, tinies []string
	for _, t := range all {
		if !re.MatchString(t.Name) {
			continue
		}
		switch t.Kind {
		case twoHost:
			pairs = append(pairs, t.Name)
		case tiny:
			tinies = append(tinies, t.Name)
		default:
			singles = append(singles, t.Name)
		}
	}
	if h.tiny == "" {
		singles, tinies = append(singles, tinies...), nil
	}
	primary := map[string]string{"VM_HOST": h.host, "VM_RESET": h.reset, "VM_HOST2": "", "VM_RESET2": "", "VM_TINY": "", "VM_RESET_TINY": ""}
	var first []lane
	if h.host2 == "" {
		first = append(first, lane{Name: "a", Tests: append(singles, pairs...), Env: primary})
		pairs = nil
	} else {
		parts := split(singles, durations, 2)
		second := maps.Clone(primary)
		second["VM_HOST"], second["VM_RESET"] = h.host2, h.reset2
		first = append(first, lane{Name: "a", Tests: parts[0], Env: primary}, lane{Name: "b", Tests: parts[1], Env: second})
	}
	if len(tinies) > 0 {
		env := maps.Clone(primary)
		env["VM_TINY"], env["VM_RESET_TINY"] = h.tiny, h.resetTiny
		env["VM_HOST"], env["VM_RESET"] = h.tiny, h.resetTiny
		first = append(first, lane{Name: "tiny", Tests: tinies, Env: env})
	}
	phases := [][]lane{first}
	if len(pairs) > 0 {
		env := maps.Clone(primary)
		env["VM_HOST2"], env["VM_RESET2"] = h.host2, h.reset2
		phases = append(phases, []lane{{Name: "pair", Tests: pairs, Env: env}})
	}
	for i, p := range phases {
		phases[i] = slices.DeleteFunc(p, func(l lane) bool { return len(l.Tests) == 0 })
	}
	return slices.DeleteFunc(phases, func(p []lane) bool { return len(p) == 0 })
}

func printPlan(w io.Writer, phases [][]lane, durations map[string]float64) {
	for i, p := range phases {
		fmt.Fprintf(w, "phase %d\n", i+1)
		for _, l := range p {
			var sum float64
			for _, t := range l.Tests {
				sum += cmp.Or(durations[t], unknownSeconds)
			}
			fmt.Fprintf(w, "  %-5s %-24s %3d tests, ~%.0f min\n", l.Name, l.Env["VM_HOST"], len(l.Tests), sum/60)
		}
	}
}

func runPhase(ctx context.Context, binary, dir string, phase []lane, timeout time.Duration) []laneRun {
	runs := make([]laneRun, len(phase))
	var wg sync.WaitGroup
	for i, l := range phase {
		runs[i] = laneRun{lane: l, Log: filepath.Join(dir, l.Name+".log")}
		wg.Go(func() { runLane(ctx, binary, &runs[i], timeout) })
	}
	wg.Wait()
	return runs
}

var progress sync.Mutex

func runLane(ctx context.Context, binary string, r *laneRun, timeout time.Duration) {
	f, err := os.Create(r.Log)
	if err != nil {
		r.Err = err
		return
	}
	defer f.Close()
	if err := os.Remove(trafficLog(r.Log)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.Err = err
		return
	}
	cmd := exec.CommandContext(ctx, binary, "-test.v", "-test.count=1", "-test.timeout", timeout.String(), "-test.run", runPattern(r.Tests))
	cmd.Dir = "test/vm"
	cmd.Env = os.Environ()
	for k, v := range r.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	if traffic, err := filepath.Abs(trafficLog(r.Log)); err == nil {
		cmd.Env = append(cmd.Env, "VM_TRAFFIC_LOG="+traffic)
	}
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = time.Minute
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	start := time.Now()
	if err := cmd.Start(); err != nil {
		r.Err = err
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(io.TeeReader(pr, f))
		sc.Buffer(make([]byte, 1<<20), 16<<20)
		for sc.Scan() {
			if line := sc.Text(); resultLine.MatchString(line) || strings.HasPrefix(line, "FAIL") || strings.HasPrefix(line, "panic:") {
				progress.Lock()
				fmt.Printf("[%s %s] %s\n", time.Now().Format("15:04"), r.Name, line)
				progress.Unlock()
			}
		}
		if err := sc.Err(); err != nil {
			fmt.Fprintf(f, "\nvmpar: log scan: %v\n", err)
		}
		_, _ = io.Copy(f, pr)
	}()
	r.Err = cmd.Wait()
	_ = pw.Close()
	<-done
	r.Elapsed = time.Since(start)
	r.Results = resultsOf(r.Log)
}

func loadDurations(path, seed string) map[string]float64 {
	out := map[string]float64{}
	if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &out) == nil && len(out) > 0 {
		return out
	}
	for _, r := range resultsOf(seed) {
		if r.Status == "PASS" {
			out[r.Name] = r.Seconds
		}
	}
	return out
}

func saveDurations(path string, d map[string]float64) error {
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

func writeReport(path string, runs []laneRun, total time.Duration) bool {
	var b strings.Builder
	failed := false
	fmt.Fprintf(&b, "# VM tests in parallel\n\nWall time %s.\n\n| Lane | Host | Tests | Pass | Fail | Skip | Time | Result |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n", total.Round(time.Second))
	var failures []string
	for _, r := range runs {
		count := map[string]int{}
		for _, res := range r.Results {
			count[res.Status]++
			if res.Status == "FAIL" {
				failures = append(failures, fmt.Sprintf("- %s (%s, %.0fs)", res.Name, r.Name, res.Seconds))
			}
		}
		status := "ok"
		if r.Err != nil {
			status = "FAIL: " + r.Err.Error()
			failed = true
		}
		missing := len(r.Tests) - len(r.Results)
		if missing > 0 {
			status += fmt.Sprintf(", %d without a result", missing)
			failed = true
		}
		fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %d | %s | %s |\n", r.Name, r.Env["VM_HOST"], len(r.Tests), count["PASS"], count["FAIL"], count["SKIP"], r.Elapsed.Round(time.Second), status)
	}
	if len(failures) > 0 {
		fmt.Fprintf(&b, "\n## Failures\n\n%s\n", strings.Join(failures, "\n"))
	}
	traffic := readTraffic(runs)
	writeTraffic(&b, traffic)
	writeDisk(&b, traffic)
	b.WriteString("\nLogs: one `<lane>.log` per lane next to this file; failed tests keep host logs in `.vmtest/<test>/`.\n")
	_ = os.WriteFile(path, []byte(b.String()), 0o600)
	fmt.Print("\n" + b.String())
	return failed
}

func proxmox(ids, format string) error {
	var cmds []string
	for id := range strings.FieldsSeq(ids) {
		cmds = append(cmds, fmt.Sprintf(format, id))
	}
	if len(cmds) == 0 {
		return nil
	}
	host := cmp.Or(os.Getenv("VM_PROXMOX"), "pve")
	out, err := exec.CommandContext(context.Background(), "ssh", "-o", "BatchMode=yes", "root@"+host, strings.Join(cmds, "; ")).CombinedOutput()
	if err != nil {
		return fmt.Errorf("proxmox %q: %w\n%s", cmds, err, out)
	}
	return nil
}

func waitHosts(ctx context.Context, phases [][]lane, limit time.Duration) error {
	seen := map[string]bool{}
	for _, p := range phases {
		for _, l := range p {
			for _, k := range []string{"VM_HOST", "VM_HOST2", "VM_TINY"} {
				if addr := l.Env[k]; addr != "" {
					seen[addr] = true
				}
			}
		}
	}
	end := time.Now().Add(limit)
	for addr := range seen {
		for {
			err := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "-o", "StrictHostKeyChecking=accept-new", addr, "true").Run()
			if err == nil {
				break
			}
			if ctx.Err() != nil || time.Now().After(end) {
				return fmt.Errorf("ssh to %s: %w", addr, cmp.Or(ctx.Err(), err))
			}
			time.Sleep(3 * time.Second)
		}
	}
	return nil
}
