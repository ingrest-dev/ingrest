package doctor

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/runtimes"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/systemd"
)

const (
	StatusOK   = "ok"
	StatusWarn = "warn"
	StatusFail = "fail"

	serviceName = "ingrest.service"
)

type Check struct {
	Name   string `json:"name"`
	Status string `json:"status" enum:"ok,warn,fail"`
	Detail string `json:"detail"`
}

func Run(ctx context.Context, cfg *config.Config) []Check {
	results := []Check{
		{"config", StatusOK, cfg.Path()},
		checkUser(),
		checkMasterKey(cfg),
		checkCert(cfg.TLS.Cert),
		checkDev(cfg.Dev),
	}
	results = append(results, checkDatabase(ctx, cfg)...)
	return append(results,
		checkService(ctx),
		checkPanelPort(ctx, cfg),
		checkPublic(ctx, cfg),
		checkRuntime(ctx, cfg),
		checkEdge(ctx, cfg),
		checkBinary("nftables", "nft"),
	)
}

func checkDev(d config.Dev) Check {
	on := d.Set()
	if len(on) == 0 {
		return Check{"dev", StatusOK, "no test settings"}
	}
	return Check{"dev", StatusWarn, "test settings on, never use them in production: dev." + strings.Join(on, ", dev.")}
}

func checkUser() Check {
	if os.Geteuid() != 0 {
		return Check{"user", StatusWarn, "not running as root, host management will not work"}
	}
	return Check{"user", StatusOK, "root"}
}

func checkMasterKey(cfg *config.Config) Check {
	if _, err := secrets.LoadKey(cfg.MasterKeyPath()); err != nil {
		return Check{"master key", StatusFail, err.Error()}
	}
	return Check{"master key", StatusOK, cfg.MasterKeyPath()}
}

func checkCert(path string) Check {
	data, err := os.ReadFile(path)
	if err != nil {
		return Check{"tls", StatusFail, err.Error()}
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return Check{"tls", StatusFail, "no PEM block in " + path}
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return Check{"tls", StatusFail, err.Error()}
	}
	left := time.Until(cert.NotAfter)
	detail := fmt.Sprintf("expires %s", cert.NotAfter.UTC().Format(time.DateOnly))
	switch {
	case left <= 0:
		return Check{"tls", StatusFail, "certificate expired " + cert.NotAfter.UTC().Format(time.DateOnly)}
	case left < 30*24*time.Hour:
		return Check{"tls", StatusWarn, detail}
	}
	return Check{"tls", StatusOK, detail}
}

func checkDatabase(ctx context.Context, cfg *config.Config) []Check {
	st, err := store.Open(ctx, cfg.DatabasePath())
	if err != nil {
		return []Check{{"database", StatusFail, err.Error()}}
	}
	defer st.Close()
	var res string
	if err := st.DB.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&res); err != nil {
		return []Check{{"database", StatusFail, err.Error()}}
	}
	if res != "ok" {
		return []Check{{"database", StatusFail, "quick_check: " + res}}
	}
	out := []Check{{"database", StatusOK, cfg.DatabasePath()}}
	svc, err := auth.NewService(cfg, st, nil)
	if err != nil {
		return append(out, Check{"admin", StatusFail, err.Error()})
	}
	needs, err := svc.NeedsSetup(ctx)
	switch {
	case err != nil:
		out = append(out, Check{"admin", StatusFail, err.Error()})
	case needs:
		out = append(out, Check{"admin", StatusWarn, "not created yet, run: ingrest setup-token"})
	default:
		out = append(out, Check{"admin", StatusOK, "created"})
	}
	return out
}

func checkService(ctx context.Context) Check {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return Check{"service", StatusWarn, "systemd not found"}
	}
	state := systemd.State(ctx, serviceName)
	if state != "active" {
		return Check{"service", StatusWarn, serviceName + " is " + state}
	}
	return Check{"service", StatusOK, serviceName + " is active"}
}

var procNet = "/proc/net"

func checkListen(ctx context.Context, name string, binds []string) Check {
	for _, spec := range binds {
		addr, dev, _ := strings.Cut(spec, "@")
		host, port, _ := net.SplitHostPort(addr)
		if dev != "" {
			if !listening(port) {
				return Check{name, StatusWarn, "nothing listens on " + spec}
			}
			continue
		}
		switch ip := net.ParseIP(host); {
		case host == "" || ip != nil && ip.IsUnspecified() && ip.To4() != nil:
			host = "127.0.0.1"
		case ip != nil && ip.IsUnspecified():
			host = "::1"
		}
		d := net.Dialer{Timeout: 2 * time.Second}
		conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
		if err != nil {
			return Check{name, StatusWarn, "nothing listens on " + spec}
		}
		conn.Close()
	}
	return Check{name, StatusOK, strings.Join(binds, ", ")}
}

func listening(port string) bool {
	p, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return false
	}
	want := fmt.Sprintf(":%04X", p)
	for _, f := range []string{"tcp", "tcp6"} {
		data, err := os.ReadFile(filepath.Join(procNet, f))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n")[1:] {
			fields := strings.Fields(line)
			if len(fields) > 3 && fields[3] == "0A" && strings.HasSuffix(fields[1], want) {
				return true
			}
		}
	}
	return false
}

func checkPanelPort(ctx context.Context, cfg *config.Config) Check {
	if !cfg.ListenEdgeOnly {
		return checkListen(ctx, "listen", cfg.Binds())
	}
	c := checkSocket(ctx, filepath.Join(edge.PathsFor(cfg).Panel, sites.PanelSocket))
	c.Name = "listen"
	if c.Status == StatusOK {
		c.Detail = "port closed, the panel answers through the web server; " + c.Detail
	}
	return c
}

func checkSocket(ctx context.Context, path string) Check {
	d := net.Dialer{Timeout: 2 * time.Second}
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return Check{"socket", StatusWarn, "nothing listens on " + path}
	}
	conn.Close()
	return Check{"socket", StatusOK, path}
}

func checkPublic(ctx context.Context, cfg *config.Config) Check {
	if cfg.PublicListen == "" {
		return Check{"public port", StatusOK, "off: webhooks, MCP OAuth and API tokens use the panel port"}
	}
	if cfg.PublicEdgeOnly {
		c := checkSocket(ctx, filepath.Join(edge.PathsFor(cfg).Panel, sites.PublicSocket))
		c.Name = "public port"
		if c.Status == StatusOK {
			c.Detail = "port closed, the public address answers through the web server; " + c.Detail
		}
		return c
	}
	return checkListen(ctx, "public port", cfg.PublicBinds())
}

func checkRuntime(ctx context.Context, cfg *config.Config) Check {
	manual := ""
	if st, err := store.Open(ctx, cfg.DatabasePath()); err == nil {
		manual = runtimes.ManualSocket(ctx, st)
		_ = st.Close()
	}
	for _, p := range engine.Detect(ctx, cfg.RuntimeSockets, manual).Sockets {
		cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		rt, err := engine.Connect(cctx, p)
		cancel()
		if err == nil {
			_ = rt.Close()
			return Check{"runtime", StatusOK, p}
		}
	}
	return Check{"runtime", StatusWarn, "no Docker socket answers"}
}

func checkEdge(ctx context.Context, cfg *config.Config) Check {
	paths := edge.PathsFor(cfg)
	if _, err := os.Stat(paths.APISocket); err != nil {
		return Check{"web server", StatusWarn, "not deployed"}
	}
	if err := edge.NewManager(paths, nil, nil, nil).Healthy(ctx); err != nil {
		return Check{"web server", StatusFail, err.Error()}
	}
	return Check{"web server", StatusOK, "healthy"}
}

func checkBinary(name, bin string) Check {
	path, err := exec.LookPath(bin)
	if err != nil {
		return Check{name, StatusWarn, bin + " not found"}
	}
	return Check{name, StatusOK, path}
}
