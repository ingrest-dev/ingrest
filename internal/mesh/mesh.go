package mesh

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	KindTailscale = "tailscale"
	KindNetBird   = "netbird"
	KindWireGuard = "wireguard"
)

var nameRe = regexp.MustCompile(`^(tailscale[0-9]{0,6}|wt[0-9]{1,6}|wg[0-9A-Za-z_.-]{0,13})$`)

func ValidName(name string) bool { return nameRe.MatchString(name) }

func KindOf(name string) string {
	switch {
	case strings.HasPrefix(name, "tailscale"):
		return KindTailscale
	case strings.HasPrefix(name, "wt"):
		return KindNetBird
	default:
		return KindWireGuard
	}
}

type MeshInterface struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind" enum:"tailscale,netbird,wireguard"`
	Up        bool     `json:"up"`
	Addresses []string `json:"addresses" doc:"Interface addresses without link-local ones"`
}

type MeshPeer struct {
	Kind      string     `json:"kind" enum:"tailscale,netbird"`
	Name      string     `json:"name"`
	DNSName   string     `json:"dns_name,omitempty"`
	Addresses []string   `json:"addresses"`
	Online    bool       `json:"online"`
	OS        string     `json:"os,omitempty"`
	LastSeen  *time.Time `json:"last_seen,omitempty"`
}

type MeshClient struct {
	Kind      string   `json:"kind" enum:"tailscale,netbird"`
	Version   string   `json:"version,omitempty"`
	State     string   `json:"state,omitempty" doc:"Backend state reported by the client, e.g. Running or Connected"`
	Name      string   `json:"name,omitempty" doc:"This host's name in the private network"`
	Addresses []string `json:"addresses,omitempty"`
	DNSSuffix string   `json:"dns_suffix,omitempty" doc:"MagicDNS domain of the tailnet when MagicDNS is on"`
	Error     string   `json:"error,omitempty"`
}

type Host interface {
	Interfaces() ([]MeshInterface, error)
	LookPath(name string) bool
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

type OSHost struct{}

func (OSHost) Interfaces() ([]MeshInterface, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []MeshInterface
	for _, ifc := range ifs {
		if !ValidName(ifc.Name) {
			continue
		}
		mi := MeshInterface{Name: ifc.Name, Kind: KindOf(ifc.Name), Up: ifc.Flags&net.FlagUp != 0, Addresses: []string{}}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			p, err := netip.ParsePrefix(a.String())
			if err != nil || p.Addr().IsLinkLocalUnicast() {
				continue
			}
			mi.Addresses = append(mi.Addresses, p.Addr().String())
		}
		out = append(out, mi)
	}
	return out, nil
}

func (OSHost) LookPath(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func (OSHost) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(ee.Stderr) > 0 {
		return out, errors.New(strings.TrimSpace(string(ee.Stderr)))
	}
	return out, err
}

type tailscaleNode struct {
	HostName     string
	DNSName      string
	TailscaleIPs []string
	Online       bool
	OS           string
	LastSeen     time.Time
}

type tailscaleStatus struct {
	Version      string
	BackendState string
	Self         *tailscaleNode
	Peer         map[string]tailscaleNode

	MagicDNSSuffix string
	CurrentTailnet *struct{ MagicDNSEnabled bool }
}

func parseTailscale(raw []byte) (MeshClient, []MeshPeer, error) {
	var st tailscaleStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return MeshClient{}, nil, err
	}
	c := MeshClient{Kind: KindTailscale, Version: strings.SplitN(st.Version, "-", 2)[0], State: st.BackendState}
	if st.CurrentTailnet != nil && st.CurrentTailnet.MagicDNSEnabled {
		c.DNSSuffix = strings.TrimSuffix(st.MagicDNSSuffix, ".")
	}
	if st.Self != nil {
		c.Name, c.Addresses = st.Self.HostName, st.Self.TailscaleIPs
	}
	peers := make([]MeshPeer, 0, len(st.Peer))
	for _, n := range st.Peer {
		p := MeshPeer{Kind: KindTailscale, Name: n.HostName, DNSName: strings.TrimSuffix(n.DNSName, "."), Addresses: n.TailscaleIPs, Online: n.Online, OS: n.OS}
		if p.Addresses == nil {
			p.Addresses = []string{}
		}
		if !n.LastSeen.IsZero() && n.LastSeen.Year() > 1 {
			t := n.LastSeen
			p.LastSeen = &t
		}
		peers = append(peers, p)
	}
	return c, peers, nil
}

type netbirdStatus struct {
	DaemonVersion string `json:"daemonVersion"`
	NetbirdIP     string `json:"netbirdIp"`
	FQDN          string `json:"fqdn"`
	Management    struct {
		Connected bool `json:"connected"`
	} `json:"management"`
	Peers struct {
		Details []struct {
			FQDN        string    `json:"fqdn"`
			NetbirdIP   string    `json:"netbirdIp"`
			Status      string    `json:"status"`
			StatusSince time.Time `json:"statusSince"`
		} `json:"details"`
	} `json:"peers"`
}

func parseNetBird(raw []byte) (MeshClient, []MeshPeer, error) {
	var st netbirdStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return MeshClient{}, nil, err
	}
	c := MeshClient{Kind: KindNetBird, Version: st.DaemonVersion, State: "Disconnected", Name: firstLabel(st.FQDN)}
	if st.Management.Connected {
		c.State = "Connected"
	}
	if ip, _, _ := strings.Cut(st.NetbirdIP, "/"); ip != "" {
		c.Addresses = []string{ip}
	}
	peers := make([]MeshPeer, 0, len(st.Peers.Details))
	for _, d := range st.Peers.Details {
		ip, _, _ := strings.Cut(d.NetbirdIP, "/")
		p := MeshPeer{Kind: KindNetBird, Name: firstLabel(d.FQDN), DNSName: d.FQDN, Addresses: []string{ip}, Online: strings.EqualFold(d.Status, "connected")}
		if !p.Online && !d.StatusSince.IsZero() {
			t := d.StatusSince
			p.LastSeen = &t
		}
		peers = append(peers, p)
	}
	return c, peers, nil
}

func firstLabel(fqdn string) string {
	name, _, _ := strings.Cut(strings.TrimSuffix(fqdn, "."), ".")
	return name
}

func clients(ctx context.Context, h Host) ([]MeshClient, []MeshPeer) {
	var cs []MeshClient
	var peers []MeshPeer
	probe := func(kind, bin string, args []string, parse func([]byte) (MeshClient, []MeshPeer, error)) {
		if !h.LookPath(bin) {
			return
		}
		raw, err := h.Run(ctx, bin, args...)
		if err != nil && len(raw) == 0 {
			cs = append(cs, MeshClient{Kind: kind, Error: err.Error()})
			return
		}
		c, ps, perr := parse(raw)
		if perr != nil {
			cs = append(cs, MeshClient{Kind: kind, Error: perr.Error()})
			return
		}
		cs = append(cs, c)
		peers = append(peers, ps...)
	}
	probe(KindTailscale, "tailscale", []string{"status", "--json"}, parseTailscale)
	probe(KindNetBird, "netbird", []string{"status", "--json"}, parseNetBird)
	slices.SortFunc(peers, func(a, b MeshPeer) int {
		if a.Online != b.Online {
			if a.Online {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return cs, peers
}
