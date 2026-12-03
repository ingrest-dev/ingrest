package engine

import (
	"context"
	"strings"

	"github.com/moby/moby/client"
)

type PublishedPort struct {
	Container     string
	IP            string
	HostPort      int
	ContainerPort int
	Protocol      string
}

type PortLister interface {
	PublishedPorts(ctx context.Context) ([]PublishedPort, error)
}

func (r *engineRuntime) PublishedPorts(ctx context.Context) ([]PublishedPort, error) {
	ctx, cancel := context.WithTimeout(ctx, readWait)
	defer cancel()
	res, err := r.cli.ContainerList(ctx, client.ContainerListOptions{})
	if err != nil {
		return nil, err
	}
	var out []PublishedPort
	for _, c := range res.Items {
		name := c.ID
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		for _, p := range c.Ports {
			if p.PublicPort == 0 {
				continue
			}
			ip := ""
			if p.IP.IsValid() {
				ip = p.IP.String()
			}
			out = append(out, PublishedPort{Container: name, IP: ip, HostPort: int(p.PublicPort), ContainerPort: int(p.PrivatePort), Protocol: p.Type})
		}
	}
	return out, nil
}
