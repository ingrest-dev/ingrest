package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestParseDaemonArgs(t *testing.T) {
	d := ParseDaemonArgs([]string{"-H", "fd://", "--host=tcp://0.0.0.0:2375", "-Hunix:///a.sock", "-H=unix:///b.sock", "--host", "unix:///c.sock", "--containerd=/run/c.sock", "--config-file", "/opt/d.json"})
	if want := []string{"fd://", "tcp://0.0.0.0:2375", "unix:///a.sock", "unix:///b.sock", "unix:///c.sock"}; !slices.Equal(d.Hosts, want) || d.ConfigFile != "/opt/d.json" {
		t.Fatalf("%+v", d)
	}
	if d := ParseDaemonArgs([]string{"--config-file=/x.json"}); d.ConfigFile != "/x.json" {
		t.Fatalf("%+v", d)
	}
}

func TestDaemonSocket(t *testing.T) {
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "daemon.json")
	if err := os.WriteFile(file, []byte(`{"hosts":["tcp://127.0.0.1:2375","unix:///srv/from-config.sock"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		d    Daemon
		want string
	}{
		{Daemon{Hosts: []string{"unix:///run/dk.sock"}}, "/run/dk.sock"},
		{Daemon{Hosts: []string{"unix:///var/run/docker.sock"}}, ""},
		{Daemon{Hosts: []string{"unix:///run/user/1000/docker.sock"}}, ""},
		{Daemon{Hosts: []string{"tcp://127.0.0.1:2375"}}, ""},
		{Daemon{ConfigFile: file}, "/srv/from-config.sock"},
	} {
		if got, _ := daemonSocket(ctx, c.d); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.d, got, c.want)
		}
	}
}

func TestDetectPriority(t *testing.T) {
	ctx := t.Context()
	if l := Detect(ctx, nil, "/run/manual.sock"); l.Source != SourceManual || l.Sockets[0] != "/run/manual.sock" {
		t.Fatalf("%+v", l)
	}
	if l := Detect(ctx, []string{"/run/cfg.sock"}, "/run/manual.sock"); l.Source != SourceConfig || l.Sockets[0] != "/run/cfg.sock" {
		t.Fatalf("%+v", l)
	}
}

func TestDiscoveryFollowsSocket(t *testing.T) {
	cur := Layout{Source: SourceDetected, Sockets: []string{"/run/a.sock"}, PID: 10}
	changes := make(chan struct{}, 4)
	d := NewDiscovery(nil)
	d.SetResolver(func(context.Context) Layout { return cur }, func() { changes <- struct{}{} })
	if d.Layout(t.Context()).Sockets[0] != "/run/a.sock" {
		t.Fatal("first layout")
	}
	cur = Layout{Source: SourceDefault, Sockets: DefaultSockets}
	d.Refresh()
	if l := d.Layout(t.Context()); l.Sockets[0] != "/run/a.sock" || l.Source != SourceDetected {
		t.Fatalf("stopped daemon must keep its socket: %+v", l)
	}
	cur = Layout{Source: SourceDetected, Sockets: []string{"/run/b.sock"}, PID: 11}
	d.Refresh()
	if d.Layout(t.Context()).Sockets[0] != "/run/b.sock" {
		t.Fatal("moved socket")
	}
	<-changes
	if !IsSocket("/run/b.sock") {
		t.Fatal("active socket must count as the Docker socket")
	}
}
