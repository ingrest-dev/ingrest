package hostsys

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const hostsBase = "127.0.0.1\tlocalhost\n127.0.1.1\tlocalhost.localdomain\tlocalhost\n# IPv6\n::1     localhost ip6-localhost ip6-loopback\n"

func (r *rig) hosts() string {
	r.t.Helper()
	raw, err := os.ReadFile(r.at(HostsPath))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(raw)
}

func (r *rig) checkHosts(step string) {
	r.t.Helper()
	var loop []string
	for line := range strings.SplitSeq(r.hosts(), "\n") {
		if f := strings.Fields(line); len(f) > 0 && f[0] == hostsLoopback {
			loop = append(loop, line)
		}
	}
	if len(loop) != 1 {
		r.t.Fatalf("%s: want one %s line, got %q", step, hostsLoopback, loop)
	}
	if f := strings.Fields(loop[0]); f[1] != r.host {
		r.t.Fatalf("%s: %s line %q does not start with the host name %q", step, hostsLoopback, loop[0], r.host)
	}
	for _, keep := range []string{"127.0.0.1\tlocalhost\n", "::1     localhost ip6-localhost ip6-loopback\n", "# IPv6\n"} {
		if !strings.Contains(r.hosts(), keep) {
			r.t.Fatalf("%s: lost %q:\n%s", step, keep, r.hosts())
		}
	}
}

func TestSetHostnameSequence(t *testing.T) {
	r := newRig(t)
	if err := os.MkdirAll(r.at("/etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.write(HostsPath, hostsBase)

	for _, bad := range []string{"", "bad_name", "-web", "web-", "123", "1.2.3.4", "a..b", strings.Repeat("a", 65), "web one"} {
		if _, err := r.svc.SetHostname(t.Context(), bad); !errors.Is(err, ErrHostnameInvalid) {
			t.Fatalf("%q: want ErrHostnameInvalid, got %v", bad, err)
		}
	}
	if r.hosts() != hostsBase || r.host != "vm" || len(r.calls) != 0 {
		t.Fatalf("invalid names changed something: host %q, calls %v", r.host, r.calls)
	}

	r.inLXC = true
	if _, err := r.svc.SetHostname(t.Context(), "web-1"); !errors.Is(err, ErrHostnameContainer) {
		t.Fatalf("container: %v", err)
	}
	if r.hosts() != hostsBase || r.host != "vm" {
		t.Fatal("container: changed the name")
	}
	r.inLXC = false

	res, err := r.svc.SetHostname(t.Context(), "  Web-1 ")
	if err != nil || res.Name != "web-1" || res.CloudHosts || r.host != "web-1" {
		t.Fatalf("set web-1: %+v %v, host %q", res, err, r.host)
	}
	r.checkHosts("web-1")
	if !strings.Contains(r.hosts(), "127.0.1.1\tweb-1 localhost.localdomain localhost\n") {
		t.Fatalf("web-1 keeps the old aliases:\n%s", r.hosts())
	}
	if r.has(CloudHostnameCfg) {
		t.Fatal("cloud-init setting written without cloud-init")
	}
	if r.svc.Services(t.Context()).Host != "web-1" {
		t.Fatal("services still show the old name")
	}

	if err := os.MkdirAll(r.at(CloudDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.SetHostname(t.Context(), "app.example.com"); err != nil {
		t.Fatal(err)
	}
	r.checkHosts("fqdn")
	if !strings.Contains(r.hosts(), "127.0.1.1\tapp.example.com app localhost.localdomain localhost\n") {
		t.Fatalf("fqdn line:\n%s", r.hosts())
	}
	if raw, _ := os.ReadFile(r.at(CloudHostnameCfg)); string(raw) != "preserve_hostname: true\n" {
		t.Fatalf("cloud-init setting: %q", raw)
	}

	if _, err := r.svc.SetHostname(t.Context(), "web-1"); err != nil {
		t.Fatal(err)
	}
	r.checkHosts("back")
	if !strings.Contains(r.hosts(), "127.0.1.1\tweb-1 localhost.localdomain localhost\n") {
		t.Fatalf("old fqdn and its short name stay:\n%s", r.hosts())
	}

	before := r.hosts()
	r.failCmd = "hostnamectl"
	if _, err := r.svc.SetHostname(t.Context(), "web-2"); err == nil {
		t.Fatal("hostnamectl failure was ignored")
	}
	if r.hosts() != before || r.host != "web-1" {
		t.Fatalf("failure left hosts changed:\n%s", r.hosts())
	}
	r.checkHosts("failed")
	if raw, _ := os.ReadFile(r.at(CloudHostnameCfg)); string(raw) != "preserve_hostname: true\n" {
		t.Fatalf("failure lost the cloud-init setting: %q", raw)
	}
	if err := os.Remove(r.at(CloudHostnameCfg)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.SetHostname(t.Context(), "web-2"); err == nil {
		t.Fatal("hostnamectl failure was ignored")
	}
	if r.has(CloudHostnameCfg) || r.hosts() != before {
		t.Fatal("failure left the cloud-init setting behind")
	}
	if err := os.Remove(r.at(HostsPath)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.SetHostname(t.Context(), "web-2"); err == nil {
		t.Fatal("hostnamectl failure was ignored")
	}
	if r.has(HostsPath) || r.has(CloudHostnameCfg) {
		t.Fatal("failure left a new hosts file or cloud-init setting")
	}
	r.write(HostsPath, before)
	if err := os.RemoveAll(r.at(filepath.Dir(CloudHostnameCfg))); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.SetHostname(t.Context(), "web-2"); err == nil {
		t.Fatal("hostnamectl failure was ignored")
	}
	if r.has(filepath.Dir(CloudHostnameCfg)) || r.hosts() != before || r.host != "web-1" {
		t.Fatal("failure left the created cloud.cfg.d behind")
	}

	if _, err := r.svc.SetHostname(t.Context(), "web-1"); err == nil {
		t.Fatal("hostnamectl failure was ignored")
	}
	if r.has(CloudHostnameCfg) || r.hosts() != before || r.host != "web-1" {
		t.Fatal("a failed call with the current name left changes behind")
	}

	r.partial = "kernel"
	if _, err := r.svc.SetHostname(t.Context(), "web-2"); err == nil {
		t.Fatal("hostnamectl failure was ignored")
	}
	if r.hosts() != before || r.has(CloudHostnameCfg) {
		t.Fatalf("a name set only in the kernel, not saved, must roll back:\n%s", r.hosts())
	}
	r.host = "web-1"

	r.partial = "saved"
	if _, err := r.svc.SetHostname(t.Context(), "web-2"); err == nil {
		t.Fatal("hostnamectl failure was ignored")
	}
	r.checkHosts("partial")
	if r.host != "web-2" || !r.has(CloudHostnameCfg) {
		t.Fatalf("saved name: host %q, hosts and cloud-init must follow it:\n%s", r.host, r.hosts())
	}
	r.partial = ""
	r.failCmd = ""
	if _, err := r.svc.SetHostname(t.Context(), "web-1"); err != nil {
		t.Fatal(err)
	}
	r.checkHosts("after partial")

	if err := os.Remove(r.at(CloudHostnameCfg)); err != nil {
		t.Fatal(err)
	}
	r.write(HostnamePath, "# static name\nweb-2\n")
	r.failCmd = "hostnamectl"
	if _, err := r.svc.SetHostname(t.Context(), "web-2"); err == nil {
		t.Fatal("hostnamectl failure was ignored")
	}
	if r.hosts() != before || r.has(CloudHostnameCfg) || r.host != "web-1" {
		t.Fatalf("a saved name that was already there before the call must not keep changes:\n%s", r.hosts())
	}

	r.write(HostnamePath, "web-1\n")
	r.host = "web-2"
	r.partial = "saved"
	if _, err := r.svc.SetHostname(t.Context(), "web-2"); err == nil {
		t.Fatal("hostnamectl failure was ignored")
	}
	r.checkHosts("partial same live name")
	if !r.has(CloudHostnameCfg) {
		t.Fatal("a newly saved name lost the cloud-init setting")
	}
	r.partial = ""
	r.failCmd = ""
	if _, err := r.svc.SetHostname(t.Context(), "web-1"); err != nil {
		t.Fatal(err)
	}
	r.checkHosts("after same live name")

	r.write(HostsPath, "127.0.0.1\tlocalhost\n# IPv6\n::1     localhost ip6-localhost ip6-loopback")
	if _, err := r.svc.SetHostname(t.Context(), "web-3"); err != nil {
		t.Fatal(err)
	}
	r.checkHosts("appended")
	if !strings.HasSuffix(r.hosts(), "ip6-loopback\n127.0.1.1\tweb-3\n") {
		t.Fatalf("appended line:\n%s", r.hosts())
	}

	r.write(HostsPath, "# Your system has configured 'manage_etc_hosts' as True.\n127.0.1.1 web-3 web-3\n127.0.0.1 localhost\n# IPv6\n::1     localhost ip6-localhost ip6-loopback\n")
	res, err = r.svc.SetHostname(t.Context(), "web-4")
	if err != nil || !res.CloudHosts {
		t.Fatalf("cloud-init managed hosts: %+v %v", res, err)
	}
	if !strings.Contains(r.hosts(), "127.0.1.1\tweb-4\n") || !strings.HasPrefix(r.hosts(), "# Your system") {
		t.Fatalf("managed hosts:\n%s", r.hosts())
	}
}
