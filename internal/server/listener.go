package server

import (
	"crypto/tls"
	"io"
	"net"

	"github.com/ingrest-dev/ingrest/internal/tlsutil"
)

type sniffListener struct {
	net.Listener
}

func (l sniffListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &sniffConn{Conn: c}, nil
}

type sniffConn struct {
	net.Conn
	checked bool
	bad     bool
}

func (c *sniffConn) Read(b []byte) (int, error) {
	if c.bad {
		return 0, io.EOF
	}
	n, err := c.Conn.Read(b)
	if !c.checked && n > 0 {
		c.checked = true
		if b[0] != 0x16 {
			c.bad = true
			c.Close()
		}
	}
	if c.bad {
		return 0, io.EOF
	}
	return n, err
}

func newTLSListener(inner net.Listener, cfg *tls.Config) net.Listener {
	return tls.NewListener(sniffListener{inner}, cfg)
}

func tlsConfig(certFile, keyFile string) (*tls.Config, error) {
	r, err := tlsutil.NewReloader(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: r.GetCertificate,
		NextProtos:     []string{"h2", "http/1.1"},
	}, nil
}
