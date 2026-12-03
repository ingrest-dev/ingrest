package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/maint"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/systemd"
)

const (
	edgeRotateService = edge.RotateService
	edgeRotateTimer   = edge.RotateTimer
	edgeRotateState   = ".rotated"
)

var proxyExec = regexp.MustCompile(`(?m)^ExecStart=\S+ edge-proxy `)

type edgeCert struct {
	name    string
	domains string
	source  string
	expires string
}

type webEdge struct {
	runtime engine.Kind
	socket  string
	paths   edge.Paths
	certs   []edgeCert
	logs    maint.WebLogSettings
}

func planEdge(ctx context.Context, e *env) (*webEdge, error) {
	disc := engine.NewDiscovery(e.sockets(ctx))
	defer disc.Close()
	paths := edge.PathsFor(e.cfg)
	st, err := edge.NewManager(paths, e.st, disc, edge.OSHost{}).State(ctx)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, errors.New("--keep-web: the web server is not deployed")
	}
	if _, err := os.Stat(edge.ProxyUnitPath); err != nil {
		return nil, errors.New("--keep-web: " + edge.ProxyUnit + " is missing; start the panel once so it installs the unit")
	}
	rt, err := disc.Runtime(ctx, st.Runtime)
	if err != nil {
		return nil, err
	}
	w := &webEdge{runtime: st.Runtime, socket: rt.Socket(), paths: paths}
	ms, err := maint.StoredSettings(ctx, e.st.Q)
	if err != nil {
		return nil, err
	}
	w.logs = ms.Web
	rows, err := e.st.Q.ListCertificates(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	for _, c := range rows {
		if !c.NotAfter.Valid {
			continue
		}
		var subjects []string
		if json.Unmarshal([]byte(c.Subjects), &subjects) != nil {
			subjects = []string{c.Subjects}
		}
		w.certs = append(w.certs, edgeCert{name: c.Name, domains: strings.Join(subjects, ", "), source: c.Source, expires: c.NotAfter.Time.UTC().Format(time.DateOnly)})
	}
	slices.SortFunc(w.certs, func(a, b edgeCert) int { return strings.Compare(a.expires, b.expires) })
	return w, nil
}

func (w *webEdge) binary() string { return filepath.Join(w.paths.DetachedBin(), "ingrest") }

func detachEdge(ctx context.Context, e *env, w *webEdge) error {
	edgeBinary := w.binary()
	if err := copyBinary(edgeBinary); err != nil {
		return err
	}
	unit, err := os.ReadFile(edge.ProxyUnitPath)
	if err != nil {
		return err
	}
	unit = proxyExec.ReplaceAll(unit, []byte("ExecStart="+edgeBinary+" edge-proxy "))
	if err := fsutil.WriteFileAtomic(edge.ProxyUnitPath, unit, 0o644); err != nil {
		return err
	}
	panelRun := e.cfg.Paths.Run
	tmpfiles := string(w.paths.Tmpfiles()) + fmt.Sprintf("d %s 0755 root root -\nd %s 0755 root root -\n", panelRun, w.paths.Upstreams)
	if err := fsutil.WriteFileAtomic(edge.TmpfilesPath, []byte(tmpfiles), 0o644); err != nil {
		return err
	}
	service := rotateUnit(edgeBinary, w)
	timer := `[Unit]
Description=Rotate the Ingrest web server logs every hour when they grow, and daily

[Timer]
OnCalendar=hourly
RandomizedDelaySec=300
Persistent=true

[Install]
WantedBy=timers.target
`
	if err := fsutil.WriteFileAtomic("/etc/systemd/system/"+edgeRotateService, []byte(service), 0o644); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic("/etc/systemd/system/"+edgeRotateTimer, []byte(timer), 0o644); err != nil {
		return err
	}
	_ = os.WriteFile(filepath.Join(w.paths.Logs, edgeRotateState), []byte(time.Now().Format(time.DateOnly)), 0o600)
	if err := fsutil.WriteFileAtomic(w.paths.DetachedReadme(), []byte(edgeReadmeText(w)), 0o644); err != nil {
		return err
	}
	if err := systemd.Run(ctx, "daemon-reload"); err != nil {
		return err
	}
	if err := systemd.Run(ctx, "enable", "--now", edgeRotateTimer); err != nil {
		return err
	}
	return systemd.Run(ctx, "try-restart", edge.ProxyUnit)
}

func copyBinary(dst string) error {
	src, err := os.Executable()
	if err != nil {
		return err
	}
	if src, err = filepath.EvalSymlinks(src); err != nil {
		return err
	}
	if src == dst {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".ingrest-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	if err := errors.Join(tmp.Chmod(0o755), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

func edgeReadmeText(w *webEdge) string {
	p := w.paths
	var b strings.Builder
	fmt.Fprintf(&b, `This web server was kept by ingrest uninstall --keep-web on %s.

The nginx container %s (%s) keeps serving the sites as they were configured in the panel.
Nothing updates it any more: change the config by hand and reload.

Everything it uses lives in %s:
Config      %s/current/edge.conf (and the files next to it)
Certs       %s, %s
Logs        %s (rotated hourly by %s, 7 files kept)
Cache       %s
Binary      %s (runs the two units below only)
Runtime     %s, %s
Units       %s (container discovery for upstreams), %s

Reload after editing the config:
`, time.Now().UTC().Format(time.DateOnly), edge.ContainerName, w.runtime, p.Edge, p.Conf, p.Certs, p.ACME, p.Logs, edgeRotateTimer, p.Cache, w.binary(), p.Run, p.Upstreams, edge.ProxyUnit, edgeRotateTimer)
	fmt.Fprintf(&b, "  docker exec %s nginx -t -q -e stderr -c %s/current/%s && docker kill -s HUP %s\n", edge.ContainerName, p.Conf, edge.ConfFile, edge.ContainerName)
	b.WriteString("\nCertificates are not renewed any more. Replace the files before they expire:\n")
	if len(w.certs) == 0 {
		b.WriteString("  (none)\n")
	}
	for _, c := range w.certs {
		fmt.Fprintf(&b, "  %s  %s (%s): %s\n", c.expires, c.name, c.source, c.domains)
	}
	b.WriteString("\nTo remove this web server completely:\n")
	fmt.Fprintf(&b, "  systemctl disable --now %s %s\n", edgeRotateTimer, edge.ProxyUnit)
	fmt.Fprintf(&b, "  docker rm -f %s\n", edge.ContainerName)
	fmt.Fprintf(&b, "  rm /etc/systemd/system/%s /etc/systemd/system/%s %s %s\n", edgeRotateService, edgeRotateTimer, edge.ProxyUnitPath, edge.TmpfilesPath)
	fmt.Fprintf(&b, "  systemctl daemon-reload && userdel %s\n", edge.WorkerUser)
	fmt.Fprintf(&b, "  rm -r %s\n", p.Edge)
	return b.String()
}

func rotateUnit(bin string, w *webEdge) string {
	return fmt.Sprintf(`[Unit]
Description=Rotate the Ingrest web server logs

[Service]
Type=oneshot
ExecStart=%s edge-rotate --dir %s --runtime %s --container %s --max-mb %d --keep %d --keep-mb %d
`, bin, w.paths.Logs, w.socket, edge.ContainerName, w.logs.MaxSizeMB, w.logs.Keep, w.logs.KeepMB)
}
