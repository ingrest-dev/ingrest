package app

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/firewall"
	"github.com/ingrest-dev/ingrest/internal/resolver"
)

const resolvePart = 2 * time.Second

func (a *App) firewallWorkloads(ctx context.Context) (firewall.Workloads, error) {
	out := firewall.Workloads{Containers: map[string][]netip.Addr{}, Users: map[string]int{}}
	inv, err := a.egressContainers(ctx)
	if err != nil {
		return out, err
	}
	for _, c := range inv.Items {
		switch {
		case c.Runtime != "docker":
			out.Rootless = append(out.Rootless, c.Name)
		case c.HostNetwork:
			out.HostNet = append(out.HostNet, c.Name)
		case c.State == "running":
			out.Containers[c.Name] = containerAddrs(c)
		}
	}
	if out.Bridges, err = a.Ctrs.NetworkBridges(ctx); err != nil {
		return out, err
	}
	users, err := a.egressUsers(ctx)
	if err != nil {
		return out, err
	}
	for _, u := range users {
		out.Users[u.Name] = u.UID
	}
	return out, nil
}

func containerAddrs(c containers.ContainerSummary) []netip.Addr {
	var out []netip.Addr
	for _, n := range c.Networks {
		for _, s := range []string{n.IP, n.IPv6} {
			if ip, err := netip.ParseAddr(s); err == nil {
				out = append(out, ip)
			}
		}
	}
	slices.SortFunc(out, netip.Addr.Compare)
	return slices.Compact(out)
}

func nameservers(path string) []netip.Addr {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return resolver.Nameservers(raw)
}

func aptHosts(root string) []string {
	files, _ := filepath.Glob(filepath.Join(root, "etc/apt/sources.list.d/*"))
	files = append(files, filepath.Join(root, "etc/apt/sources.list"))
	var out []string
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for _, field := range strings.Fields(string(raw)) {
			if !strings.HasPrefix(field, "http://") && !strings.HasPrefix(field, "https://") {
				continue
			}
			if u, err := url.Parse(field); err == nil && u.Hostname() != "" {
				out = append(out, u.Hostname())
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (a *App) firewallNeeds(ctx context.Context) []firewall.HostNeed {
	var out []firewall.HostNeed
	for _, ip := range nameservers("/etc/resolv.conf") {
		out = append(out, firewall.HostNeed{Name: "DNS resolver", Addr: ip, Protocol: "udp", Port: 53})
	}
	resolve := func(name, host string, ports ...int) {
		ctx, cancel := context.WithTimeout(ctx, resolvePart)
		defer cancel()
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			slog.Debug("resolve for the firewall check", "host", host, "err", err)
			return
		}
		for _, ip := range ips {
			for _, port := range ports {
				out = append(out, firewall.HostNeed{Name: name, Addr: ip.Unmap(), Protocol: "tcp", Port: port})
			}
		}
	}
	if a.PG != nil {
		for _, ap := range a.PG.StandbyNeeds(ctx) {
			out = append(out, firewall.HostNeed{Name: "PostgreSQL primary", Addr: ap.Addr(), Protocol: "tcp", Port: int(ap.Port())})
		}
	}
	if ctls, err := a.Store.Q.ListAgentControllers(ctx); err == nil {
		for _, c := range ctls {
			host, p, err := net.SplitHostPort(c.Address)
			if port, perr := strconv.Atoi(p); err == nil && perr == nil {
				resolve("controller "+c.Name, host, port)
			}
		}
	}
	resolve("Let's Encrypt", "acme-v02.api.letsencrypt.org", 443)
	if host := a.Panel.UpdateHost(); host != "" {
		resolve("panel updates", host, 443)
		if host == "github.com" {
			for _, h := range []string{"objects.githubusercontent.com", "release-assets.githubusercontent.com"} {
				resolve("panel updates", h, 443)
			}
		}
	}
	for _, host := range []string{"ghcr.io", "pkg-containers.githubusercontent.com"} {
		resolve("web server image", host, 443)
	}
	for _, host := range aptHosts("/") {
		resolve("apt "+host, host, 80, 443)
	}
	return out
}

func (a *App) watchFirewallWorkloads(ctx context.Context) {
	sub := a.Broker.Subscribe(ctx, containers.TopicEvents)
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-sub:
			if !ok {
				return
			}
			a.FW.WorkloadsChanged()
		}
	}
}
