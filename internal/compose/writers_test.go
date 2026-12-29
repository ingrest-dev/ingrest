package compose

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/moby/moby/client"
)

func TestStopWriters(t *testing.T) {
	bind := func(source string, rw bool) map[string]any {
		return map[string]any{"Type": "bind", "Source": source, "RW": rw}
	}
	boxes := []map[string]any{
		{"Id": "parent", "State": "running", "Mounts": []any{bind("/srv/app/data", true)}},
		{"Id": "looping", "State": "restarting", "Mounts": []any{bind("/srv/app", true)}},
		{"Id": "same", "State": "running", "Mounts": []any{bind("/srv/app/data/sub", true)}},
		{"Id": "reader", "State": "running", "Mounts": []any{bind("/srv/app/data", false)}},
		{"Id": "beside", "State": "running", "Mounts": []any{bind("/srv/app/dat", true)}},
		{"Id": "exited", "State": "exited", "Mounts": []any{bind("/srv/app/data", true)}},
		{"Id": "device", "State": "running", "Mounts": []any{map[string]any{"Type": "volume", "Name": "held", "Driver": "local", "Source": "/var/lib/docker/volumes/held/_data", "RW": true}}},
	}
	var stopped []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			_ = json.NewEncoder(w).Encode(boxes)
		case strings.HasSuffix(r.URL.Path, "/volumes/held"):
			_ = json.NewEncoder(w).Encode(map[string]any{"Name": "held", "Options": map[string]string{"device": "/srv/app/data"}})
		case strings.HasSuffix(r.URL.Path, "/stop"):
			parts := strings.Split(r.URL.Path, "/")
			stopped = append(stopped, parts[len(parts)-2])
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.52"))
	if err != nil {
		t.Fatal(err)
	}
	rt := apiRuntime{cli: cli}
	found, err := StopWriters(t.Context(), io.Discard, rt, "app", []string{"/srv/app/data/sub"})
	if err != nil || !found || !slices.Equal(stopped, []string{"parent", "looping", "device"}) {
		t.Fatalf("stopped %v: %v %v", stopped, found, err)
	}
	stopped = nil
	if found, err = StopWriters(t.Context(), io.Discard, rt, "app", []string{"/srv/else"}); err != nil || found || len(stopped) != 0 {
		t.Fatalf("stopped %v: %v %v", stopped, found, err)
	}
}
