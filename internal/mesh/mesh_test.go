package mesh

import (
	"context"
	"errors"
	"slices"
	"testing"
)

const tailscaleJSON = `{"Version":"1.102.4-t3caf7d9e7-g084ee3b64","BackendState":"Running",
"Self":{"HostName":"vm230","DNSName":"vm230.mesh.test.","TailscaleIPs":["100.64.0.2","fd7a:115c:a1e0::2"],"Online":true,"OS":"linux"},
"Peer":{"k1":{"HostName":"vm232","DNSName":"vm232.mesh.test.","TailscaleIPs":["100.64.0.1"],"Online":true,"OS":"linux","LastSeen":"0001-01-01T00:00:00Z"},
"k2":{"HostName":"laptop","DNSName":"laptop.mesh.test.","TailscaleIPs":["100.64.0.3"],"Online":false,"OS":"macOS","LastSeen":"2026-10-20T10:00:00Z"}}}`

const netbirdJSON = `{"daemonVersion":"0.59.1","netbirdIp":"100.92.0.5/16","fqdn":"srv.netbird.cloud","management":{"connected":true},
"peers":{"details":[{"fqdn":"db.netbird.cloud","netbirdIp":"100.92.0.7","status":"Connected","statusSince":"2026-10-20T10:00:00Z"},
{"fqdn":"old.netbird.cloud","netbirdIp":"100.92.0.9","status":"Idle","statusSince":"2026-10-19T10:00:00Z"}]}}`

type fakeHost struct {
	ifs  []MeshInterface
	bins map[string]string
}

func (h *fakeHost) Interfaces() ([]MeshInterface, error) { return h.ifs, nil }

func (h *fakeHost) LookPath(name string) bool { _, ok := h.bins[name]; return ok }

func (h *fakeHost) Run(_ context.Context, name string, _ ...string) ([]byte, error) {
	out, ok := h.bins[name]
	if !ok {
		return nil, errors.New("missing")
	}
	return []byte(out), nil
}

func TestNames(t *testing.T) {
	for name, want := range map[string]string{"tailscale0": KindTailscale, "wt0": KindNetBird, "wg-home": KindWireGuard} {
		if !ValidName(name) || KindOf(name) != want {
			t.Fatal(name)
		}
	}
	for _, name := range []string{"eth0", "wt", "docker0", "wg0;rm"} {
		if ValidName(name) {
			t.Fatal(name)
		}
	}
}

func TestClients(t *testing.T) {
	h := &fakeHost{bins: map[string]string{"tailscale": tailscaleJSON, "netbird": netbirdJSON}}
	cs, peers := clients(t.Context(), h)
	if len(cs) != 2 || cs[0].Version != "1.102.4" || cs[0].State != "Running" || cs[0].Name != "vm230" || cs[1].State != "Connected" || cs[1].Addresses[0] != "100.92.0.5" {
		t.Fatalf("%+v", cs)
	}
	names := make([]string, len(peers))
	for i, p := range peers {
		names[i] = p.Name
	}
	if !slices.Equal(names, []string{"db", "vm232", "laptop", "old"}) {
		t.Fatal(names)
	}
	if peers[1].DNSName != "vm232.mesh.test" || peers[1].LastSeen != nil || peers[2].LastSeen == nil || peers[2].Online {
		t.Fatalf("%+v %+v", peers[1], peers[2])
	}
	h.bins = map[string]string{"tailscale": "not json"}
	cs, peers = clients(t.Context(), h)
	if len(cs) != 1 || cs[0].Error == "" || len(peers) != 0 {
		t.Fatalf("%+v", cs)
	}
}

func TestTickReconcilesAndReportsAddresses(t *testing.T) {
	h := &fakeHost{ifs: []MeshInterface{{Name: "tailscale0", Kind: KindTailscale, Up: true, Addresses: []string{"100.64.0.2"}}}}
	var changes []string
	var addrChanges [][]string
	reconciled := 0
	s := NewService(Deps{
		Host:      h,
		OnChange:  func(op string) { changes = append(changes, op) },
		OnAddrs:   func(_ context.Context, c []string) { addrChanges = append(addrChanges, c) },
		Reconcile: func() { reconciled++ },
	})
	s.Init(t.Context())
	s.tick(t.Context())
	if reconciled != 1 || len(addrChanges) != 0 || len(changes) != 0 {
		t.Fatalf("quiet tick: reconciled %d, addresses %v, changes %v", reconciled, addrChanges, changes)
	}
	h.ifs[0].Addresses = []string{"100.64.0.9"}
	s.tick(t.Context())
	if reconciled != 2 || len(addrChanges) != 1 || addrChanges[0][0] != "tailscale0" || !slices.Equal(changes, []string{"meshAddresses"}) {
		t.Fatalf("address change: reconciled %d, addresses %v, changes %v", reconciled, addrChanges, changes)
	}
	h.ifs = nil
	s.tick(t.Context())
	if len(addrChanges) != 2 || addrChanges[1][0] != "tailscale0" {
		t.Fatalf("interface gone: %v", addrChanges)
	}
}

func TestTailnetSuffix(t *testing.T) {
	c, _, err := parseTailscale([]byte(`{"Version":"1.102.4","BackendState":"Running","MagicDNSSuffix":"tail.ts.net.","CurrentTailnet":{"MagicDNSEnabled":true}}`))
	if err != nil || c.DNSSuffix != "tail.ts.net" {
		t.Fatalf("%v %+v", err, c)
	}
	c, _, err = parseTailscale([]byte(`{"BackendState":"Running","MagicDNSSuffix":"tail.ts.net","CurrentTailnet":{"MagicDNSEnabled":false}}`))
	if err != nil || c.DNSSuffix != "" {
		t.Fatalf("%v %+v", err, c)
	}
}
