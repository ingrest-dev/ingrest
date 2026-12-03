package certs

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-acme/lego/v5/certcrypto"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
)

const (
	ChainFile     = "fullchain.pem"
	KeyFile       = "privkey.pem"
	selfSignedTTL = 365 * 24 * time.Hour
	maxPEM        = 64 << 10
)

func legoKeyType(kt string) certcrypto.KeyType {
	return certcrypto.KeyType(strings.ToUpper(kt))
}

func generateKey(kt string) (crypto.Signer, error) {
	return certcrypto.GeneratePrivateKey(legoKeyType(kt))
}

func encodeKey(key crypto.Signer) []byte {
	return certcrypto.PEMEncode(key)
}

type leafInfo struct {
	Subjects  []string
	Issuer    string
	Serial    string
	NotBefore time.Time
	NotAfter  time.Time
	Leaf      *x509.Certificate
}

func inspect(chain []byte) (*leafInfo, error) {
	certs, err := certcrypto.ParsePEMBundle(chain)
	if err != nil {
		return nil, err
	}
	leaf := certs[0]
	if leaf.IsCA && len(certs) > 1 {
		return nil, errors.New("the first certificate must be the leaf, not a CA")
	}
	subjects := certcrypto.ExtractDomains(leaf)
	issuer := leaf.Issuer.CommonName
	if issuer == "" && len(leaf.Issuer.Organization) > 0 {
		issuer = leaf.Issuer.Organization[0]
	}
	return &leafInfo{
		Subjects:  subjects,
		Issuer:    issuer,
		Serial:    hex.EncodeToString(leaf.SerialNumber.Bytes()),
		NotBefore: leaf.NotBefore.UTC(),
		NotAfter:  leaf.NotAfter.UTC(),
		Leaf:      leaf,
	}, nil
}

type publicKeyer interface {
	Equal(crypto.PublicKey) bool
}

func validatePair(chain, key []byte) (*leafInfo, error) {
	if len(chain) > maxPEM || len(key) > maxPEM {
		return nil, invalid("certificate", "PEM data is too large")
	}
	info, err := inspect(chain)
	if err != nil {
		return nil, invalid("certificate", "%v", err)
	}
	signer, err := certcrypto.ParsePEMPrivateKey(key)
	if err != nil {
		return nil, invalid("private_key", "%v", err)
	}
	pub, ok := signer.Public().(publicKeyer)
	if !ok || !pub.Equal(info.Leaf.PublicKey) {
		return nil, invalid("private_key", "does not match the certificate")
	}
	if len(info.Subjects) == 0 {
		return nil, invalid("certificate", "has no DNS names or IP addresses")
	}
	return info, nil
}

func selfSigned(names []string, kt string) (chain, key []byte, err error) {
	signer, err := generateKey(kt)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, err
	}
	now := time.Now().UTC()
	tpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: names[0], Organization: []string{"Ingrest self-signed"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(selfSignedTTL),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			tpl.IPAddresses = append(tpl.IPAddresses, ip)
		} else {
			tpl.DNSNames = append(tpl.DNSNames, n)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, signer.Public(), signer)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), encodeKey(signer), nil
}

func writePair(dir string, chain, key []byte, uid, gid int) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(dir, KeyFile), key, 0o600); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(dir, ChainFile), chain, 0o644); err != nil {
		return err
	}
	if uid < 0 {
		return nil
	}
	for _, p := range []string{dir, filepath.Join(dir, KeyFile), filepath.Join(dir, ChainFile)} {
		if err := os.Lchown(p, uid, gid); err != nil {
			return err
		}
	}
	return nil
}

func readPair(dir string) (chain, key []byte, err error) {
	if chain, err = os.ReadFile(filepath.Join(dir, ChainFile)); err != nil {
		return nil, nil, err
	}
	key, err = os.ReadFile(filepath.Join(dir, KeyFile))
	return chain, key, err
}

func samePair(dir string, chain, key []byte) bool {
	c, k, err := readPair(dir)
	return err == nil && bytes.Equal(c, chain) && bytes.Equal(k, key)
}
