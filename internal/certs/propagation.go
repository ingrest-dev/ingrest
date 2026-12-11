package certs

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"time"

	"github.com/go-acme/lego/v5/challenge"
	"github.com/go-acme/lego/v5/challenge/dns01"
)

const (
	maxDNSServers    = 8
	dnsCleanupWait   = 30 * time.Second
	dnsProgressEvery = 30 * time.Second
)

func normalizeDNSServers(in []string) ([]string, error) {
	if len(in) > maxDNSServers {
		return nil, invalid("dns_servers", "at most %d servers", maxDNSServers)
	}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		if ip, err := netip.ParseAddr(raw); err == nil {
			out = append(out, ip.String())
			continue
		}
		if ap, err := netip.ParseAddrPort(raw); err == nil && ap.Port() != 0 {
			out = append(out, ap.String())
			continue
		}
		return nil, invalid("dns_servers", "%q is not an IP address or IP:port", raw)
	}
	return out, nil
}

func dialAddress(server string) string {
	if ap, err := netip.ParseAddrPort(server); err == nil {
		return ap.String()
	}
	return net.JoinHostPort(server, "53")
}

func useDNSServers(servers []string) {
	opts := dns01.NewOptions()
	for _, s := range servers {
		opts.RecursiveNameservers = append(opts.RecursiveNameservers, dialAddress(s))
	}
	dns01.SetDefaultClient(dns01.NewClient(opts))
}

func lookupResolver(servers []string) *net.Resolver {
	if len(servers) == 0 {
		return net.DefaultResolver
	}
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, dialAddress(servers[0]))
	}}
}

type propagation struct {
	ctx  context.Context
	out  io.Writer
	now  func() time.Time
	last string
	said time.Time
}

func (p *propagation) check(_ context.Context, _, fqdn, value string, check dns01.PreCheckFunc) (bool, error) {
	if err := p.ctx.Err(); err != nil {
		return true, err
	}
	found, err := check(p.ctx, fqdn, value)
	if cerr := p.ctx.Err(); cerr != nil {
		return true, cerr
	}
	if found {
		fmt.Fprintf(p.out, "%s is visible on every authoritative nameserver\n", dns01.UnFqdn(fqdn))
		return true, nil
	}
	p.report(fqdn, err)
	return false, err
}

func (p *propagation) report(fqdn string, err error) {
	msg := "waiting for " + dns01.UnFqdn(fqdn)
	if err != nil {
		msg += ": " + err.Error()
	}
	now := p.now()
	if msg == p.last && now.Sub(p.said) < dnsProgressEvery {
		return
	}
	p.last, p.said = msg, now
	fmt.Fprintln(p.out, msg)
}

type cleanupProvider struct {
	challenge.Provider
	limit time.Duration
}

func (p cleanupProvider) CleanUp(ctx context.Context, domain, token, keyAuth string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dnsCleanupWait)
	defer cancel()
	return p.Provider.CleanUp(ctx, domain, token, keyAuth)
}

func (p cleanupProvider) Timeout() (time.Duration, time.Duration) {
	limit, every := dns01.DefaultPropagationTimeout, dns01.DefaultPollingInterval
	if t, ok := p.Provider.(challenge.ProviderTimeout); ok {
		limit, every = t.Timeout()
	}
	if p.limit > 0 {
		limit = p.limit
	}
	return limit, every
}

type sequentialProvider interface {
	Sequential() time.Duration
}

type sequentialCleanupProvider struct {
	cleanupProvider
	order sequentialProvider
}

func (p sequentialCleanupProvider) Sequential() time.Duration {
	return p.order.Sequential()
}

func cleansUpAfterCancel(prov challenge.Provider, limit time.Duration) challenge.Provider {
	if order, ok := prov.(sequentialProvider); ok {
		return sequentialCleanupProvider{cleanupProvider{prov, limit}, order}
	}
	return cleanupProvider{prov, limit}
}
