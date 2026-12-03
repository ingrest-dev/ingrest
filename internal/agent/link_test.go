package agent

import (
	"errors"
	"net"
	"net/http"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

type scriptListener struct {
	conns chan net.Conn
	err   error
}

func (l *scriptListener) Accept() (net.Conn, error) {
	if c, ok := <-l.conns; ok {
		return c, nil
	}
	return nil, l.err
}

func (l *scriptListener) Close() error   { return nil }
func (l *scriptListener) Addr() net.Addr { return &net.TCPAddr{} }

func TestDeadTunnelEndsServe(t *testing.T) {
	timedOut := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ETIMEDOUT)}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"tcp user timeout", timedOut},
		{"session shutdown", yamux.ErrSessionShutdown},
		{"keepalive timeout", yamux.ErrKeepAliveTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := &scriptListener{conns: make(chan net.Conn, 1), err: tc.err}
			server, client := net.Pipe()
			l.conns <- server
			close(l.conns)
			fired := 0
			accepted := &firstAccept{Listener: l, fn: func() { fired++ }}
			srv := &http.Server{Handler: http.NotFoundHandler(), ReadHeaderTimeout: time.Second}
			done := make(chan error, 1)
			go func() { done <- srv.Serve(accepted) }()
			select {
			case err := <-done:
				if !errors.Is(err, tc.err) {
					t.Fatalf("Serve returned %v, want %v", err, tc.err)
				}
			case <-time.After(3 * time.Second):
				_ = srv.Close()
				t.Fatal("Serve keeps accepting on a dead tunnel, the agent never reconnects")
			}
			_ = client.Close()
			_ = srv.Close()
			if fired != 1 || !accepted.fired() {
				t.Fatalf("first accept fired %d times", fired)
			}
		})
	}
}
