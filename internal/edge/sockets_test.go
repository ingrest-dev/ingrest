package edge

import (
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func socketIn(t *testing.T, dir, name string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, name)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGrantSocketsOpensGroupAccessOnly(t *testing.T) {
	dir, err := os.MkdirTemp("", "ing")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := socketIn(t, dir, "xhttp.sock", 0o700)
	plain := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(plain, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := grantSockets(dir, os.Getgid()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o760 {
		t.Fatalf("socket mode %o", got)
	}
	if st := info.Sys().(*syscall.Stat_t); int(st.Gid) != os.Getgid() {
		t.Fatalf("socket group %d", st.Gid)
	}
	if info, _ := os.Stat(plain); info.Mode().Perm() != 0o600 {
		t.Fatalf("regular file changed: %o", info.Mode().Perm())
	}
}

func TestWorkerCanConnect(t *testing.T) {
	dir, err := os.MkdirTemp("", "ing")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := socketIn(t, dir, "x.sock", 0o700)
	stranger := WorkerInfo{UID: 60000, GID: 60000}
	if WorkerCanConnect(sock, stranger) == nil {
		t.Fatal("a stranger connects to a 0700 socket")
	}
	if err := WorkerCanConnect(sock, WorkerInfo{UID: os.Getuid(), GID: os.Getgid()}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sock, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := WorkerCanConnect(sock, WorkerInfo{UID: 60000, GID: os.Getgid()}); err != nil {
		t.Fatal(err)
	}
	if err := WorkerCanConnect(filepath.Join(dir, "gone.sock"), stranger); err != nil {
		t.Fatal(err)
	}
}

func TestSocketIssuesWarnOutsideUpstreams(t *testing.T) {
	const dir = "/run/ingrest/upstreams"
	text := `upstream a { server unix:/run/ingrest/upstreams/a.sock; server unix:/opt/b.sock; }
server {
	location /x { grpc_pass unix:/opt/xhttp.sock; }
	location /y { proxy_pass http://unix:/tmp/app.sock:/; }
	location /z { proxy_pass http://127.0.0.1:8080; }
	location /v { proxy_pass http://unix:/tmp/$name.sock:/; }
}`
	got := SocketIssues(text, dir)
	if len(got) != 3 {
		t.Fatalf("issues: %+v", got)
	}
	for _, i := range got {
		if i.Severity != "warning" {
			t.Fatalf("severity: %+v", i)
		}
	}
	if got[1].Directive != "grpc_pass" || got[1].Line != 3 {
		t.Fatalf("second issue: %+v", got[1])
	}
}
