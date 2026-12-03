package systemd

import (
	"reflect"
	"testing"
)

func TestParseUnits(t *testing.T) {
	raw := []byte("docker.service       loaded failed failed Docker Application Container Engine\n● srv-data.mount loaded failed failed /srv/data\n\nx.timer loaded failed failed\n")
	want := []Unit{{"docker.service", "Docker Application Container Engine"}, {"srv-data.mount", "/srv/data"}, {"x.timer", ""}}
	if got := ParseUnits(raw); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v", got)
	}
	if got := ParseUnits(nil); len(got) != 0 {
		t.Fatalf("empty output: %#v", got)
	}
}
