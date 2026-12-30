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
	"time"

	"github.com/moby/moby/client"
)

func TestStopWriters(t *testing.T) {
	bind := func(source string, rw bool) map[string]any {
		return map[string]any{"Type": "bind", "Source": source, "RW": rw}
	}
	boxes := []map[string]any{
		{"Id": "parent", "Names": []string{"/parent"}, "State": "running", "Mounts": []any{bind("/srv/app/data", true)}},
		{"Id": "looping", "Names": []string{"/looping"}, "State": "restarting", "Mounts": []any{bind("/srv/app", true)}},
		{"Id": "same", "Names": []string{"/same"}, "State": "running", "Mounts": []any{bind("/srv/app/data/sub", true)}},
		{"Id": "reader", "Names": []string{"/reader"}, "State": "running", "Mounts": []any{bind("/srv/app/data", false)}},
		{"Id": "beside", "Names": []string{"/beside"}, "State": "running", "Mounts": []any{bind("/srv/app/dat", true)}},
		{"Id": "exited", "Names": []string{"/exited"}, "State": "exited", "Mounts": []any{bind("/srv/app/data", true)}},
		{"Id": "device", "Names": []string{"/device"}, "State": "running", "Mounts": []any{map[string]any{"Type": "volume", "Name": "held", "Driver": "local", "Source": "/var/lib/docker/volumes/held/_data", "RW": true}}},
	}
	var stopped, started []string
	failStop, missing, needs := "", "", map[string]string{}
	var onStop func()
	broken, polls, exited := false, 0, make(chan struct{})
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
				if onStop != nil {
					onStop()
				}
				http.Error(w, `{"message":"cannot stop"}`, http.StatusInternalServerError)
				return
			}
			stopped = append(stopped, id)
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/"+id+"/json"):
			if polls++; polls == 1 || broken {
				http.Error(w, `{"message":"try again"}`, http.StatusInternalServerError)
				return
			}
			running := true
			select {
			case <-exited:
				running = false
				started = append(started, "saw the end of "+id)
			default:
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": id, "State": map[string]any{"Running": running}})
		case strings.HasSuffix(r.URL.Path, "/start") && id == missing:
			http.Error(w, `{"message":"no such container"}`, http.StatusNotFound)
		case strings.HasSuffix(r.URL.Path, "/start") && needs[id] != "" && !slices.Contains(started, needs[id]):
			http.Error(w, `{"message":"cannot join network of a non running container"}`, http.StatusConflict)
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
	stop := func(ctx context.Context, fails bool, want ...string) (*Stopped, *strings.Builder) {
		t.Helper()
		stopped, started = nil, nil
		out := &strings.Builder{}
		w, err := StopWriters(ctx, out, rt, "app", []string{"/srv/app/data/sub"})
		if (err != nil) != fails || !slices.Equal(stopped, want) {
			t.Fatalf("stopped %v, want %v: %v", stopped, want, err)
		}
		return w, out
	}
	expect := func(step string, out *strings.Builder, warns string, want ...string) {
		t.Helper()
		if !slices.Equal(started, want) || strings.Contains(out.String(), "warning") != (warns != "") || !strings.Contains(out.String(), warns) {
			t.Fatalf("%s: started %v, want %v: %s", step, started, want, out)
		}
	}
	fine := func([]string) error { return nil }
	all := []string{"parent", "looping", "device"}

	w, out := stop(t.Context(), false, all...)
	missing = "looping"
	w.Restart(t.Context(), fine)
	expect("one is gone", out, "", "device", "parent")
	missing = ""

	w, out = stop(t.Context(), false, all...)
	w.Restart(t.Context(), func(paths []string) error {
		if slices.Equal(paths, []string{"/srv/app"}) {
			return errors.New("/srv/app/x is a symlink")
		}
		return nil
	})
	expect("own folder replaced", out, "looping stays off: /srv/app/x is a symlink", "device", "parent")

	w, out = stop(t.Context(), false, all...)
	needs = map[string]string{"device": "looping", "looping": "parent"}
	w.Restart(t.Context(), fine)
	expect("containers that need each other", out, "", "parent", "looping", "device")
	needs = map[string]string{"device": "nobody"}
	w, out = stop(t.Context(), false, all...)
	w.Restart(t.Context(), fine)
	expect("one cannot start", out, "device did not start again", "looping", "parent")
	needs = nil

	failStop = "looping"
	w, out = stop(t.Context(), true, "parent")
	w.Restart(t.Context(), fine)
	expect("failed stop", out, "", "looping", "parent")

	ctx, cancel := context.WithCancel(t.Context())
	onStop = func() {
		cancel()
		time.AfterFunc(20*time.Millisecond, func() { close(exited) })
	}
	w, out = stop(ctx, true, "parent")
	w.Restart(ctx, fine)
	expect("canceled while stopping", out, "", "parent", "saw the end of looping", "looping")

	exited = make(chan struct{})
	ctx, cancel = context.WithCancel(t.Context())
	onStop = cancel
	w, out = stop(ctx, true, "parent")
	w.shutdown = 300 * time.Millisecond
	w.Restart(ctx, fine)
	expect("still stopping", out, "looping did not stop in time and is not started again", "parent")

	broken = true
	ctx, cancel = context.WithCancel(t.Context())
	onStop = cancel
	w, out = stop(ctx, true, "parent")
	w.silence = 300 * time.Millisecond
	began := time.Now()
	w.Restart(t.Context(), fine)
	expect("Docker does not answer", out, "looping did not stop in time and is not started again", "parent")
	if took := time.Since(began); took > 10*time.Second {
		t.Fatalf("waited %s for a silent Docker", took)
	}

	for _, paths := range [][]string{nil, {"/srv/else"}} {
		stopped, started = nil, nil
		w, err := StopWriters(t.Context(), io.Discard, rt, "app", paths)
		if err != nil || w.Any() || len(stopped) != 0 {
			t.Fatalf("%v: stopped %v: %v", paths, stopped, err)
		}
		if w.Restart(t.Context(), fine); len(started) != 0 {
			t.Fatalf("%v: started %v without a stop", paths, started)
		}
	}
}
