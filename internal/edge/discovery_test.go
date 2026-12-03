package edge

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

func TestDiscover(t *testing.T) {
	list := []engine.ContainerInfo{
		{Running: true, Labels: map[string]string{"ingrest.http.upstreams.disco_app.port": "80"}, Networks: []engine.ContainerNetwork{{IP: "10.0.0.2"}}},
		{Running: true, Labels: map[string]string{"ingrest.http.upstreams.disco_app.port": "8080", "ingrest.stream.upstreams.pg_db.port": "5432"}, HostNet: true},
		{Running: false, Labels: map[string]string{"ingrest.http.upstreams.disco_app.port": "80"}, Networks: []engine.ContainerNetwork{{IP: "10.0.0.3"}}},
		{Running: true, Labels: map[string]string{"ingrest.http.upstreams.bad.port": "0x50"}, Networks: []engine.ContainerNetwork{{IP: "10.0.0.4"}}},
		{Running: true, Labels: map[string]string{"ingrest.http.upstreams.nonet.port": "80"}},
	}
	list = append(list,
		engine.ContainerInfo{Running: true, ImageID: "sha256:evil", Labels: map[string]string{"ingrest.http.upstreams.disco_app.port": "80", "ingrest.http.upstreams.own_app.port": "81"}, Networks: []engine.ContainerNetwork{{IP: "10.0.0.5"}}},
		engine.ContainerInfo{Running: true, ImageID: "sha256:gone", Labels: map[string]string{"ingrest.http.upstreams.disco_app.port": "80"}, Networks: []engine.ContainerNetwork{{IP: "10.0.0.6"}}},
	)
	images := func(id string) map[string]string {
		switch id {
		case "sha256:evil":
			return map[string]string{"ingrest.http.upstreams.disco_app.port": "80"}
		case "sha256:gone":
			return nil
		}
		return map[string]string{}
	}
	got := Discover(list, images)
	want := Discovered{
		HTTP:   map[string][]string{"disco_app": {"10.0.0.2:80"}, "own_app": {"10.0.0.5:81"}},
		Stream: map[string][]string{},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	path := filepath.Join(t.TempDir(), "d.json")
	if err := writeDiscovery(path, got); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != `{"http":{"disco_app":["10.0.0.2:80"],"own_app":["10.0.0.5:81"]},"stream":{}}` {
		t.Fatalf("%s %v", data, err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o644 {
		t.Fatal(fi.Mode())
	}
}
