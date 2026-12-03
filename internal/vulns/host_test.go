package vulns

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/ai"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestDebianKernelPackage(t *testing.T) {
	gcc := "(x86_64-linux-gnu-gcc-14 (Debian 14.2.0-19) 14.2.0, GNU ld (GNU Binutils for Debian) 2.44)"
	for in, want := range map[string]string{
		"Linux version 6.12.113+deb13-cloud-amd64 (debian-kernel@lists.debian.org) " + gcc + " #1 SMP PREEMPT_DYNAMIC Debian 6.12.113-1 (2026-10-15)\n":                                 "6.12.113-1",
		"Linux version 7.0.14-26-pve (build@proxmox) (gcc (Debian 14.2.0-19) 14.2.0, GNU ld (GNU Binutils for Debian) 2.44) #1 SMP PREEMPT_DYNAMIC PMX 7.0.14-26 (2026-10-22T18:45Z)\n": "",
		"Linux version 6.16.3+deb13-amd64 " + gcc + " #1 SMP Debian 6.16.3-1~bpo13+1 (2026-09-01)\n":                                                                                    "",
		"Linux version 6.8 custom " + gcc + " #1 SMP\n": "",
		"": "",
	} {
		name, ver := debianKernelPackage(in)
		if ver != want || (want != "") != (name == "linux") {
			t.Fatalf("%q: %q %q", in, name, ver)
		}
	}
}

func TestUbuntuKernelPackage(t *testing.T) {
	for in, want := range map[string][2]string{
		"linux-signed 6.8.0-147.147":                   {"linux", "6.8.0-147.147"},
		"linux-signed-hwe-6.11 6.11.0-29.29~24.04.1":   {"linux-hwe-6.11", "6.11.0-29.29~24.04.1"},
		"linux-signed-aws-6.14 6.14.0-1018.18~24.04.1": {"linux-aws-6.14", "6.14.0-1018.18~24.04.1"},
		"linux-kvm 6.8.0-1020.21":                      {"linux-kvm", "6.8.0-1020.21"},
		"linux 6.8.0-147.147":                          {"linux", "6.8.0-147.147"},
		"":                                             {"", ""},
		"custom-kernel 1.0":                            {"", ""},
	} {
		name, ver := ubuntuKernelPackage(in)
		if name != want[0] || ver != want[1] {
			t.Fatalf("%q: %q %q", in, name, ver)
		}
	}
}

func TestKernelSBOM(t *testing.T) {
	raw, err := kernelSBOM("debian", "13.7", "linux", "6.12.113-1", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "pkg:deb/debian/linux@6.12.113-1?arch=amd64\\u0026distro=debian-13.7") {
		t.Fatal(string(raw))
	}
}

func fakeHostTrivy(t *testing.T) (*trivy, string) {
	t.Helper()
	dir := t.TempDir()
	var base report
	if err := json.Unmarshal([]byte(`{"Metadata":{"OS":{"Family":"debian","Name":"13.7"}},"Results":[{"Target":"web (debian 13.7)"}]}`), &base); err != nil {
		t.Fatal(err)
	}
	rec := func(id, pkg, sev string) vulnRec {
		return vulnRec{VulnerabilityID: id, PkgName: pkg, InstalledVersion: "1", Severity: sev, PkgIdentifier: identifier{UID: pkg}}
	}
	rootfs := base
	rootfs.Results = []result{{Target: base.Results[0].Target, Class: "os-pkgs", Type: "debian", Vulnerabilities: []vulnRec{rec("CVE-2026-1000", "openssl", "HIGH")}, Packages: []pkgInfo{{Name: "openssl", Version: "1", Identifier: identifier{UID: "openssl"}}}}}
	kernel := base
	kernel.Results = []result{{Target: "bom", Class: "os-pkgs", Type: "debian", Vulnerabilities: []vulnRec{rec("CVE-2026-2000", "linux", "CRITICAL")}, Packages: []pkgInfo{{Name: "linux", Version: "1", Identifier: identifier{UID: "linux"}}}}}
	for name, r := range map[string]report{"rootfs": rootfs, "sbom": kernel} {
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join(dir, "trivy")
	body := "#!/bin/sh\necho \"$@\" >> " + filepath.Join(dir, "args") + "\nm=$1\nwhile [ $# -gt 0 ]; do\n  if [ \"$1\" = --output ]; then cp " + dir + "/$m.json \"$2\"; fi\n  shift\ndone\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return &trivy{exec: scriptRunner(script), cache: dir, work: dir}, dir
}

func testHost() HostInfo {
	return HostInfo{Name: "node1", OS: "debian", Kernel: "linux", Version: "6.12.113-1", Stamp: "a"}
}

func TestHostScanCoversKernel(t *testing.T) {
	s := newTestService(t)
	tr, dir := fakeHostTrivy(t)
	if _, err := s.scanTarget(t.Context(), tr, hostTarget(testHost())); err != nil {
		t.Fatal(err)
	}
	st := statuses(t, s)
	if st["CVE-2026-1000"] != StatusOpen || st["CVE-2026-2000"] != StatusOpen {
		t.Fatalf("statuses %v", st)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "rootfs "+skipChecks+" --pkg-types os") || !strings.HasSuffix(lines[0], " "+hostRoot) || !strings.Contains(lines[0], ",var/lib/docker,") || strings.Contains(lines[0], " /var/lib/docker") || !strings.HasPrefix(lines[1], "sbom ") {
		t.Fatalf("%q", lines)
	}
	for _, l := range lines {
		if !strings.Contains(l, "--severity "+hostSeverity) || !strings.Contains(l, "--ignore-status "+hostStatuses) {
			t.Fatalf("%q", l)
		}
	}
}

func TestHostWithoutKernelPackage(t *testing.T) {
	s := newTestService(t)
	tr, dir := fakeHostTrivy(t)
	h := testHost()
	h.Kernel, h.Version = "", ""
	if _, err := s.scanTarget(t.Context(), tr, hostTarget(h)); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "args"))
	if strings.Contains(string(raw), "sbom") {
		t.Fatal(string(raw))
	}
}

func TestHostToggleSequence(t *testing.T) {
	s := newTestService(t)
	s.d.Host = func(context.Context) HostInfo { return testHost() }
	ctx := t.Context()
	has := func() bool {
		list, err := s.inventory(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(list, func(x target) bool { return x.kind == KindHost })
	}
	if has() {
		t.Fatal("the host is opt-in")
	}
	set, err := s.Sources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{true, false, true} {
		set.Host = on
		if _, err := s.SaveSources(ctx, set); err != nil {
			t.Fatal(err)
		}
		got, err := s.Sources(ctx)
		if err != nil || got.Host != on || has() != on {
			t.Fatalf("host %v: %+v %v", on, got, err)
		}
	}
}

func TestHostFingerprint(t *testing.T) {
	h := testHost()
	a := fingerprint(hostTarget(h), nil)
	if a != fingerprint(hostTarget(h), nil) {
		t.Fatal("unstable")
	}
	h.Stamp = "b"
	if a == fingerprint(hostTarget(h), nil) {
		t.Fatal("a package or kernel change must rescan")
	}
}

func TestHostFindingsOnlyNotify(t *testing.T) {
	now := time.Date(2026, 10, 24, 3, 0, 0, 0, time.UTC)
	for _, action := range []string{ActionStop, ActionQuarantine, ActionNotify} {
		s, _ := newRespondService(t, &now, nil)
		ctx := t.Context()
		stopped := 0
		s.d.ContainerAction = func(context.Context, string, string, string) error {
			stopped++
			return nil
		}
		set := quarantinePolicy()
		set.Policies[0].Action = action
		if _, err := s.SaveResponse(ctx, set); err != nil {
			t.Fatal(err)
		}
		if _, err := s.merge(ctx, hostTarget(testHost()), lockReport(critical("CVE-2026-0001", now))); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			if err := s.Respond(ctx); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Hour)
		}
		live := liveResponses(t, s)
		if len(live) != 1 || live[0].Kind != ActionNotify || stopped != 0 {
			t.Fatalf("%s: %+v stopped %d", action, live, stopped)
		}
		if _, err := s.Control(ctx, live[0].ID, "act", 0, "admin"); err == nil {
			t.Fatalf("%s: acting on a host response must fail", action)
		}
		if stopped != 0 {
			t.Fatal("nothing may stop")
		}
	}
}

func TestStopRefusesNonContainer(t *testing.T) {
	now := time.Date(2026, 10, 24, 3, 0, 0, 0, time.UTC)
	s, _ := newRespondService(t, &now, nil)
	ctx := t.Context()
	if _, err := s.merge(ctx, hostTarget(testHost()), lockReport(critical("CVE-2026-0001", now))); err != nil {
		t.Fatal(err)
	}
	row, err := s.d.Store.Q.GetVulnTargetByKey(ctx, db.GetVulnTargetByKeyParams{NodeID: store.LocalNode, Key: hostKey})
	if err != nil {
		t.Fatal(err)
	}
	stopped := 0
	s.d.ContainerAction = func(context.Context, string, string, string) error {
		stopped++
		return nil
	}
	if _, err := s.act(ctx, &VulnResponse{Kind: ActionStop, SubjectID: row.ID}, "admin"); err == nil || stopped != 0 {
		t.Fatalf("%v stopped %d", err, stopped)
	}
}

func TestResponseListKeepsWorstFirst(t *testing.T) {
	c := &candidate{vulns: map[string]bool{}, advs: map[string]*VulnAdvisory{}}
	for i := range maxResponseIDs + 5 {
		id := "CVE-A-" + strings.Repeat("0", 3) + string(rune('a'+i%26)) + string(rune('a'+i/26))
		c.vulns[id], c.advs[id] = true, &VulnAdvisory{ID: id, Severity: "high"}
	}
	c.vulns["CVE-Z"], c.advs["CVE-Z"] = true, &VulnAdvisory{ID: "CVE-Z", Severity: "critical"}
	list := c.list()
	if len(list) != maxResponseIDs || list[0] != "CVE-Z" {
		t.Fatalf("%d %v", len(list), list[:2])
	}
}

func TestHostKernelFieldInAPI(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	h := testHost()
	if _, err := s.merge(ctx, hostTarget(h), lockReport(vLodash)); err != nil {
		t.Fatal(err)
	}
	row, err := s.d.Store.Q.GetVulnTargetByKey(ctx, db.GetVulnTargetByKeyParams{NodeID: store.LocalNode, Key: hostKey})
	if err != nil {
		t.Fatal(err)
	}
	if got := targetFromRow(row); got.Kernel != "linux 6.12.113-1" || got.Image != "" {
		t.Fatalf("%+v", got)
	}
	h.Kernel, h.Version = "", ""
	if tg := hostTarget(h); tg.image != "" {
		t.Fatalf("%+v", tg)
	}
}

func TestHostFlagsKnownToTrivy(t *testing.T) {
	bin := os.Getenv("INGREST_TEST_TRIVY")
	if bin == "" {
		t.Skip("set INGREST_TEST_TRIVY to the trivy binary")
	}
	tr, dir := fakeHostTrivy(t)
	script := filepath.Join(dir, "real")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexport HOME="+dir+"\necho \"$@\" >> "+dir+"/args\n"+bin+" \"$1\" --help > "+dir+"/help-$1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	tr.exec = scriptRunner(script)
	_, _ = tr.scanHost(t.Context(), hostTarget(testHost()), filepath.Join(dir, "keep"))
	raw, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		f := strings.Fields(line)
		help, err := os.ReadFile(filepath.Join(dir, "help-"+f[0]))
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range f {
			if strings.HasPrefix(a, "--") && !strings.Contains(string(help), a) {
				t.Errorf("%s: unknown flag %s", f[0], a)
			}
		}
	}
}

func stopPolicy() VulnResponseSettings {
	set := quarantinePolicy()
	set.Policies[0].Action = ActionStop
	return set
}

func advisableService(t *testing.T, now *time.Time) *Service {
	t.Helper()
	s, _ := newRespondService(t, now, nil)
	s.d.AI = ai.NewService(ai.Deps{Store: s.d.Store, Box: plainBox{}})
	if err := s.d.AI.Import(t.Context(), ai.AIInput{Protocol: ai.ProtocolOpenAI, Model: "m", APIKey: "sk-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveAdvisor(t.Context(), VulnAdvisorInput{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestHostResponseIsNotAdvisable(t *testing.T) {
	now := time.Date(2026, 10, 24, 3, 0, 0, 0, time.UTC)
	s := advisableService(t, &now)
	ctx := t.Context()
	if _, err := s.SaveResponse(ctx, stopPolicy()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.merge(ctx, hostTarget(testHost()), lockReport(critical("CVE-2026-0001", now))); err != nil {
		t.Fatal(err)
	}
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	got := liveResponses(t, s)
	if len(got) != 1 || got[0].Kind != ActionNotify || got[0].Advisable {
		t.Fatalf("host response %+v", got)
	}
	if _, err := s.Control(ctx, got[0].ID, "advise", 0, "admin"); !errors.Is(err, ErrNoAdvice) {
		t.Fatalf("advise on the host: %v", err)
	}
	if err := apiErr(ErrNoAdvice); !strings.Contains(err.Error(), ErrNoAdvice.Error()) {
		t.Fatalf("api error %v", err)
	}
}

func TestStoppedContainerSequence(t *testing.T) {
	now := time.Date(2026, 10, 24, 3, 0, 0, 0, time.UTC)
	s := advisableService(t, &now)
	ctx := t.Context()
	var calls []string
	s.d.ContainerAction = func(_ context.Context, _, _, action string) error {
		calls = append(calls, action)
		return nil
	}
	if _, err := s.SaveResponse(ctx, stopPolicy()); err != nil {
		t.Fatal(err)
	}
	tg := target{key: containerKey("docker", "web"), kind: KindContainer, name: "web", runtime: "docker", exposed: true, sites: []VulnSiteRef{}}
	if _, err := s.merge(ctx, tg, lockReport(critical("CVE-2026-0002", now))); err != nil {
		t.Fatal(err)
	}
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	got := liveResponses(t, s)
	if len(got) != 1 || got[0].Kind != ActionStop || !got[0].Advisable {
		t.Fatalf("running container %+v", got)
	}
	id := got[0].ID
	v, err := s.Control(ctx, id, "act", 0, "admin")
	if err != nil || v.State != StateActive || !v.Advisable {
		t.Fatalf("act %+v %v", v, err)
	}
	if err := s.markGone(ctx, map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	if err := s.prune(ctx); err != nil {
		t.Fatal(err)
	}
	got = liveResponses(t, s)
	if len(got) != 1 || got[0].State != StateActive || got[0].Advisable {
		t.Fatalf("stopped container %+v", got)
	}
	if _, err := s.Control(ctx, id, "advise", 0, "admin"); !errors.Is(err, ErrNoAdvice) {
		t.Fatalf("advise on a stopped container: %v", err)
	}
	v, err = s.Control(ctx, id, "restore", 0, "admin")
	if err != nil || v.State != StateRestored || v.Advisable {
		t.Fatalf("restore %+v %v", v, err)
	}
	if len(calls) != 2 || calls[1] != "start" {
		t.Fatalf("container actions %v", calls)
	}
	if err := s.prune(ctx); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.d.Store.Q.ListVulnTargets(ctx, store.LocalNode); err != nil || len(rows) != 0 {
		t.Fatalf("a restored target is pruned: %d %v", len(rows), err)
	}
}

func TestRestoreOfMissingContainerCloses(t *testing.T) {
	for name, missing := range map[string]func(s *Service, id string){
		"container removed": func(s *Service, _ string) {
			s.d.ContainerAction = func(context.Context, string, string, string) error { return ErrContainerGone }
		},
		"target pruned": func(s *Service, id string) {
			if err := s.d.Store.Q.DeleteVulnTarget(t.Context(), id); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Date(2026, 10, 24, 3, 0, 0, 0, time.UTC)
			s, _ := newRespondService(t, &now, nil)
			ctx := t.Context()
			s.d.ContainerAction = func(context.Context, string, string, string) error { return nil }
			if _, err := s.SaveResponse(ctx, stopPolicy()); err != nil {
				t.Fatal(err)
			}
			tg := target{key: containerKey("docker", "web"), kind: KindContainer, name: "web", runtime: "docker", exposed: true, sites: []VulnSiteRef{}}
			if _, err := s.merge(ctx, tg, lockReport(critical("CVE-2026-0003", now))); err != nil {
				t.Fatal(err)
			}
			if err := s.Respond(ctx); err != nil {
				t.Fatal(err)
			}
			r := liveResponses(t, s)[0]
			if _, err := s.Control(ctx, r.ID, "act", 0, "admin"); err != nil {
				t.Fatal(err)
			}
			missing(s, r.SubjectID)
			v, err := s.Control(ctx, r.ID, "restore", 0, "admin")
			if err != nil || v.State != StateClosed || v.Note != ErrContainerGone.Error() || len(liveResponses(t, s)) != 0 {
				t.Fatalf("restore %+v %v", v, err)
			}
		})
	}
}
