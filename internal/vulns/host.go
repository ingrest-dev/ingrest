package vulns

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/runtimes"
)

const (
	hostKey      = "host"
	hostSeverity = "CRITICAL,HIGH"
	hostStatuses = "will_not_fix,end_of_life"
)

var (
	hostSkipDirs   = []string{"proc", "sys", "dev", "run", "tmp", "var/lib/docker", "var/lib/containerd", "srv", "home", "opt/ingrest"}
	debianKernel   = regexp.MustCompile(`\sDebian (\d[^\s~]*) \(\d{4}-\d{2}-\d{2}\)\s*$`)
	hostPackageDBs = []string{"/var/lib/dpkg/status", "/var/lib/rpm/rpmdb.sqlite"}
)

type HostProbe func(ctx context.Context) HostInfo

type HostInfo struct {
	Name    string
	OS      string
	Kernel  string
	Version string
	Stamp   string
}

func ReadHost(ctx context.Context) HostInfo {
	name, err := os.Hostname()
	if err != nil || name == "" {
		name = hostKey
	}
	info := HostInfo{Name: name}
	for _, p := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		if data, err := os.ReadFile(p); err == nil {
			info.OS = runtimes.ParseOSRelease(data).ID
			break
		}
	}
	switch info.OS {
	case "debian":
		version, _ := os.ReadFile("/proc/version")
		info.Kernel, info.Version = debianKernelPackage(string(version))
	case "ubuntu":
		release, _ := os.ReadFile("/proc/sys/kernel/osrelease")
		out, err := exec.CommandContext(ctx, "dpkg-query", "-W", "-f=${source:Package} ${source:Version}", "linux-image-"+strings.TrimSpace(string(release))).Output()
		if err == nil {
			info.Kernel, info.Version = ubuntuKernelPackage(string(out))
		}
	}
	parts := []string{info.Kernel, info.Version}
	for _, p := range hostPackageDBs {
		parts = append(parts, statKey(p))
	}
	info.Stamp = strings.Join(parts, "\x00")
	return info
}

func debianKernelPackage(version string) (string, string) {
	if m := debianKernel.FindStringSubmatch(version); m != nil {
		return "linux", m[1]
	}
	return "", ""
}

func ubuntuKernelPackage(query string) (string, string) {
	f := strings.Fields(query)
	if len(f) != 2 || !strings.HasPrefix(f[0], "linux") {
		return "", ""
	}
	name := f[0]
	if rest, ok := strings.CutPrefix(name, "linux-signed"); ok {
		name = "linux" + rest
	}
	return name, f[1]
}

func hostTarget(h HostInfo) target {
	tg := target{key: hostKey, kind: KindHost, name: h.Name, path: "/", exposed: true, sites: []VulnSiteRef{}, hostStamp: h.Stamp}
	if h.Kernel != "" {
		tg.image = h.Kernel + " " + h.Version
	}
	tg.kernel, tg.kernelVersion = h.Kernel, h.Version
	return tg
}

func kernelSBOM(family, release, name, version, arch string) ([]byte, error) {
	purl := url.URL{Scheme: "pkg", Opaque: fmt.Sprintf("deb/%s/%s@%s", family, name, version), RawQuery: url.Values{"arch": {arch}, "distro": {family + "-" + release}}.Encode()}
	type dep struct {
		Ref       string   `json:"ref"`
		DependsOn []string `json:"dependsOn"`
	}
	type component struct {
		Ref     string `json:"bom-ref"`
		Type    string `json:"type"`
		Name    string `json:"name"`
		Version string `json:"version"`
		PURL    string `json:"purl,omitempty"`
	}
	system := component{Ref: "os", Type: "operating-system", Name: family, Version: release}
	root := system
	root.Ref = "host"
	return json.Marshal(map[string]any{
		"bomFormat": "CycloneDX", "specVersion": "1.6", "version": 1,
		"metadata":     map[string]any{"component": root},
		"components":   []component{system, {Ref: "kernel", Type: "library", Name: name, Version: version, PURL: purl.String()}},
		"dependencies": []dep{{Ref: "host", DependsOn: []string{"os"}}, {Ref: "os", DependsOn: []string{"kernel"}}},
	})
}

func (t *trivy) scanHost(ctx context.Context, tg target, keep string) (*report, error) {
	ctx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()
	filter := append(slices.Clone(offline),
		"--scanners", "vuln", "--list-all-pkgs",
		"--severity", hostSeverity, "--ignore-status", hostStatuses,
		"--format", "json", "--ignorefile", "", "--timeout", scanTimeout.String(),
	)
	out := t.temp(".json")
	defer os.Remove(out)
	args := append([]string{"rootfs", skipChecks, "--pkg-types", "os", "--parallel", strconv.Itoa(trivyParallel), "--output", out, "--skip-dirs", strings.Join(hostSkipDirs, ",")}, filter...)
	root := engine.Mount{Source: "/", Target: hostRoot, ReadOnly: true}
	if err := t.run(ctx, t.call(append(args, hostRoot), root)); err != nil {
		return nil, err
	}
	rep, err := readReport(out)
	if err != nil {
		return nil, err
	}
	if o := rep.Metadata.OS; o != nil && tg.kernel != "" && (o.Family == "debian" || o.Family == "ubuntu") {
		kernel, err := t.scanKernel(ctx, filter, o.Family, o.Name, tg)
		if err != nil {
			return nil, err
		}
		mergeKernel(rep, kernel)
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		return nil, err
	}
	merged := t.temp(".json")
	defer os.Remove(merged)
	if err := os.WriteFile(merged, raw, 0o600); err != nil {
		return nil, err
	}
	return rep, storeReport(merged, keep)
}

func (t *trivy) scanKernel(ctx context.Context, filter []string, family, release string, tg target) (*report, error) {
	bom, err := kernelSBOM(family, release, tg.kernel, tg.kernelVersion, runtime.GOARCH)
	if err != nil {
		return nil, err
	}
	in, out := t.temp(".cdx.json"), t.temp(".json")
	defer os.Remove(in)
	defer os.Remove(out)
	if err := os.WriteFile(in, bom, 0o600); err != nil {
		return nil, err
	}
	args := append([]string{"sbom", "--output", out}, filter...)
	if err := t.run(ctx, t.call(append(args, in))); err != nil {
		return nil, err
	}
	return readReport(out)
}

func mergeKernel(rep, kernel *report) {
	for _, r := range kernel.Results {
		if len(rep.Results) == 0 {
			rep.Results = append(rep.Results, r)
			continue
		}
		rep.Results[0].Packages = append(rep.Results[0].Packages, r.Packages...)
		rep.Results[0].Vulnerabilities = append(rep.Results[0].Vulnerabilities, r.Vulnerabilities...)
	}
}
