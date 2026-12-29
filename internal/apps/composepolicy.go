package apps

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/ingrest-dev/ingrest/internal/compose"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/hostres"
)

func (d *deployRun) checkHostReach(p *types.Project, code, disk, composeFile string) error {
	if d.spec.Run.HostAccess && d.preview == nil {
		return nil
	}
	err := composeHostReach(p, code, disk, composeFile)
	if d.preview != nil {
		if err == nil {
			err = previewReach(p)
		}
		if err != nil {
			return fmt.Errorf("%w; previews never get host access", err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w; allow it with host access in the app settings if the repository is trusted", err)
	}
	return externalReach(p, d.spec.Run)
}

func (d *deployRun) checkSubnets(p *types.Project) error {
	if d.spec.Run.HostAccess && d.preview == nil {
		return nil
	}
	nets := compose.PublicSubnets(p)
	if len(nets) == 0 {
		return nil
	}
	err := fmt.Errorf("network %s takes %s, and the server would send its own traffic for these addresses into the app: use a private range (%s)", nets[0].Network, nets[0].Subnet, hostres.PrivateRanges)
	if d.preview != nil {
		return fmt.Errorf("%w; previews never get host access", err)
	}
	return fmt.Errorf("%w or allow host access in the app settings if the repository is trusted", err)
}

type external struct{ volumes, networks []string }

func externalOf(p *types.Project) external {
	foreign := func(name string) bool { return !strings.HasPrefix(name, p.Name+"_") }
	var out external
	for key, v := range p.Volumes {
		if name := cmp.Or(v.Name, key); (v.Name != "" || bool(v.External)) && foreign(name) {
			out.volumes = append(out.volumes, name)
		}
	}
	for key, n := range p.Networks {
		if name := cmp.Or(n.Name, key); name != "host" && (n.Name != "" || bool(n.External)) && foreign(name) {
			out.networks = append(out.networks, name)
		}
	}
	for _, svc := range p.Services {
		m := svc.NetworkMode
		if slices.Contains([]string{"", "none", "bridge", "default", "host"}, m) || strings.HasPrefix(m, "service:") || strings.HasPrefix(m, "container:") {
			continue
		}
		if foreign(m) {
			out.networks = append(out.networks, m)
		}
	}
	slices.Sort(out.volumes)
	slices.Sort(out.networks)
	out.volumes, out.networks = slices.Compact(out.volumes), slices.Compact(out.networks)
	return out
}

func externalReach(p *types.Project, run AppRun) error {
	ext := externalOf(p)
	volumes := slices.DeleteFunc(ext.volumes, func(n string) bool { return slices.Contains(run.ExtVolumes, n) })
	networks := slices.DeleteFunc(ext.networks, func(n string) bool { return n == run.Network || slices.Contains(run.ExtNetworks, n) })
	var parts []string
	if len(volumes) > 0 {
		parts = append(parts, "volumes "+strings.Join(volumes, ", "))
	}
	if len(networks) > 0 {
		parts = append(parts, "networks "+strings.Join(networks, ", "))
	}
	if len(parts) == 0 {
		return nil
	}
	return fmt.Errorf("the compose file uses %s outside the app; add the names to external volumes and networks in the app settings if the repository is trusted with them", strings.Join(parts, " and "))
}

type hostPaths struct {
	code, disk, realDisk string
	writable, shared     []string
}

func (h *hostPaths) resolve(f string) (string, bool) {
	rel, ok := within(h.code, f)
	if !ok {
		return "", false
	}
	real, ok := resolvePath(filepath.Join(h.disk, rel))
	if !ok {
		return "", false
	}
	_, ok = within(h.realDisk, real)
	return real, ok
}

const maxLabelFile = 1 << 20

func (h *hostPaths) labelFile(f string) (map[string]string, error) {
	real, ok := h.resolve(f)
	if !ok {
		return nil, errors.New("not found in the repository")
	}
	file, err := os.OpenFile(real, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if fi, err := file.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxLabelFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxLabelFile {
		return nil, fmt.Errorf("larger than %d MiB", maxLabelFile>>20)
	}
	return compose.ParseDotenv(data)
}

func (h *hostPaths) inCode(f string) bool {
	real, ok := resolvePath(f)
	if !ok {
		return false
	}
	root, ok := resolvePath(h.code)
	if !ok {
		return false
	}
	_, ok = within(root, real)
	return ok
}

func (h *hostPaths) inRepo(f string) bool {
	_, ok := h.resolve(f)
	return ok
}

func (h *hostPaths) inside(f string) bool {
	real, ok := h.resolve(f)
	if !ok {
		return false
	}
	for _, w := range h.writable {
		if rel, ok := within(w, f); ok && rel != "." {
			return false
		}
		if rw, ok := h.resolve(w); ok {
			if rel, ok := within(rw, real); ok && rel != "." {
				return false
			}
		}
	}
	return true
}

func (h *hostPaths) nestedShared(f string) bool {
	return slices.ContainsFunc(h.shared, func(s string) bool {
		rel, ok := within(s, f)
		return ok && rel != "."
	})
}

func resolvePath(p string) (string, bool) {
	rest := ""
	for cur := filepath.Clean(p); ; {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(real, rest), true
		}
		if _, err := os.Lstat(cur); err == nil {
			return "", false
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Join(cur, rest), true
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

func composeHostReach(p *types.Project, code, disk, composeFile string) error {
	realDisk, _ := resolvePath(disk)
	h := &hostPaths{code: code, disk: disk, realDisk: realDisk}
	for _, svc := range p.Services {
		for _, v := range svc.Volumes {
			if v.Type != types.VolumeTypeBind || v.ReadOnly {
				continue
			}
			if codeMount(v, composeFile) {
				h.writable = append(h.writable, v.Source)
			} else if rel, ok := within(code, v.Source); ok && rel != "." {
				h.shared = append(h.shared, v.Source)
			}
		}
	}
	for _, v := range p.Volumes {
		if dev, ok := v.DriverOpts["device"]; ok && v.DriverOpts["type"] != "tmpfs" && !readOnlyOpts(v.DriverOpts["o"]) {
			h.writable = append(h.writable, dev)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Networks)) {
		n := p.Networks[name]
		if n.Name == "host" || n.Driver == "host" {
			return fmt.Errorf("network %s is the host network", name)
		}
		if n.Driver != "" && n.Driver != "bridge" {
			return fmt.Errorf("network %s uses the network driver %s", name, n.Driver)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Volumes)) {
		v := p.Volumes[name]
		if v.Driver != "" && v.Driver != "local" {
			return fmt.Errorf("volume %s uses the volume driver %s", name, v.Driver)
		}
		if len(v.DriverOpts) > 0 && !localVolumeOpts(v.DriverOpts, h.inside) {
			return fmt.Errorf("volume %s mounts a host path or device with driver_opts", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Secrets)) {
		if f := p.Secrets[name].File; f != "" && !h.inside(f) {
			return fmt.Errorf("secret %s reads host file %s", name, f)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Configs)) {
		if f := p.Configs[name].File; f != "" && !h.inside(f) {
			return fmt.Errorf("config %s reads host file %s", name, f)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Services)) {
		if err := serviceHostReach(name, p.Services[name], composeFile, h); err != nil {
			return err
		}
	}
	return nil
}

func localVolumeOpts(opts map[string]string, inside func(string) bool) bool {
	for k := range opts {
		if k != "type" && k != "o" && k != "device" {
			return false
		}
	}
	switch opts["type"] {
	case "tmpfs":
		return opts["device"] == "" || opts["device"] == "tmpfs"
	case "", "none":
		for o := range strings.SplitSeq(opts["o"], ",") {
			if o != "" && !slices.Contains([]string{"bind", "rbind", "ro", "rw"}, o) {
				return false
			}
		}
		dev, ok := opts["device"]
		return !ok || inside(dev)
	}
	return false
}

func readOnlyOpts(o string) bool {
	ro := false
	for opt := range strings.SplitSeq(o, ",") {
		switch opt {
		case "ro":
			ro = true
		case "rw":
			ro = false
		}
	}
	return ro
}

func previewReach(p *types.Project) error {
	own := func(name string) bool {
		return name == "" || strings.HasPrefix(name, p.Name+"_") || strings.HasPrefix(name, p.Name+"-")
	}
	for _, name := range slices.Sorted(maps.Keys(p.Volumes)) {
		if v := p.Volumes[name]; bool(v.External) || !own(v.Name) {
			return fmt.Errorf("volume %s uses %s outside the preview project", name, v.Name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Networks)) {
		if n := p.Networks[name]; bool(n.External) || !own(n.Name) {
			return fmt.Errorf("network %s joins %s outside the preview project", name, n.Name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Services)) {
		if m := p.Services[name].NetworkMode; m != "" && m != "none" && m != "bridge" && m != "default" && !strings.HasPrefix(m, "service:") {
			return fmt.Errorf("service %s joins the network %s outside the preview project", name, m)
		}
	}
	return nil
}

func (h *hostPaths) mountedWritable(f string) bool {
	real, ok := h.resolve(f)
	return ok && slices.ContainsFunc(h.writable, func(w string) bool {
		rw, ok := h.resolve(w)
		return ok && rw == real
	})
}

func (h *hostPaths) labelFiles(name string, files []string) error {
	for _, f := range files {
		if !h.inside(f) {
			return fmt.Errorf("service %s reads label_file %s outside the repository", name, f)
		}
		if h.mountedWritable(f) {
			return fmt.Errorf("service %s reads label_file %s, which a container may change", name, f)
		}
		labels, err := h.labelFile(f)
		if err != nil {
			return fmt.Errorf("service %s: label_file %s: %w", name, f, err)
		}
		if slices.ContainsFunc(slices.Collect(maps.Keys(labels)), edge.IsDiscoveryLabel) {
			return fmt.Errorf("service %s joins site upstreams through discovery labels in label_file %s", name, f)
		}
	}
	return nil
}

func serviceHostReach(name string, svc types.ServiceConfig, composeFile string, h *hostPaths) error {
	shared := func(mode string) bool { return mode == "host" || strings.HasPrefix(mode, "container:") }
	switch {
	case svc.Privileged:
		return fmt.Errorf("service %s runs privileged", name)
	case shared(svc.NetworkMode) || shared(svc.Pid) || shared(svc.Ipc) || svc.UserNSMode == "host" || svc.Cgroup == "host" || svc.Uts == "host":
		return fmt.Errorf("service %s shares host or container namespaces", name)
	case len(svc.CapAdd) > 0 || len(svc.Devices) > 0 || len(svc.DeviceCgroupRules) > 0 || len(svc.VolumesFrom) > 0 || len(svc.Gpus) > 0 || deviceRequests(svc):
		return fmt.Errorf("service %s adds capabilities, devices, GPUs or volumes_from", name)
	case slices.ContainsFunc(slices.Collect(maps.Keys(svc.Labels)), edge.IsDiscoveryLabel):
		return fmt.Errorf("service %s joins site upstreams through discovery labels", name)
	case svc.UseAPISocket || svc.Provider != nil:
		return fmt.Errorf("service %s uses use_api_socket or provider", name)
	case len(svc.Annotations) > 0:
		return fmt.Errorf("service %s sets annotations, which reach the container runtime on the host; remove them or use labels", name)
	case svc.Runtime != "" && svc.Runtime != "runc":
		return fmt.Errorf("service %s picks the container runtime %s", name, svc.Runtime)
	case len(svc.PreStart) > 0 || slices.ContainsFunc(append(slices.Clone(svc.PostStart), svc.PreStop...), func(h types.ServiceHook) bool { return h.Privileged }):
		return fmt.Errorf("service %s runs pre_start or privileged lifecycle hooks", name)
	}
	for _, o := range svc.SecurityOpt {
		if compose.WeakSecurityOpt(o) {
			return fmt.Errorf("service %s turns off confinement with security_opt %s", name, o)
		}
	}
	for _, f := range svc.EnvFiles {
		if !h.inCode(f.Path) {
			return fmt.Errorf("service %s reads env_file %s outside the repository", name, f.Path)
		}
	}
	if err := h.labelFiles(name, svc.LabelFiles); err != nil {
		return err
	}
	for _, v := range svc.Volumes {
		if v.Type == types.VolumeTypeNamedPipe {
			return fmt.Errorf("service %s mounts the named pipe %s", name, v.Source)
		}
		if v.Type != types.VolumeTypeBind {
			continue
		}
		if !v.ReadOnly && !codeMount(v, composeFile) && h.inRepo(v.Source) {
			if h.nestedShared(v.Source) {
				return fmt.Errorf("service %s mounts %s inside another writable mount of the release", name, v.Source)
			}
			continue
		}
		if !h.inside(v.Source) {
			return fmt.Errorf("service %s mounts %s, a host path or one under a writable mount of the release", name, v.Source)
		}
	}
	return nil
}

func deviceRequests(svc types.ServiceConfig) bool {
	return svc.Deploy != nil && svc.Deploy.Resources.Reservations != nil && len(svc.Deploy.Resources.Reservations.Devices) > 0
}
