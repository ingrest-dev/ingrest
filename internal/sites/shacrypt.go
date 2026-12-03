package sites

import (
	"crypto/rand"
	"crypto/sha512"
	"regexp"
	"strings"
)

const cryptAlphabet = "./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

var sha512CryptRe = regexp.MustCompile(`^\$6\$(rounds=[0-9]{4,9}\$)?[./A-Za-z0-9]{1,16}\$[./A-Za-z0-9]{86}$`)

var sha512Order = [...][3]int{
	{0, 21, 42},
	{22, 43, 1},
	{44, 2, 23},
	{3, 24, 45},
	{25, 46, 4},
	{47, 5, 26},
	{6, 27, 48},
	{28, 49, 7},
	{50, 8, 29},
	{9, 30, 51},
	{31, 52, 10},
	{53, 11, 32},
	{12, 33, 54},
	{34, 55, 13},
	{56, 14, 35},
	{15, 36, 57},
	{37, 58, 16},
	{59, 17, 38},
	{18, 39, 60},
	{40, 61, 19},
	{62, 20, 41},
}

func sha512Crypt(password string) string {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	for i, b := range salt {
		salt[i] = cryptAlphabet[b&0x3f]
	}
	return sha512CryptSalt([]byte(password), salt)
}

func sha512CryptSalt(pw, salt []byte) string {
	const rounds = 5000
	repeat := func(h interface{ Write([]byte) (int, error) }, src []byte, n int) {
		for ; n > len(src); n -= len(src) {
			_, _ = h.Write(src)
		}
		_, _ = h.Write(src[:n])
	}
	b := sha512.New()
	_, _ = b.Write(pw)
	_, _ = b.Write(salt)
	_, _ = b.Write(pw)
	bsum := b.Sum(nil)

	a := sha512.New()
	_, _ = a.Write(pw)
	_, _ = a.Write(salt)
	repeat(a, bsum, len(pw))
	for n := len(pw); n > 0; n >>= 1 {
		if n&1 != 0 {
			_, _ = a.Write(bsum)
		} else {
			_, _ = a.Write(pw)
		}
	}
	asum := a.Sum(nil)

	dp := sha512.New()
	for range pw {
		_, _ = dp.Write(pw)
	}
	p := make([]byte, 0, len(pw))
	for dpsum := dp.Sum(nil); len(p) < len(pw); {
		p = append(p, dpsum[:min(len(dpsum), len(pw)-len(p))]...)
	}

	ds := sha512.New()
	for range 16 + int(asum[0]) {
		_, _ = ds.Write(salt)
	}
	s := ds.Sum(nil)[:len(salt)]

	c := asum
	for i := range rounds {
		h := sha512.New()
		if i&1 != 0 {
			_, _ = h.Write(p)
		} else {
			_, _ = h.Write(c)
		}
		if i%3 != 0 {
			_, _ = h.Write(s)
		}
		if i%7 != 0 {
			_, _ = h.Write(p)
		}
		if i&1 != 0 {
			_, _ = h.Write(c)
		} else {
			_, _ = h.Write(p)
		}
		c = h.Sum(c[:0])
	}

	var out strings.Builder
	out.WriteString("$6$")
	out.Write(salt)
	out.WriteByte('$')
	enc := func(w uint32, n int) {
		for range n {
			out.WriteByte(cryptAlphabet[w&0x3f])
			w >>= 6
		}
	}
	for _, o := range sha512Order {
		enc(uint32(c[o[0]])<<16|uint32(c[o[1]])<<8|uint32(c[o[2]]), 4)
	}
	enc(uint32(c[63]), 2)
	return out.String()
}
