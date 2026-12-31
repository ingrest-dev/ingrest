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
	"sync"
	"sync/atomic"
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
	var mu sync.Mutex
	failStop, missing, needs := "", "", map[string]string{}
	var onStop func()
	type faulty func(w http.ResponseWriter, r *http.Request) bool
	var fault atomic.Pointer[faulty]
	polls, exited := 0, make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(r.URL.Path, "/")
		id := parts[max(0, len(parts)-2)]
		if f := fault.Load(); f != nil && (*f)(w, r) {
			return
		}
		mu.Lock()
		defer mu.Unlock()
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
			if polls++; polls == 1 {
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
		mu.Lock()
		defer mu.Unlock()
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
	w.limits.shutdown = 300 * time.Millisecond
	w.Restart(ctx, fine)
	expect("still stopping", out, "looping did not stop in time and is not started again", "parent")

	drop := func(w http.ResponseWriter) {
		if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = c.Close()
		}
	}
	onlyRestart := func(f func(w http.ResponseWriter, r *http.Request)) {
		on := faulty(func(w http.ResponseWriter, r *http.Request) bool {
			if !strings.HasSuffix(r.URL.Path, "/looping/json") && !strings.HasSuffix(r.URL.Path, "/start") && !strings.HasSuffix(r.URL.Path, "/_ping") {
				return false
			}
			f(w, r)
			return true
		})
		fault.Store(&on)
	}
	for name, f := range map[string]func(w http.ResponseWriter, r *http.Request){
		"Docker is down": func(w http.ResponseWriter, _ *http.Request) { drop(w) },
		"Docker hangs":   func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
	} {
		fault.Store(nil)
		ctx, cancel = context.WithCancel(t.Context())
		onStop = cancel
		w, out = stop(ctx, true, "parent")
		w.limits.docker, w.limits.inspect, w.limits.start = 300*time.Millisecond, 100*time.Millisecond, 100*time.Millisecond
		onlyRestart(f)
		began := time.Now()
		w.Restart(t.Context(), fine)
		expect(name, out, "looping did not stop in time and is not started again")
		if !strings.Contains(out.String(), "parent did not start again") {
			t.Fatalf("%s: nothing about parent: %s", name, out)
		}
		if took := time.Since(began); took > 10*time.Second {
			t.Fatalf("%s: waited %s", name, took)
		}
	}

	fault.Store(nil)
	ctx, cancel = context.WithCancel(t.Context())
	onStop = cancel
	w, out = stop(ctx, true, "parent")
	w.limits.docker, w.limits.inspect = 300*time.Millisecond, 100*time.Millisecond
	onlyRestart(func(rw http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/start") {
			mu.Lock()
			defer mu.Unlock()
			started = append(started, "parent")
			rw.WriteHeader(http.StatusNoContent)
			return
		}
		<-r.Context().Done()
	})
	w.Restart(t.Context(), fine)
	expect("one container hangs", out, "looping did not stop in time and is not started again", "parent")

	fault.Store(nil)
	failStop, onStop = "", nil
	w, out = stop(t.Context(), false, all...)
	w.limits.total, w.limits.docker, w.limits.start, w.limits.turn = 2*time.Second, 300*time.Millisecond, 200*time.Millisecond, 50*time.Millisecond
	slow := faulty(func(_ http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/device/start") {
			return false
		}
		<-r.Context().Done()
		return true
	})
	fault.Store(&slow)
	w.Restart(t.Context(), fine)
	expect("the first start hangs", out, "device did not start again", "looping", "parent")
	if strings.Contains(out.String(), "no answer from Docker") {
		t.Fatalf("a slow container is taken for a silent Docker: %s", out)
	}

	w, out = stop(t.Context(), false, all...)
	w.limits.docker = 300 * time.Millisecond
	var dropped atomic.Bool
	long := faulty(func(rw http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/start") {
			return false
		}
		if strings.HasSuffix(r.URL.Path, "/parent/start") {
			if dropped.CompareAndSwap(false, true) {
				drop(rw)
				return true
			}
			return false
		}
		time.Sleep(200 * time.Millisecond)
		return false
	})
	fault.Store(&long)
	w.Restart(t.Context(), fine)
	expect("a short outage after slow starts", out, "", "device", "looping", "parent")

	fault.Store(nil)
	w, out = stop(t.Context(), false, all...)
	var misses atomic.Int32
	onlyRestart(func(w http.ResponseWriter, _ *http.Request) {
		if misses.Add(1) == 3 {
			fault.Store(nil)
		}
		drop(w)
	})
	w.Restart(t.Context(), fine)
	expect("Docker comes back", out, "", "device", "looping", "parent")

	blind := faulty(func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/volumes/held") {
			return false
		}
		http.Error(w, `{"message":"try again"}`, http.StatusInternalServerError)
		return true
	})
	fault.Store(&blind)
	if w, _ = stop(t.Context(), true); w.Any() {
		t.Fatalf("a volume that cannot be read: something is stopped")
	}
	device := boxes[len(boxes)-1]["Mounts"].([]any)
	boxes[len(boxes)-1]["Mounts"] = append([]any{map[string]any{"Type": "volume", "Name": "held", "Driver": "local", "RW": true}}, bind("/srv/app/data", true))
	if w, _ = stop(t.Context(), true); w.Any() {
		t.Fatalf("a container that could not start again is stopped")
	}
	boxes[len(boxes)-1]["Mounts"] = []any{map[string]any{"Type": "volume", "Name": "held", "Driver": "nfs", "Source": "/mnt/nfs", "RW": true}}
	w, _ = stop(t.Context(), false, "parent", "looping")
	w.Restart(t.Context(), fine)
	boxes[len(boxes)-1]["Mounts"] = device
	fault.Store(nil)

	failStop, exited = "looping", make(chan struct{})
	ctx, cancel = context.WithCancel(t.Context())
	onStop = func() {
		cancel()
		close(exited)
	}
	w, out = stop(ctx, true, "parent")
	w.limits.shutdown = time.Second
	hung := faulty(func(_ http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/parent/start") {
			return false
		}
		<-r.Context().Done()
		return true
	})
	fault.Store(&hung)
	w.Restart(ctx, fine)
	expect("another start hangs while one stops", out, "parent did not start again", "saw the end of looping", "looping")
	fault.Store(nil)

	failStop, onStop, needs = "", nil, map[string]string{"looping": "parent"}
	w, out = stop(t.Context(), false, all...)
	w.limits.total, w.limits.turn = time.Second, 50*time.Millisecond
	hung = faulty(func(_ http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/device/start") {
			return false
		}
		<-r.Context().Done()
		return true
	})
	fault.Store(&hung)
	w.Restart(t.Context(), fine)
	expect("one hangs, two depend on each other", out, "device did not start again", "parent", "looping")
	fault.Store(nil)
	needs = nil
	failStop, onStop = "", nil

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
