package compose

import (
	"context"
	"encoding/json"
	"errors"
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
	var stopped, started []string
	failStop := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(r.URL.Path, "/")
		id := parts[max(0, len(parts)-2)]
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			_ = json.NewEncoder(w).Encode(boxes)
		case strings.HasSuffix(r.URL.Path, "/volumes/held"):
			_ = json.NewEncoder(w).Encode(map[string]any{"Name": "held", "Options": map[string]string{"device": "/srv/app/data"}})
		case strings.HasSuffix(r.URL.Path, "/stop"):
			if id == failStop {
				http.Error(w, `{"message":"cannot stop"}`, http.StatusInternalServerError)
				return
			}
			stopped = append(stopped, id)
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/start") && id == "looping":
			http.Error(w, `{"message":"no such container"}`, http.StatusNotFound)
		case strings.HasSuffix(r.URL.Path, "/start"):
			started = append(started, id)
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
	paths := []string{"/srv/app/data/sub"}
	fine := func() error { return nil }
	found, err := StopWriters(t.Context(), io.Discard, rt, "app", paths)
	if err != nil || !found.Any() || !slices.Equal(stopped, []string{"parent", "looping", "device"}) {
		t.Fatalf("stopped %v: %v", stopped, err)
	}
	var out strings.Builder
	found.out = &out
	found.Restart(t.Context(), func() error { return errors.New("data is a symlink") })
	if len(started) != 0 || !strings.Contains(out.String(), "stay off: data is a symlink") {
		t.Fatalf("started %v over a replaced folder: %s", started, out.String())
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	found.Restart(gone, fine)
	if !slices.Equal(started, []string{"parent", "device"}) || strings.Contains(out.String(), "did not start") {
		t.Fatalf("started %v after a canceled job: %s", started, out.String())
	}

	stopped, started, failStop = nil, nil, "looping"
	found, err = StopWriters(t.Context(), io.Discard, rt, "app", paths)
	if err == nil || !slices.Equal(stopped, []string{"parent"}) {
		t.Fatalf("stopped %v: %v", stopped, err)
	}
	if found.Restart(t.Context(), fine); !slices.Equal(started, []string{"parent"}) {
		t.Fatalf("started %v after a failed stop", started)
	}

	stopped, started, failStop = nil, nil, ""
	if found, err = StopWriters(t.Context(), io.Discard, rt, "app", []string{"/srv/else"}); err != nil || found.Any() || len(stopped) != 0 {
		t.Fatalf("stopped %v: %v", stopped, err)
	}
	found.Restart(t.Context(), fine)
	if found, err = StopWriters(t.Context(), io.Discard, rt, "app", nil); err != nil || found.Any() {
		t.Fatalf("no paths: %v", err)
	}
	if found.Restart(t.Context(), fine); len(started) != 0 {
		t.Fatalf("started %v without a stop", started)
	}
}
