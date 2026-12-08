package alerts

import (
	"context"
	"log/slog"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	SSHNewIP = "new_ip"
	SSHEvery = "every"

	sshKnownKeep = 400 * 24 * time.Hour
)

var sshUser = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,31}\$?$`)

type SSHLogin struct {
	At          time.Time
	User        string
	IP          string
	Method      string
	KeyType     string
	Fingerprint string
	TTY         string
	Prime       bool
}

func normalizeExcept(e string, validName func(string) bool) (string, error) {
	e = strings.TrimSpace(e)
	if e == "" {
		return "", invalid("params.except", "an empty entry")
	}
	if p, ok := parsePrefix(e); ok {
		return p, nil
	}
	name, addr := splitExcept(e)
	if name == "" || !validName(name) {
		return "", invalid("params.except", "%q is not a name, an address, a CIDR or name@CIDR", e)
	}
	if addr == "" {
		return name, nil
	}
	return name + "@" + addr, nil
}

func splitExcept(e string) (string, string) {
	i := strings.LastIndexByte(e, '@')
	if i < 0 {
		return e, ""
	}
	if p, ok := parsePrefix(e[i+1:]); ok {
		return e[:i], p
	}
	return e, ""
}

func sshUserName(name string) bool { return sshUser.MatchString(name) }

func tokenName(name string) bool {
	return name == strings.TrimSpace(name) && !strings.HasSuffix(name, "@") && utf8.RuneCountInString(name) <= 64
}

func normalizeExceptList(list []string, validName func(string) bool) ([]string, error) {
	if len(list) > 50 {
		return nil, invalid("params.except", "at most 50 entries")
	}
	var out []string
	for _, e := range list {
		norm, err := normalizeExcept(e, validName)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(out, norm) {
			out = append(out, norm)
		}
	}
	return out, nil
}

func parsePrefix(s string) (string, bool) {
	if a, err := netip.ParseAddr(s); err == nil && a.Zone() == "" {
		return a.Unmap().String(), true
	}
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked().String(), true
	}
	return "", false
}

func excepted(list []string, user, ip string) bool {
	addr, addrErr := netip.ParseAddr(ip)
	if addrErr == nil {
		addr = addr.Unmap()
	}
	for _, e := range list {
		u, a := splitExcept(e)
		if _, ok := parsePrefix(e); ok {
			u, a = "", e
		}
		if u != "" && u != user {
			continue
		}
		if a == "" {
			return true
		}
		if addrErr != nil {
			continue
		}
		if p, err := netip.ParsePrefix(a); err == nil && p.Contains(addr) {
			return true
		}
		if b, err := netip.ParseAddr(a); err == nil && b == addr {
			return true
		}
	}
	return false
}

func (s *Service) SSHLogin(ctx context.Context, l SSHLogin) error {
	select {
	case <-s.seeded:
	case <-ctx.Done():
		return ctx.Err()
	}
	q := s.deps.Store.Q
	at := l.At.UTC()
	if at.IsZero() {
		at = s.now()
	}
	fresh := false
	if l.IP != "" {
		n, err := q.TouchSSHKnown(ctx, db.TouchSSHKnownParams{At: at, Username: l.User, IP: l.IP})
		if err != nil {
			return err
		}
		if n == 0 {
			if err := q.InsertSSHKnown(ctx, db.InsertSSHKnownParams{Username: l.User, IP: l.IP, At: at}); err != nil {
				return err
			}
			fresh = true
		}
	}
	if l.Prime {
		return nil
	}
	_ = q.PruneSSHKnown(ctx, at.Add(-sshKnownKeep))
	name, found := "", false
	if l.Fingerprint != "" && s.deps.SSHKeyName != nil {
		name, found = s.deps.SSHKeyName(l.User, l.Fingerprint)
	}
	key := l.User + "@" + l.IP
	link := "/logs?q=" + url.QueryEscape("source:security who:sshd action:login user:"+l.User)
	if l.Method == "console" {
		key = l.User + "@" + l.TTY
		link = "/logs?q=" + url.QueryEscape("source:system who:login")
	}
	text := func(lang string) (string, string) {
		if l.Method == "console" {
			return tr(lang, "ssh.console_title", l.User, l.TTY), tr(lang, "ssh.console_detail")
		}
		var how string
		switch {
		case l.Fingerprint != "" && found && name != "":
			how = tr(lang, "ssh.key", name, l.KeyType)
		case l.Fingerprint != "" && found:
			how = tr(lang, "ssh.key_unnamed", l.KeyType, l.Fingerprint)
		case l.Fingerprint != "":
			how = tr(lang, "ssh.key_unknown", l.KeyType, l.Fingerprint)
		case l.Method == "password":
			how = tr(lang, "ssh.password")
		default:
			how = tr(lang, "ssh.method", l.Method)
		}
		if fresh {
			how += " " + tr(lang, "ssh.new_ip")
		}
		return tr(lang, "ssh.title", l.User, l.IP), how + " " + tr(lang, "ssh.unexpected")
	}
	left, err := s.recordEventFor(ctx, KindSSHLogin, key, link, text, func(r AlertRule) bool {
		if excepted(r.Params.Except, l.User, l.IP) {
			return false
		}
		return l.Method == "console" || r.Params.Mode == SSHEvery || fresh
	})
	if err != nil {
		slog.Warn("ssh login alert", "user", l.User, "ip", l.IP, "err", err)
		return nil
	}
	if len(left) > 0 {
		go s.resend(ctx, left)
	}
	s.changed("sshLoginAlert", key)
	return nil
}
