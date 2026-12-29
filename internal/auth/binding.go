package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"strconv"
	"strings"
	"time"
)

const (
	LinkParam = "link_ticket"
	LinkTTL   = time.Minute
)

type Binding func(secret string) bool

func BoundBySecret(got string) Binding {
	return func(secret string) bool {
		return secret != "" && subtle.ConstantTimeCompare([]byte(got), []byte(secret)) == 1
	}
}

func BoundByLink(target, ticket string, now time.Time) Binding {
	return func(secret string) bool {
		raw, _, ok := strings.Cut(ticket, ".")
		until, err := strconv.ParseInt(raw, 10, 64)
		if !ok || err != nil || secret == "" || now.Unix() > until {
			return false
		}
		return hmac.Equal([]byte(ticket), []byte(linkTicket(secret, target, until)))
	}
}

func linkTicket(secret, target string, until int64) string {
	exp := strconv.FormatInt(until, 10)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("link\n" + exp + "\n" + target))
	return exp + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (p *Principal) SignLink(target string, now time.Time) string {
	sep := "?"
	if strings.Contains(target, "?") {
		sep = "&"
	}
	return target + sep + LinkParam + "=" + linkTicket(p.CSRFToken, target, now.Add(LinkTTL).Unix())
}

func CutLink(uri string) (target, ticket string, ok bool) {
	i := strings.LastIndex(uri, LinkParam+"=")
	if i < 1 || uri[i-1] != '?' && uri[i-1] != '&' {
		return uri, "", false
	}
	return uri[:i-1], uri[i+len(LinkParam)+1:], true
}
