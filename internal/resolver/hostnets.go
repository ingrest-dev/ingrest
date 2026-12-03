package resolver

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const (
	hostNetsTTL      = time.Minute
	hostNetsWatchTTL = 10 * time.Minute
)

type ifaceNets struct {
	name string
	nets []*net.IPNet
}

func readIfaces() ([]ifaceNets, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]ifaceNets, 0, len(ifs))
	for _, i := range ifs {
		addrs, err := i.Addrs()
		if err != nil {
			continue
		}
		in := ifaceNets{name: i.Name}
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				in.nets = append(in.nets, ipn)
			}
		}
		out = append(out, in)
	}
	return out, nil
}

func OverlappingInterface(p netip.Prefix) string {
	ifs, err := readIfaces()
	if err != nil {
		return ""
	}
	return overlapping(ifs, p)
}

func overlapping(ifs []ifaceNets, p netip.Prefix) string {
	for _, i := range ifs {
		for _, ipn := range i.nets {
			ip, ok := netip.AddrFromSlice(ipn.IP)
			if !ok {
				continue
			}
			bits, _ := ipn.Mask.Size()
			if netip.PrefixFrom(ip.Unmap(), bits).Masked().Overlaps(p) {
				return i.name
			}
		}
	}
	return ""
}

func netsOf(ifs []ifaceNets, extra []string) (local []netip.Addr, bridges []netip.Prefix) {
	for _, i := range ifs {
		bridge := bridgeInterface(i.name, extra)
		for _, ipn := range i.nets {
			ip, ok := netip.AddrFromSlice(ipn.IP)
			if !ok {
				continue
			}
			local = append(local, ip.Unmap())
			if bridge {
				bits, _ := ipn.Mask.Size()
				bridges = append(bridges, netip.PrefixFrom(ip.Unmap(), bits).Masked())
			}
		}
	}
	return local, bridges
}

func HostNets(extra ...string) (local []netip.Addr, bridges []netip.Prefix) {
	ifs, err := readIfaces()
	if err != nil {
		return nil, nil
	}
	return netsOf(ifs, extra)
}

type hostNetCache struct {
	load  func() ([]ifaceNets, error)
	watch func(changed, failed func()) error
	now   func() time.Time
	once  sync.Once
	mu    sync.Mutex
	ifs   []ifaceNets
	at    time.Time
	ok    bool
	ttl   time.Duration
}

var hostNets = &hostNetCache{load: readIfaces, watch: watchLinks, now: time.Now}

func CachedHostNets(extra ...string) (local []netip.Addr, bridges []netip.Prefix) {
	return hostNets.get(extra)
}

func (c *hostNetCache) get(extra []string) ([]netip.Addr, []netip.Prefix) {
	c.once.Do(func() {
		ttl := hostNetsWatchTTL
		if c.watch(c.invalidate, c.fallback) != nil {
			ttl = hostNetsTTL
		}
		c.mu.Lock()
		c.ttl = ttl
		c.mu.Unlock()
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := c.now(); !c.ok || now.Sub(c.at) >= c.ttl || now.Before(c.at) {
		if ifs, err := c.load(); err == nil {
			c.ifs, c.at, c.ok = ifs, now, true
		}
	}
	return netsOf(c.ifs, extra)
}

func (c *hostNetCache) invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ok = false
}

func (c *hostNetCache) fallback() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ok, c.ttl = false, hostNetsTTL
}

func watchLinks(changed, failed func()) error {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, unix.NETLINK_ROUTE)
	if err != nil {
		return err
	}
	groups := uint32(unix.RTMGRP_LINK | unix.RTMGRP_IPV4_IFADDR | unix.RTMGRP_IPV6_IFADDR)
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: groups}); err != nil {
		_ = unix.Close(fd)
		return err
	}
	f := os.NewFile(uintptr(fd), "rtnetlink")
	go func() {
		defer func() { _ = f.Close() }()
		buf := make([]byte, 64<<10)
		for {
			_, err := f.Read(buf)
			changed()
			if err != nil && !errors.Is(err, unix.ENOBUFS) {
				failed()
				return
			}
		}
	}()
	return nil
}
