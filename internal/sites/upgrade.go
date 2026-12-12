package sites

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/nginxconf"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var serverSoftware = regexp.MustCompile(`(?m)^([ \t]*fastcgi_param[ \t]+SERVER_SOFTWARE[ \t]+)([A-Za-z][\w.-]*);`)

func generatedSoftware(base string) string {
	if m := serverSoftware.FindStringSubmatch(base); m != nil && m[2] != "nginx" {
		return m[2]
	}
	return ""
}

func replaceSoftware(s, old string) string {
	if old == "" {
		return s
	}
	return serverSoftware.ReplaceAllStringFunc(s, func(line string) string {
		m := serverSoftware.FindStringSubmatch(line)
		if m[2] != old {
			return line
		}
		return m[1] + "nginx;"
	})
}

var acmeLine = regexp.MustCompile(`^([ \t]*)location \^~ /\.well-known/acme-challenge/ \{$`)

func addHiddenGuard(text string) string {
	if text == "" || strings.Contains(text, edge.HiddenVar) {
		return text
	}
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines)+3)
	site := false
	for _, l := range lines {
		switch t := strings.TrimSpace(l); {
		case t == "server {":
			site = false
		case strings.HasPrefix(t, "set $ingrest_site "):
			site = true
		}
		if m := acmeLine.FindStringSubmatch(l); m != nil && site {
			out = append(out, m[1]+"if ("+edge.HiddenVar+") {", m[1]+"    return 404;", m[1]+"}")
			site = false
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

func addBanGuard(text string) string {
	if text == "" || strings.Contains(text, edge.BanVar) {
		return text
	}
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines)+len(edge.BanLines))
	site := false
	for _, l := range lines {
		out = append(out, l)
		switch t := strings.TrimSpace(l); {
		case t == "server {":
			site = false
		case strings.HasPrefix(t, "set $ingrest_site "):
			site = true
		case site && strings.HasPrefix(t, "set $shield "):
			indent := l[:len(l)-len(strings.TrimLeft(l, " \t"))]
			for _, b := range edge.BanLines {
				out = append(out, indent+b)
			}
			site = false
		}
	}
	return strings.Join(out, "\n")
}

var (
	staticTryFiles = regexp.MustCompile(`^[ \t]*try_files \$uri \$uri/ (?:=404|/index\.html);$`)
	staticField    = regexp.MustCompile(`^# field: spec\.(?:static|locations\[\d+\]\.path)$`)
)

func staticHeads(bases ...string) []string {
	var heads []string
	for _, base := range bases {
		marked := false
		for l := range strings.SplitSeq(base, "\n") {
			t := strings.TrimSpace(l)
			if marked && strings.HasPrefix(t, "location ") && !slices.Contains(heads, t) {
				heads = append(heads, t)
			}
			marked = staticField.MatchString(t)
		}
	}
	return heads
}

func addPHPGuard(text string, heads []string) string {
	if text == "" || len(heads) == 0 || strings.Contains(text, phpSourceGuard) {
		return text
	}
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines)+3*len(heads))
	block := ""
	for _, l := range lines {
		t := strings.TrimSpace(l)
		indent := l[:len(l)-len(strings.TrimLeft(l, " \t"))]
		switch {
		case block == "" && slices.Contains(heads, t):
			block = indent + "}"
		case block != "" && l == block:
			block = ""
		case block != "" && staticTryFiles.MatchString(l):
			out = append(out, indent+phpSourceGuard+" {", indent+"    "+phpGuardAction(strings.HasSuffix(l, "/index.html;")), indent+"}")
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

var accessField = regexp.MustCompile(`(?m)^[ \t]*# field: spec\.locations\[\d+\]\.access$`)

func accessPaths(bases ...string) []string {
	var paths []string
	for _, base := range bases {
		f, err := nginxconf.ParseString(base)
		if err != nil {
			continue
		}
		for _, n := range fileLocations(f) {
			if v := n.Values(); len(v) == 1 && accessField.MatchString(f.Text(n)) && !slices.Contains(paths, v[0]) {
				paths = append(paths, v[0])
			}
		}
	}
	return paths
}

func guardAccessPaths(text string, paths []string) string {
	for _, p := range paths {
		f, err := nginxconf.ParseString(text)
		if err != nil {
			return text
		}
		locs := fileLocations(f)
		i := slices.IndexFunc(locs, func(n *node) bool { return slices.Equal(n.Values(), []string{p}) })
		if i < 0 {
			continue
		}
		n := locs[i]
		indent := f.Indent(n) + "    "
		var b strings.Builder
		for _, r := range locs {
			if regexLocation(r) {
				b.WriteString(indent + strings.ReplaceAll(f.NodeText(r), "\n", "\n"+indent) + "\n")
			}
		}
		at, lead := n.Close, "\n"
		if ls := strings.LastIndexByte(string(f.Src[:n.Close]), '\n') + 1; strings.TrimSpace(string(f.Src[ls:n.Close])) == "" {
			at, lead = ls, ""
		} else if b.Len() > 0 {
			b.WriteString(f.Indent(n))
		}
		if b.Len() > 0 {
			if f, err = f.Splice(at, at, lead+b.String()); err != nil {
				return text
			}
		}
		if f, err = f.Splice(n.Args[0].Start, n.Args[0].Start, "^~ "); err != nil {
			return text
		}
		text = f.String()
	}
	return text
}

func upgradeFile(f db.SiteFile) db.UpsertSiteFileParams {
	old := cmp.Or(generatedSoftware(f.Base), generatedSoftware(f.GenFrom))
	up := func(s string) string { return replaceSoftware(s, old) }
	if !strings.Contains(f.Base, "# field: spec.custom") {
		hidden, ban, php := !strings.Contains(f.Base, edge.HiddenVar), !strings.Contains(f.Base, edge.BanVar), !strings.Contains(f.Base, phpSourceGuard)
		heads := staticHeads(f.Base, f.GenFrom)
		paths := accessPaths(f.Base, f.GenFrom)
		up = func(s string) string {
			s = replaceSoftware(s, old)
			if hidden {
				s = addHiddenGuard(s)
			}
			if ban {
				s = addBanGuard(s)
			}
			if php {
				s = addPHPGuard(s, heads)
			}
			s = guardAccessPaths(s, paths)
			for _, l := range edge.OldBanLines {
				s = strings.ReplaceAll(s, l, edge.BanLines[1])
			}
			return s
		}
	}
	return db.UpsertSiteFileParams{SiteID: f.SiteID, Conf: up(f.Conf), Base: up(f.Base), Gen: f.Gen, GenFrom: up(f.GenFrom)}
}

func (s *Service) upgradeFiles(ctx context.Context) error {
	rows, err := s.st.Q.ListSiteFiles(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	return s.st.Tx(ctx, func(q *db.Queries) error {
		for _, r := range rows {
			next := upgradeFile(r)
			if next.Conf == r.Conf && next.Base == r.Base && next.GenFrom == r.GenFrom {
				continue
			}
			if err := q.UpsertSiteFile(ctx, next); err != nil {
				return err
			}
		}
		return nil
	})
}
