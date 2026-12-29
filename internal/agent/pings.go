package agent

import (
	"encoding/binary"
	"errors"
	"net"
	"time"

	"golang.org/x/time/rate"
)

const (
	frameHeader = 12
	frameData   = 0
	framePing   = 2
	frameSYN    = 1
	pingEvery   = time.Second
	pingBurst   = 30
)

var errPings = errors.New("the node sends too many pings")

type pingLimit struct {
	net.Conn
	lim  *rate.Limiter
	head []byte
	skip uint64
}

func limitPings(c net.Conn) net.Conn {
	return &pingLimit{Conn: c, lim: rate.NewLimiter(rate.Every(pingEvery), pingBurst), head: make([]byte, 0, frameHeader)}
}

func (l *pingLimit) Read(p []byte) (int, error) {
	n, err := l.Conn.Read(p)
	if !l.allow(p[:n]) {
		return 0, errPings
	}
	return n, err
}

func (l *pingLimit) allow(b []byte) bool {
	for len(b) > 0 {
		if l.skip > 0 {
			n := min(l.skip, uint64(len(b)))
			l.skip -= n
			b = b[n:]
			continue
		}
		n := min(frameHeader-len(l.head), len(b))
		l.head = append(l.head, b[:n]...)
		b = b[n:]
		if len(l.head) < frameHeader {
			return true
		}
		switch l.head[1] {
		case frameData:
			l.skip = uint64(binary.BigEndian.Uint32(l.head[8:]))
		case framePing:
			if binary.BigEndian.Uint16(l.head[2:])&frameSYN != 0 && !l.lim.Allow() {
				return false
			}
		}
		l.head = l.head[:0]
	}
	return true
}
