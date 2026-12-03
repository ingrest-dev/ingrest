package containers

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"syscall"

	"github.com/moby/moby/client"
)

const maxResolvConf = 64 << 10

var extServers = regexp.MustCompile(`^#\s*ExtServers:\s*\[(.*)\]`)

func parseServers(raw string) []string {
	var out []string
	for line := range strings.Lines(raw) {
		if m := extServers.FindStringSubmatch(line); m != nil {
			for _, f := range strings.Fields(m[1]) {
				if v, ok := strings.CutPrefix(f, "host("); ok {
					f = strings.TrimSuffix(v, ")")
				}
				out = append(out, f)
			}
			return out
		}
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "nameserver" {
			out = append(out, f[1])
		}
	}
	return out
}

func (s *Service) DNSServers(ctx context.Context, c ContainerSummary) ([]string, error) {
	for _, h := range s.runtimes(ctx) {
		if h.rt.Name() != c.Runtime {
			continue
		}
		ictx, cancel := context.WithTimeout(ctx, s.limit())
		defer cancel()
		ins, err := h.cli.ContainerInspect(ictx, c.ID, client.ContainerInspectOptions{})
		if err != nil {
			return nil, err
		}
		if ins.Container.HostConfig != nil && len(ins.Container.HostConfig.DNS) > 0 {
			return nil, nil
		}
		f, err := os.OpenFile(ins.Container.ResolvConfPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		st, err := f.Stat()
		if err != nil {
			return nil, err
		}
		if !st.Mode().IsRegular() || !ownedBy(c.Runtime, st) {
			return nil, fmt.Errorf("resolv.conf of %s is not a file of its runtime user", c.Name)
		}
		raw, err := io.ReadAll(io.LimitReader(f, maxResolvConf))
		if err != nil {
			return nil, err
		}
		return parseServers(string(raw)), nil
	}
	return nil, ErrNotFound
}
