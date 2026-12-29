package agent

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/netip"
	"time"

	"github.com/ingrest-dev/ingrest/internal/auth"
)

const (
	HeaderNode      = "X-Ingrest-Node"
	HeaderPrincipal = "X-Ingrest-Principal"
	HeaderCSRF      = "X-CSRF-Token"
	nodeCSRF        = "checked-by-controller"
)

type forwarded struct {
	Source  string   `json:"s"`
	Actor   string   `json:"a"`
	Session string   `json:"si,omitempty"`
	Token   string   `json:"ti,omitempty"`
	Scopes  []string `json:"sc,omitempty"`
	Sudo    int64    `json:"su,omitempty"`
	IP      string   `json:"ip,omitempty"`
}

func encodePrincipal(p *auth.Principal) string {
	f := forwarded{Source: string(p.Source), Actor: p.Actor, Session: p.SessionID, Token: p.TokenID, Scopes: p.Scopes}
	if !p.SudoUntil.IsZero() {
		f.Sudo = p.SudoUntil.Unix()
	}
	if p.IP.IsValid() {
		f.IP = p.IP.String()
	}
	b, _ := json.Marshal(f)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodePrincipal(raw, via, csrf string) (*auth.Principal, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, err
	}
	var f forwarded
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	if f.Actor == "" || f.Source == "" {
		return nil, errors.New("incomplete principal")
	}
	p := &auth.Principal{Source: auth.Source(f.Source), Actor: f.Actor + "@" + via, Scopes: f.Scopes, Remote: true, CSRFToken: csrf}
	if f.Session != "" {
		p.SessionID = "remote:" + via + ":" + f.Session
	}
	if f.Token != "" {
		p.TokenID = "remote:" + via + ":" + f.Token
	}
	if f.Sudo > 0 {
		p.SudoUntil = time.Unix(f.Sudo, 0)
	}
	if ip, err := netip.ParseAddr(f.IP); err == nil {
		p.IP = ip
	} else {
		p.IP = netip.IPv6Loopback()
	}
	return p, nil
}
