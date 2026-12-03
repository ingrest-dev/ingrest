package sites

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func TestDynamic(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1:80": false, "[::1]:80": false, "localhost:80": false, "unix:/run/x.sock": false, "app.ts.net:80": true, "backend:80": true} {
		if Dynamic(addr) != want {
			t.Fatal(addr)
		}
	}
	r := Renderer{Paths: testPaths("/x")}
	site := proxySite("app", "example.com")
	site.Spec.Upstreams[0].Servers = append(site.Spec.Upstreams[0].Servers, Server{Address: "node.example.ts.net:3000"})
	conf := string(r.Bundle([]Site{site}).Files["http.d/app.conf"])
	if !strings.Contains(conf, "server 127.0.0.1:8080;") || !strings.Contains(conf, "server node.example.ts.net:3000 resolve;") {
		t.Fatal(conf)
	}
}

func TestValidateContainerName(t *testing.T) {
	v := validator{upstreamsDir: "/x/run/upstreams", containers: containerNames([]engine.ContainerInfo{
		{Name: "proj-app-1", Labels: map[string]string{"com.docker.compose.service": "app"}, Networks: []engine.ContainerNetwork{{Name: "proj_default", Aliases: []string{"web"}}}},
		{Name: "hostnet", HostNet: true},
	})}
	for _, host := range []string{"app", "proj-app-1", "WEB"} {
		s := proxySite("site", "example.com")
		s.Spec.Upstreams[0].Servers[0].Address = host + ":3000"
		var fe *fielderr.Error
		if err := v.site(&s); !errors.As(err, &fe) || fe.Field != "spec.upstreams[0].servers[0].address" {
			t.Fatalf("%s: %v", host, err)
		}
	}
	s := proxySite("site", "example.com")
	s.Spec.Upstreams[0].Servers[0].Address = "hostnet:3000"
	if err := v.site(&s); err != nil {
		t.Fatal(err)
	}
}

func TestCheckUpstreams(t *testing.T) {
	c := &checker{
		upstreams: "/run",
		resolvers: []string{"127.0.0.53"},
		names:     map[string]bool{"app": true},
		local:     []netip.Addr{netip.MustParseAddr("192.168.1.10")},
		lookup: func(_ context.Context, _, host string) ([]netip.Addr, error) {
			switch host {
			case "db.example.com":
				return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
			}
			return nil, errors.New("no such host")
		},
		dial: func(_ context.Context, network, addr string) error {
			if addr == "127.0.0.1:8080" || addr == "10.0.0.5:5432" || addr == "172.18.0.2:3000" || (network == "unix" && addr == "/run/ok.sock") {
				return nil
			}
			return errors.New("connection refused")
		},
	}
	list := []engine.ContainerInfo{
		{Name: "web-1", Runtime: engine.Docker, Running: true, Labels: map[string]string{"ingrest.http.upstreams.site_disc.port": "3000"}, Networks: []engine.ContainerNetwork{{Name: "n", IP: "172.18.0.2"}}},
		{Name: "web-2", Running: false, Labels: map[string]string{"ingrest.http.upstreams.site_disc.port": "3000"}},
	}
	in := UpstreamCheckIn{Site: "site", Upstreams: []Upstream{
		{Name: "a", Servers: []Server{{Address: "127.0.0.1:8080"}, {Address: "127.0.0.1:9"}, {Address: "db.example.com:5432"}, {Address: "app:3000"}, {Address: "node.tail1.ts.net:80"}, {Address: "100.101.102.103:80"}, {Address: "unix:/run/ok.sock"}}},
		{Name: "disc", Discovery: true},
		{Name: "empty", Discovery: true},
		{Name: "other", Discovery: true},
	}}
	got := c.run(t.Context(), in, list)
	type want struct{ status, hint string }
	exp := []want{{"ok", ""}, {"failed", ""}, {"ok", ""}, {"failed", HintContainerName}, {"failed", HintMeshDNS}, {"failed", HintMeshNoInterface}, {"ok", ""}, {"ok", ""}, {"skipped", HintNoContainers}, {"skipped", HintNoContainers}}
	if len(got) != len(exp) {
		t.Fatalf("%+v", got)
	}
	for i, e := range exp {
		if got[i].Status != e.status || got[i].Hint != e.hint {
			t.Fatalf("%d: %+v", i, got[i])
		}
	}
	if !got[2].Dynamic || !slices.Equal(got[2].Resolved, []string{"10.0.0.5"}) || got[0].Dynamic {
		t.Fatalf("%+v", got[2])
	}
	if got[7].Container != "web-1" || got[7].Address != "172.18.0.2:3000" {
		t.Fatalf("%+v", got[7])
	}

	c.local = append(c.local, netip.MustParseAddr("100.64.0.7"))
	got = c.run(t.Context(), UpstreamCheckIn{Upstreams: []Upstream{{Name: "a", Servers: []Server{{Address: "100.101.102.103:80"}}}}}, nil)
	if got[0].Hint != HintMeshPeer || got[0].HintText == "" {
		t.Fatalf("%+v", got[0])
	}
	got = c.run(t.Context(), UpstreamCheckIn{Protocol: "udp", Upstreams: []Upstream{{Name: "a", Servers: []Server{{Address: "10.0.0.1:53"}}}}}, nil)
	if got[0].Status != "skipped" || got[0].Hint != HintUDP {
		t.Fatalf("%+v", got[0])
	}
	c.resolvers = nil
	got = c.run(t.Context(), UpstreamCheckIn{Upstreams: []Upstream{{Name: "a", Servers: []Server{{Address: "db.example.com:5432"}, {Address: "localhost:8080"}}}}}, nil)
	if got[0].Hint != HintNoResolver || got[1].Status != "ok" {
		t.Fatalf("%+v", got)
	}
}

func TestUpstreamContainers(t *testing.T) {
	s := &Service{containers: func(context.Context) ([]engine.ContainerInfo, error) {
		return []engine.ContainerInfo{
			{
				ID: "0123456789abcdef", Runtime: engine.Docker, Name: "web", Running: true, Labels: map[string]string{"ingrest.http.upstreams.site_app.port": "80", "other": "x"}, Networks: []engine.ContainerNetwork{{Name: "bridge"}},
				Ports: []engine.ContainerPort{{Private: 80, Public: 8081, IP: "0.0.0.0", Protocol: "tcp"}, {Private: 80, Public: 8081, IP: "::", Protocol: "tcp"}, {Private: 9000, Protocol: "tcp"}, {Private: 53, Public: 5353, IP: "10.0.0.1", Protocol: "udp"}},
			},
			{ID: "x", Name: "ingrest-edge"},
		}, nil
	}}
	got, err := s.UpstreamContainers(t.Context())
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	c := got[0]
	if c.ID != "0123456789ab" || c.Runtime != "docker" || c.Discoverable || !slices.Equal(c.Upstreams, []string{"site_app"}) || len(c.Ports) != 3 {
		t.Fatalf("%+v", c)
	}
	if c.Ports[0].Port != 53 || c.Ports[0].Address != "10.0.0.1:5353" || c.Ports[1].Address != "127.0.0.1:8081" || c.Ports[2].Address != "" {
		t.Fatalf("%+v", c.Ports)
	}
}

func TestPanelSitesAndSockets(t *testing.T) {
	for _, name := range []string{PanelSite, PublicSite} {
		if !IsPanelSite(name) || managed(Site{ID: "x", Name: name}) {
			t.Fatalf("%s is not treated as a panel site", name)
		}
	}
	if IsPanelSite("ingrest-panel-x") {
		t.Fatal("a user site name counts as a panel site")
	}
	for _, sock := range []string{PanelSocket, PublicSocket} {
		panel := Site{Name: PublicSite, Enabled: true, Spec: Spec{Upstreams: []Upstream{{Name: "p", Servers: []Server{{Address: "unix:/run/ingrest/upstreams/" + sock}}}}}}
		if NeedsEdgeProxy([]Site{panel}) {
			t.Fatalf("%s: a panel socket needs the edge proxy", sock)
		}
		v := validator{upstreamsDir: "/run/ingrest/upstreams"}
		if err := v.address("upstreams[0]", "unix:/run/ingrest/upstreams/"+sock); err == nil {
			t.Fatalf("%s accepted for a user site", sock)
		}
	}
}

func TestRawSocketNeedsEdgeProxy(t *testing.T) {
	cases := map[string]bool{
		"grpc_pass grpc://unix:/run/ingrest/upstreams/x.sock;":              true,
		"proxy_pass http://unix:/run/ingrest/upstreams/x.sock:/api;":        true,
		"proxy_pass \"http://unix:/run/ingrest/upstreams/x.sock\";":         true,
		"grpc_pass grpc://unix:/run/ingrest/upstreams/" + PanelSocket + ";": false,
		"proxy_pass http://unix:/run/app/gunicorn.socket:/;":                true,
		"proxy_pass http://127.0.0.1:9000;":                                 false,
		"":                                                                  false,
	}
	for text, want := range cases {
		for _, custom := range []bool{false, true} {
			site := Site{Name: "a", Enabled: true}
			if custom {
				site.Spec.Custom = text
			} else {
				site.Spec.Raw = text
			}
			if got := NeedsEdgeProxy([]Site{site}); got != want {
				t.Fatalf("%q custom=%v: %v, want %v", text, custom, got, want)
			}
		}
	}
}
