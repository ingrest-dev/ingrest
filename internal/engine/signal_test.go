package engine

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/moby/moby/client"
)

func TestSignalProcess(t *testing.T) {
	id := strings.Repeat("ab", 32)
	child := exec.CommandContext(t.Context(), "sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill() })
	pid := child.Process.Pid
	var state map[string]any
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			calls = append(calls, r.URL.Path+"?"+r.URL.RawQuery)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_ = json.NewEncoder(w).Encode(state)
	}))
	t.Cleanup(srv.Close)
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.52"))
	if err != nil {
		t.Fatal(err)
	}
	group := "0::/system.slice/docker-" + id + ".scope\n"
	real := cgroupOf
	t.Cleanup(func() { cgroupOf = real })
	cgroupOf = func(int) (string, error) { return group, nil }
	box := func(id string, pid int) map[string]any {
		return map[string]any{"Id": id, "State": map[string]any{"Running": pid > 0, "Pid": pid}}
	}
	rt := &engineRuntime{cli: cli}
	for name, c := range map[string]struct {
		signal, group string
		state         map[string]any
	}{
		"stopped":           {"HUP", group, box(id, 0)},
		"another process":   {"HUP", "0::/system.slice/ssh.service\n", box(id, pid)},
		"no container id":   {"HUP", group, box("", pid)},
		"unknown signal":    {"NOPE", group, box(id, pid)},
		"another container": {"HUP", strings.ReplaceAll(group, "ab", "cd"), box(id, pid)},
	} {
		group, state = c.group, c.state
		if err := SignalProcess(t.Context(), rt, "web", c.signal); err == nil {
			t.Fatalf("%s: no error", name)
		}
	}
	if err := child.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("a refused signal reached the process: %v", err)
	}

	state = box(id, pid)
	if err := SignalProcess(t.Context(), &engineRuntime{cli: cli, user: "bob"}, "web", "HUP"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"/v1.52/containers/web/kill?signal=HUP"}; !slices.Equal(calls, want) {
		t.Fatalf("rootless calls %v, want %v", calls, want)
	}

	group = "0::/system.slice/docker-" + id + ".scope\n"
	if err := SignalProcess(t.Context(), rt, "web", "USR1"); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	if st, _ := child.ProcessState.Sys().(syscall.WaitStatus); st.Signal() != syscall.SIGUSR1 || len(calls) != 1 {
		t.Fatalf("the process ended with %v after %v, want SIGUSR1", child.ProcessState, calls)
	}
}
