package analytics

import (
	"context"
	"sort"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	countryBaselineDays = 30
	countryMinHistory   = 7
)

type NewCountry struct {
	Country  string
	Requests int64
}

func (s *Service) NewCountries(ctx context.Context, minRequests int64) (map[string][]NewCountry, error) {
	today := dayOf(s.now())
	first, err := s.st.Q.TopFirstDays(ctx, KindCountries)
	if err != nil {
		return nil, err
	}
	eligible := map[string]bool{}
	for _, f := range first {
		if f.FirstDay <= today-countryMinHistory {
			eligible[f.Site] = true
		}
	}
	if len(eligible) == 0 {
		return map[string][]NewCountry{}, nil
	}
	seen, err := s.st.Q.TopKeysRange(ctx, db.TopKeysRangeParams{Kind: KindCountries, FromDay: today - countryBaselineDays, ToDay: today})
	if err != nil {
		return nil, err
	}
	known := map[string]map[string]bool{}
	for _, r := range seen {
		if known[r.Site] == nil {
			known[r.Site] = map[string]bool{}
		}
		known[r.Site][r.Key] = true
	}
	now, err := s.st.Q.TopKeysRange(ctx, db.TopKeysRangeParams{Kind: KindCountries, FromDay: today, ToDay: today + 1})
	if err != nil {
		return nil, err
	}
	out := map[string][]NewCountry{}
	for _, r := range now {
		if !eligible[r.Site] || r.Key == "" || r.Key == OtherKey || known[r.Site][r.Key] || r.Total < minRequests {
			continue
		}
		out[r.Site] = append(out[r.Site], NewCountry{Country: r.Key, Requests: r.Total})
	}
	for _, list := range out {
		sort.Slice(list, func(i, j int) bool { return list[i].Requests > list[j].Requests })
	}
	return out, nil
}
