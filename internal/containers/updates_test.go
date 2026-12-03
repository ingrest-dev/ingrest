package containers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
)

func TestRegistryDigest(t *testing.T) {
	const digest = "sha256:" + "ab12000000000000000000000000000000000000000000000000000000000000"
	body := []byte(`{"schemaVersion":2}`)
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			if r.URL.Query().Get("scope") != "repository:org/app:pull" || r.URL.Query().Get("service") != "test" {
				http.Error(w, "bad scope", http.StatusBadRequest)
				return
			}
			if u, p, ok := r.BasicAuth(); !ok || u != "bot" || p != "pw" {
				http.Error(w, "no creds", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"token":"t0k"}`))
		case strings.HasPrefix(r.URL.Path, "/v2/org/app/manifests/"):
			if r.Header.Get("Authorization") != "Bearer t0k" {
				w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="test",scope="repository:org/app:pull"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if !strings.Contains(r.Header.Get("Accept"), "application/vnd.oci.image.index.v1+json") {
				http.Error(w, "accept", http.StatusBadRequest)
				return
			}
			switch strings.TrimPrefix(r.URL.Path, "/v2/org/app/manifests/") {
			case "1.0":
				w.Header().Set("Docker-Content-Digest", digest)
			case "nohead":
				if r.Method == http.MethodGet {
					_, _ = w.Write(body)
				}
			default:
				http.NotFound(w, r)
			}
		case strings.HasPrefix(r.URL.Path, "/v2/basic/app/manifests/"):
			if u, _, ok := r.BasicAuth(); !ok || u != "bot" {
				w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Docker-Content-Digest", digest)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "https://")
	creds := func(_ context.Context, h string) (*RegistryCred, error) {
		if h != host {
			t.Fatalf("credentials for %s", h)
		}
		return &RegistryCred{Host: h, Username: "bot", Password: "pw"}, nil
	}
	c := newRegistryClient(creds)
	c.http = srv.Client()
	for _, tc := range []struct {
		ref, want, err string
	}{
		{"org/app:1.0", digest, ""},
		{"org/app:nohead", func() string { s := sha256.Sum256(body); return "sha256:" + hex.EncodeToString(s[:]) }(), ""},
		{"org/app:missing", "", "not found"},
		{"basic/app:1.0", digest, ""},
	} {
		r, _, _ := parseTagged(host + "/" + tc.ref)
		got, err := c.Digest(t.Context(), r)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("%s: err %v", tc.ref, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("%s: %q %v", tc.ref, got, err)
		}
	}
	anon := newRegistryClient(nil)
	anon.http = srv.Client()
	r, _, _ := parseTagged(host + "/basic/app:1.0")
	if _, err := anon.Digest(t.Context(), r); err == nil || !strings.Contains(err.Error(), "requires credentials") {
		t.Fatalf("basic without creds: %v", err)
	}
}

func TestParseTagged(t *testing.T) {
	r, pinned, err := parseTagged("nginx")
	if err != nil || pinned || r.String() != "docker.io/library/nginx:latest" {
		t.Fatalf("%v %v %v", r, pinned, err)
	}
	if _, pinned, err := parseTagged("nginx@sha256:" + strings.Repeat("a", 64)); err != nil || !pinned {
		t.Fatalf("pinned %v %v", pinned, err)
	}
	if _, _, err := parseTagged("sha256:" + strings.Repeat("a", 64)); err == nil {
		t.Fatal("image id must not parse as a reference")
	}
}

func TestCloneOptions(t *testing.T) {
	port80, _ := network.ParsePort("80/tcp")
	port9, _ := network.ParsePort("9000/tcp")
	id := strings.Repeat("c", 64)
	ins := container.InspectResponse{
		ID:   id,
		Name: "/web",
		Config: &container.Config{
			Hostname: id[:12], Image: "nginx:1.29", Env: []string{"PATH=/usr/bin", "NGINX_VERSION=1.29.0", "TOKEN=x"},
			Cmd: []string{"nginx", "-g", "daemon off;"}, Labels: map[string]string{"maintainer": "nginx", "app": "web"},
			ExposedPorts: network.PortSet{port80: {}, port9: {}}, Volumes: map[string]struct{}{"/cache": {}},
		},
		HostConfig: &container.HostConfig{NetworkMode: "appnet", Binds: []string{"data:/data"}},
		Mounts: []container.MountPoint{
			{Type: mount.TypeVolume, Name: "data", Destination: "/data"},
			{Type: mount.TypeVolume, Name: strings.Repeat("f", 64), Destination: "/cache"},
		},
		NetworkSettings: &container.NetworkSettings{Networks: map[string]*network.EndpointSettings{"appnet": {Aliases: []string{"web", id[:12]}}}},
	}
	base := &container.Config{Env: []string{"PATH=/usr/bin", "NGINX_VERSION=1.29.0"}, Cmd: []string{"nginx", "-g", "daemon off;"}, Labels: map[string]string{"maintainer": "nginx"}, ExposedPorts: network.PortSet{port80: {}}, Volumes: map[string]struct{}{"/cache": {}}}
	o := cloneOptions(ins, base, "nginx:1.30")
	c := o.Config
	if o.Name != "web" || c.Image != "nginx:1.30" || c.Hostname != "" || c.Cmd != nil {
		t.Fatalf("config %+v", c)
	}
	if strings.Join(c.Env, ",") != "TOKEN=x" {
		t.Fatalf("env %v", c.Env)
	}
	if len(c.Labels) != 1 || c.Labels["app"] != "web" || len(c.ExposedPorts) != 1 || len(c.Volumes) != 0 {
		t.Fatalf("labels %v ports %v vols %v", c.Labels, c.ExposedPorts, c.Volumes)
	}
	if len(o.HostConfig.Mounts) != 1 || o.HostConfig.Mounts[0].Target != "/cache" || o.HostConfig.Mounts[0].Source != strings.Repeat("f", 64) {
		t.Fatalf("mounts %+v", o.HostConfig.Mounts)
	}
	ep := o.NetworkingConfig.EndpointsConfig["appnet"]
	if ep == nil || len(ep.Aliases) != 1 || ep.Aliases[0] != "web" {
		t.Fatalf("network %+v", o.NetworkingConfig)
	}
	if ins.Config.Image != "nginx:1.29" || len(ins.Config.Env) != 3 {
		t.Fatal("clone must not modify the inspected config")
	}
}

func TestCloneOptionsFillsAnonymousMountSource(t *testing.T) {
	name := strings.Repeat("e", 64)
	ins := container.InspectResponse{
		ID: strings.Repeat("c", 64), Name: "/app", Config: &container.Config{Image: "img:1"},
		HostConfig: &container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeVolume, Target: "/data"}}},
		Mounts:     []container.MountPoint{{Type: mount.TypeVolume, Name: name, Destination: "/data", RW: true}},
	}
	o := cloneOptions(ins, nil, "img:2")
	if len(o.HostConfig.Mounts) != 1 || o.HostConfig.Mounts[0].Source != name || o.HostConfig.Mounts[0].Target != "/data" {
		t.Fatalf("mounts %+v", o.HostConfig.Mounts)
	}
	if ins.HostConfig.Mounts[0].Source != "" {
		t.Fatal("clone must not modify the inspected config")
	}
}
