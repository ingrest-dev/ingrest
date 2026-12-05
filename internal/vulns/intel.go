package vulns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	intelEvery = 20 * time.Hour
	kevFile    = "kev.json"
	epssFile   = "epss.json"
	maxIntel   = 64 << 20
	epssPage   = 100
)

type kevEntry struct {
	added      time.Time
	ransomware bool
}

type epssEntry struct {
	Score float64 `json:"s"`
	Pct   float64 `json:"p"`
}

type epssCache struct {
	FetchedAt time.Time            `json:"fetched_at"`
	Scores    map[string]epssEntry `json:"scores"`
	Checked   []string             `json:"checked"`
}

type intel struct {
	dir    string
	mu     sync.RWMutex
	loaded bool
	kev    map[string]kevEntry
	epss   map[string]epssEntry
}

func newIntel(dir string) *intel {
	return &intel{dir: dir, kev: map[string]kevEntry{}, epss: map[string]epssEntry{}}
}

func (i *intel) updatedAt() *time.Time {
	fi, err := os.Stat(filepath.Join(i.dir, kevFile))
	if err != nil {
		return nil
	}
	t := fi.ModTime().UTC()
	return &t
}

func (i *intel) lookup(id string) VulnIntel {
	i.mu.RLock()
	defer i.mu.RUnlock()
	out := VulnIntel{}
	if k, ok := i.kev[id]; ok {
		out.KEV, out.KEVRansomware = true, k.ransomware
		if !k.added.IsZero() {
			a := k.added
			out.KEVAdded = &a
		}
	}
	if e, ok := i.epss[id]; ok {
		out.EPSS, out.EPSSPercentile = e.Score, e.Pct
	}
	return out
}

func (i *intel) load() error {
	kev := map[string]kevEntry{}
	raw, err := os.ReadFile(filepath.Join(i.dir, kevFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		var doc struct {
			Vulnerabilities []struct {
				CveID      string `json:"cveID"`
				DateAdded  string `json:"dateAdded"`
				Ransomware string `json:"knownRansomwareCampaignUse"`
			} `json:"vulnerabilities"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("parse KEV: %w", err)
		}
		for _, v := range doc.Vulnerabilities {
			t, _ := time.Parse(time.DateOnly, v.DateAdded)
			kev[v.CveID] = kevEntry{added: t, ransomware: strings.EqualFold(v.Ransomware, "known")}
		}
	}
	cache, err := i.readEPSS()
	if err != nil {
		return err
	}
	i.mu.Lock()
	i.kev, i.epss, i.loaded = kev, cache.Scores, true
	i.mu.Unlock()
	return nil
}

func (i *intel) drop(kev, epss bool) error {
	var names []string
	if kev {
		names = append(names, kevFile, kevMetaFile)
	}
	if epss {
		names = append(names, epssFile)
	}
	removed := false
	for _, n := range names {
		err := os.Remove(filepath.Join(i.dir, n))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		removed = removed || err == nil
	}
	if !removed {
		return nil
	}
	return i.load()
}

func (i *intel) readEPSS() (epssCache, error) {
	c := epssCache{Scores: map[string]epssEntry{}}
	raw, err := os.ReadFile(filepath.Join(i.dir, epssFile))
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if json.Unmarshal(raw, &c) != nil {
		c = epssCache{}
	}
	if c.Scores == nil {
		c.Scores = map[string]epssEntry{}
	}
	return c, nil
}

func (i *intel) writeEPSS(c epssCache) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(filepath.Join(i.dir, epssFile), raw, 0o600)
}

func (s *Service) vulnIDs(ctx context.Context) ([]string, error) {
	rows, err := s.d.Store.Q.ListVulnFindings(ctx, db.ListVulnFindingsParams{NodeID: store.LocalNode, Statuses: []string{StatusOpen, StatusIgnored}})
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, r := range rows {
		if strings.HasPrefix(r.VulnID, "CVE-") && !seen[r.VulnID] {
			seen[r.VulnID] = true
			out = append(out, r.VulnID)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (s *Service) refreshEPSS(ctx context.Context, logf func(string, ...any)) error {
	ids, err := s.vulnIDs(ctx)
	if err != nil {
		return err
	}
	cache, err := s.intel.readEPSS()
	if err != nil {
		return err
	}
	full := s.d.Now().Sub(cache.FetchedAt) >= intelEvery
	todo := ids
	if !full {
		checked := map[string]bool{}
		for _, id := range cache.Checked {
			checked[id] = true
		}
		todo = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return checked[id] })
	}
	if len(todo) == 0 {
		return nil
	}
	logf("Fetching EPSS scores for %d CVEs", len(todo))
	scores := map[string]epssEntry{}
	for start := 0; start < len(todo); start += epssPage {
		page := todo[start:min(start+epssPage, len(todo))]
		got, err := s.fetchEPSS(ctx, page)
		if err != nil {
			return err
		}
		for k, v := range got {
			scores[k] = v
		}
	}
	if full {
		cache = epssCache{FetchedAt: s.d.Now(), Scores: scores, Checked: ids}
	} else {
		for k, v := range scores {
			cache.Scores[k] = v
		}
		cache.Checked = append(cache.Checked, todo...)
	}
	return s.intel.writeEPSS(cache)
}

func (s *Service) fetchEPSS(ctx context.Context, ids []string) (map[string]epssEntry, error) {
	u := s.d.EPSSURL + "?limit=" + strconv.Itoa(len(ids)) + "&cve=" + url.QueryEscape(strings.Join(ids, ","))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	var body struct {
		Data []struct {
			CVE        string `json:"cve"`
			EPSS       string `json:"epss"`
			Percentile string `json:"percentile"`
		} `json:"data"`
	}
	if err := s.getJSON(req, 8<<20, &body); err != nil {
		return nil, err
	}
	out := map[string]epssEntry{}
	for _, d := range body.Data {
		score, err1 := strconv.ParseFloat(d.EPSS, 64)
		pct, err2 := strconv.ParseFloat(d.Percentile, 64)
		if err1 == nil && err2 == nil {
			out[d.CVE] = epssEntry{Score: score, Pct: pct}
		}
	}
	return out, nil
}

func (s *Service) ensureIntel() {
	s.intel.mu.RLock()
	loaded := s.intel.loaded
	s.intel.mu.RUnlock()
	if !loaded {
		_ = s.intel.load()
	}
}
