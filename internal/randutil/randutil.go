package randutil

import (
	"crypto/rand"
	"encoding/base64"
	"math/big"
)

const alphanum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

func Bytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}

func Token(n int) string {
	return base64.RawURLEncoding.EncodeToString(Bytes(n))
}

func String(n int) string {
	return FromAlphabet(n, alphanum)
}

func Int(lo, hi int) int {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(hi-lo)))
	if err != nil {
		panic(err)
	}
	return lo + int(v.Int64())
}

func FromAlphabet(n int, alphabet string) string {
	out := make([]byte, n)
	for i := range out {
		out[i] = alphabet[Int(0, len(alphabet))]
	}
	return string(out)
}
