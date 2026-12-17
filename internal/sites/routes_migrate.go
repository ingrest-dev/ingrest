package sites

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type legacyLocation struct {
	Location
	Root    string          `json:"root"`
	SPA     bool            `json:"spa"`
	URL     string          `json:"url"`
	Status  int             `json:"status"`
	Body    string          `json:"body"`
	Headers []Header        `json:"headers"`
	Browser json.RawMessage `json:"browser_cache"`
	Raw     string          `json:"raw"`
}

func (l legacyLocation) fits() bool {
	extra := l.Root != "" || l.SPA || l.URL != "" || l.Status != 0 || l.Body != "" || len(l.Headers) > 0 ||
		(len(l.Browser) > 0 && string(l.Browser) != "null") || l.Raw != ""
	switch l.Action {
	case "proxy", "fastcgi":
		return !extra && l.Access == nil
	case "inherit":
		return !extra
	}
	return false
}

type legacyBrowser struct {
	Expires   string `json:"expires"`
	Immutable bool   `json:"immutable"`
}

func (r Renderer) legacyText(s Site, l legacyLocation) string {
	r.Guard = nil
	var w writer
	switch l.Match {
	case "exact":
		w.open("location = %s", locPath(l.Path))
	case "regex":
		w.open("location ~ %s", quote(l.Path))
	default:
		w.open("location %s", locPath(l.Path))
	}
	if l.MaxBodySize != "" {
		w.line("client_max_body_size %s;", l.MaxBodySize)
	}
	var b legacyBrowser
	browser := len(l.Browser) > 0 && string(l.Browser) != "null" && json.Unmarshal(l.Browser, &b) == nil
	var extra []Header
	if c := l.Cache; c != nil && c.StatusHeader && (s.Spec.Cache == nil || !s.Spec.Cache.StatusHeader) {
		extra = append(extra, Header{Name: "X-Cache-Status", Value: "$upstream_cache_status"})
	}
	if len(l.Headers) > 0 || len(extra) > 0 || b.Immutable {
		hs := r.serverHeaders(s)
		var own []Header
		for _, h := range l.Headers {
			i := slices.IndexFunc(pageHeaderOrder, func(p Header) bool { return strings.EqualFold(p.Name, h.Name) })
			if i < 0 {
				own = append(own, h)
				continue
			}
			w.line("set %s %s;", pageHeaderOrder[i].Value, quote(h.Value))
			if !slices.ContainsFunc(hs, func(x Header) bool { return x.Name == pageHeaderOrder[i].Name }) {
				hs = append(hs, pageHeaderOrder[i])
			}
		}
		r.headers(&w, "spec.headers", hs)
		r.headers(&w, "spec.raw", own)
		r.headers(&w, "spec.raw", extra)
		if b.Immutable {
			w.line("add_header Cache-Control \"public, immutable\";")
		}
	}
	if browser {
		expires := "off"
		switch b.Expires {
		case "no-cache":
			expires = "epoch"
		default:
			if term, ok := browserTerm(b.Expires); ok && term != "" {
				expires = term
			}
		}
		w.line("expires %s;", expires)
		kind := ""
		switch {
		case l.Action == "proxy" || (l.Action == "inherit" && s.Type == TypeProxy):
			kind = "proxy"
		case l.Action == "fastcgi":
			kind = "fastcgi"
		}
		if kind != "" {
			w.line("%s_hide_header Cache-Control;", kind)
			w.line("%s_hide_header Expires;", kind)
		}
	}
	access := cmp.Or(l.Access, s.Spec.Access)
	if l.Access != nil {
		r.access(&w, s, "spec.raw", l.Access, s.Spec.Access)
	}
	switch l.Action {
	case "proxy":
		r.proxy(&w, s, proxyPass{upstream: l.Upstream}, l.ProxyTuning, locationCache(s, l.Location), access)
	case "fastcgi":
		r.fastcgi(&w, s, l.Location)
	case "inherit":
		r.mainHandler(&w, s, access, locationCache(s, l.Location), !browser)
	case "static":
		if !browser {
			staticMark(&w, s)
		}
		if l.Root != "" || s.Type != TypeStatic {
			w.line("root %s;", r.root(s, l.Root))
		}
		serveFiles(&w, spaFallback(l.SPA))
	case "redirect":
		w.line("return %d %s;", cmp.Or(l.Status, 301), quote(l.URL))
	case "return":
		if l.Body != "" {
			w.line("default_type text/plain;")
			w.line("return %d %s;", l.Status, quote(l.Body))
		} else {
			w.line("return %d;", l.Status)
		}
	}
	w.raw("spec.raw", l.Raw)
	w.close()
	return strings.TrimSpace(nginxconf.StripMarkers(w.b.String()))
}

func legacyRoutes(specJSON []byte, conf string, text func(Spec, legacyLocation) string) (Spec, []string, bool, error) {
	var spec Spec
	if err := json.Unmarshal(specJSON, &spec); err != nil {
		return spec, nil, false, err
	}
	var old struct {
		Locations []legacyLocation `json:"locations"`
	}
	if err := json.Unmarshal(specJSON, &old); err != nil {
		return spec, nil, false, err
	}
	if !slices.ContainsFunc(old.Locations, func(l legacyLocation) bool { return !l.fits() }) {
		return spec, nil, false, nil
	}
	f, err := nginxconf.ParseString(conf)
	if err != nil {
		f = nil
	}
	rebuild := f == nil || mainServer(f) == nil || spec.Maintenance
	type block struct {
		at   int
		text string
	}
	var blocks []block
	var moved []string
	spec.Locations = nil
	for _, l := range old.Locations {
		if l.fits() {
			spec.Locations = append(spec.Locations, l.Location)
			continue
		}
		name := strings.TrimSpace(map[string]string{"exact": "=", "regex": "~"}[l.Match] + " " + l.Path)
		if f != nil {
			if n := locationNode(f, l.Location); n != nil {
				blocks = append(blocks, block{n.Start, f.NodeText(n)})
				moved = append(moved, name)
				continue
			}
		}
		if !rebuild {
			continue
		}
		moved = append(moved, name)
		at := -1
		if len(blocks) > 0 {
			at = blocks[len(blocks)-1].at
		}
		blocks = append(blocks, block{at, text(spec, l)})
	}
	slices.SortStableFunc(blocks, func(a, b block) int { return cmp.Compare(a.at, b.at) })
	parts := make([]string, 0, len(blocks)+1)
	for _, b := range blocks {
		parts = append(parts, b.text)
	}
	if spec.Raw != "" {
		parts = append(parts, spec.Raw)
	}
	spec.Raw = strings.Join(parts, "\n")
	return spec, moved, true, nil
}

func (s *Service) migrateRoutes(ctx context.Context) error {
	rows, err := s.st.Q.ListSites(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	files, err := s.loadFiles(ctx)
	if err != nil {
		return err
	}
	r, err := s.renderer(ctx)
	if err != nil {
		return err
	}
	return s.st.Tx(ctx, func(q *db.Queries) error {
		for _, row := range rows {
			spec, moved, ok, err := legacyRoutes([]byte(row.Spec), files[row.ID].Conf, func(sp Spec, l legacyLocation) string {
				return r.legacyText(Site{Name: row.Name, Type: Type(row.Type), Spec: sp}, l)
			})
			if err != nil {
				return fmt.Errorf("site %s: %w", row.Name, err)
			}
			if !ok {
				continue
			}
			b, err := json.Marshal(spec)
			if err != nil {
				return err
			}
			if _, err := q.UpdateSite(ctx, db.UpdateSiteParams{Type: row.Type, Enabled: row.Enabled, Spec: string(b), UpdatedAt: time.Now().UTC(), ID: row.ID}); err != nil {
				return err
			}
			if len(moved) > 0 {
				slog.Info("site routes moved to raw directives", "site", row.Name, "routes", moved)
			}
		}
		return nil
	})
}
