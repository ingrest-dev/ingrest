package app

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"net"
	"net/netip"
	"net/url"
	"strconv"

	"github.com/ingrest-dev/ingrest/internal/api"
)

func (a *App) pairingLink(ctx context.Context, origin string) (base, cert string, err error) {
	noAddress := api.Conflict("no_address", "the panel has no address an app can use: set the public address in the settings")
	u, perr := url.Parse(origin)
	if perr != nil || u.Scheme != "https" || u.Host == "" {
		u = nil
	}
	if a.Server.PublicOn() {
		v, err := a.Panel.Access(ctx, netip.Addr{})
		if err != nil {
			return "", "", err
		}
		switch {
		case v.PublicURL != "":
			u, err = url.Parse(v.PublicURL)
			if err != nil {
				return "", "", noAddress
			}
		case u != nil && v.Public != nil && len(v.Public.Interfaces) == 0:
			u = &url.URL{Scheme: "https", Host: net.JoinHostPort(u.Hostname(), strconv.Itoa(v.Public.Port))}
		default:
			return "", "", noAddress
		}
	}
	if u == nil {
		return "", "", noAddress
	}
	chain, err := a.Server.ServedCertificate(u.Hostname())
	if err != nil {
		return "", "", err
	}
	return "https://" + u.Host, pinnedCert(chain, u.Hostname()), nil
}

func pinnedCert(chain []*x509.Certificate, host string) string {
	inter := x509.NewCertPool()
	for _, c := range chain[1:] {
		inter.AddCert(c)
	}
	if _, err := chain[0].Verify(x509.VerifyOptions{DNSName: host, Intermediates: inter}); err == nil {
		return ""
	}
	sum := sha256.Sum256(chain[0].Raw)
	return hex.EncodeToString(sum[:])
}
