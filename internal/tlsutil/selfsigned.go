package tlsutil

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
)

const (
	NeutralValidity = 398 * 24 * time.Hour
	RenewBefore     = 30 * 24 * time.Hour
)

func GenerateNeutral(certPath, keyPath string) error {
	return GenerateSelfSigned(certPath, keyPath, HostAddresses(), NeutralValidity)
}

func commonName(hosts []string) string {
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil && !ip.IsLoopback() {
			return h
		}
	}
	return "localhost"
}

func GenerateSelfSigned(certPath, keyPath string, hosts []string, validity time.Duration) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: commonName(hosts)},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(validity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else if h != "" {
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(keyPath+".new", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(certPath+".new", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return err
	}
	if err := os.Rename(keyPath+".new", keyPath); err != nil {
		return err
	}
	return os.Rename(certPath+".new", certPath)
}

func HostAddresses() []string {
	return append([]string{"localhost", "127.0.0.1", "::1"}, PrimaryIPs()...)
}

func PrimaryIPs() []string {
	var ips []string
	var d net.Dialer
	for _, probe := range []string{"192.0.2.1:9", "[2001:db8::1]:9"} {
		c, err := d.DialContext(context.Background(), "udp", probe)
		if err != nil {
			continue
		}
		if a, ok := c.LocalAddr().(*net.UDPAddr); ok && !a.IP.IsLoopback() {
			ips = append(ips, a.IP.String())
		}
		c.Close()
	}
	return ips
}

func SelfSigned(certFile string) bool {
	c, err := ParseFile(certFile)
	return err == nil && bytes.Equal(c.RawIssuer, c.RawSubject)
}

func NeedsRenewal(certFile string, now time.Time) bool {
	c, err := ParseFile(certFile)
	if err != nil || !bytes.Equal(c.RawIssuer, c.RawSubject) {
		return false
	}
	return now.Add(RenewBefore).After(c.NotAfter)
}

func ParseFile(certFile string) (*x509.Certificate, error) {
	raw, err := os.ReadFile(certFile)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, os.ErrInvalid
	}
	return x509.ParseCertificate(block.Bytes)
}
