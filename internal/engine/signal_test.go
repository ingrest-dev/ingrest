package engine

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/moby/moby/client"
)

func TestSignalProcess(t *testing.T) {
	const uid = 1234
	id, other := strings.Repeat("ab", 32), strings.Repeat("cd", 32)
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
	real := procDir
	t.Cleanup(func() { procDir = real })

	root := &engineRuntime{cli: cli, socket: "/run/docker.sock"}
	bob := &engineRuntime{cli: cli, user: "bob", socket: UserSocket(uid)}
	system := "0::/system.slice/docker-%s.scope\n"
	users := "0::/user.slice/user-1234.slice/user@1234.service/user.slice/docker-%s.scope\n"
	for name, c := range map[string]struct {
		rt            Runtime
		id, group     string
		uids          string
		still, paused bool
		direct        bool
	}{
		"own container":                {rt: root, id: id, group: fmt.Sprintf(system, id), uids: "0 0 0 0", direct: true},
		"stopped":                      {rt: root, id: id, group: fmt.Sprintf(system, id), uids: "0 0 0 0", still: true},
		"paused":                       {rt: root, id: id, group: fmt.Sprintf(system, id), uids: "0 0 0 0", paused: true},
		"another container":            {rt: root, id: id, group: fmt.Sprintf(system, other), uids: "0 0 0 0"},
		"no container id":              {rt: root, group: fmt.Sprintf(system, id), uids: "0 0 0 0"},
		"rootless":                     {rt: bob, id: id, group: fmt.Sprintf(users, id), uids: "101000 101000 101000 101000", direct: true},
		"rootless names a system one":  {rt: bob, id: id, group: fmt.Sprintf(system, id), uids: "101000 101000 101000 101000"},
		"rootless names a root one":    {rt: bob, id: id, group: fmt.Sprintf(users, id), uids: "1234 0 0 0"},
		"rootless names another user":  {rt: bob, id: id, group: strings.ReplaceAll(fmt.Sprintf(users, id), "1234", "12345"), uids: "12345 12345 12345 12345"},
		"rootless without own cgroups": {rt: bob, id: id, group: "0::/user.slice/user-1234.slice/user@1234.service/docker.service\n", uids: "1234 1234 1234 1234"},
	} {
		t.Run(name, func(t *testing.T) {
			child := exec.CommandContext(t.Context(), "sleep", "60")
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			pid := child.Process.Pid
			procDir = t.TempDir()
			dir := filepath.Join(procDir, fmt.Sprint(pid))
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			for file, text := range map[string]string{"cgroup": c.group, "status": "Name:\tsleep\nUid:\t" + c.uids + "\nGid:\t0 0 0 0\n"} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			state = map[string]any{"Id": c.id, "State": map[string]any{"Running": !c.still, "Paused": c.paused, "Pid": pid}}
			calls = nil
			if err := SignalProcess(t.Context(), c.rt, "web", "NOPE"); err == nil {
				t.Fatal("an unknown signal went through")
			}
			if err := SignalProcess(t.Context(), c.rt, "web", "USR1"); err != nil {
				t.Fatal(err)
			}
			want, end := []string{"/v1.52/containers/web/kill?signal=USR1"}, syscall.SIGKILL
			if c.direct {
				want, end = nil, syscall.SIGUSR1
			} else {
				_ = child.Process.Kill()
			}
			_ = child.Wait()
			if st, _ := child.ProcessState.Sys().(syscall.WaitStatus); st.Signal() != end || !slices.Equal(calls, want) {
				t.Fatalf("the process ended with %v, Docker got %v; want %v and %v", child.ProcessState, calls, end, want)
			}
		})
	}
}
