package firewall

import "net/netip"

type Listener struct {
	Addr netip.Addr
	Port int
	IPv4 bool
	IPv6 bool
}

func TCPListeners() ([]Listener, error) {
	socks, err := listeners("/proc")
	if err != nil {
		return nil, err
	}
	diag, _ := diagSockets()
	v6default := bindV6Only("/proc")
	var out []Listener
	for _, sk := range socks {
		if sk.proto != "tcp" {
			continue
		}
		l := Listener{Addr: sk.addr, Port: sk.port}
		if sk.addr.Is4() {
			l.IPv4 = true
		} else {
			l.IPv6 = true
			d := diag[sk.inode]
			only := d.v6only
			if !d.known {
				only = v6default
			}
			l.IPv4 = sk.addr.IsUnspecified() && !only
		}
		out = append(out, l)
	}
	return out, nil
}
