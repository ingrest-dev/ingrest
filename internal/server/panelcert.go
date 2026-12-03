package server

import (
	"crypto/tls"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/tlsutil"
)

type domainCert struct {
	domain string
	r      *tlsutil.Reloader
}

func (s *Server) SetPanelCert(domain, cert, key string) error {
	if domain == "" || cert == "" {
		s.panel.Store(nil)
		return nil
	}
	r, err := tlsutil.NewReloader(cert, key)
	if err != nil {
		s.panel.Store(nil)
		return err
	}
	s.panel.Store(&domainCert{domain: strings.ToLower(domain), r: r})
	return nil
}

func (s *Server) panelCertificate(neutral func(*tls.ClientHelloInfo) (*tls.Certificate, error)) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if d := s.panel.Load(); d != nil && strings.EqualFold(strings.TrimSuffix(hello.ServerName, "."), d.domain) {
			if c, err := d.r.GetCertificate(hello); err == nil {
				return c, nil
			}
		}
		return neutral(hello)
	}
}
