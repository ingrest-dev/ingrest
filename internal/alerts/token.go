package alerts

import (
	"context"
	"log/slog"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/geoip"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	TokenNewASN = "new_asn"

	tokenKnownKeep  = 400 * 24 * time.Hour
	tokenRefusedGap = 10 * time.Minute
)

type TokenUse struct {
	Cred    string
	Name    string
	Grant   bool
	MCP     bool
	Refused bool
	IP      netip.Addr
	At      time.Time
}

func (s *Service) TokenSeen(ctx context.Context, u TokenUse) error {
	select {
	case <-s.seeded:
	case <-ctx.Done():
		return ctx.Err()
	}
	if u.Cred == "" || !u.IP.IsValid() {
		return nil
	}
	ip := u.IP.Unmap()
	at := u.At.UTC()
	if at.IsZero() {
		at = s.now()
	}
	var info geoip.Info
	if s.deps.GeoIP != nil {
		info = s.deps.GeoIP(ip)
	}
	network := httpx.LimitAddr(ip).String()
	key := u.Cred + "@" + network
	if u.Refused && !s.refusedDue(key, at) {
		return nil
	}
	q := s.deps.Store.Q
	known, err := q.CountAPIKnown(ctx, u.Cred)
	if err != nil {
		return err
	}
	sameASN := false
	if info.ASN != 0 {
		n, err := q.CountAPIKnownASN(ctx, db.CountAPIKnownASNParams{Cred: u.Cred, Asn: int64(info.ASN)})
		if err != nil {
			return err
		}
		sameASN = n > 0
	}
	fresh := false
	if !u.Refused {
		n, err := q.TouchAPIKnown(ctx, db.TouchAPIKnownParams{At: at, Asn: int64(info.ASN), Cred: u.Cred, Net: network})
		if err != nil {
			return err
		}
		if n == 0 {
			added, err := q.InsertAPIKnown(ctx, db.InsertAPIKnownParams{Cred: u.Cred, Net: network, Asn: int64(info.ASN), At: at})
			if err != nil {
				return err
			}
			fresh = added > 0
		}
		if known == 0 {
			return nil
		}
		_ = q.PruneAPIKnown(ctx, at.Add(-tokenKnownKeep))
	}
	link := "/tokens#tokens"
	if u.Grant {
		link = "/tokens#oauth"
	}
	text := func(lang string) (string, string) {
		title := tr(lang, "token.title", u.Name, ip)
		lead := tr(lang, "token.new")
		if u.Refused {
			title = tr(lang, "token.refused_title", u.Name, ip)
			lead = tr(lang, "token.refused")
		}
		via := tr(lang, "token.via_api")
		if u.MCP {
			via = tr(lang, "token.via_mcp")
		}
		parts := []string{lead}
		if where := networkText(info); where != "" {
			parts = append(parts, tr(lang, "token.network", where))
		}
		parts = append(parts, via, tr(lang, "token.unexpected"))
		return title, strings.Join(parts, " ")
	}
	left, err := s.recordEventFor(ctx, KindTokenNewIP, key, link, text, func(r AlertRule) bool {
		if excepted(r.Params.Except, u.Name, ip.String()) {
			return false
		}
		switch {
		case u.Refused:
			return true
		case r.Params.Mode == SSHNewIP || info.ASN == 0:
			return fresh
		default:
			return fresh && !sameASN
		}
	})
	if err != nil {
		slog.Warn("token address alert", "token", u.Name, "ip", ip, "err", err)
		return nil
	}
	if len(left) > 0 {
		go s.resend(ctx, left)
	}
	s.changed("tokenAddressAlert", key)
	return nil
}

func (s *Service) refusedDue(key string, at time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused == nil {
		s.refused = map[string]time.Time{}
	}
	if last, ok := s.refused[key]; ok && at.Sub(last) < tokenRefusedGap {
		return false
	}
	for k, t := range s.refused {
		if at.Sub(t) >= tokenRefusedGap {
			delete(s.refused, k)
		}
	}
	s.refused[key] = at
	return true
}

func networkText(info geoip.Info) string {
	var parts []string
	if info.ASN != 0 {
		parts = append(parts, "AS"+strconv.FormatUint(uint64(info.ASN), 10))
	}
	if info.Org != "" {
		parts = append(parts, info.Org)
	}
	out := strings.Join(parts, " ")
	if info.Country != "" {
		if out != "" {
			out += ", "
		}
		out += info.Country
	}
	return out
}
