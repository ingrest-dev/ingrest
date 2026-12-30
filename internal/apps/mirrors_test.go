package apps

import "testing"

func TestMirrorConfig(t *testing.T) {
	for _, c := range []struct {
		name    string
		mirrors []string
		want    string
	}{
		{"none", nil, ""},
		{"https", []string{"https://mirror.example.com/"}, "[registry.\"docker.io\"]\n  mirrors = [\"mirror.example.com\"]\n"},
		{"http with a port", []string{"http://192.0.2.7:5000/", "https://mirror.example.com"}, "[registry.\"docker.io\"]\n  mirrors = [\"192.0.2.7:5000\", \"mirror.example.com\"]\n\n[registry.\"192.0.2.7:5000\"]\n  http = true\n"},
		{"IPv6", []string{"http://[2001:db8::1]:5000/"}, "[registry.\"docker.io\"]\n  mirrors = [\"[2001:db8::1]:5000\"]\n\n[registry.\"[2001:db8::1]:5000\"]\n  http = true\n"},
		{"the same host twice", []string{"http://m.example.com/", "https://m.example.com/", "http://m.example.com"}, "[registry.\"docker.io\"]\n  mirrors = [\"m.example.com\"]\n\n[registry.\"m.example.com\"]\n  http = true\n"},
		{"out of reach of a container", []string{"http://localhost:5000/", "http://127.0.0.1:5000/", "http://[::1]:5000/", "http://0.0.0.0:5000"}, ""},
		{"Docker Hub itself", []string{"https://docker.io/", "https://registry-1.docker.io/", "http://index.docker.io"}, ""},
		{"a path", []string{"https://harbor.example.com/proxy/"}, ""},
		{"not a URL", []string{"", "::", "mirror.example.com"}, ""},
	} {
		if got := mirrorConfig(c.mirrors); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestBuildkitSpecKeepsBuildersWithoutMirrors(t *testing.T) {
	s := &Service{deps: Deps{Data: "/data", AppsRoot: "/apps"}}
	plain := s.buildkitSpec("")
	if plain == s.buildkitSpec(mirrorConfig([]string{"https://m.example.com"})) {
		t.Fatal("a mirror does not change the spec")
	}
	if plain != s.buildkitSpec(mirrorConfig([]string{"http://localhost:5000"})) {
		t.Fatal("a mirror that builds cannot use changes the spec")
	}
}
