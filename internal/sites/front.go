package sites

import (
	"regexp"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
)

func locationParts(v []string) (mod, p string) {
	switch len(v) {
	case 2:
		return v[0], v[1]
	case 1:
		for _, m := range []string{"=", "~*", "^~", "~"} {
			if rest, ok := strings.CutPrefix(v[0], m); ok && rest != "" {
				return m, rest
			}
		}
		return "", v[0]
	}
	return "?", ""
}

func pickLocation(block []*node, uri string) (n *node, final, known bool) {
	var prefix *node
	caret, best := false, -1
	for _, c := range block {
		if c.Name != "location" {
			continue
		}
		switch mod, p := locationParts(c.Values()); mod {
		case "=":
			if p == uri {
				return c, true, true
			}
		case "", "^~":
			if strings.HasPrefix(uri, p) && len(p) > best {
				prefix, best, caret = c, len(p), mod == "^~"
			}
		}
	}
	cur := prefix
	if prefix != nil {
		in, fin, ok := pickLocation(prefix.Block, uri)
		switch {
		case !ok:
			return nil, false, false
		case fin:
			return in, true, true
		case in != nil:
			cur = in
		}
	}
	if caret {
		return cur, false, true
	}
	for _, c := range block {
		if c.Name != "location" {
			continue
		}
		mod, p := locationParts(c.Values())
		if mod != "~" && mod != "~*" {
			continue
		}
		if mod == "~*" {
			p = "(?i)" + p
		}
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, false, false
		}
		if !re.MatchString(uri) {
			continue
		}
		in, _, ok := pickLocation(c.Block, uri)
		if !ok {
			return nil, false, false
		}
		if in != nil {
			return in, true, true
		}
		return c, true, true
	}
	return cur, false, true
}

func frontShadow(conf string) (n *node, reaches, known bool) {
	f, err := nginxconf.ParseString(conf)
	if err != nil {
		return nil, false, false
	}
	server := mainServer(f)
	if server == nil {
		return nil, false, false
	}
	n, _, known = pickLocation(server.Block, frontScript)
	if !known {
		return nil, false, false
	}
	return n, n != nil && passesFastCGI(n.Block), true
}

func frontOn(s Site) bool {
	sp := s.Spec
	return s.Type == TypeStatic && sp.Static != nil && sp.Static.FrontController && sp.Custom == ""
}

func frontBlocked(s Site, conf string) *SiteFrontBlock {
	if !frontOn(s) || s.Spec.Maintenance {
		return nil
	}
	n, reaches, known := frontShadow(conf)
	switch {
	case !known || reaches:
		return nil
	case n == nil:
		return &SiteFrontBlock{}
	}
	return &SiteFrontBlock{Location: strings.Join(n.Values(), " "), Line: n.Line}
}
