package server

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/pairing"
)

func (s *Server) SetPairing(known func(code string) bool) { s.pairing = known }

func (s *Server) pairs(r *http.Request, code string) bool {
	return s.pairing != nil && r.Method == http.MethodPost && r.URL.Path == api.Prefix+pairing.Path && s.pairing(code)
}

func (s *Server) ServedCertificate(host string) ([]*x509.Certificate, error) {
	hello := &tls.ClientHelloInfo{ServerName: host}
	if net.ParseIP(host) != nil {
		hello.ServerName = ""
	}
	get := s.pub.getCertificate
	if !s.pub.on.Load() {
		cfg, err := tlsConfig(s.cfg.TLS.Cert, s.cfg.TLS.Key)
		if err != nil {
			return nil, err
		}
		get = s.panelCertificate(cfg.GetCertificate)
	}
	c, err := get(hello)
	if err != nil {
		return nil, err
	}
	out := make([]*x509.Certificate, 0, len(c.Certificate))
	for _, der := range c.Certificate {
		x, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	if len(out) == 0 {
		return nil, errors.New("the panel certificate is empty")
	}
	return out, nil
}

func (s *Server) servePairing(w http.ResponseWriter, r *http.Request, code string, next http.Handler) bool {
	switch {
	case !s.pairs(r, code):
		return false
	case limited(r):
		tooMany(w, r)
	default:
		next.ServeHTTP(w, r)
	}
	return true
}
