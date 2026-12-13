package containers

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/distribution/reference"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	"github.com/shirou/gopsutil/v4/disk"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/hostres"
)

var (
	ErrProtected = errors.New("protected runtime object")
	ErrInUse     = errors.New("object is in use")

	objectNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

	defaultNetworks = map[string]bool{"bridge": true, "host": true, "none": true}
)

type ContainerRef struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	State       string `json:"state"`
	Image       string `json:"image,omitempty"`
	System      bool   `json:"system,omitempty"`
	IP          string `json:"ip,omitempty"`
	Destination string `json:"destination,omitempty"`
}

type ImageItem struct {
	ID         string         `json:"id"`
	Runtime    string         `json:"runtime" doc:"docker or docker@<user> for rootless Docker"`
	Tags       []string       `json:"tags"`
	Digests    []string       `json:"digests"`
	Registry   string         `json:"registry,omitempty" doc:"Registry host of the first tag"`
	Size       int64          `json:"size"`
	CreatedAt  time.Time      `json:"created_at"`
	Containers []ContainerRef `json:"containers"`
	Dangling   bool           `json:"dangling" doc:"Image without tags"`
	Local      bool           `json:"local" doc:"No registry digest: built or loaded locally"`
	System     bool           `json:"system" doc:"Used by a panel system container"`
}

type NetworkSubnet struct {
	Subnet  string `json:"subnet"`
	Gateway string `json:"gateway,omitempty"`
}

type NetworkItem struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Runtime    string          `json:"runtime" doc:"docker or docker@<user> for rootless Docker"`
	Driver     string          `json:"driver"`
	Internal   bool            `json:"internal"`
	IPv6       bool            `json:"ipv6"`
	Subnets    []NetworkSubnet `json:"subnets"`
	Stack      string          `json:"stack,omitempty"`
	CreatedAt  *time.Time      `json:"created_at,omitempty"`
	Containers []ContainerRef  `json:"containers"`
	System     bool            `json:"system" doc:"Runtime default network or used by a panel system container"`
}

type VolumeItem struct {
	Name       string         `json:"name"`
	Runtime    string         `json:"runtime" doc:"docker or docker@<user> for rootless Docker"`
	Driver     string         `json:"driver"`
	Mountpoint string         `json:"mountpoint"`
	Size       int64          `json:"size" doc:"Bytes; -1 when the runtime does not report it"`
	Stack      string         `json:"stack,omitempty"`
	Anonymous  bool           `json:"anonymous"`
	CreatedAt  *time.Time     `json:"created_at,omitempty"`
	Containers []ContainerRef `json:"containers"`
	System     bool           `json:"system" doc:"Used by a panel system container"`
	Backups    []string       `json:"backups" doc:"Backup sets that include this volume"`
}

type DiskUsageItem struct {
	Runtime    string `json:"runtime" doc:"docker or docker@<user> for rootless Docker"`
	Root       string `json:"root"`
	Images     int64  `json:"images"`
	BuildCache int64  `json:"build_cache"`
	Volumes    int64  `json:"volumes"`
	Containers int64  `json:"containers" doc:"Writable layers of containers"`
	FsTotal    uint64 `json:"fs_total" doc:"Size of the filesystem holding the runtime root"`
	FsFree     uint64 `json:"fs_free"`
	Error      string `json:"error,omitempty"`
}

type usage struct {
	containers []container.Summary
	images     map[string][]ContainerRef
	networks   map[string][]ContainerRef
	volumes    map[string][]ContainerRef
}

func (u usage) systemUses(refs []ContainerRef) bool {
	return slices.ContainsFunc(refs, func(r ContainerRef) bool { return r.System })
}

func refOf(c container.Summary) ContainerRef {
	name := c.ID[:min(12, len(c.ID))]
	if len(c.Names) > 0 {
		name = strings.TrimPrefix(c.Names[0], "/")
	}
	return ContainerRef{ID: c.ID, Name: name, State: string(c.State), Image: c.Image, System: c.Labels[LabelSystem] == "true"}
}

func (s *Service) usage(ctx context.Context, h handle, size bool) (usage, error) {
	res, err := h.cli.ContainerList(ctx, client.ContainerListOptions{All: true, Size: size})
	if err != nil {
		return usage{}, err
	}
	dropListImageLabels(ctx, h.cli, res.Items)
	u := usage{containers: res.Items, images: map[string][]ContainerRef{}, networks: map[string][]ContainerRef{}, volumes: map[string][]ContainerRef{}}
	for _, c := range res.Items {
		ref := refOf(c)
		u.images[c.ImageID] = append(u.images[c.ImageID], ref)
		if c.NetworkSettings != nil {
			for name, ep := range c.NetworkSettings.Networks {
				r := ref
				if ep != nil && ep.IPAddress.IsValid() {
					r.IP = ep.IPAddress.String()
				}
				u.networks[name] = append(u.networks[name], r)
			}
		}
		if c.HostConfig.NetworkMode == "host" && (c.NetworkSettings == nil || len(c.NetworkSettings.Networks) == 0) {
			u.networks["host"] = append(u.networks["host"], ref)
		}
		for _, m := range c.Mounts {
			if m.Type == "volume" && m.Name != "" {
				r := ref
				r.Destination = m.Destination
				u.volumes[m.Name] = append(u.volumes[m.Name], r)
			}
		}
	}
	return u, nil
}

func sortRefs(refs []ContainerRef) []ContainerRef {
	if refs == nil {
		return []ContainerRef{}
	}
	slices.SortFunc(refs, func(a, b ContainerRef) int { return cmp.Compare(a.Name, b.Name) })
	return refs
}

func (s *Service) handle(ctx context.Context, kind string) (handle, error) {
	for _, h := range s.runtimes(ctx) {
		if h.rt.Name() == kind {
			return h, nil
		}
	}
	return handle{}, invalid("runtime", "runtime %q is not available", kind)
}

func eachRuntime[T any](ctx context.Context, s *Service, fn func(ctx context.Context, h handle) ([]T, error)) ([]T, []string, error) {
	total := len(s.runtimes(ctx))
	lists := make([][]T, total)
	errs := s.eachHandle(ctx, func(ctx context.Context, i int, h handle) error {
		items, err := fn(ctx, h)
		if err == nil && i < total {
			lists[i] = items
		}
		return err
	})
	if total > 0 && len(errs) >= total {
		return nil, nil, errors.Join(errs...)
	}
	out := []T{}
	for _, l := range lists {
		out = append(out, l...)
	}
	return out, errorTexts(errs), nil
}

func registryOf(tag string) string {
	named, err := reference.ParseNormalizedNamed(tag)
	if err != nil {
		return ""
	}
	return reference.Domain(named)
}

func (s *Service) ListImages(ctx context.Context) ([]ImageItem, error) {
	items, _, err := s.listImages(ctx)
	return items, err
}

func (s *Service) listImages(ctx context.Context) ([]ImageItem, []string, error) {
	return eachRuntime(ctx, s, s.imagesOf)
}

func (s *Service) imagesOf(ctx context.Context, h handle) ([]ImageItem, error) {
	u, err := s.usage(ctx, h, false)
	if err != nil {
		return nil, err
	}
	res, err := h.cli.ImageList(ctx, client.ImageListOptions{})
	if err != nil {
		return nil, err
	}
	system, err := s.systemImageIDs(ctx, h)
	if err != nil {
		return nil, err
	}
	items := make([]ImageItem, 0, len(res.Items))
	for _, im := range res.Items {
		tags := slices.DeleteFunc(slices.Clone(im.RepoTags), func(t string) bool { return t == "<none>:<none>" })
		digests := slices.DeleteFunc(slices.Clone(im.RepoDigests), func(d string) bool { return strings.HasPrefix(d, "<none>") })
		refs := u.images[im.ID]
		it := ImageItem{
			ID: im.ID, Runtime: h.rt.Name(), Tags: nonNil(tags), Digests: nonNil(digests), Size: im.Size,
			CreatedAt: time.Unix(im.Created, 0).UTC(), Containers: sortRefs(refs), Dangling: len(tags) == 0,
			Local: len(digests) == 0, System: im.Labels[LabelSystem] == "true" || system[im.ID] || u.systemUses(refs),
		}
		if len(tags) > 0 {
			it.Registry = registryOf(tags[0])
		}
		items = append(items, it)
	}
	slices.SortFunc(items, func(a, b ImageItem) int {
		return cmp.Or(-cmp.Compare(boolInt(a.System), boolInt(b.System)), b.CreatedAt.Compare(a.CreatedAt))
	})
	return items, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *Service) imageByID(ctx context.Context, kind, id string) (handle, ImageItem, error) {
	h, err := s.handle(ctx, kind)
	if err != nil {
		return handle{}, ImageItem{}, err
	}
	items, err := s.imagesOf(ctx, h)
	if err != nil {
		return handle{}, ImageItem{}, err
	}
	for _, it := range items {
		if it.Runtime == kind && (it.ID == id || strings.TrimPrefix(it.ID, "sha256:") == id || slices.Contains(it.Tags, id)) {
			return h, it, nil
		}
	}
	return handle{}, ImageItem{}, ErrNotFound
}

func (s *Service) RemoveImage(ctx context.Context, kind, id string, force bool) (ImageItem, error) {
	ctx, cancel := context.WithTimeout(ctx, s.removeWait())
	defer cancel()
	h, it, err := s.imageByID(ctx, kind, id)
	if err != nil {
		return it, err
	}
	if it.System {
		return it, ErrProtected
	}
	if len(it.Containers) > 0 && !force {
		return it, ErrInUse
	}
	ref := it.ID
	if slices.Contains(it.Tags, id) {
		ref = id
	}
	if _, err := h.cli.ImageRemove(ctx, ref, client.ImageRemoveOptions{Force: force, PruneChildren: true}); err != nil {
		return it, runtimeErr(err)
	}
	return it, nil
}

func (s *Service) ListNetworks(ctx context.Context) ([]NetworkItem, error) {
	items, _, err := s.listNetworks(ctx)
	return items, err
}

func (s *Service) listNetworks(ctx context.Context) ([]NetworkItem, []string, error) {
	return eachRuntime(ctx, s, s.networksOf)
}

func (s *Service) networksOf(ctx context.Context, h handle) ([]NetworkItem, error) {
	u, err := s.usage(ctx, h, false)
	if err != nil {
		return nil, err
	}
	res, err := h.cli.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return nil, err
	}
	items := make([]NetworkItem, 0, len(res.Items))
	for _, n := range res.Items {
		refs := u.networks[n.Name]
		it := NetworkItem{
			ID: n.ID, Name: n.Name, Runtime: h.rt.Name(), Driver: n.Driver, Internal: n.Internal, IPv6: n.EnableIPv6,
			Subnets: []NetworkSubnet{}, Stack: stackOf(n.Labels[LabelProject]), Containers: sortRefs(refs),
			System: defaultNetworks[n.Name] || n.Labels[LabelSystem] == "true" || u.systemUses(refs),
		}
		if t := n.Created; !t.IsZero() && t.Year() > 1 {
			t = t.UTC()
			it.CreatedAt = &t
		}
		for _, c := range n.IPAM.Config {
			if !c.Subnet.IsValid() {
				continue
			}
			sub := NetworkSubnet{Subnet: c.Subnet.String()}
			if c.Gateway.IsValid() {
				sub.Gateway = c.Gateway.String()
			}
			it.Subnets = append(it.Subnets, sub)
		}
		items = append(items, it)
	}
	slices.SortFunc(items, func(a, b NetworkItem) int {
		return cmp.Or(-cmp.Compare(boolInt(a.System), boolInt(b.System)), cmp.Compare(a.Name, b.Name))
	})
	return items, nil
}

type NetworkSpec struct {
	Runtime  string
	Name     string
	Subnet   string
	Gateway  string
	Internal bool
	IPv6     bool
}

func (s *Service) CreateNetwork(ctx context.Context, spec NetworkSpec) (NetworkItem, error) {
	ctx, cancel := context.WithTimeout(ctx, mutateWait)
	defer cancel()
	if !objectNameRe.MatchString(spec.Name) {
		return NetworkItem{}, invalid("name", "use letters, digits, '.', '_' or '-'")
	}
	if defaultNetworks[spec.Name] {
		return NetworkItem{}, invalid("name", "%q is reserved", spec.Name)
	}
	h, err := s.handle(ctx, spec.Runtime)
	if err != nil {
		return NetworkItem{}, err
	}
	opts := client.NetworkCreateOptions{Driver: "bridge", Internal: spec.Internal, EnableIPv6: &spec.IPv6}
	if spec.Subnet != "" {
		cfg, err := ipamConfig(spec.Subnet, spec.Gateway)
		if err != nil {
			return NetworkItem{}, err
		}
		opts.IPAM = &network.IPAM{Driver: "default", Config: []network.IPAMConfig{cfg}}
	} else if spec.Gateway != "" {
		return NetworkItem{}, invalid("gateway", "a gateway needs a subnet")
	}
	if _, err := h.cli.NetworkCreate(ctx, spec.Name, opts); err != nil {
		return NetworkItem{}, runtimeErr(err)
	}
	items, err := s.networksOf(ctx, h)
	if err != nil {
		slog.Warn("network created but the list failed", "network", spec.Name, "err", err)
		return NetworkItem{Name: spec.Name, Runtime: spec.Runtime, Subnets: []NetworkSubnet{}, Containers: []ContainerRef{}}, nil
	}
	for _, it := range items {
		if it.Name == spec.Name {
			return it, nil
		}
	}
	return NetworkItem{}, ErrNotFound
}

func (s *Service) RemoveNetwork(ctx context.Context, kind, id string) (NetworkItem, error) {
	ctx, cancel := context.WithTimeout(ctx, mutateWait)
	defer cancel()
	h, err := s.handle(ctx, kind)
	if err != nil {
		return NetworkItem{}, err
	}
	items, err := s.networksOf(ctx, h)
	if err != nil {
		return NetworkItem{}, err
	}
	i := slices.IndexFunc(items, func(n NetworkItem) bool { return n.ID == id || n.Name == id })
	if i < 0 {
		return NetworkItem{}, ErrNotFound
	}
	it := items[i]
	if it.System {
		return it, ErrProtected
	}
	if len(it.Containers) > 0 {
		return it, ErrInUse
	}
	if _, err := h.cli.NetworkRemove(ctx, it.ID, client.NetworkRemoveOptions{}); err != nil {
		return it, runtimeErr(err)
	}
	return it, nil
}

func (s *Service) volumeSizes(ctx context.Context, h handle) map[string]int64 {
	du, err := h.cli.DiskUsage(ctx, client.DiskUsageOptions{Volumes: true, Verbose: true})
	if err != nil {
		return nil
	}
	out := map[string]int64{}
	for _, v := range du.Volumes.Items {
		if v.UsageData != nil && v.UsageData.Size >= 0 {
			out[v.Name] = v.UsageData.Size
		}
	}
	return out
}

func (s *Service) ListVolumes(ctx context.Context) ([]VolumeItem, error) {
	items, _, err := s.listVolumes(ctx)
	return items, err
}

func (s *Service) ListVolumesWarn(ctx context.Context) ([]VolumeItem, []string, error) {
	return eachRuntime(ctx, s, func(ctx context.Context, h handle) ([]VolumeItem, error) {
		return s.volumesOf(ctx, h, nil)
	})
}

func (s *Service) listVolumes(ctx context.Context) ([]VolumeItem, []string, error) {
	backed, berr := s.backupSets(ctx)
	items, warns, err := eachRuntime(ctx, s, func(ctx context.Context, h handle) ([]VolumeItem, error) {
		return s.volumesOf(ctx, h, backed)
	})
	if err == nil && berr != nil {
		warns = append(warns, "backup sets: "+berr.Error())
	}
	return items, warns, err
}

func (s *Service) backupSets(ctx context.Context) (map[string][]string, error) {
	if s.deps.VolumeBackups == nil {
		return nil, nil
	}
	return s.deps.VolumeBackups(ctx)
}

func (s *Service) volumesOf(ctx context.Context, h handle, backed map[string][]string) ([]VolumeItem, error) {
	u, err := s.usage(ctx, h, false)
	if err != nil {
		return nil, err
	}
	res, err := h.cli.VolumeList(ctx, client.VolumeListOptions{})
	if err != nil {
		return nil, err
	}
	sizes := s.volumeSizes(ctx, h)
	items := make([]VolumeItem, 0, len(res.Items))
	for _, v := range res.Items {
		refs := u.volumes[v.Name]
		it := VolumeItem{
			Name: v.Name, Runtime: h.rt.Name(), Driver: v.Driver, Mountpoint: mountpoint(h.rt.Name(), v.Mountpoint), Size: -1,
			Stack: stackOf(v.Labels[LabelProject]), Containers: sortRefs(refs),
			Anonymous: v.Labels["com.docker.volume.anonymous"] != "" || hex64.MatchString(v.Name),
			System:    v.Labels[LabelSystem] == "true" || u.systemUses(refs),
			Backups:   backed[h.rt.Name()+"/"+v.Name],
		}
		if it.Backups == nil {
			it.Backups = []string{}
		}
		if size, ok := sizes[v.Name]; ok {
			it.Size = size
		}
		if t, err := time.Parse(time.RFC3339Nano, v.CreatedAt); err == nil {
			t = t.UTC()
			it.CreatedAt = &t
		}
		items = append(items, it)
	}
	slices.SortFunc(items, func(a, b VolumeItem) int {
		return cmp.Or(cmp.Compare(boolInt(a.Anonymous), boolInt(b.Anonymous)), cmp.Compare(a.Name, b.Name))
	})
	return items, nil
}

func (s *Service) CreateVolume(ctx context.Context, kind, name string) (VolumeItem, error) {
	ctx, cancel := context.WithTimeout(ctx, mutateWait)
	defer cancel()
	if !objectNameRe.MatchString(name) {
		return VolumeItem{}, invalid("name", "use letters, digits, '.', '_' or '-'")
	}
	h, err := s.handle(ctx, kind)
	if err != nil {
		return VolumeItem{}, err
	}
	switch _, err := h.cli.VolumeInspect(ctx, name, client.VolumeInspectOptions{}); {
	case err == nil:
		return VolumeItem{}, invalid("name", "volume %q already exists", name)
	case !cerrdefs.IsNotFound(err):
		return VolumeItem{}, runtimeErr(err)
	}
	res, err := h.cli.VolumeCreate(ctx, client.VolumeCreateOptions{Name: name, Driver: "local"})
	if err != nil {
		return VolumeItem{}, runtimeErr(err)
	}
	return VolumeItem{Name: res.Volume.Name, Runtime: kind, Driver: res.Volume.Driver, Mountpoint: mountpoint(h.rt.Name(), res.Volume.Mountpoint), Size: 0, Containers: []ContainerRef{}, Backups: []string{}}, nil
}

func mountpoint(runtime, path string) string {
	if engine.UserOf(runtime) == "" || path == "" {
		return path
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	fi, err := os.Stat(real)
	if err != nil || !fi.IsDir() || !ownedBy(runtime, fi) {
		return ""
	}
	return real
}

func (s *Service) RemoveVolume(ctx context.Context, kind, name string) (VolumeItem, error) {
	ctx, cancel := context.WithTimeout(ctx, s.removeWait())
	defer cancel()
	h, err := s.handle(ctx, kind)
	if err != nil {
		return VolumeItem{}, err
	}
	backed, _ := s.backupSets(ctx)
	items, err := s.volumesOf(ctx, h, backed)
	if err != nil {
		return VolumeItem{}, err
	}
	i := slices.IndexFunc(items, func(v VolumeItem) bool { return v.Name == name })
	if i < 0 {
		return VolumeItem{}, ErrNotFound
	}
	it := items[i]
	if it.System {
		return it, ErrProtected
	}
	if len(it.Containers) > 0 {
		return it, ErrInUse
	}
	if _, err := h.cli.VolumeRemove(ctx, it.Name, client.VolumeRemoveOptions{}); err != nil {
		return it, runtimeErr(err)
	}
	return it, nil
}

func (s *Service) DiskUsage(ctx context.Context) ([]DiskUsageItem, error) {
	items, _, err := eachRuntime(ctx, s, func(ctx context.Context, h handle) ([]DiskUsageItem, error) {
		it := DiskUsageItem{Runtime: h.rt.Name()}
		if info, err := h.rt.Info(ctx); err == nil {
			it.Root = info.RootDir
		}
		du, err := h.cli.DiskUsage(ctx, client.DiskUsageOptions{Containers: true, Images: true, BuildCache: true, Volumes: true})
		if err != nil {
			it.Error = err.Error()
		} else {
			it.Images, it.BuildCache, it.Volumes, it.Containers = du.Images.TotalSize, du.BuildCache.TotalSize, du.Volumes.TotalSize, du.Containers.TotalSize
		}
		if it.Root != "" {
			if st, err := disk.UsageWithContext(ctx, it.Root); err == nil {
				it.FsTotal, it.FsFree = st.Total, st.Free
			}
		}
		return []DiskUsageItem{it}, nil
	})
	return items, err
}

var (
	privateNets  = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("fc00::/7")}
	hostNetworks = hostres.HostNetworks
)

func ipamConfig(subnet, gateway string) (network.IPAMConfig, error) {
	prefix, err := netip.ParsePrefix(subnet)
	if err != nil || prefix.Masked() != prefix {
		return network.IPAMConfig{}, invalid("subnet", "use a network address in CIDR notation, e.g. 172.30.0.0/16")
	}
	if !slices.ContainsFunc(privateNets, func(p netip.Prefix) bool { return p.Bits() <= prefix.Bits() && p.Contains(prefix.Addr()) }) {
		return network.IPAMConfig{}, invalid("subnet", "use a private range: 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16 or fc00::/7")
	}
	for _, host := range hostNetworks() {
		if host.Overlaps(prefix) {
			return network.IPAMConfig{}, invalid("subnet", "%s overlaps %s, a network the server reaches: its traffic would go into the bridge", prefix, host)
		}
	}
	cfg := network.IPAMConfig{Subnet: prefix}
	if gateway != "" {
		gw, err := netip.ParseAddr(gateway)
		if err != nil || !prefix.Contains(gw) {
			return network.IPAMConfig{}, invalid("gateway", "the gateway must be an address inside the subnet")
		}
		cfg.Gateway = gw
	}
	return cfg, nil
}
