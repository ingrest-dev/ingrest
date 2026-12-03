package httpx

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

type ipKey struct{}

func WithClientIP(ctx context.Context, ip netip.Addr) context.Context {
	return context.WithValue(ctx, ipKey{}, ip)
}

func ClientIP(ctx context.Context) netip.Addr {
	ip, _ := ctx.Value(ipKey{}).(netip.Addr)
	return ip
}

func ResolveClientIP(r *http.Request, trusted []netip.Prefix) netip.Addr {
	peer := remoteAddr(r.RemoteAddr)
	if !peer.IsValid() || !contains(trusted, peer) {
		return peer
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			return peer
		}
		a = a.Unmap()
		if !contains(trusted, a) {
			return a
		}
		peer = a
	}
	return peer
}

func contains(list []netip.Prefix, ip netip.Addr) bool {
	for _, p := range list {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func remoteAddr(s string) netip.Addr {
	host, _, err := net.SplitHostPort(s)
	if err != nil {
		host = s
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	return a.Unmap()
}

type agentPeerKey struct{}

func WithAgentPeer(ctx context.Context, ip netip.Addr) context.Context {
	return context.WithValue(ctx, agentPeerKey{}, ip)
}

func AgentPeer(ctx context.Context) netip.Addr {
	ip, _ := ctx.Value(agentPeerKey{}).(netip.Addr)
	return ip
}

type uaKey struct{}

func WithUserAgent(ctx context.Context, ua string) context.Context {
	return context.WithValue(ctx, uaKey{}, ua)
}

func UserAgent(ctx context.Context) string {
	ua, _ := ctx.Value(uaKey{}).(string)
	return ua
}

func LimitAddr(ip netip.Addr) netip.Addr {
	ip = ip.Unmap()
	if ip.Is6() {
		if p, err := ip.Prefix(64); err == nil {
			return p.Addr()
		}
	}
	return ip
}

func LimitKey(key string) string {
	prefix, addr := "", key
	if i := strings.LastIndexByte(key, '|'); i >= 0 {
		prefix, addr = key[:i+1], key[i+1:]
	}
	if a, err := netip.ParseAddr(addr); err == nil {
		return prefix + LimitAddr(a).String()
	}
	return key
}
