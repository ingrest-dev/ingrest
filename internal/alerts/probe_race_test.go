package alerts

import (
	"fmt"
	"testing"
	"time"
)

func TestProbeAllMixesReusedAndFreshResults(t *testing.T) {
	s := newTestService(t, Deps{ProbeHost: "127.0.0.1"})
	now := time.Now()
	var sites []SiteTarget
	for i := range 24 {
		name := fmt.Sprintf("site%d", i)
		sites = append(sites, SiteTarget{ID: name, Name: name, Domains: []string{name + ".example.com"}, Addr: "127.0.0.1"})
		if i%2 == 1 {
			s.probes[name] = probeResult{ok: true, detail: "reused", at: now}
		}
	}
	for range 3 {
		out := s.probeAll(t.Context(), sites, now)
		if len(out) != len(sites) {
			t.Fatalf("results for %d of %d sites", len(out), len(sites))
		}
		for i, site := range sites {
			if r := out[site.Name]; (i%2 == 1) != (r.detail == "reused") {
				t.Fatalf("%s: %+v", site.Name, r)
			}
		}
	}
}
