package engine

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/moby/moby/client"
)

func TestSignalProcess(t *testing.T) {
	const uid = 1234
	id, other := strings.Repeat("ab", 32), strings.Repeat("cd", 32)
	var state map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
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
		rt        Runtime
		id, group string
		uids      string
		state     string
		runtime   string
		direct    bool
		unknown   bool
	}{
		"own container":                {rt: root, id: id, group: fmt.Sprintf(system, id), uids: "0 0 0 0", direct: true},
		"stopped":                      {rt: root, id: id, group: fmt.Sprintf(system, id), uids: "0 0 0 0", state: "exited"},
		"paused":                       {rt: root, id: id, group: fmt.Sprintf(system, id), uids: "0 0 0 0", state: "paused", direct: true},
		"restarting":                   {rt: root, id: id, group: fmt.Sprintf(system, id), uids: "0 0 0 0", state: "restarting"},
		"another container":            {rt: root, id: id, group: fmt.Sprintf(system, other), uids: "0 0 0 0", unknown: true},
		"no container id":              {rt: root, group: fmt.Sprintf(system, id), uids: "0 0 0 0", unknown: true},
		"another runc":                 {rt: root, id: id, group: fmt.Sprintf(system, id), uids: "0 0 0 0", runtime: "sysbox-runc", direct: true},
		"runs in gVisor":               {rt: root, id: id, group: fmt.Sprintf(system, id), uids: "0 0 0 0", runtime: "runsc", unknown: true},
		"runs in a virtual machine":    {rt: root, id: id, group: fmt.Sprintf(system, id), uids: "0 0 0 0", runtime: "runcvm", unknown: true},
		"rootless":                     {rt: bob, id: id, group: fmt.Sprintf(users, id), uids: "101000 101000 101000 101000", direct: true},
		"rootless names a system one":  {rt: bob, id: id, group: fmt.Sprintf(system, id), uids: "101000 101000 101000 101000", unknown: true},
		"rootless names a root one":    {rt: bob, id: id, group: fmt.Sprintf(users, id), uids: "1234 0 0 0", unknown: true},
		"rootless names another user":  {rt: bob, id: id, group: strings.ReplaceAll(fmt.Sprintf(users, id), "1234", "12345"), uids: "12345 12345 12345 12345", unknown: true},
		"rootless without own cgroups": {rt: bob, id: id, group: "0::/user.slice/user-1234.slice/user@1234.service/docker.service\n", uids: "1234 1234 1234 1234", unknown: true},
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
			shown := pid
			if c.state == "exited" || c.state == "restarting" {
				shown = 0
			}
			state = map[string]any{"Id": c.id, "HostConfig": map[string]any{"Runtime": cmp.Or(c.runtime, "runc")}, "State": map[string]any{"Running": c.state != "exited", "Paused": c.state == "paused", "Restarting": c.state == "restarting", "Pid": shown}}
			if err := SignalProcess(t.Context(), c.rt, "web", "NOPE"); err == nil {
				t.Fatal("an unknown signal went through")
			}
			err := SignalProcess(t.Context(), c.rt, "web", "USR1")
			if errors.Is(err, ErrUnknownProcess) != c.unknown || (err != nil) != (c.unknown || c.state == "exited") {
				t.Fatalf("signal: %v", err)
			}
			end := syscall.SIGUSR1
			if !c.direct {
				end = syscall.SIGKILL
				_ = child.Process.Kill()
			}
			_ = child.Wait()
			if st, _ := child.ProcessState.Sys().(syscall.WaitStatus); st.Signal() != end {
				t.Fatalf("the process ended with %v, want %v", child.ProcessState, end)
			}
		})
	}
}
