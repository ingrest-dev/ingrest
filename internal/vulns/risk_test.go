package vulns

import (
	"context"
	"database/sql"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type riskCase struct {
	id   string
	sev  string
	kev  bool
	epss float64
}

var riskOrder = []riskCase{
	{"CVE-2026-0009", "critical", true, 0.1},
	{"CVE-2026-0001", "critical", false, 0.9},
	{"CVE-2026-0008", "critical", false, 0},
	{"CVE-2026-0002", "critical", false, 0},
	{"CVE-2026-0003", "high", true, 0},
	{"CVE-2026-0004", "high", false, 0.5},
	{"CVE-2026-0007", "high", false, 0.2},
	{"CVE-2026-0006", "high", false, 0},
	{"CVE-2026-0005", "high", false, 0},
	{"CVE-2026-0010", "unknown", false, 0.99},
}

func riskIDs() []string {
	out := make([]string, 0, len(riskOrder))
	for _, c := range riskOrder {
		out = append(out, c.id)
	}
	return out
}

func shuffled() []riskCase {
	out := slices.Clone(riskOrder)
	rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

func TestOneRiskOrder(t *testing.T) {
	s := newTestService(t)
	ctx := context.Background()
	s.intel.loaded = true
	for _, c := range riskOrder {
		if c.kev {
			s.intel.kev[c.id] = kevEntry{}
		}
		if c.epss > 0 {
			s.intel.epss[c.id] = epssEntry{Score: c.epss}
		}
	}
	want := riskIDs()
	for round := range 20 {
		list := shuffled()
		advs := make([]VulnAdvisory, 0, len(list))
		cand := &candidate{kind: ActionQuarantine, advs: map[string]*VulnAdvisory{}}
		rep := &report{Results: []result{{Target: "app", Class: "lang-pkgs", Type: "npm", Packages: []pkgInfo{{Name: "p", Version: "1", Identifier: identifier{UID: "p"}}}}}}
		for _, c := range list {
			a := VulnAdvisory{ID: c.id, Severity: c.sev, Intel: s.intel.lookup(c.id)}
			advs = append(advs, a)
			cand.advs[c.id] = &a
			rep.Results[0].Vulnerabilities = append(rep.Results[0].Vulnerabilities, vulnRec{VulnerabilityID: c.id, PkgName: "p", PkgIdentifier: identifier{UID: "p"}, InstalledVersion: "1", Severity: c.sev})
		}
		slices.SortStableFunc(advs, func(x, y VulnAdvisory) int { return compareRisk(x.risk(), y.risk()) })
		var got []string
		for _, a := range advs {
			got = append(got, a.ID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("round %d advisories: %v", round, got)
		}
		got = got[:0]
		for _, v := range s.aiInput(cand, false).Vulnerability {
			got = append(got, v.ID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("round %d AI context: %v", round, got)
		}
		gate, err := s.gateFindings(ctx, VulnGate{MinSeverity: "unknown"}, rep)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ids(gate), want) {
			t.Fatalf("round %d gate: %v", round, ids(gate))
		}
	}
}

func TestGateIgnoresOnlyLiveGlobalIgnores(t *testing.T) {
	s := newTestService(t)
	ctx := context.Background()
	s.intel.loaded = true
	now := s.d.Now()
	add := func(id, vuln, pkg, target string, expires *time.Time) {
		t.Helper()
		in := db.InsertVulnIgnoreParams{ID: id, NodeID: store.LocalNode, VulnID: vuln, Pkg: pkg, TargetID: target, Reason: "test", CreatedAt: store.Now()}
		if expires != nil {
			in.ExpiresAt = sql.NullTime{Time: *expires, Valid: true}
		}
		if err := s.d.Store.Q.InsertVulnIgnore(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	gate := VulnGate{MinSeverity: "high"}
	steps := []struct {
		name string
		do   func()
		want []string
	}{
		{"no ignores", func() {}, []string{"CVE-IGN", "CVE-CRIT", "CVE-KEV", "CVE-HIGH"}},
		{"ignore bound to a target", func() {
			add("01a16e00-0000-7000-8000-0000000000b1", "CVE-CRIT", "", "01a16e00-0000-7000-8000-0000000000f1", nil)
		}, []string{"CVE-IGN", "CVE-CRIT", "CVE-KEV", "CVE-HIGH"}},
		{"ignore for another package", func() { add("01a16e00-0000-7000-8000-0000000000b2", "CVE-HIGH", "a", "", nil) }, []string{"CVE-IGN", "CVE-CRIT", "CVE-KEV", "CVE-HIGH"}},
		{"expired ignore", func() {
			past := now.Add(-time.Hour)
			add("01a16e00-0000-7000-8000-0000000000b3", "CVE-KEV", "", "", &past)
		}, []string{"CVE-IGN", "CVE-CRIT", "CVE-KEV", "CVE-HIGH"}},
		{"live global ignore", func() {
			soon := now.Add(time.Hour)
			add("01a16e00-0000-7000-8000-0000000000b4", "CVE-HIGH", "b", "", &soon)
		}, []string{"CVE-IGN", "CVE-CRIT", "CVE-KEV"}},
	}
	for _, st := range steps {
		st.do()
		got, err := s.gateFindings(ctx, gate, gateReport())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ids(got), st.want) {
			t.Fatalf("%s: got %v, want %v", st.name, ids(got), st.want)
		}
	}
}
