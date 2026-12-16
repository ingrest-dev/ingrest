package hints

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/shield"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const cacheFor = 10 * time.Minute

type Deps struct {
	Store   *store.Store
	LogDir  string
	Site    func(ctx context.Context, id string) (sites.Site, error)
	Shield  func(ctx context.Context, site sites.Site) (ShieldView, error)
	QUIC    func(ctx context.Context) bool
	Now     func() time.Time
	MaxScan int64
}

type SiteHintWindow struct {
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	Requests int64     `json:"requests" doc:"Requests of the site read from the access logs, without health probes, panel scans and loopback clients"`
	Partial  bool      `json:"partial" doc:"The scan stopped at its size or time limit before reaching the start of the window"`
}

type SiteHints struct {
	Items     []SiteRecommendation `json:"items"`
	Hidden    []SiteRecommendation `json:"hidden" doc:"Recommendations that still apply but were hidden"`
	Window    SiteHintWindow       `json:"window"`
	ScannedAt time.Time            `json:"scanned_at"`
	Enough    bool                 `json:"enough" doc:"False below the minimum number of requests: there is too little traffic to recommend anything"`
	Unchecked []string             `json:"unchecked,omitempty" enum:"ready_copies,asset_cache,images,cache_low" doc:"Checks left out because the site does not log successful static file requests"`
}

type cached struct {
	at      time.Time
	seq     uint64
	traffic *Traffic
}

type Service struct {
	d     Deps
	scan  sync.Mutex
	mu    sync.Mutex
	seq   uint64
	cache map[string]cached
}

func NewService(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Service{d: d, cache: map[string]cached{}}
}

func (s *Service) lookup(id string) (cached, bool, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.cache[id]
	return c, ok, s.seq
}

func (s *Service) traffic(ctx context.Context, site sites.Site, refresh bool) (cached, error) {
	c, ok, asked := s.lookup(site.ID)
	if ok && !refresh && s.d.Now().Sub(c.at) < cacheFor {
		return c, nil
	}
	s.scan.Lock()
	defer s.scan.Unlock()
	if err := ctx.Err(); err != nil {
		return cached{}, err
	}
	if c, ok, _ = s.lookup(site.ID); ok && (c.seq > asked || !refresh && s.d.Now().Sub(c.at) < cacheFor) {
		return c, nil
	}
	t, err := scanner{dir: s.d.LogDir, now: s.d.Now, limit: s.d.MaxScan}.scan(ctx, site.Name)
	if err != nil {
		return cached{}, err
	}
	t.compact()
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, v := range s.cache {
		if s.d.Now().Sub(v.at) >= cacheFor {
			delete(s.cache, id)
		}
	}
	s.seq++
	c = cached{at: s.d.Now(), seq: s.seq, traffic: t}
	s.cache[site.ID] = c
	return c, nil
}

func (s *Service) Get(ctx context.Context, id string, refresh bool) (*SiteHints, error) {
	site, err := s.d.Site(ctx, id)
	if err != nil {
		return nil, err
	}
	if site.Type == sites.TypeStream || site.Type == sites.TypeRedirect {
		now := s.d.Now()
		return &SiteHints{Items: []SiteRecommendation{}, Hidden: []SiteRecommendation{}, ScannedAt: now, Window: SiteHintWindow{From: now, To: now}}, nil
	}
	c, err := s.traffic(ctx, site, refresh)
	if err != nil {
		return nil, err
	}
	var view ShieldView
	if s.d.Shield != nil {
		if view, err = s.d.Shield(ctx, site); err != nil {
			return nil, err
		}
	}
	hidden, err := s.d.Store.Q.ListSiteHintHidden(ctx, site.ID)
	if err != nil {
		return nil, err
	}
	out := &SiteHints{
		Items: []SiteRecommendation{}, Hidden: []SiteRecommendation{}, ScannedAt: c.at, Enough: c.traffic.Requests >= MinRequests, Unchecked: unchecked(site),
		Window: SiteHintWindow{From: c.traffic.From, To: c.traffic.To, Requests: c.traffic.Requests, Partial: c.traffic.Partial},
	}
	for _, r := range Recommend(Input{Site: site, Traffic: c.traffic, Shield: view, QUIC: s.d.QUIC == nil || s.d.QUIC(ctx)}) {
		if slices.Contains(hidden, r.Key) {
			out.Hidden = append(out.Hidden, r)
		} else {
			out.Items = append(out.Items, r)
		}
	}
	return out, nil
}

func (s *Service) SetHidden(ctx context.Context, id, key string, hidden bool) error {
	site, err := s.d.Site(ctx, id)
	if err != nil {
		return err
	}
	if hidden {
		return s.d.Store.Q.HideSiteHint(ctx, db.HideSiteHintParams{SiteID: site.ID, Key: key, HiddenAt: store.Now()})
	}
	return s.d.Store.Q.ShowSiteHint(ctx, db.ShowSiteHintParams{SiteID: site.ID, Key: key})
}

func ShieldFor(cfg shield.Config, site sites.Site) ShieldView {
	v := ShieldView{On: cfg.Mode(site.ID) != shield.ModeOff, Presets: map[string]bool{}, Custom: map[string]bool{}}
	scopes := map[string][]string{}
	for _, r := range cfg.Rules {
		if r.Managed == "" || r.Orphaned {
			continue
		}
		key := shield.PresetOf(r.Managed)
		if len(r.Sites) == 0 || slices.Contains(r.Sites, site.ID) {
			v.Presets[key] = true
		}
		got := slices.Sorted(slices.Values(r.Sites))
		if prev, seen := scopes[key]; r.Disabled || r.LogOnly || len(r.Sites) == 0 || seen && !slices.Equal(prev, got) {
			v.Custom[key] = true
		}
		scopes[key] = got
	}
	return v
}
