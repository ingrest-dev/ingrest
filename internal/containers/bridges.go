package containers

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

const bridgeNameOption = "com.docker.network.bridge.name"

var bridgeName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,15}$`)

func customBridge(name string) bool {
	return bridgeName.MatchString(name) && !strings.HasPrefix(name, "docker") && !strings.HasPrefix(name, "br-")
}

func (s *Service) dockerNetworks(ctx context.Context) ([]network.Summary, error) {
	var out []network.Summary
	for _, h := range s.runtimes(ctx) {
		if h.rt.Name() != "docker" {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, s.limit())
		res, err := h.cli.NetworkList(rctx, client.NetworkListOptions{})
		cancel()
		if err != nil {
			return nil, err
		}
		out = append(out, res.Items...)
	}
	return out, nil
}

func (s *Service) NetworkBridges(ctx context.Context) (map[string]string, error) {
	list, err := s.dockerNetworks(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, n := range list {
		if n.Driver != "bridge" {
			continue
		}
		name := n.Options[bridgeNameOption]
		if name == "" && len(n.ID) >= 12 {
			name = "br-" + n.ID[:12]
		}
		out[n.Name] = name
	}
	return out, nil
}

func (s *Service) BridgeNames(ctx context.Context) ([]string, error) {
	list, err := s.dockerNetworks(ctx)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, n := range list {
		if name := n.Options[bridgeNameOption]; customBridge(name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
