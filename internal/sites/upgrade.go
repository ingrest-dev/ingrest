package sites

import (
	"cmp"
	"context"
	"regexp"
	"slices"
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

var (
	staticTryFiles = regexp.MustCompile(`^[ \t]*try_files \$uri \$uri/ (?:=404|/index\.html);$`)
	staticField    = regexp.MustCompile(`^# field: spec\.(?:static|locations\[\d+\]\.path)$`)
	routeField     = regexp.MustCompile(`^# field: spec\.locations\[\d+\]$`)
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
			out = append(out, indent+phpSourceGuard+" {", indent+"    "+phpGuardAction(spaFallback(strings.HasSuffix(l, "/index.html;"))), indent+"}")
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

func fastcgiHeads(bases ...string) []string {
	var heads []string
	for _, base := range bases {
		head, marked := "", false
		lines := strings.Split(base, "\n")
		for i, l := range lines {
			t := strings.TrimSpace(l)
			switch {
			case marked && strings.HasPrefix(t, "location "):
				head = t
			case i > 0 && head != "" && strings.HasPrefix(t, "fastcgi_pass ") && routeField.MatchString(strings.TrimSpace(lines[i-1])) && !slices.Contains(heads, head):
				heads = append(heads, head)
			}
			marked = staticField.MatchString(t)
		}
	}
	return heads
}

func addUploadGuard(text string, heads []string) string {
	if text == "" || len(heads) == 0 || strings.Contains(text, phpUploadGuard) {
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
		case block != "" && strings.HasPrefix(t, "fastcgi_pass "):
			out = append(out, indent+phpUploadGuard+" {", indent+"    return 404;", indent+"}")
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

func upgradeFile(f db.SiteFile) db.UpsertSiteFileParams {
	old := cmp.Or(generatedSoftware(f.Base), generatedSoftware(f.GenFrom))
	up := func(s string) string { return replaceSoftware(s, old) }
	if !strings.Contains(f.Base, "# field: spec.custom") {
		hidden, ban, php := !strings.Contains(f.Base, edge.HiddenVar), !strings.Contains(f.Base, edge.BanVar), !strings.Contains(f.Base, phpSourceGuard)
		uploads := !strings.Contains(f.Base, phpUploadGuard)
		heads, fcgi := staticHeads(f.Base, f.GenFrom), fastcgiHeads(f.Base, f.GenFrom)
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
			if uploads {
				s = addUploadGuard(s, fcgi)
			}
			for _, l := range edge.OldBanLines {
				s = strings.ReplaceAll(s, l, edge.BanLines[1])
			}
			return s
		}
	}
	out := db.UpsertSiteFileParams{SiteID: f.SiteID, Conf: up(f.Conf), Base: up(f.Base), Gen: f.Gen, GenFrom: up(f.GenFrom)}
	if strings.Contains(out.Base, phpFrontTry) {
		fronts := frontInserts(out.Base)
		out.Conf = addFrontLocations(out.Conf, fronts, false)
		out.Base = addFrontLocations(out.Base, fronts, true)
		if out.GenFrom != "" {
			out.GenFrom = addFrontLocations(out.GenFrom, frontInserts(out.GenFrom), true)
		}
	}
	return out
}

func upgradeStored(f SiteFile) SiteFile {
	up := upgradeFile(db.SiteFile{Conf: f.Conf, Base: f.Base, Gen: f.Gen, GenFrom: f.GenFrom})
	return SiteFile{Conf: up.Conf, Base: up.Base, Gen: up.Gen, GenFrom: up.GenFrom}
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
