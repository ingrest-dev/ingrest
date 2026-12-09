package sites

import (
	"cmp"
	"context"
	"regexp"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/edge"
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

func upgradeFile(f db.SiteFile) db.UpsertSiteFileParams {
	old := cmp.Or(generatedSoftware(f.Base), generatedSoftware(f.GenFrom))
	up := func(s string) string { return replaceSoftware(s, old) }
	if !strings.Contains(f.Base, "# field: spec.custom") {
		hidden, ban := !strings.Contains(f.Base, edge.HiddenVar), !strings.Contains(f.Base, edge.BanVar)
		up = func(s string) string {
			s = replaceSoftware(s, old)
			if hidden {
				s = addHiddenGuard(s)
			}
			if ban {
				s = addBanGuard(s)
			}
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
