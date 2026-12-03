package authtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/url"
	"testing"

	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
)

const (
	Origin = "https://panel.example.com"
	idLen  = 32
)

type Key struct {
	t       testing.TB
	key     *ecdsa.PrivateKey
	ID      []byte
	Handle  []byte
	Origin  string
	counter uint32
}

func NewKey(t testing.TB, handle []byte) *Key {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, idLen)
	_, _ = rand.Read(id)
	return &Key{t: t, key: key, ID: id, Handle: handle, Origin: Origin}
}

func (k *Key) rpHash() []byte {
	u, err := url.Parse(Origin)
	if err != nil {
		k.t.Fatal(err)
	}
	h := sha256.Sum256([]byte(u.Hostname()))
	return h[:]
}

func (k *Key) clientData(kind string, challenge []byte) []byte {
	b, _ := json.Marshal(map[string]string{"type": kind, "challenge": B64(challenge), "origin": k.Origin})
	return b
}

func (k *Key) authData(flags byte, attested []byte) []byte {
	k.counter++
	out := append(k.rpHash(), flags)
	out = binary.BigEndian.AppendUint32(out, k.counter)
	return append(out, attested...)
}

func (k *Key) CreateJSON(challenge []byte) map[string]any {
	k.t.Helper()
	pub, err := k.key.PublicKey.Bytes()
	if err != nil {
		k.t.Fatal(err)
	}
	cose, err := webauthncbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: pub[1:33], -3: pub[33:]})
	if err != nil {
		k.t.Fatal(err)
	}
	attested := make([]byte, 16)
	attested = binary.BigEndian.AppendUint16(attested, idLen)
	attested = append(append(attested, k.ID...), cose...)
	obj, err := webauthncbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": k.authData(0x45, attested)})
	if err != nil {
		k.t.Fatal(err)
	}
	return map[string]any{
		"id": B64(k.ID), "rawId": B64(k.ID), "type": "public-key",
		"response": map[string]any{"clientDataJSON": B64(k.clientData("webauthn.create", challenge)), "attestationObject": B64(obj)},
	}
}

func (k *Key) GetJSON(challenge []byte) map[string]any {
	k.t.Helper()
	client := k.clientData("webauthn.get", challenge)
	auth := k.authData(0x05, nil)
	sum := sha256.Sum256(client)
	digest := sha256.Sum256(append(append([]byte{}, auth...), sum[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, k.key, digest[:])
	if err != nil {
		k.t.Fatal(err)
	}
	return map[string]any{
		"id": B64(k.ID), "rawId": B64(k.ID), "type": "public-key",
		"response": map[string]any{
			"clientDataJSON": B64(client), "authenticatorData": B64(auth), "signature": B64(sig), "userHandle": B64(k.Handle),
		},
	}
}

func (k *Key) Create(challenge []byte) []byte { return k.marshal(k.CreateJSON(challenge)) }

func (k *Key) Get(challenge []byte) []byte { return k.marshal(k.GetJSON(challenge)) }

func (k *Key) marshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		k.t.Fatal(err)
	}
	return b
}

func B64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
