package containers

import (
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

func recreateOptions(ins container.InspectResponse, base *container.Config, prev, f ContainerForm, image string, secrets map[string]string) (client.ContainerCreateOptions, error) {
	opts := cloneOptions(ins, base, image)
	opts.Name = f.Name
	cfg, hc := opts.Config, opts.HostConfig
	if cfg.Labels == nil {
		cfg.Labels = map[string]string{}
	}
	if !slices.Equal(prev.Command, f.Command) {
		cfg.Cmd = nil
		if len(f.Command) > 0 {
			cfg.Cmd = f.Command
		}
	}
	cfg.Env = overlayEnv(cfg.Env, prev.Env, f.Env, secrets)
	if prev.Restart != f.Restart {
		hc.RestartPolicy = container.RestartPolicy{Name: container.RestartPolicyMode(f.Restart)}
		if f.Restart == "on-failure" {
			hc.RestartPolicy.MaximumRetryCount = 5
		}
	}
	if !slices.Equal(prev.Ports, f.Ports) {
		if err := overlayPorts(cfg, hc, f.Ports); err != nil {
			return opts, err
		}
	}
	overlayVolumes(cfg, hc, ins, prev.Volumes, f.Volumes)
	if prev.Network != f.Network {
		overlayNetwork(&opts, prev.Network, f.Network)
	}
	if prev.CPUs != f.CPUs {
		hc.NanoCPUs, hc.CPUPeriod, hc.CPUQuota = int64(f.CPUs*1e9), 0, 0
	}
	if prev.Memory != f.Memory {
		hc.Memory, hc.MemorySwap = 0, 0
		if f.Memory != "" {
			mem, err := parseMemory(f.Memory)
			if err != nil {
				return opts, invalid("memory", "%v", err)
			}
			hc.Memory = mem
		}
	}
	if prev.PIDs != f.PIDs {
		hc.PidsLimit = nil
		if f.PIDs > 0 {
			pids := f.PIDs
			hc.PidsLimit = &pids
		}
	}
	return opts, nil
}

func overlayEnv(env []string, prev, next []CtrFormEnv, secrets map[string]string) []string {
	out := slices.Clone(env)
	drop := func(key string) {
		out = slices.DeleteFunc(out, func(kv string) bool { k, _, _ := strings.Cut(kv, "="); return k == key })
	}
	for _, e := range prev {
		if !slices.ContainsFunc(next, func(n CtrFormEnv) bool { return n.Key == e.Key }) {
			drop(e.Key)
		}
	}
	for _, e := range next {
		v := e.Value
		if e.Secret {
			sealed, ok := secrets[e.Key]
			if !ok {
				continue
			}
			v = sealed
		}
		i := slices.IndexFunc(out, func(kv string) bool { k, _, _ := strings.Cut(kv, "="); return k == e.Key })
		if i >= 0 {
			out[i] = e.Key + "=" + v
			continue
		}
		out = append(out, e.Key+"="+v)
	}
	return out
}

func randomBinding(b network.PortBinding) bool {
	n, err := strconv.Atoi(b.HostPort)
	return err != nil || n == 0
}

func overlayPorts(cfg *container.Config, hc *container.HostConfig, rows []CtrFormPort) error {
	bindings := network.PortMap{}
	exposed := network.PortSet{}
	for _, p := range rows {
		port, err := network.ParsePort(fmt.Sprintf("%d/%s", p.ContainerPort, p.Protocol))
		if err != nil {
			return invalid("ports", "%v", err)
		}
		exposed[port] = struct{}{}
		if p.HostPort == 0 {
			if kept := slices.DeleteFunc(slices.Clone(hc.PortBindings[port]), func(b network.PortBinding) bool { return !randomBinding(b) }); len(kept) > 0 {
				bindings[port] = kept
			}
			continue
		}
		b := network.PortBinding{HostPort: strconv.Itoa(p.HostPort)}
		if p.HostIP != "" {
			b.HostIP, _ = netip.ParseAddr(p.HostIP)
		}
		bindings[port] = append(bindings[port], b)
	}
	for port, binds := range hc.PortBindings {
		proto := string(port.Proto())
		if proto != "tcp" && proto != "udp" {
			bindings[port] = binds
			continue
		}
		if _, ok := exposed[port]; !ok {
			delete(cfg.ExposedPorts, port)
		}
	}
	if len(exposed) > 0 && cfg.ExposedPorts == nil {
		cfg.ExposedPorts = network.PortSet{}
	}
	maps.Copy(cfg.ExposedPorts, exposed)
	hc.PortBindings = bindings
	return nil
}

func dropMount(cfg *container.Config, hc *container.HostConfig, target string) {
	hc.Binds = slices.DeleteFunc(slices.Clone(hc.Binds), func(b string) bool {
		f := strings.Split(b, ":")
		return len(f) >= 2 && f[1] == target
	})
	hc.Mounts = slices.DeleteFunc(hc.Mounts, func(m mount.Mount) bool { return m.Target == target })
	delete(cfg.Volumes, target)
}

func overlayVolumes(cfg *container.Config, hc *container.HostConfig, ins container.InspectResponse, prev, next []CtrFormMount) {
	for _, v := range prev {
		if !slices.Contains(next, v) {
			dropMount(cfg, hc, v.Target)
		}
	}
	for _, v := range next {
		if slices.Contains(prev, v) {
			continue
		}
		dropMount(cfg, hc, v.Target)
		src := v.Source
		if src == "" {
			for _, m := range ins.Mounts {
				if m.Type == mount.TypeVolume && m.Destination == v.Target {
					src = m.Name
				}
			}
		}
		if src == "" {
			if cfg.Volumes == nil {
				cfg.Volumes = map[string]struct{}{}
			}
			cfg.Volumes[v.Target] = struct{}{}
			continue
		}
		bind := src + ":" + v.Target
		if v.ReadOnly {
			bind += ":ro"
		}
		hc.Binds = append(hc.Binds, bind)
	}
}

func overlayNetwork(opts *client.ContainerCreateOptions, prev, next string) {
	mode := next
	if mode == "" {
		mode = "bridge"
	}
	opts.HostConfig.NetworkMode = container.NetworkMode(mode)
	nc := opts.NetworkingConfig
	if nc == nil {
		return
	}
	delete(nc.EndpointsConfig, prev)
	if next == "host" || len(nc.EndpointsConfig) == 0 {
		opts.NetworkingConfig = nil
	}
}
