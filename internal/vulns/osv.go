package vulns

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	osvBatch     = 500
	osvMaxBody   = 32 << 20
	osvMaxDetail = 300
	osvCacheTTL  = 24 * time.Hour
)

type osvPkg struct {
	purl, name, version, ecosystem, path string
	direct                               bool
}

type osvTarget struct {
	key  string
	role string
	pkgs []osvPkg
}

func osvPackages(tg target, rep *report) osvTarget {
	out := osvTarget{key: tg.key}
	for _, r := range rep.Results {
		if r.Class != "lang-pkgs" {
			continue
		}
		role := roleOf(tg, r.Type)
		if role != RoleRuntime {
			continue
		}
		out.role = role
		for _, p := range r.Packages {
			if p.Dev || p.Identifier.PURL == "" || p.Version == "" {
				continue
			}
			path := p.FilePath
			if path == "" {
				path = r.Target
			}
			out.pkgs = append(out.pkgs, osvPkg{purl: stripQualifiers(p.Identifier.PURL), name: p.Name, version: p.Version, ecosystem: r.Type, path: textx.Clip(path, 300), direct: p.Relationship == "direct"})
		}
	}
	return out
}

func stripQualifiers(purl string) string {
	if i := strings.IndexAny(purl, "?#"); i >= 0 {
		return purl[:i]
	}
	return purl
}

type osvVuln struct {
	ID        string     `json:"id"`
	Summary   string     `json:"summary"`
	Details   string     `json:"details"`
	Aliases   []string   `json:"aliases"`
	Published time.Time  `json:"published"`
	Withdrawn *time.Time `json:"withdrawn"`
	Severity  []struct {
		Type  string `json:"type"`
		Score string `json:"score"`
	} `json:"severity"`
	Affected []struct {
		Package struct {
			Name      string `json:"name"`
			Ecosystem string `json:"ecosystem"`
			PURL      string `json:"purl"`
		} `json:"package"`
		Ranges []struct {
			Events []map[string]string `json:"events"`
		} `json:"ranges"`
	} `json:"affected"`
	DatabaseSpecific struct {
		Severity string `json:"severity"`
	} `json:"database_specific"`
	References []struct {
		Type string `json:"type"`
		URL  string `json:"url"`
	} `json:"references"`
}

func (v *osvVuln) canonicalID() string {
	for _, a := range v.Aliases {
		if strings.HasPrefix(a, "CVE-") {
			return a
		}
	}
	return v.ID
}

func (v *osvVuln) severity() string {
	switch strings.ToUpper(v.DatabaseSpecific.Severity) {
	case "CRITICAL":
		return "critical"
	case "HIGH":
		return "high"
	case "MODERATE", "MEDIUM":
		return "medium"
	case "LOW":
		return "low"
	}
	return "unknown"
}

func (v *osvVuln) vector() string {
	for _, s := range v.Severity {
		if strings.HasPrefix(s.Type, "CVSS_V") {
			return s.Score
		}
	}
	return ""
}

func (v *osvVuln) fixed(purl string) string {
	base := purl
	if i := strings.LastIndex(base, "@"); i > 0 {
		base = base[:i]
	}
	var fixes []string
	for _, a := range v.Affected {
		if a.Package.PURL != "" && stripQualifiers(a.Package.PURL) != base {
			continue
		}
		for _, r := range a.Ranges {
			for _, e := range r.Events {
				if f := e["fixed"]; f != "" && !slices.Contains(fixes, f) {
					fixes = append(fixes, f)
				}
			}
		}
	}
	return strings.Join(fixes, ", ")
}

func (v *osvVuln) link() string {
	for _, r := range v.References {
		if r.Type == "ADVISORY" && webURL(r.URL) != "" {
			return r.URL
		}
	}
	return "https://osv.dev/vulnerability/" + url.PathEscape(v.ID)
}

type osvCached struct {
	at time.Time
	v  *osvVuln
}

func (s *Service) osvPost(ctx context.Context, path string, body any, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.d.OSVURL+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return s.getJSON(req, osvMaxBody, out)
}

func webURL(v string) string {
	u, err := url.Parse(strings.TrimSpace(v))
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" {
		return ""
	}
	return u.String()
}

func (s *Service) pruneOSVCache() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, c := range s.osvCache {
		if s.d.Now().Sub(c.at) >= osvCacheTTL {
			delete(s.osvCache, id)
		}
	}
}

func (s *Service) osvFresh(id string) *osvVuln {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.osvCache[id]; ok && s.d.Now().Sub(c.at) < osvCacheTTL {
		return c.v
	}
	return nil
}

func (s *Service) osvDetail(ctx context.Context, id string) (*osvVuln, error) {
	if v := s.osvFresh(id); v != nil {
		return v, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.d.OSVURL+"/v1/vulns/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, err
	}
	var v osvVuln
	if err := s.getJSON(req, osvMaxBody, &v); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.osvCache[id] = osvCached{at: s.d.Now(), v: &v}
	s.mu.Unlock()
	return &v, nil
}

func (s *Service) checkOSV(ctx context.Context, queue []osvTarget, logf func(string, ...any)) error {
	s.pruneOSVCache()
	uniq := map[string]bool{}
	var purls []string
	for _, t := range queue {
		for _, p := range t.pkgs {
			k := p.purl + "@" + p.version
			if strings.Contains(p.purl, "@") {
				k = p.purl
			}
			if !uniq[k] {
				uniq[k] = true
				purls = append(purls, k)
			}
		}
	}
	if len(purls) == 0 {
		return nil
	}
	hits := map[string][]string{}
	for start := 0; start < len(purls); start += osvBatch {
		end := min(start+osvBatch, len(purls))
		type query struct {
			Package struct {
				PURL string `json:"purl"`
			} `json:"package"`
		}
		qs := make([]query, 0, end-start)
		for _, p := range purls[start:end] {
			var q query
			q.Package.PURL = p
			qs = append(qs, q)
		}
		var res struct {
			Results []struct {
				Vulns []struct {
					ID string `json:"id"`
				} `json:"vulns"`
			} `json:"results"`
		}
		if err := s.osvPost(ctx, "/v1/querybatch", map[string]any{"queries": qs}, &res); err != nil {
			return err
		}
		for i, r := range res.Results {
			if start+i >= len(purls) {
				break
			}
			for _, v := range r.Vulns {
				hits[purls[start+i]] = append(hits[purls[start+i]], v.ID)
			}
		}
	}
	var ids []string
	for _, list := range hits {
		ids = append(ids, list...)
	}
	slices.Sort(ids)
	details := map[string]*osvVuln{}
	var fetchErr error
	fetched := 0
	for _, id := range slices.Compact(ids) {
		if v := s.osvFresh(id); v != nil {
			details[id] = v
			continue
		}
		if fetched >= osvMaxDetail {
			continue
		}
		fetched++
		v, err := s.osvDetail(ctx, id)
		if err != nil {
			fetchErr = err
			continue
		}
		details[id] = v
	}
	added := 0
	for _, t := range queue {
		row, err := s.d.Store.Q.GetVulnTargetByKey(ctx, db.GetVulnTargetByKeyParams{NodeID: store.LocalNode, Key: t.key})
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return err
		}
		cur, complete := map[string]db.VulnFinding{}, true
		for _, p := range t.pkgs {
			k := p.purl + "@" + p.version
			if strings.Contains(p.purl, "@") {
				k = p.purl
			}
			for _, id := range hits[k] {
				v := details[id]
				if v == nil {
					complete = false
					continue
				}
				if v.Withdrawn != nil {
					continue
				}
				f := db.VulnFinding{
					VulnID: v.canonicalID(), Source: SourceOSV, Pkg: p.name, Version: p.version, PkgPath: p.path, Ecosystem: p.ecosystem,
					Class: "lang-pkgs", Role: t.role, Severity: v.severity(), CvssVector: v.vector(), Title: textx.Clip(v.Summary, 300), Description: textx.Clip(v.Details, maxText),
					FixedVersion: textx.Clip(v.fixed(k), 200), Url: textx.Clip(v.link(), 500),
				}
				if p.direct {
					f.Direct = 1
				}
				if !v.Published.IsZero() {
					f.Published = sql.NullTime{Time: v.Published.UTC(), Valid: true}
				}
				cur[findingKey(f.VulnID, f.Pkg, f.Version, f.PkgPath)] = f
			}
		}
		before := len(cur)
		err = s.d.Store.Tx(ctx, func(q *db.Queries) error { return applyFindings(ctx, q, row.ID, cur, SourceOSV, complete) })
		if err != nil {
			return err
		}
		added += before
	}
	logf("OSV: %d packages checked, %d advisories matched", len(purls), added)
	return fetchErr
}
