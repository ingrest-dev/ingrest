package server

import (
	"crypto/tls"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/tlsutil"
)

func TestPanelCertBySNI(t *testing.T) {
	s, _ := newGuardServer(t)
	dir := t.TempDir()
	neutral, nkey := filepath.Join(dir, "n"), filepath.Join(dir, "nk")
	domain, dkey := filepath.Join(dir, "d"), filepath.Join(dir, "dk")
	if err := tlsutil.GenerateNeutral(neutral, nkey); err != nil {
		t.Fatal(err)
	}
	if err := tlsutil.GenerateSelfSigned(domain, dkey, []string{"panel.example.com"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	cfg, err := tlsConfig(neutral, nkey)
	if err != nil {
		t.Fatal(err)
	}
	cfg.GetCertificate = s.panelCertificate(cfg.GetCertificate)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(newTLSListener(ln, cfg)) }()
	defer srv.Close()
	served := func(sni string) bool {
		t.Helper()
		d := tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true, ServerName: sni}}
		c, err := d.DialContext(t.Context(), "tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		for _, n := range c.(*tls.Conn).ConnectionState().PeerCertificates[0].DNSNames {
			if n == "panel.example.com" {
				return true
			}
		}
		return false
	}
	steps := []struct {
		name   string
		set    func() error
		domain []string
		other  []string
	}{
		{"no domain", nil, nil, []string{"panel.example.com", "", "127.0.0.1"}},
		{"domain set", func() error { return s.SetPanelCert("Panel.Example.com", domain, dkey) }, []string{"panel.example.com", "PANEL.example.com", "panel.example.com."}, []string{"", "127.0.0.1", "other.example.com", "x.panel.example.com"}},
		{"broken files keep the neutral one", func() error {
			if s.SetPanelCert("panel.example.com", filepath.Join(dir, "missing"), dkey) == nil {
				t.Fatal("missing files accepted")
			}
			return nil
		}, nil, []string{"panel.example.com", ""}},
		{"set again", func() error { return s.SetPanelCert("panel.example.com", domain, dkey) }, []string{"panel.example.com"}, []string{""}},
		{"cleared", func() error { return s.SetPanelCert("", "", "") }, nil, []string{"panel.example.com", ""}},
	}
	for _, st := range steps {
		if st.set != nil {
			if err := st.set(); err != nil {
				t.Fatalf("%s: %v", st.name, err)
			}
		}
		for _, sni := range st.domain {
			if !served(sni) {
				t.Fatalf("%s: %q got the neutral certificate", st.name, sni)
			}
		}
		for _, sni := range st.other {
			if served(sni) {
				t.Fatalf("%s: %q got the domain certificate", st.name, sni)
			}
		}
	}
}
