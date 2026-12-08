package netmatch

import (
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

const (
	CountryPrefix = "@country:"
	ASNPrefix     = "@asn:"
	ListPrefix    = "@list:"
)

var countryRe = regexp.MustCompile(`^[A-Z]{2}$`)

func Normalize(s string) (string, error) {
	s = strings.TrimSpace(s)
	if id, ok := strings.CutPrefix(s, ListPrefix); ok {
		u, err := uuid.Parse(id)
		if err != nil {
			return "", fmt.Errorf("%q: use @list: with the id of a list", s)
		}
		return ListPrefix + u.String(), nil
	}
	if num, ok := strings.CutPrefix(strings.ToLower(s), ASNPrefix); ok {
		n, err := strconv.ParseUint(strings.TrimPrefix(num, "as"), 10, 32)
		if err != nil || n == 0 {
			return "", fmt.Errorf("%q: use @asn: with an AS number", s)
		}
		return ASNPrefix + strconv.FormatUint(n, 10), nil
	}
	if code, ok := strings.CutPrefix(strings.ToLower(s), CountryPrefix); ok {
		code = strings.ToUpper(code)
		if !countryRe.MatchString(code) {
			return "", fmt.Errorf("%q: use @country: with a two-letter ISO code", s)
		}
		return CountryPrefix + code, nil
	}
	return NormalizeCIDR(s)
}

func NormalizeCIDR(s string) (string, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return "", fmt.Errorf("%q is not an IP address or CIDR", s)
		}
		p = p.Masked()
		if p.Addr().Is4In6() {
			return "", fmt.Errorf("%q: use a plain IPv4 CIDR", s)
		}
		if p.IsSingleIP() {
			return p.Addr().String(), nil
		}
		return p.String(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return "", fmt.Errorf("%q is not an IP address or CIDR", s)
	}
	return a.Unmap().String(), nil
}

type Resolver struct {
	Lookup func(netip.Addr) (country string, asn uint32)
	List   func(id string) []netip.Prefix
}

func Match(entries []string, addr netip.Addr, r Resolver) bool {
	addr = addr.Unmap()
	looked := false
	var country string
	var asn uint32
	lookup := func() {
		if !looked && r.Lookup != nil && addr.IsValid() {
			country, asn = r.Lookup(addr)
			country = strings.ToUpper(country)
		}
		looked = true
	}
	for _, e := range entries {
		switch {
		case strings.HasPrefix(e, CountryPrefix):
			lookup()
			if country != "" && country == strings.TrimPrefix(e, CountryPrefix) {
				return true
			}
		case strings.HasPrefix(e, ASNPrefix):
			lookup()
			if asn != 0 && strconv.FormatUint(uint64(asn), 10) == strings.TrimPrefix(e, ASNPrefix) {
				return true
			}
		case strings.HasPrefix(e, ListPrefix):
			if r.List == nil {
				continue
			}
			for _, p := range r.List(strings.TrimPrefix(e, ListPrefix)) {
				if p.Contains(addr) {
					return true
				}
			}
		default:
			if p, err := netip.ParsePrefix(e); err == nil {
				if p.Contains(addr) {
					return true
				}
			} else if a, err := netip.ParseAddr(e); err == nil && a.Unmap() == addr {
				return true
			}
		}
	}
	return false
}
