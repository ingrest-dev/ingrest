package sites

import (
	"cmp"
	"regexp"
	"slices"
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

func frontPaths(p string) (guarded, glued string) {
	return frontScript + p, frontScript + strings.TrimPrefix(p, "/")
}

func frontProtected(s Site, l Location) bool {
	return frontGuardable(s, l) && (l.Access != nil || slices.ContainsFunc(s.Spec.Locations, func(o Location) bool {
		return o.Access != nil && frontOpens(o.Path, l.Path) && cmp.Or(o.Match, "prefix") == "prefix" && frontGuardable(s, o)
	}))
}

func frontOpens(guarded, p string) bool { return p != guarded && strings.HasPrefix(p, guarded) }

func frontGuardable(s Site, l Location) bool {
	m := cmp.Or(l.Match, "prefix")
	if !frontOn(s) || l.Action != "inherit" || m == "regex" || l.Path == "/" || strings.HasPrefix(l.Path, frontScript) {
		return false
	}
	guarded, glued := frontPaths(l.Path)
	taken := func(match, p string) bool { return match == m && (p == guarded || p == glued) }
	return !slices.ContainsFunc(s.Spec.Locations, func(o Location) bool { return taken(cmp.Or(o.Match, "prefix"), o.Path) }) &&
		!slices.ContainsFunc(rawLocations(s.Spec.Raw), func(n *node) bool {
			match, p, ok := rawLocation(n)
			return ok && taken(match, p)
		})
}

func (r Renderer) frontLocations(w *writer, s Site, field string, l Location, utf8 bool) {
	if !frontProtected(s, l) {
		return
	}
	guarded, glued := frontPaths(l.Path)
	l.Path = guarded
	r.location(w, s, field, l, utf8)
	w.field(field + ".path")
	w.b.WriteString(nginxconf.IndentLines(frontGlued(l.Match, glued), strings.Repeat("    ", w.depth)) + "\n")
}

func frontGlued(match, p string) string {
	mod := "^~"
	if match == "exact" {
		mod = "="
	}
	return "location " + mod + " " + locPath(p) + " {\n    return 404;\n}"
}

func frontLocation(s *Site, n *node) bool {
	mod, p := locationParts(n.Values())
	return frontOn(*s) && slices.ContainsFunc(s.Spec.Locations, func(l Location) bool {
		guarded, glued := frontPaths(l.Path)
		return l.Action == "inherit" && (mod == "=") == (l.Match == "exact") && (p == guarded || p == glued)
	})
}

type frontInsert struct {
	after, text string
	paths       []string
}

func hasPath(locs []*node, paths ...string) bool {
	return slices.ContainsFunc(locs, func(n *node) bool {
		_, p := locationParts(n.Values())
		return slices.Contains(paths, p)
	})
}

func frontInserts(base string) []frontInsert {
	f, err := nginxconf.ParseString(base)
	if err != nil {
		return nil
	}
	locs := fileLocations(f)
	guardable := func(n *node) bool {
		mod, p := locationParts(n.Values())
		body, inner := n.Block, shellInner(n)
		if inner != nil {
			body = inner.Block
		}
		fb, _ := fallbackOf(body)
		guarded, glued := frontPaths(p)
		return strings.HasPrefix(f.Tag(n), "spec.locations[") && (inner != nil || mod == "=") && fb == fallbackPHP &&
			p != "/" && !strings.HasPrefix(p, frontScript) && !hasPath(locs, guarded, glued)
	}
	shut := func(n *node) bool { return slices.ContainsFunc(n.Block, isAccess) }
	var out []frontInsert
	for _, n := range locs {
		mod, p := locationParts(n.Values())
		if !guardable(n) || !shut(n) && !slices.ContainsFunc(locs, func(o *node) bool {
			_, above := locationParts(o.Values())
			return frontOpens(above, p) && shellInner(o) != nil && shut(o) && guardable(o)
		}) {
			continue
		}
		tag, inner := f.Tag(n), shellInner(n)
		guarded, glued := frontPaths(p)
		text := f.NodeText(n)
		match := "exact"
		if inner != nil {
			match = "prefix"
			text = strings.Replace(text, "    location "+inner.Args[0].Raw+" {", "    location "+locPath(guarded)+" {", 1)
		}
		_, rest, _ := strings.Cut(text, "{")
		text = "location " + mod + " " + locPath(guarded) + " {" + rest
		out = append(out, frontInsert{after: locKey(n), paths: []string{guarded, glued}, text: nginxconf.Marker + tag + "\n" + text + "\n" + nginxconf.Marker + tag + "\n" + frontGlued(match, glued)})
	}
	return out
}

func addFrontLocations(text string, add []frontInsert, marked bool) string {
	for _, a := range add {
		f, err := nginxconf.ParseString(text)
		if err != nil {
			return text
		}
		locs := fileLocations(f)
		i := slices.IndexFunc(locs, func(n *node) bool { return locKey(n) == a.after })
		if i < 0 || hasPath(locs, a.paths...) {
			continue
		}
		block := a.text
		if !marked {
			block = nginxconf.StripMarkers(block)
		}
		if f, err = f.Insert(locs[i].Parent, locs[i], block); err != nil {
			return text
		}
		text = f.String()
	}
	return text
}
