package sites

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/hostname"
	"github.com/ingrest-dev/ingrest/internal/hostres"
)

const (
	DNSOK       = "ok"
	DNSLocal    = "local"
	DNSOther    = "other"
	DNSMissing  = "missing"
	DNSWildcard = "wildcard"

	dnsProbeTimeout = 6 * time.Second
	maxDNSCheck     = 20
)

type DNSCheck struct {
	Domain    string   `json:"domain"`
	Status    string   `json:"status" enum:"ok,local,other,missing,wildcard" doc:"ok: HTTP on port 80 reaches this server, so HTTP-01 works; local: points to an address of this server but the HTTP check failed; other: points elsewhere or port 80 is closed; missing: no A/AAAA records; wildcard: not checked"`
	Addresses []string `json:"addresses"`
	CNAME     string   `json:"cname,omitempty"`
	Error     string   `json:"error,omitempty"`
}

type DNSCheckResult struct {
	Items    []DNSCheck `json:"items"`
	Local    []string   `json:"local" doc:"External address of this server when one is set, then the global addresses of its interfaces"`
	Warnings []string   `json:"warnings,omitempty" doc:"Conditions this check cannot see, such as a firewall that drops CA validation from other countries"`
}

func globalAddrs() []netip.Addr {
	var out []netip.Addr
	for _, a := range hostres.GlobalAddrs(nil) {
		out = append(out, a.Addr)
	}
	return out
}

func (s *Service) externalAddr() string {
	if s.external == nil {
		return ""
	}
	return s.external()
}

func (s *Service) CheckDNS(ctx context.Context, domains []string) (*DNSCheckResult, error) {
	if len(domains) == 0 || len(domains) > maxDNSCheck {
		return nil, invalid("domains", "between 1 and %d domains", maxDNSCheck)
	}
	clean := make([]string, 0, len(domains))
	for i, d := range domains {
		d = hostname.Normalize(d)
		if !hostname.Valid(d) {
			return nil, invalid(fmt.Sprintf("domains[%d]", i), "invalid domain %q", d)
		}
		if !slices.Contains(clean, d) {
			clean = append(clean, d)
		}
	}
	local := globalAddrs()
	all := localAddrs()
	if ext, err := netip.ParseAddr(s.externalAddr()); err == nil {
		local, all = slices.Insert(local, 0, ext), append(all, ext)
	}
	res := &DNSCheckResult{Items: make([]DNSCheck, len(clean)), Local: []string{}}
	for _, a := range local {
		res.Local = append(res.Local, a.String())
	}
	token, body, cleanup, err := s.probeToken()
	if err != nil {
		return nil, err
	}
	defer cleanup()
	var wg sync.WaitGroup
	for i, d := range clean {
		wg.Go(func() { res.Items[i] = checkDomain(ctx, d, all, token, body) })
	}
	wg.Wait()
	if s.inbound != nil {
		if hint := s.inbound(ctx); hint != "" {
			res.Warnings = append(res.Warnings, hint)
		}
	}
	return res, nil
}

func (s *Service) probeToken() (token, body string, cleanup func(), err error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", "", nil, err
	}
	token = "ingrest-dns-" + hex.EncodeToString(buf[:8])
	body = hex.EncodeToString(buf[8:])
	root := s.edge.Paths().ACME
	dir := filepath.Join(root, ".well-known", "acme-challenge")
	if err := fsutil.MkdirUnder(root, dir, 0o755); err != nil {
		return "", "", nil, err
	}
	path := filepath.Join(dir, token)
	if err := fsutil.WriteFileAtomic(path, []byte(body), 0o644); err != nil {
		return "", "", nil, err
	}
	return token, body, func() { _ = os.Remove(path) }, nil
}

func checkDomain(ctx context.Context, domain string, local []netip.Addr, token, body string) DNSCheck {
	out := DNSCheck{Domain: domain, Addresses: []string{}}
	if hostname.Wildcard(domain) {
		out.Status = DNSWildcard
		return out
	}
	if cname, err := net.DefaultResolver.LookupCNAME(ctx, domain); err == nil && strings.TrimSuffix(cname, ".") != domain {
		out.CNAME = strings.TrimSuffix(cname, ".")
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", domain)
	if err != nil || len(ips) == 0 {
		out.Status = DNSMissing
		var dnsErr *net.DNSError
		if err != nil && (!errors.As(err, &dnsErr) || !dnsErr.IsNotFound) {
			out.Error = err.Error()
		}
		return out
	}
	isLocal := false
	for _, ip := range ips {
		ip = ip.Unmap()
		out.Addresses = append(out.Addresses, ip.String())
		if slices.Contains(local, ip) || ip.IsLoopback() {
			isLocal = true
		}
	}
	err = probe(ctx, domain, token, body)
	switch {
	case err == nil:
		out.Status = DNSOK
	case isLocal:
		out.Status = DNSLocal
		out.Error = err.Error()
	default:
		out.Status = DNSOther
		out.Error = err.Error()
	}
	return out
}

func probe(ctx context.Context, domain, token, body string) error {
	ctx, cancel := context.WithTimeout(ctx, dnsProbeTimeout)
	defer cancel()
	tr := &http.Transport{Proxy: nil, DisableKeepAlives: true, DialContext: (&net.Dialer{Timeout: dnsProbeTimeout}).DialContext}
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+domain+"/.well-known/acme-challenge/"+token, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("HTTP check: %w", unwrapURL(err))
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(io.LimitReader(resp.Body, 256))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(got)) != body {
		return fmt.Errorf("HTTP check: port 80 answered with %d from another server", resp.StatusCode)
	}
	return nil
}

func unwrapURL(err error) error {
	var ue interface{ Unwrap() error }
	if errors.As(err, &ue) {
		if inner := ue.Unwrap(); inner != nil {
			return inner
		}
	}
	return err
}
