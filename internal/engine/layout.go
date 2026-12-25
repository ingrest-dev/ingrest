package engine

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
)

const (
	SourceConfig   = "config"
	SourceManual   = "manual"
	SourceDetected = "detected"
	SourceDefault  = "default"

	defaultDaemonFile = "/etc/docker/daemon.json"
)

type Layout struct {
	Source     string
	Sockets    []string
	ConfigFile string
	PID        int
	Unknown    bool
}

type Daemon struct {
	PID        int
	Args       []string
	Hosts      []string
	ConfigFile string
}

var activeSockets atomic.Pointer[[]string]

func ParseDaemonArgs(args []string) Daemon {
	d := Daemon{Args: args}
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch {
		case a == "-H" || a == "--host":
			d.Hosts = append(d.Hosts, next())
		case strings.HasPrefix(a, "--host="):
			d.Hosts = append(d.Hosts, strings.TrimPrefix(a, "--host="))
		case strings.HasPrefix(a, "-H"):
			d.Hosts = append(d.Hosts, strings.TrimPrefix(strings.TrimPrefix(a, "-H"), "="))
		case a == "--config-file":
			d.ConfigFile = next()
		case strings.HasPrefix(a, "--config-file="):
			d.ConfigFile = strings.TrimPrefix(a, "--config-file=")
		}
	}
	return d
}

type daemonCache struct {
	mu    sync.Mutex
	proc  string
	uid   uint32
	last  Daemon
	start string
}

var daemons = &daemonCache{proc: "/proc"}

func runningDaemon() (Daemon, bool) { return daemons.find() }

func DaemonEpoch() string {
	daemons.mu.Lock()
	defer daemons.mu.Unlock()
	d, ok := daemons.findLocked()
	if !ok {
		return ""
	}
	return strconv.Itoa(d.PID) + ":" + daemons.start
}

func (c *daemonCache) find() (Daemon, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.findLocked()
}

func (c *daemonCache) findLocked() (Daemon, bool) {
	if c.last.PID != 0 {
		pid := strconv.Itoa(c.last.PID)
		if c.start != "" && startTime(c.proc, pid) == c.start && comm(c.proc, pid) == "dockerd" {
			return c.last, true
		}
	}
	d, ok := c.scan()
	c.last, c.start = Daemon{}, ""
	if ok {
		c.last, c.start = d, startTime(c.proc, strconv.Itoa(d.PID))
	}
	return d, ok
}

func comm(proc, pid string) string {
	raw, err := os.ReadFile(filepath.Join(proc, pid, "comm"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func startTime(proc, pid string) string {
	raw, err := os.ReadFile(filepath.Join(proc, pid, "stat"))
	if err != nil {
		return ""
	}
	i := strings.LastIndexByte(string(raw), ')')
	if i < 0 {
		return ""
	}
	f := strings.Fields(string(raw[i+1:]))
	if len(f) < 20 {
		return ""
	}
	return f[19]
}

func (c *daemonCache) sameNamespace(pid string) bool {
	self, err := os.Readlink(filepath.Join(c.proc, "self", "ns", "mnt"))
	if err != nil {
		return false
	}
	other, err := os.Readlink(filepath.Join(c.proc, pid, "ns", "mnt"))
	return err == nil && other == self
}

func (c *daemonCache) allUids(pid string) bool {
	raw, err := os.ReadFile(filepath.Join(c.proc, pid, "status"))
	if err != nil {
		return false
	}
	for line := range strings.Lines(string(raw)) {
		f := strings.Fields(line)
		if len(f) != 5 || f[0] != "Uid:" {
			continue
		}
		want := strconv.FormatUint(uint64(c.uid), 10)
		return f[1] == want && f[2] == want && f[3] == want && f[4] == want
	}
	return false
}

func (c *daemonCache) scan() (Daemon, bool) {
	entries, err := os.ReadDir(c.proc)
	if err != nil {
		return Daemon{}, false
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		dir := filepath.Join(c.proc, e.Name())
		if comm(c.proc, e.Name()) != "dockerd" {
			continue
		}
		fi, err := os.Stat(dir)
		if err != nil {
			continue
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Uid != c.uid || !c.allUids(e.Name()) || !c.sameNamespace(e.Name()) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if err != nil {
			continue
		}
		args := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")[1:]
		if slices.Contains(args, "--validate") {
			continue
		}
		d := ParseDaemonArgs(args)
		d.PID = pid
		if d.ConfigFile != "" && !filepath.IsAbs(d.ConfigFile) {
			if cwd, err := os.Readlink(filepath.Join(dir, "cwd")); err == nil {
				d.ConfigFile = filepath.Join(cwd, d.ConfigFile)
			}
		}
		return d, true
	}
	return Daemon{}, false
}

var argvRe = regexp.MustCompile(`argv\[\]=(.*?) ;`)

func unitDaemon(ctx context.Context) (Daemon, bool) {
	out, err := exec.CommandContext(ctx, "systemctl", "show", "docker.service", "--property=ExecStart", "--value").Output()
	if err != nil {
		return Daemon{}, false
	}
	return parseExecStart(out)
}

func parseExecStart(out []byte) (Daemon, bool) {
	m := argvRe.FindSubmatch(out)
	if m == nil {
		return Daemon{}, false
	}
	argv := strings.Fields(string(m[1]))
	if len(argv) == 0 {
		return Daemon{}, false
	}
	return ParseDaemonArgs(argv[1:]), true
}

func DaemonArgs(ctx context.Context) (running, unit []string) {
	if d, ok := runningDaemon(); ok {
		running = d.Args
	}
	if d, ok := unitDaemon(ctx); ok {
		unit = d.Args
	}
	return running, unit
}

func configHosts(path string) []string {
	if path == "" {
		path = defaultDaemonFile
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc struct {
		Hosts []string `json:"hosts"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	return doc.Hosts
}

var listenCache struct {
	sync.Mutex
	pid   int
	value string
}

func unitListen(ctx context.Context, pid int) (string, bool) {
	listenCache.Lock()
	defer listenCache.Unlock()
	if pid != 0 && pid == listenCache.pid {
		return listenCache.value, true
	}
	out, err := exec.CommandContext(ctx, "systemctl", "show", "docker.socket", "--property=Listen", "--value").Output()
	if err != nil {
		return "", false
	}
	f := strings.Fields(string(out))
	if len(f) == 0 || !filepath.IsAbs(f[0]) {
		return "", true
	}
	listenCache.pid, listenCache.value = pid, f[0]
	return f[0], true
}

func usableSocket(path string) string {
	if path == "" || slices.Contains(DefaultSockets, path) || SocketOwner(path) != 0 {
		return ""
	}
	return path
}

func daemonSocket(ctx context.Context, d Daemon) (string, bool) {
	hosts := d.Hosts
	if len(hosts) == 0 {
		hosts = configHosts(d.ConfigFile)
	}
	for _, h := range hosts {
		if strings.HasPrefix(h, "fd://") {
			p, ok := unitListen(ctx, d.PID)
			return usableSocket(p), ok
		}
		if p, ok := strings.CutPrefix(h, "unix://"); ok {
			return usableSocket(p), true
		}
	}
	return "", true
}

func Detect(ctx context.Context, configured []string, manual string) Layout {
	l := Layout{Source: SourceDefault, Sockets: DefaultSockets}
	d, ok := runningDaemon()
	if !ok {
		d, ok = unitDaemon(ctx)
	}
	if ok {
		l.PID, l.ConfigFile = d.PID, d.ConfigFile
		s, known := daemonSocket(ctx, d)
		l.Unknown = !known
		if s != "" {
			l.Source, l.Sockets = SourceDetected, []string{s}
		}
	}
	if manual != "" {
		l.Source, l.Sockets = SourceManual, []string{manual}
	}
	if len(configured) > 0 {
		l.Source, l.Sockets = SourceConfig, configured
	}
	return l
}
