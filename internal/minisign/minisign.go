package minisign

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"

	"golang.org/x/crypto/blake2b"
)

type PublicKey struct {
	ID  [8]byte
	Key ed25519.PublicKey
}

type SecretKey struct {
	ID  [8]byte
	Key ed25519.PrivateKey
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func ParsePublicKey(s string) (*PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(lastLine(s))
	if err != nil || len(raw) != 42 || string(raw[:2]) != "Ed" {
		return nil, errors.New("not a minisign public key")
	}
	pk := &PublicKey{Key: ed25519.PublicKey(bytes.Clone(raw[10:]))}
	copy(pk.ID[:], raw[2:10])
	return pk, nil
}

func (pk *PublicKey) String() string {
	raw := append(append([]byte("Ed"), pk.ID[:]...), pk.Key...)
	return "untrusted comment: minisign public key\n" + base64.StdEncoding.EncodeToString(raw) + "\n"
}

func (pk *PublicKey) Verify(msg []byte, sig string) error {
	_, err := pk.VerifyTrusted(msg, sig)
	return err
}

func (pk *PublicKey) VerifyTrusted(msg []byte, sig string) (string, error) {
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(sig), "\r", ""), "\n")
	if len(lines) < 4 || !strings.HasPrefix(lines[2], "trusted comment: ") {
		return "", errors.New("malformed signature")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(lines[1]))
	if err != nil || len(raw) != 74 {
		return "", errors.New("malformed signature")
	}
	alg, keyID, s := string(raw[:2]), raw[2:10], raw[10:]
	if !bytes.Equal(keyID, pk.ID[:]) {
		return "", errors.New("signed by another key")
	}
	data := msg
	switch alg {
	case "ED":
		h := blake2b.Sum512(msg)
		data = h[:]
	case "Ed":
	default:
		return "", errors.New("unsupported signature algorithm")
	}
	if !ed25519.Verify(pk.Key, data, s) {
		return "", errors.New("signature verification failed")
	}
	global, err := base64.StdEncoding.DecodeString(strings.TrimSpace(lines[3]))
	if err != nil || len(global) != 64 {
		return "", errors.New("malformed signature")
	}
	trusted := strings.TrimPrefix(lines[2], "trusted comment: ")
	if !ed25519.Verify(pk.Key, append(bytes.Clone(s), trusted...), global) {
		return "", errors.New("trusted comment verification failed")
	}
	return trusted, nil
}

func GenerateKey() (*PublicKey, *SecretKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, nil, err
	}
	return &PublicKey{ID: id, Key: pub}, &SecretKey{ID: id, Key: priv}, nil
}

func (sk *SecretKey) String() string {
	keynum := append(append(bytes.Clone(sk.ID[:]), sk.Key...), make([]byte, 32)...)
	sum := blake2b.Sum256(append([]byte("Ed"), keynum[:72]...))
	copy(keynum[72:], sum[:])
	raw := append([]byte("Ed\x00\x00B2"), make([]byte, 48)...)
	raw = append(raw, keynum...)
	return "untrusted comment: minisign unencrypted secret key\n" + base64.StdEncoding.EncodeToString(raw) + "\n"
}

func ParseSecretKey(s string) (*SecretKey, error) {
	raw, err := base64.StdEncoding.DecodeString(lastLine(s))
	if err != nil || len(raw) != 158 || string(raw[:2]) != "Ed" || string(raw[4:6]) != "B2" {
		return nil, errors.New("not a minisign secret key")
	}
	if raw[2] != 0 || raw[3] != 0 {
		return nil, errors.New("encrypted minisign keys are not supported; create one with minisign -G -W")
	}
	keynum := raw[54:]
	sum := blake2b.Sum256(append([]byte("Ed"), keynum[:72]...))
	if !bytes.Equal(sum[:], keynum[72:]) && !bytes.Equal(keynum[72:], make([]byte, 32)) {
		return nil, errors.New("secret key checksum mismatch")
	}
	sk := &SecretKey{Key: ed25519.PrivateKey(bytes.Clone(keynum[8:72]))}
	copy(sk.ID[:], keynum[:8])
	return sk, nil
}

func (sk *SecretKey) Sign(msg []byte, trusted string) string {
	h := blake2b.Sum512(msg)
	s := ed25519.Sign(sk.Key, h[:])
	raw := append(append([]byte("ED"), sk.ID[:]...), s...)
	global := ed25519.Sign(sk.Key, append(bytes.Clone(s), trusted...))
	return "untrusted comment: signature from ingrest\n" + base64.StdEncoding.EncodeToString(raw) + "\ntrusted comment: " + trusted + "\n" + base64.StdEncoding.EncodeToString(global) + "\n"
}
