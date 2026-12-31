package agent

import (
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"runtime"
	"strconv"
	"testing"
	"testing/iotest"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func frame(kind byte, flags uint16, length uint32) []byte {
	h := make([]byte, frameHeader)
	h[1] = kind
	binary.BigEndian.PutUint16(h[2:], flags)
	binary.BigEndian.PutUint32(h[8:], length)
	return h
}

type readConn struct {
	net.Conn
	r io.Reader
}

func (c readConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func TestPingLimitCountsOnlyPings(t *testing.T) {
	ping, ack := frame(framePing, frameSYN, 7), frame(framePing, 2, 7)
	body := bytes.Repeat(ping, 500)
	busy := append(frame(frameData, 0, uint32(len(body))), body...)
	busy = append(busy, bytes.Repeat(ack, 500)...)
	busy = append(busy, bytes.Repeat(frame(1, 0, 1<<30), 500)...)
	busy = append(busy, bytes.Repeat(ping, pingBurst)...)
	for name, split := range map[string]func(io.Reader) io.Reader{
		"whole": func(r io.Reader) io.Reader { return r }, "byte by byte": iotest.OneByteReader, "halves": iotest.HalfReader,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := io.ReadAll(limitPings(readConn{r: split(bytes.NewReader(busy))}))
			if err != nil || !bytes.Equal(got, busy) {
				t.Fatalf("%d of %d bytes, %v", len(got), len(busy), err)
			}
			if _, err := io.ReadAll(limitPings(readConn{r: split(bytes.NewReader(append(busy[:len(busy):len(busy)], ping...)))})); !errors.Is(err, errPings) {
				t.Fatalf("one ping too many: %v", err)
			}
		})
	}
}

func TestPingsCannotPileUp(t *testing.T) {
	node, conn := net.Pipe()
	defer func() { _ = node.Close() }()
	before := runtime.NumGoroutine()
	sess, err := yamux.Client(limitPings(conn), tunnelConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close() }()
	go func() {
		for {
			if _, err := node.Write(bytes.Repeat(frame(framePing, frameSYN, 1), 100)); err != nil {
				return
			}
		}
	}()
	select {
	case <-sess.CloseChan():
	case <-time.After(5 * time.Second):
		t.Fatalf("the session stays open, %d goroutines more", runtime.NumGoroutine()-before)
	}
}

func TestControllerDropsATunnelOverThePingLimit(t *testing.T) {
	st := openStore(t)
	ctl, port := startController(t, st)
	id, err := LoadIdentity(t.TempDir(), "ingrest-agent")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Q.InsertNode(t.Context(), db.InsertNodeParams{ID: "n1", Name: "edge", Fingerprint: id.Fingerprint, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	conn, err := (&tls.Dialer{Config: tunnelTLS(id, ctl.Fingerprint(), tunnelALPN)}).DialContext(t.Context(), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write(bytes.Repeat(frame(framePing, frameSYN, 1), 100)); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.Copy(io.Discard, conn); errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("the controller kept the tunnel")
	}
}
