package edge

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"text/template"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

const (
	ProxyUnit     = "ingrest-edge-proxy.service"
	ProxyUnitPath = "/etc/systemd/system/" + ProxyUnit
	TmpfilesPath  = "/etc/tmpfiles.d/ingrest-edge.conf"

	RotateService = "ingrest-edge-rotate.service"
	RotateTimer   = "ingrest-edge-rotate.timer"
)

var proxyUnitTmpl = template.Must(template.New("unit").Parse(`[Unit]
Description=Container discovery for the Ingrest web server
After=local-fs.target systemd-tmpfiles-setup.service
Before=docker.service

[Service]
Type=simple
ExecStart={{.Binary}} edge-proxy --upstream {{.Upstream}} --out {{.Out}} --sockets {{.Sockets}} --socket-gid {{.GID}}
Restart=always
RestartSec=2
UMask=0077
NoNewPrivileges=yes
CapabilityBoundingSet=CAP_CHOWN CAP_FOWNER
ProtectSystem=strict
ReadWritePaths={{.Dir}} -{{.Sockets}}
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
PrivateNetwork=yes
RestrictAddressFamilies=AF_UNIX
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
LockPersonality=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
MemoryMax=64M

[Install]
WantedBy=multi-user.target
`))

func (m *Manager) proxyUnit(upstream string) ([]byte, error) {
	var b bytes.Buffer
	err := proxyUnitTmpl.Execute(&b, map[string]any{
		"Binary":   m.binary,
		"Upstream": upstream,
		"Out":      m.paths.DiscoveryFile(),
		"Dir":      m.paths.Run,
		"Sockets":  m.paths.Upstreams,
		"GID":      m.WorkerGID(),
	})
	return b.Bytes(), err
}

func (p Paths) Tmpfiles() []byte {
	var b strings.Builder
	for _, d := range p.RuntimeDirs() {
		if d.Path == p.Upstreams || d.Path == "" {
			continue
		}
		group := cmp.Or(d.Group, "root")
		fmt.Fprintf(&b, "d %s %04o root %s -\n", d.Path, d.Mode, group)
	}
	return []byte(b.String())
}

func (m *Manager) SetProxyNeed(fn func(context.Context) (bool, error)) { m.needProxy = fn }

func (m *Manager) proxyNeeded(ctx context.Context) bool {
	if m.needProxy == nil {
		return true
	}
	need, err := m.needProxy(ctx)
	if err != nil {
		slog.Warn("edge proxy: check whether sites need it", "err", err)
		return true
	}
	return need
}

func (m *Manager) ensureEdge(ctx context.Context, rt engine.Runtime) error {
	if m.binary == "" {
		return errors.New("cannot find the ingrest binary for the edge proxy")
	}
	if err := m.writeIfChanged(TmpfilesPath, m.paths.Tmpfiles()); err != nil {
		return err
	}
	unit, err := m.proxyUnit(rt.Socket())
	if err != nil {
		return err
	}
	old, err := m.host.ReadFile(ProxyUnitPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	changed := !bytes.Equal(old, unit)
	if changed {
		if err := m.host.WriteFile(ProxyUnitPath, unit, 0o644); err != nil {
			return err
		}
		if err := m.host.Systemctl(ctx, "daemon-reload"); err != nil {
			return err
		}
	}
	return m.runProxy(ctx, m.proxyNeeded(ctx), changed)
}

func (m *Manager) runProxy(ctx context.Context, need, changed bool) error {
	active := m.host.UnitActive(ctx, ProxyUnit)
	switch {
	case need && (changed || !active):
		if err := m.host.Systemctl(ctx, "enable", ProxyUnit); err != nil {
			return err
		}
		return m.host.Systemctl(ctx, "restart", ProxyUnit)
	case !need && (changed || active):
		return m.host.Systemctl(ctx, "disable", "--now", ProxyUnit)
	}
	return nil
}

func (m *Manager) SyncProxy(ctx context.Context, need bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, err := m.host.ReadFile(ProxyUnitPath); err != nil {
		return nil
	}
	return m.runProxy(ctx, need, false)
}

func (m *Manager) writeIfChanged(path string, data []byte) error {
	if old, err := m.host.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return nil
	}
	return m.host.WriteFile(path, data, 0o644)
}

func (m *Manager) removeEdge(ctx context.Context) error {
	if _, err := m.host.ReadFile(ProxyUnitPath); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return errors.Join(
		m.host.Systemctl(ctx, "disable", "--now", ProxyUnit),
		ignoreMissing(m.host.RemoveFile(ProxyUnitPath)),
		ignoreMissing(m.host.RemoveFile(TmpfilesPath)),
		m.host.Systemctl(ctx, "daemon-reload"),
	)
}

func ignoreMissing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (m *Manager) EnsureEdgeProxy(ctx context.Context) error {
	if os.Geteuid() != 0 {
		if err := ensureDirs(m.paths.RuntimeDirs(), m.WorkerGID()); err != nil {
			return err
		}
		return WatchDiscovery(ctx, m.discoverySocket, m.paths.DiscoveryFile())
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := m.State(ctx)
	if err != nil || st == nil {
		return err
	}
	rt, err := m.runtimes.Runtime(ctx, st.Runtime)
	if err != nil {
		return err
	}
	if err := ensureDirs(m.paths.RuntimeDirs(), m.WorkerGID()); err != nil {
		return err
	}
	if err := m.ensureEdge(ctx, rt); err != nil {
		return err
	}
	return m.reattach(ctx)
}

func (m *Manager) reattach(ctx context.Context) error {
	if _, err := m.host.ReadFile(m.paths.DetachedReadme()); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	err := errors.Join(
		m.host.Systemctl(ctx, "disable", "--now", RotateTimer),
		ignoreMissing(m.host.RemoveFile("/etc/systemd/system/"+RotateTimer)),
		ignoreMissing(m.host.RemoveFile("/etc/systemd/system/"+RotateService)),
		m.host.Systemctl(ctx, "daemon-reload"),
	)
	if err != nil {
		return err
	}
	return errors.Join(os.RemoveAll(m.paths.DetachedBin()), ignoreMissing(m.host.RemoveFile(m.paths.DetachedReadme())))
}
