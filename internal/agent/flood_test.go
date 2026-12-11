package agent

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"testing"
	"time"
)

func TestHandshakeFloodLeavesRoomForKnownNodes(t *testing.T) {
	p := newPair(t, echoInner())
	ctx := p.ctx
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(p.port))
	var idle []net.Conn
	t.Cleanup(func() {
		for _, c := range idle {
			_ = c.Close()
		}
	})
	dial := func(from string) net.Conn {
		t.Helper()
		d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(from)}}
		c, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	refused := func(what string, c net.Conn) {
		t.Helper()
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Fatalf("%s was kept: %v", what, err)
		}
		_ = c.Close()
	}
	held := func(want int) {
		t.Helper()
		waitFor(t, fmt.Sprintf("%d handshakes held", want), func() bool { return len(p.ctl.handshake)+len(p.ctl.reserved) == want })
	}

	for i := range wideHandshakes {
		idle = append(idle, dial(fmt.Sprintf("127.0.1.%d", 10+i)))
	}
	held(wideHandshakes)
	refused("a handshake over the subnet cap", dial("127.0.1.200"))
	held(wideHandshakes)

	for n := 2; len(idle) < maxHandshakes; n++ {
		for i := 0; i < wideHandshakes && len(idle) < maxHandshakes; i++ {
			idle = append(idle, dial(fmt.Sprintf("127.0.%d.%d", n, 10+i)))
		}
	}
	held(maxHandshakes)
	refused("an unknown peer with every slot taken", dial("127.0.9.10"))
	if len(p.ctl.reserved) != 0 {
		t.Fatalf("an unknown peer took %d reserved slots", len(p.ctl.reserved))
	}

	p.ctl.dropSessions()
	waitFor(t, "the node reconnects during the flood", online(p.ctl, p.node))

	for _, c := range idle {
		_ = c.Close()
	}
	idle = nil
	waitFor(t, "slots released", func() bool {
		p.ctl.pending.mu.Lock()
		p.ctl.wide.mu.Lock()
		defer p.ctl.pending.mu.Unlock()
		defer p.ctl.wide.mu.Unlock()
		return len(p.ctl.handshake)+len(p.ctl.reserved) == 0 && len(p.ctl.pending.n) == 0 && len(p.ctl.wide.n) == 0
	})
	if p.ctl.knownPeer(peerKey(netip.MustParseAddr("127.0.9.10"))) || !p.ctl.knownPeer(peerKey(netip.MustParseAddr("127.0.0.1"))) {
		t.Fatal("known peers are not the node addresses")
	}
}

func TestKnownPeersFollowTheLiveAddress(t *testing.T) {
	p := newPair(t, echoInner())
	waitFor(t, "node online", online(p.ctl, p.node))
	known := func(addr string) bool { return p.ctl.knownPeer(peerKey(netip.MustParseAddr(addr))) }
	if !known("127.0.0.1") {
		t.Fatal("the node address is not known")
	}

	p.ctl.mu.Lock()
	p.ctl.nodes[p.node].row.Address = "192.0.2.7"
	p.ctl.indexPeers()
	p.ctl.mu.Unlock()
	if !known("192.0.2.7") || known("127.0.0.1") {
		t.Fatal("a new node address did not replace the old one")
	}

	if err := p.ctl.load(p.ctx); err != nil {
		t.Fatal(err)
	}
	if !known("192.0.2.7") || known("127.0.0.1") {
		t.Fatal("a stale snapshot replaced the address of a connected node")
	}
}
