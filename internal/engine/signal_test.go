package engine

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/moby/moby/client"
)

func TestSignalProcessKeepsTheContainerStarted(t *testing.T) {
	pids := []int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/containers/web/json") {
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		pid := pids[0]
		if len(pids) > 1 {
			pids = pids[1:]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Id": "web", "State": map[string]any{"Running": pid > 0, "Pid": pid}})
	}))
	t.Cleanup(srv.Close)
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.52"))
	if err != nil {
		t.Fatal(err)
	}
	rt := &engineRuntime{cli: cli}
	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill() })
	pid := child.Process.Pid
	for name, c := range map[string]struct {
		signal string
		pids   []int
	}{
		"stopped":   {"HUP", []int{0}},
		"restarted": {"HUP", []int{pid, pid + 1}},
		"unknown":   {"NOPE", []int{pid}},
	} {
		if pids = c.pids; SignalProcess(t.Context(), rt, "web", c.signal) == nil {
			t.Fatalf("%s: no error", name)
		}
	}
	pids = []int{pid}
	if err := SignalProcess(t.Context(), rt, "web", "USR1"); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	if st, _ := child.ProcessState.Sys().(syscall.WaitStatus); st.Signal() != syscall.SIGUSR1 {
		t.Fatalf("the process ended with %v, want SIGUSR1", child.ProcessState)
	}
}
