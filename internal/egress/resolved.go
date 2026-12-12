package egress

import (
	"errors"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
)

var (
	resolvedMain    = []string{"/etc/systemd/resolved.conf", "/run/systemd/resolved.conf", "/usr/local/lib/systemd/resolved.conf", "/usr/lib/systemd/resolved.conf"}
	resolvedDropins = []string{ResolvedDir, "/run/systemd/resolved.conf.d", "/usr/local/lib/systemd/resolved.conf.d", "/usr/lib/systemd/resolved.conf.d"}
)

type resolvedDNS struct {
	servers []string
	from    string
	tls     string
	tlsFrom string
}

func (s *Service) resolvedDNS() (resolvedDNS, error) {
	var out resolvedDNS
	for _, p := range resolvedMain {
		raw, err := s.d.Host.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return out, err
		}
		out.apply(raw, p)
		break
	}
	seen := map[string]string{}
	for _, dir := range resolvedDropins {
		names, err := s.d.Host.ListDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return out, err
		}
		for _, n := range names {
			if _, ok := seen[n]; !ok && strings.HasSuffix(n, ".conf") {
				seen[n] = path.Join(dir, n)
			}
		}
	}
	for _, n := range slices.Sorted(maps.Keys(seen)) {
		raw, err := s.d.Host.ReadFile(seen[n])
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return out, err
		}
		out.apply(raw, seen[n])
	}
	return out, nil
}

func (r *resolvedDNS) apply(conf []byte, file string) {
	section := ""
	for line := range strings.Lines(string(conf)) {
		line = strings.TrimSpace(line)
		switch {
		case line == "" || line[0] == '#' || line[0] == ';':
			continue
		case line[0] == '[':
			section = line
			continue
		}
		if section != "[Resolve]" {
			continue
		}
		if v, ok := strings.CutPrefix(line, "DNSOverTLS="); ok {
			r.tls, r.tlsFrom = strings.ToLower(strings.TrimSpace(v)), file
			continue
		}
		v, ok := strings.CutPrefix(line, "DNS=")
		if !ok {
			continue
		}
		if f := strings.Fields(v); len(f) > 0 {
			r.servers = append(r.servers, f...)
		} else {
			r.servers = nil
		}
		r.from = file
	}
}

func (s *Service) hostPointsAt(addr string) (bool, error) {
	for _, p := range []string{ResolvedCfg, ResolvedOld} {
		raw, err := s.d.Host.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if pointsAt(raw, addr) {
			return true, nil
		}
	}
	return false, nil
}
