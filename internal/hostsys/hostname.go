package hostsys

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
)

const (
	HostsPath        = "/etc/hosts"
	HostnamePath     = "/etc/hostname"
	CloudDir         = "/etc/cloud"
	CloudHostnameCfg = "/etc/cloud/cloud.cfg.d/99-ingrest-hostname.cfg"
	hostsLoopback    = "127.0.1.1"
	hostnameMax      = 64
)

var (
	ErrHostnameInvalid   = errors.New("use lowercase letters, digits, hyphens and dots; each part starts and ends with a letter or digit, up to 64 characters")
	ErrHostnameContainer = errors.New("this server is a container: set the name on its host")
	hostnamePattern      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)
	allDigits            = regexp.MustCompile(`^[0-9.]+$`)
)

func NormalizeHostname(name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if len(name) > hostnameMax || !hostnamePattern.MatchString(name) || allDigits.MatchString(name) {
		return "", ErrHostnameInvalid
	}
	return name, nil
}

func LiveHostname() string {
	h, _ := os.Hostname()
	return h
}

type HostnameResult struct {
	Name       string `json:"name"`
	CloudHosts bool   `json:"cloud_hosts" doc:"cloud-init rewrites /etc/hosts at boot from its own data: change the name there too"`
}

func (s *Service) SetHostname(ctx context.Context, name string) (HostnameResult, error) {
	name, err := NormalizeHostname(name)
	if err != nil {
		return HostnameResult{}, err
	}
	if s.inContainer(ctx) {
		return HostnameResult{}, ErrHostnameContainer
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.d.Hostname()
	savedBefore := s.savedHostname()
	hostsFile := s.path(HostsPath)
	prev, err := os.ReadFile(hostsFile)
	hadHosts := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return HostnameResult{}, err
	}
	undoCloud, err := s.preserveCloudHostname()
	if err != nil {
		return HostnameResult{}, err
	}
	undo := func() {
		if hadHosts {
			_ = fsutil.WriteFileAtomic(hostsFile, prev, 0o644)
		} else {
			_ = os.Remove(hostsFile)
		}
		undoCloud()
	}
	if err := fsutil.WriteFileAtomic(hostsFile, []byte(hostsWithName(string(prev), old, name)), 0o644); err != nil {
		undoCloud()
		return HostnameResult{}, err
	}
	if _, err := s.d.Exec(ctx, "hostnamectl", "set-hostname", name); err != nil {
		if savedBefore != name && s.savedHostname() == name {
			s.changed("setHostname")
		} else {
			undo()
		}
		return HostnameResult{}, err
	}
	s.changed("setHostname")
	return HostnameResult{Name: name, CloudHosts: strings.Contains(string(prev), "manage_etc_hosts")}, nil
}

func (s *Service) savedHostname() string {
	raw, err := os.ReadFile(s.path(HostnamePath))
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			return line
		}
	}
	return ""
}

func (s *Service) preserveCloudHostname() (func(), error) {
	noop := func() {}
	if !isDir(s.path(CloudDir)) {
		return noop, nil
	}
	cfg := s.path(CloudHostnameCfg)
	dir := filepath.Dir(cfg)
	_, statErr := os.Stat(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return noop, err
	}
	createdDir := errors.Is(statErr, os.ErrNotExist)
	fail := func(err error) (func(), error) {
		if createdDir {
			_ = os.Remove(dir)
		}
		return noop, err
	}
	if createdDir {
		if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec
			return fail(err)
		}
	}
	prev, err := os.ReadFile(cfg)
	existed := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fail(err)
	}
	if err := fsutil.WriteFileAtomic(cfg, []byte("preserve_hostname: true\n"), 0o644); err != nil {
		return fail(err)
	}
	return func() {
		if existed {
			_ = fsutil.WriteFileAtomic(cfg, prev, 0o644)
		} else {
			_ = os.Remove(cfg)
		}
		if createdDir {
			_ = os.Remove(dir)
		}
	}, nil
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func hostsWithName(content, old, name string) string {
	lines := strings.Split(content, "\n")
	short, _, _ := strings.Cut(name, ".")
	oldShort, _, _ := strings.Cut(old, ".")
	for i, line := range lines {
		body, comment, hasComment := strings.Cut(line, "#")
		f := strings.Fields(body)
		if len(f) == 0 || f[0] != hostsLoopback {
			continue
		}
		names := []string{name}
		if short != name {
			names = append(names, short)
		}
		for _, n := range f[1:] {
			if n == old || n == oldShort || slices.Contains(names, n) {
				continue
			}
			names = append(names, n)
		}
		lines[i] = hostsLoopback + "\t" + strings.Join(names, " ")
		if hasComment {
			lines[i] += " #" + comment
		}
		return strings.Join(lines, "\n")
	}
	entry := hostsLoopback + "\t" + name
	if short != name {
		entry += " " + short
	}
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return content + entry + "\n"
}
