package engine

import (
	"context"
	"slices"
	"strings"

	"github.com/moby/moby/client"
)

type ContainerPort struct {
	Private  int
	Public   int
	IP       string
	Protocol string
}

type ContainerNetwork struct {
	Name    string
	IP      string
	Aliases []string
}

type ContainerInfo struct {
	ID       string
	Runtime  Kind
	Name     string
	Image    string
	ImageID  string
	State    string
	Running  bool
	Labels   map[string]string
	Ports    []ContainerPort
	Networks []ContainerNetwork
	HostNet  bool
}

func (c ContainerInfo) DNSNames() []string {
	names := []string{c.Name}
	if s := c.Labels["com.docker.compose.service"]; s != "" {
		names = append(names, s)
	}
	for _, n := range c.Networks {
		names = append(names, n.Aliases...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

type ContainerLister interface {
	Containers(ctx context.Context) ([]ContainerInfo, error)
}

func (r *engineRuntime) Containers(ctx context.Context) ([]ContainerInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, readWait)
	defer cancel()
	res, err := r.cli.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, err
	}
	out := make([]ContainerInfo, 0, len(res.Items))
	for _, c := range res.Items {
		info := ContainerInfo{
			ID:      c.ID,
			Runtime: r.kind,
			Name:    c.ID,
			Image:   c.Image,
			ImageID: c.ImageID,
			State:   string(c.State),
			Running: c.State == "running",
			Labels:  c.Labels,
			HostNet: c.HostConfig.NetworkMode == "host",
		}
		if len(c.Names) > 0 {
			info.Name = strings.TrimPrefix(c.Names[0], "/")
		}
		for _, p := range c.Ports {
			cp := ContainerPort{Private: int(p.PrivatePort), Public: int(p.PublicPort), Protocol: p.Type}
			if p.IP.IsValid() {
				cp.IP = p.IP.String()
			}
			info.Ports = append(info.Ports, cp)
		}
		if c.NetworkSettings != nil {
			for name, ep := range c.NetworkSettings.Networks {
				if ep == nil {
					continue
				}
				n := ContainerNetwork{Name: name, Aliases: slices.Concat(ep.Aliases, ep.DNSNames)}
				if ep.IPAddress.IsValid() {
					n.IP = ep.IPAddress.String()
				}
				info.Networks = append(info.Networks, n)
			}
			slices.SortFunc(info.Networks, func(a, b ContainerNetwork) int { return strings.Compare(a.Name, b.Name) })
		}
		out = append(out, info)
	}
	return out, nil
}
