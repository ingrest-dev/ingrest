package tlsutil

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSelfSigned(t *testing.T) {
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem")
	if err := GenerateSelfSigned(cert, key, []string{"panel"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if !SelfSigned(cert) {
		t.Fatal("a generated certificate is self-signed")
	}
	if SelfSigned(filepath.Join(dir, "missing")) {
		t.Fatal("a missing file is not a self-signed certificate")
	}
	if err := os.WriteFile(cert, []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if SelfSigned(cert) {
		t.Fatal("junk is not a self-signed certificate")
	}
}

func TestNeutralCertificate(t *testing.T) {
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem")
	if err := GenerateNeutral(cert, key); err != nil {
		t.Fatal(err)
	}
	c, err := ParseFile(cert)
	if err != nil {
		t.Fatal(err)
	}
	host, _ := os.Hostname()
	if bytes.Contains(bytes.ToLower(c.Raw), []byte("ingrest")) || host != "" && bytes.Contains(c.Raw, []byte(host)) {
		t.Fatalf("the certificate names the panel or the host: %s %v", c.Subject, c.DNSNames)
	}
	if len(c.Subject.Organization) != 0 || len(c.DNSNames) != 1 || c.DNSNames[0] != "localhost" {
		t.Fatalf("subject %v names %v", c.Subject, c.DNSNames)
	}
	if d := time.Until(c.NotAfter); d > NeutralValidity || d < NeutralValidity-2*time.Hour {
		t.Fatalf("validity %s", d)
	}
	now := time.Now()
	if NeedsRenewal(cert, now) {
		t.Fatal("a new certificate needs no renewal")
	}
	if !NeedsRenewal(cert, now.Add(NeutralValidity-RenewBefore+time.Hour)) {
		t.Fatal("a certificate close to expiry needs renewal")
	}
	if NeedsRenewal(filepath.Join(dir, "missing"), now) {
		t.Fatal("a missing certificate is not renewed by the panel")
	}
	if commonName([]string{"localhost", "127.0.0.1", "10.0.0.5"}) != "10.0.0.5" || commonName([]string{"::1"}) != "localhost" {
		t.Fatal("common name")
	}
	if strings.Contains(c.Subject.CommonName, "ingrest") {
		t.Fatal(c.Subject.CommonName)
	}
}

func TestReloaderPicksUpNewCertificate(t *testing.T) {
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem")
	if err := GenerateNeutral(cert, key); err != nil {
		t.Fatal(err)
	}
	r, err := NewReloader(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	first, err := r.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if err := GenerateNeutral(cert, key); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(cert, time.Now().Add(time.Minute), time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.checked = time.Time{}
	r.mu.Unlock()
	second, _ := r.GetCertificate(&tls.ClientHelloInfo{})
	if bytes.Equal(first.Certificate[0], second.Certificate[0]) {
		t.Fatal("the renewed certificate was not picked up")
	}
	if err := os.WriteFile(cert, []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(cert, time.Now().Add(2*time.Minute), time.Now().Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.checked = time.Time{}
	r.mu.Unlock()
	third, err := r.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil || !bytes.Equal(third.Certificate[0], second.Certificate[0]) {
		t.Fatalf("a broken file must keep the last good certificate: %v", err)
	}
}

func writeSelfSigned(t *testing.T, path, cn string, validity time.Duration) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(validity)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRenewalFollowsValidity(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	for _, c := range []struct {
		cn       string
		validity time.Duration
		want     bool
	}{
		{"ingrest", 10 * 365 * 24 * time.Hour, false},
		{"panel.example.com", 10 * 365 * 24 * time.Hour, false},
		{"ingrest.example.com", 10 * 365 * 24 * time.Hour, false},
		{"203.0.113.7", 10 * 24 * time.Hour, true},
		{"203.0.113.7", 300 * 24 * time.Hour, false},
	} {
		path := filepath.Join(dir, c.cn+".pem")
		writeSelfSigned(t, path, c.cn, c.validity)
		if got := NeedsRenewal(path, now); got != c.want {
			t.Errorf("%s valid %v: renewal %v, want %v", c.cn, c.validity, got, c.want)
		}
	}
}

func TestGenerateLeavesNoTemporaryFiles(t *testing.T) {
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem")
	for range 2 {
		if err := GenerateNeutral(cert, key); err != nil {
			t.Fatal(err)
		}
		if _, err := tls.LoadX509KeyPair(cert, key); err != nil {
			t.Fatalf("the pair does not match: %v", err)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("files left: %v", entries)
	}
}
