package guard

import (
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/edge"
)

const (
	RuleWebShell    = "web_shell"
	RuleCodeWrite   = "code_write"
	RulePersistence = "host_persistence"
	RuleKernelLoad  = "kernel_load"
	RuleAppShell    = "app_shell"
	RuleHostShell   = "host_shell"
	RuleEdgeExec    = "edge_exec"

	kernelPolicy = "ingrest-kernel"

	SeverityCritical = "critical"
	SeverityWarning  = "warning"
)

var (
	Rules  = []string{RuleWebShell, RuleCodeWrite, RulePersistence, RuleKernelLoad, RuleEdgeExec, RuleAppShell, RuleHostShell}
	OptIn  = []string{RuleAppShell, RuleHostShell}
	OptOut = []string{RuleWebShell, RuleCodeWrite, RulePersistence, RuleKernelLoad, RuleEdgeExec}
)

const initGrace = time.Minute

var severities = map[string]string{
	RuleWebShell:    SeverityCritical,
	RuleCodeWrite:   SeverityWarning,
	RulePersistence: SeverityCritical,
	RuleKernelLoad:  SeverityCritical,
	RuleEdgeExec:    SeverityCritical,
	RuleAppShell:    SeverityWarning,
	RuleHostShell:   SeverityWarning,
}

type proc struct {
	Binary    string
	Args      string
	UID       uint32
	Container string
	Outside   bool
}

type event struct {
	Kind      string
	At        time.Time
	InitStart time.Time
	Proc      proc
	Parent    proc
	Ancestors []string
	AncCtrs   []string
	Path      string
	Policy    string
	Addr      netip.Addr
	Port      uint16
}

type hit struct {
	Rule      string
	Name      string
	Scope     string
	Severity  string
	Container string
	Binary    string
	Args      string
	Parent    string
	Chain     []string
	Target    string
	UID       uint32
}

const (
	webServerNames  = `(nginx|php-fpm[0-9.]*|php-cgi[0-9.]*|lsphp[0-9]*|apache2|httpd|uwsgi|frankenphp|caddy)`
	shellNames      = `(sh|bash|dash|ash|zsh|ksh|csh|tcsh|fish|busybox)`
	fetchNames      = `(curl|wget|nc|ncat|netcat|socat|telnet)`
	appShellNames   = `(` + shellNames + `|` + fetchNames + `|python[0-9.]*|perl[0-9.]*|ruby[0-9.]*|lua[0-9.]*|php[0-9.]*|node)`
	suspiciousNames = `(` + appShellNames + `|base64|whoami|id|uname|hostname|ps|ifconfig|netstat|ss|crontab|chmod|nohup|setsid)`
	hostShellNames  = `(` + shellNames + `|` + fetchNames + `)`
)

var (
	webServer     = regexp.MustCompile(`^` + webServerNames + `$`)
	suspicious    = regexp.MustCompile(`^` + suspiciousNames + `$`)
	shell         = regexp.MustCompile(`^` + shellNames + `$`)
	appShellBin   = regexp.MustCompile(`^` + appShellNames + `$`)
	hostShellBin  = regexp.MustCompile(`^` + hostShellNames + `$`)
	containerInit = []string{"docker-init", "tini", "dumb-init"}
	interactive   = []string{"sshd", "sshd-session", "login", "su", "sudo", "doas", "tmux", "tmux: server", "screen", "SCREEN", "cron", "crond", "anacron", "atd", "run-parts"}
	hostServices  = []string{"systemd", "init", "needrestart", "unattended-upgrade"}
	mailer        = regexp.MustCompile(`^-c\s+["']?(?:/usr/lib/|(?:/usr|/usr/local)?/s?bin/)?(sendmail|msmtp|ssmtp|exim4?|postfix)(\s|["']|$)`)
	codeExt       = []string{".php", ".phtml", ".phar", ".php5", ".php7", ".pht", ".phps", ".jsp", ".jspx", ".aspx", ".cgi"}
	persistent    = []string{"/etc/cron", "/var/spool/cron/", "/etc/systemd/system/", "/etc/ld.so.preload", "/etc/sudoers", "/etc/passwd", "/etc/shadow", "/etc/ssh/sshd_config", "/etc/profile", "/etc/bash.bashrc", "/root/.ssh/", "/root/.bashrc", "/root/.profile"}
	bpfLoaders    = []string{"systemd", "runc", "containerd", "containerd-shim", "containerd-shim-runc-v2", "dockerd"}
	moduleLoaders = []string{"systemd", "systemd-modules-load", "systemd-udevd"}
	modprobes     = []string{"modprobe", "kmod"}
	modprobeBy    = []string{"systemd-udevd", "systemd-modules-load", "dockerd", "containerd"}
	packageTools  = []string{"dpkg", "apt", "apt-get", "aptitude", "unattended-upgrade"}
	systemDirs    = []string{"/usr/bin/", "/usr/sbin/", "/usr/lib/", "/usr/libexec/", "/bin/", "/sbin/", "/lib/", "/usr/lib/systemd/", "/lib/systemd/", "/usr/lib/openssh/", "/usr/libexec/openssh/"}
	sysWriters    = []string{"dpkg", "apt", "apt-get", "aptitude", "useradd", "usermod", "userdel", "groupadd", "groupmod", "groupdel", "chpasswd", "passwd", "chsh", "chfn", "vipw", "newusers", "systemd-sysusers", "systemd-tmpfiles", "unattended-upgrade"}
)

func base(p string) string { return path.Base(p) }

type judge struct {
	panel   string
	skipCtr func(id string) bool
	edgeCtr func(id string) bool
	inTree  func(module string) bool
}

func (j judge) fromPanel(ev event) bool {
	if j.panel == "" {
		return false
	}
	return ev.Proc.Binary == j.panel || ev.Parent.Binary == j.panel || slices.Contains(ev.Ancestors, j.panel)
}

func (j judge) by(ev event, names []string) bool {
	if slices.Contains(names, base(ev.Proc.Binary)) || slices.Contains(names, base(ev.Parent.Binary)) {
		return true
	}
	for _, a := range ev.Ancestors {
		if slices.Contains(names, base(a)) {
			return true
		}
	}
	return slices.ContainsFunc(names, func(n string) bool { return strings.Contains(ev.Proc.Args, "/"+n) })
}

func (j judge) eval(ev event) (hit, bool) {
	if ev.Proc.Container != "" && j.skipCtr != nil && j.skipCtr(ev.Proc.Container) {
		return hit{}, false
	}
	if ev.Kind == "write" && buildStep(ev) {
		return hit{}, false
	}
	h := hit{Container: ev.Proc.Container, Binary: ev.Proc.Binary, Args: ev.Proc.Args, Parent: ev.Parent.Binary, Chain: ev.Ancestors, UID: ev.Proc.UID}
	switch ev.Kind {
	case "exec":
		child, parent := base(ev.Proc.Binary), base(ev.Parent.Binary)
		if sendsMail(ev.Proc) {
			return hit{}, false
		}
		switch {
		case webServer.MatchString(parent) && suspicious.MatchString(child):
			h.Rule = RuleWebShell
		case j.edgeExec(ev):
			h.Rule = RuleEdgeExec
		case webServer.MatchString(parent):
			return hit{}, false
		case ev.Proc.Container != "" && j.appShell(ev):
			h.Rule = RuleAppShell
		case ev.Proc.Container == "" && j.hostShell(ev):
			h.Rule = RuleHostShell
		default:
			return hit{}, false
		}
		h.Target = parent + " → " + child
	case "write":
		if j.fromPanel(ev) {
			return hit{}, false
		}
		h.Target = ev.Path
		keys := strings.HasSuffix(ev.Path, "/.ssh/authorized_keys") || strings.HasSuffix(ev.Path, "/.ssh/authorized_keys2")
		switch {
		case ev.Proc.Container == "" && (keys || slices.ContainsFunc(persistent, func(p string) bool { return strings.HasPrefix(ev.Path, p) })):
			if j.by(ev, sysWriters) {
				return hit{}, false
			}
			h.Rule = RulePersistence
		case !keys && slices.ContainsFunc(codeExt, func(x string) bool { return strings.HasSuffix(ev.Path, x) }):
			if j.by(ev, []string{"dpkg", "apt", "apt-get"}) {
				return hit{}, false
			}
			h.Rule = RuleCodeWrite
		default:
			return hit{}, false
		}
	case "kernel":
		if j.fromPanelLoad(ev) || j.kernelLoader(ev) {
			return hit{}, false
		}
		h.Rule, h.Target = RuleKernelLoad, ev.Path
	default:
		return hit{}, false
	}
	h.Severity = severities[h.Rule]
	return h, true
}

func sendsMail(p proc) bool {
	return shell.MatchString(base(p.Binary)) && mailer.MatchString(p.Args) && !strings.ContainsAny(p.Args, ";|&$`<>()\n")
}

func (j judge) edgeExec(ev event) bool {
	return ev.Proc.Container != "" && j.edgeCtr != nil && j.edgeCtr(ev.Proc.Container) &&
		base(ev.Parent.Binary) == "nginx" && ev.Proc.Binary != edge.NginxBinary
}

func (j judge) spawn(ev event) bool {
	child, parent := base(ev.Proc.Binary), base(ev.Parent.Binary)
	return ev.Parent.Binary != "" && !strings.HasPrefix(ev.Parent.Binary, "[") && child != parent &&
		!shell.MatchString(parent) && !launcher(ev) && !runStep(ev)
}

func runtimeBin(p string) bool {
	b := base(p)
	return (strings.HasPrefix(b, "runc") || strings.HasPrefix(b, "containerd-shim")) && slices.Contains(systemDirs, path.Dir(p)+"/")
}

func launcher(ev event) bool {
	if ev.Parent.Container == "" && runtimeBin(ev.Parent.Binary) {
		return true
	}
	return slices.Contains(containerInit, base(ev.Parent.Binary)) && len(ev.Ancestors) > 0 && len(ev.AncCtrs) > 0 &&
		ev.AncCtrs[0] == "" && runtimeBin(ev.Ancestors[0])
}

func runStep(ev event) bool {
	return ev.Proc.Container == "" && systemBin(ev.Parent.Binary, []string{"buildkit-runc"}) &&
		len(ev.Ancestors) > 0 && systemBin(ev.Ancestors[0], []string{"buildkitd"})
}

func (j judge) appShell(ev event) bool {
	if ev.Proc.Outside || !appShellBin.MatchString(base(ev.Proc.Binary)) || !j.spawn(ev) {
		return false
	}
	return ev.InitStart.IsZero() || ev.At.IsZero() || ev.At.Sub(ev.InitStart) >= initGrace
}

func (j judge) hostShell(ev event) bool {
	if !hostShellBin.MatchString(base(ev.Proc.Binary)) || !j.spawn(ev) || j.fromPanel(ev) {
		return false
	}
	if systemBin(ev.Parent.Binary, hostServices) || rootLogrotate(ev) {
		return false
	}
	return !slices.ContainsFunc(append([]string{ev.Parent.Binary}, ev.Ancestors...), func(a string) bool {
		return systemBin(a, interactive) || systemBin(a, packageTools)
	})
}

func rootLogrotate(ev event) bool {
	return systemBin(ev.Parent.Binary, []string{"logrotate"}) && ev.Parent.UID == 0 && startedByUnit(ev.Ancestors)
}

func startedByUnit(chain []string) bool {
	if len(chain) == 0 {
		return false
	}
	if systemBin(chain[0], []string{"systemd"}) {
		return true
	}
	return strings.HasPrefix(chain[0], "/proc/self/fd/") && len(chain) > 1 && systemBin(chain[1], []string{"systemd"})
}

func systemBin(p string, names []string) bool {
	return slices.Contains(names, base(p)) && slices.Contains(systemDirs, path.Dir(p)+"/")
}

func buildStep(ev event) bool {
	if ev.Proc.Container != "" {
		return false
	}
	chain := append([]string{ev.Parent.Binary}, ev.Ancestors...)
	for i := range len(chain) - 1 {
		if systemBin(chain[i], []string{"buildkit-runc"}) && systemBin(chain[i+1], []string{"buildkitd"}) {
			return true
		}
	}
	return false
}

func (j judge) byUnit(ev event) bool {
	return startedByUnit(append([]string{ev.Parent.Binary}, ev.Ancestors...))
}

func (j judge) kernelLoader(ev event) bool {
	kernel := ev.Parent.Binary == "" || strings.HasPrefix(ev.Parent.Binary, "[")
	switch {
	case ev.Path == "kexec":
		return false
	case ev.Path == "bpf CGROUP_DEVICE" && systemBin(ev.Proc.Binary, []string{"buildkit-runc"}) && systemBin(ev.Parent.Binary, []string{"buildkitd"}):
		return true
	case strings.HasPrefix(ev.Path, "bpf"):
		if systemBin(ev.Proc.Binary, bpfLoaders) {
			return true
		}
	case systemBin(ev.Proc.Binary, moduleLoaders), systemBin(ev.Proc.Binary, modprobes) && (kernel || systemBin(ev.Parent.Binary, modprobeBy)):
		return true
	case j.byUnit(ev) && j.inTreeModprobe(ev):
		return true
	}
	return slices.ContainsFunc(append([]string{ev.Parent.Binary}, ev.Ancestors...), func(a string) bool { return systemBin(a, packageTools) })
}

func (j judge) fromPanelLoad(ev event) bool {
	switch {
	case j.panel == "", ev.Path == "kexec":
		return false
	case ev.Proc.Binary == j.panel:
		return true
	case ev.Parent.Binary != j.panel, !strings.HasPrefix(ev.Path, "module "):
		return false
	}
	return j.inTreeModprobe(ev)
}

func (j judge) inTreeModprobe(ev event) bool {
	return systemBin(ev.Proc.Binary, modprobes) && plainModprobe(ev.Proc.Args) && j.inTree != nil && j.inTree(strings.TrimPrefix(ev.Path, "module "))
}

var modprobeRedirects = []string{"--dirname", "--config", "--set-version", "--force"}

func plainModprobe(args string) bool {
	for i, f := range strings.Fields(strings.NewReplacer(`"`, " ", "'", " ").Replace(args)) {
		switch {
		case i == 0 && f == "insmod", strings.Contains(f, "/"), strings.Contains(f, ".ko"):
			return false
		case strings.HasPrefix(f, "--"):
			if slices.ContainsFunc(modprobeRedirects, func(o string) bool { return strings.HasPrefix(f, o) }) {
				return false
			}
		case strings.HasPrefix(f, "-") && strings.ContainsAny(f, "dCSf"):
			return false
		}
	}
	return true
}

func (h hit) fingerprint(workload string) string {
	return strings.Join([]string{h.Rule, workload, base(h.Binary), h.Target}, "|")
}
