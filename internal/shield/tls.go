package shield

import (
	"regexp"
	"slices"
	"strings"
)

const (
	TLSNone    = "none"
	TLSUnknown = "unknown"

	tlsBrowser = "browser"
	tlsLibrary = "library"
)

type tlsSig struct {
	Name    string
	Kind    string
	Pattern string
}

var tlsSigs = []tlsSig{
	{"chromium", tlsBrowser, `^t[0-9a-z]{9}_8daaf6152771_`},
	{"chromium", tlsBrowser, `^q13d0309h3_55b375c5d22e_b38c0b1a492c$`},
	{"firefox", tlsBrowser, `^t[0-9a-z]{9}_(86a278354501|5b57614c22b0)_`},
	{"safari", tlsBrowser, `^t[0-9a-z]{9}_a09f3c656075_`},
	{"openssl", tlsLibrary, `^t[0-9a-z]{9}_1d37bd780c83_`},
	{"openssl", tlsLibrary, `^q13d0312h3_55b375c5d22e_e01b5de7605b$`},
	{"python", tlsLibrary, `^t[0-9a-z]{9}_ab0a1bf427ad_`},
	{"gnutls", tlsLibrary, `^t[0-9a-z]{9}_723694b0fccc_`},
	{"go", tlsLibrary, `^t[0-9a-z]{9}_f57a46bbacb6_`},
	{"java", tlsLibrary, `^t[0-9a-z]{9}_1d947a95fc68_`},
	{"node", tlsLibrary, `^t[0-9a-z]{9}_b262b3658495_`},
	{"php", tlsLibrary, `^t[0-9a-z]{9}_13e0e9e1c501_`},
}

type uaSig struct {
	Name    string
	Pattern string
}

var uaSigs = []uaSig{
	{"safari", `iPhone|iPad|iPod|CriOS/|FxiOS/|EdgiOS/`},
	{"firefox", `Firefox/`},
	{"chromium", `Chrome/|Chromium/`},
	{"safari", `Version/[0-9.]+ (Mobile/[0-9A-Za-z]+ )?Safari/`},
}

var (
	tlsRegexps = compileSigs(tlsSigs, func(s tlsSig) string { return s.Pattern })
	uaRegexps  = compileSigs(uaSigs, func(s uaSig) string { return s.Pattern })
	ja4Re      = regexp.MustCompile(`^[tqd][0-9a-z]{9}_[0-9a-f]{12}_[0-9a-f]{12}$`)
	ja4PartRe  = regexp.MustCompile(`^[0-9a-z_]{1,36}$`)
)

func compileSigs[T any](list []T, pat func(T) string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(list))
	for i, s := range list {
		out[i] = regexp.MustCompile(pat(s))
	}
	return out
}

func TLSFamilies() []string {
	var out []string
	for _, s := range tlsSigs {
		if !slices.Contains(out, s.Name) {
			out = append(out, s.Name)
		}
	}
	return out
}

var tlsValues = append(TLSFamilies(), TLSUnknown, TLSNone)

func TLSFamily(ja4 string) string {
	if ja4 == "" {
		return ""
	}
	for i, re := range tlsRegexps {
		if re.MatchString(ja4) {
			return tlsSigs[i].Name
		}
	}
	return TLSUnknown
}

func libraryTLS(name string) bool {
	return slices.ContainsFunc(tlsSigs, func(s tlsSig) bool { return s.Name == name && s.Kind == tlsLibrary })
}

func UAFamily(ua string) string {
	for i, re := range uaRegexps {
		if re.MatchString(ua) {
			return uaSigs[i].Name
		}
	}
	return ""
}

func Spoofed(ua, ja4 string) bool {
	return UAFamily(ua) != "" && libraryTLS(TLSFamily(ja4))
}

func (c Config) noFingerprint(r ShieldRule) bool {
	return !c.Fingerprints && usesFingerprints(r)
}

func usesFingerprints(r ShieldRule) bool {
	return slices.ContainsFunc(r.Conditions, func(c ShieldCondition) bool {
		return c.Field == "ja4" || c.Field == "tls" || c.Field == "bot" && slices.Contains(c.Values, BotSpoofed)
	})
}

func (g *Guard) tlsHTTP(line func(int, string, ...any)) {
	line(0, "map $sh_ja4 $sh_tls {")
	line(1, "default %s;", TLSUnknown)
	line(1, "\"\" \"\";")
	for _, s := range tlsSigs {
		line(1, "%s %s;", quote("~"+s.Pattern), s.Name)
	}
	line(0, "}")
	var libs []string
	for _, s := range tlsSigs {
		if s.Kind == tlsLibrary && !slices.Contains(libs, s.Name) {
			libs = append(libs, s.Name)
		}
	}
	line(0, "map $sh_tls $sh_tls_lib {")
	line(1, "default \"\";")
	line(1, "%s $1;", quote("~^("+strings.Join(libs, "|")+")$"))
	line(0, "}")
}

func (g *Guard) spoofHTTP(line func(int, string, ...any)) {
	line(0, "map $http_user_agent $sh_ua_family {")
	line(1, "default \"\";")
	for _, s := range uaSigs {
		line(1, "%s %s;", quote("~"+s.Pattern), s.Name)
	}
	line(0, "}")
	line(0, "map \"$sh_ua_family:$sh_tls_lib\" $sh_spoof {")
	line(1, "default 0;")
	line(1, "\"~^[a-z]+:[a-z]+$\" 1;")
	line(0, "}")
}

func hasField(conds []ShieldCondition, field string) bool {
	return slices.ContainsFunc(conds, func(c ShieldCondition) bool { return c.Field == field })
}

func (g *Guard) fieldUsed(rules []int, field string) bool {
	return slices.ContainsFunc(rules, func(i int) bool { return hasField(g.cfg.Rules[i].Conditions, field) })
}
