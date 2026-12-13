package vulns

import (
	"math/rand/v2"
	"slices"
	"testing"
)

func adv(id, severity string, kev, runtime bool, rows ...VulnAffected) VulnAdvisory {
	return VulnAdvisory{ID: id, Severity: severity, Intel: VulnIntel{KEV: kev}, Runtime: runtime, Affected: rows}
}

func row(target, pkg, fixed, status string) VulnAffected {
	return VulnAffected{TargetID: "id-" + target, TargetName: target, TargetKind: KindHost, Pkg: pkg, FixedVersion: fixed, Status: status}
}

func filterFixture() []VulnAdvisory {
	return []VulnAdvisory{
		adv("A", "critical", true, false, row("srv", "linux-headers-amd64", "6.12.117", StatusOpen), row("web", "openssl", "", StatusOpen)),
		adv("B", "high", false, true, row("web", "openssl", "3.5.2", StatusOpen)),
		adv("C", "critical", false, true, row("web", "zlib", "1.3.1", StatusOpen), row("srv", "zlib", "1.3.1", StatusFixed)),
		adv("D", "low", false, false, row("srv", "linux-kbuild", "", StatusOpen)),
	}
}

func advisoryIDs(list []VulnAdvisory) []string {
	out := []string{}
	for _, a := range list {
		out = append(out, a.ID)
	}
	return out
}

func TestAdvisoryFilter(t *testing.T) {
	for _, c := range []struct {
		name string
		f    AdvisoryFilter
		want []string
	}{
		{"none", AdvisoryFilter{}, []string{"A", "C", "B", "D"}},
		{"severity", AdvisoryFilter{Severity: []string{"critical", "low"}}, []string{"A", "C", "D"}},
		{"kev", AdvisoryFilter{KEV: true}, []string{"A"}},
		{"runtime", AdvisoryFilter{Runtime: true}, []string{"C", "B"}},
		{"fixable", AdvisoryFilter{Fixable: true}, []string{"C", "B"}},
		{"target name", AdvisoryFilter{Target: "SRV"}, []string{"A", "D", "C"}},
		{"target id", AdvisoryFilter{Target: "id-web"}, []string{"A", "C", "B"}},
		{"fixable on a target", AdvisoryFilter{Target: "srv", Fixable: true}, []string{"A"}},
		{"fixable on another target", AdvisoryFilter{Target: "web", Fixable: true}, []string{"C", "B"}},
		{"pkg", AdvisoryFilter{Pkg: "LINUX"}, []string{"A", "D"}},
		{"critical fixable on web", AdvisoryFilter{Severity: []string{"critical"}, Target: "web", Fixable: true}, []string{"C"}},
		{"nothing", AdvisoryFilter{Target: "gone"}, []string{}},
	} {
		list := filterFixture()
		got := c.f.Apply(list)
		if !slices.Equal(advisoryIDs(got), c.want) {
			t.Errorf("%s: %v, want %v", c.name, advisoryIDs(got), c.want)
		}
		if !slices.EqualFunc(list, filterFixture(), func(a, b VulnAdvisory) bool { return len(a.Affected) == len(b.Affected) }) {
			t.Fatalf("%s: the filter changed its input", c.name)
		}
		for _, a := range got {
			for _, r := range a.Affected {
				if !c.f.matches(r) {
					t.Errorf("%s: %s keeps %s on %s", c.name, a.ID, r.Pkg, r.TargetName)
				}
			}
		}
	}
}

func TestSummarize(t *testing.T) {
	list := filterFixture()
	s := Summarize(list)
	if s.Advisories != 4 || s.Open != (VulnCounts{Critical: 2, High: 1, Low: 1}) || s.Fixable != 2 || s.Runtime != 2 || s.KEV != 1 {
		t.Fatalf("summary %+v", s)
	}
	if len(s.Targets) != 2 || s.Targets[0].Name != "web" || s.Targets[0].Open != (VulnCounts{Critical: 2, High: 1}) ||
		s.Targets[1].Name != "srv" || s.Targets[1].Open != (VulnCounts{Critical: 1, Low: 1}) {
		t.Fatalf("targets %+v", s.Targets)
	}
	want := map[string]VulnPackageCount{
		"openssl":             {Pkg: "openssl", Advisories: 2, Fixable: 1, Targets: 1},
		"zlib":                {Pkg: "zlib", Advisories: 1, Fixable: 1, Targets: 1},
		"linux-headers-amd64": {Pkg: "linux-headers-amd64", Advisories: 1, Fixable: 1, Targets: 1},
		"linux-kbuild":        {Pkg: "linux-kbuild", Advisories: 1, Targets: 1},
	}
	if len(s.Packages) != len(want) || s.Packages[0].Pkg != "openssl" {
		t.Fatalf("packages %+v", s.Packages)
	}
	for _, p := range s.Packages {
		if p != want[p.Pkg] {
			t.Errorf("package %+v, want %+v", p, want[p.Pkg])
		}
	}
	var many []VulnAdvisory
	for i := range 30 {
		many = append(many, adv(string(rune('a'+i)), "low", false, false, row("srv", string(rune('a'+i)), "", StatusOpen)))
	}
	if got := Summarize(many); len(got.Packages) != summaryPackages {
		t.Fatalf("%d packages, want the top %d", len(got.Packages), summaryPackages)
	}
}

func ctrRow(target, role, fixed string) VulnAffected {
	return VulnAffected{TargetID: "id-" + target, TargetName: target, TargetKind: KindContainer, Pkg: "zlib", Role: role, FixedVersion: fixed, Status: StatusOpen}
}

func TestAdvisoryFilterNarrowsFlags(t *testing.T) {
	list := func() []VulnAdvisory {
		a := VulnAdvisory{ID: "X", Severity: "high", Affected: []VulnAffected{ctrRow("a", RoleRuntime, ""), ctrRow("b", RoleBuild, "1.3.1")}}
		a.setFlags()
		return []VulnAdvisory{a}
	}
	if whole := list()[0]; !whole.Runtime || whole.Fixable {
		t.Fatalf("whole advisory: runtime %v fixable %v", whole.Runtime, whole.Fixable)
	}
	for _, c := range []struct {
		name             string
		f                AdvisoryFilter
		want             []string
		runtime, fixable bool
	}{
		{"build-only target", AdvisoryFilter{Target: "b"}, []string{"X"}, false, true},
		{"runtime on a build-only target", AdvisoryFilter{Target: "b", Runtime: true}, []string{}, false, false},
		{"fixable on a build-only target", AdvisoryFilter{Target: "b", Fixable: true}, []string{"X"}, false, true},
		{"runtime target", AdvisoryFilter{Target: "a", Runtime: true}, []string{"X"}, true, false},
		{"fixable on the runtime target", AdvisoryFilter{Target: "a", Fixable: true}, []string{}, false, false},
		{"runtime anywhere", AdvisoryFilter{Runtime: true}, []string{"X"}, true, false},
	} {
		got := c.f.Apply(list())
		if !slices.Equal(advisoryIDs(got), c.want) {
			t.Errorf("%s: %v, want %v", c.name, advisoryIDs(got), c.want)
			continue
		}
		if len(got) == 1 && (got[0].Runtime != c.runtime || got[0].Fixable != c.fixable) {
			t.Errorf("%s: runtime %v fixable %v, want %v %v", c.name, got[0].Runtime, got[0].Fixable, c.runtime, c.fixable)
		}
	}
}

func TestSummaryPackageFixableOnAnyRow(t *testing.T) {
	a := VulnAdvisory{ID: "X", Severity: "high", Affected: []VulnAffected{ctrRow("a", RoleRuntime, ""), ctrRow("b", RoleRuntime, "1.3.1")}}
	s := Summarize([]VulnAdvisory{a})
	if len(s.Packages) != 1 || s.Packages[0].Advisories != 1 || s.Packages[0].Fixable != 1 || s.Packages[0].Targets != 2 {
		t.Fatalf("packages %+v", s.Packages)
	}
}

func TestAdvisoryActionOrder(t *testing.T) {
	mk := func(id, sev string, kev bool, rows ...VulnAffected) VulnAdvisory {
		a := VulnAdvisory{ID: id, Severity: sev, Intel: VulnIntel{KEV: kev}, Affected: rows}
		a.setFlags()
		return a
	}
	host := ctrRow("host", RoleRuntime, "")
	host.TargetKind = KindHost
	closed := ctrRow("a", RoleRuntime, "2.0")
	closed.Status = "fixed"
	list := []VulnAdvisory{
		mk("closed-critical", "critical", true, closed),
		mk("kernel-high", "high", false, host),
		mk("lib-medium", "medium", false, ctrRow("a", RoleRuntime, "1.1")),
		mk("build-critical", "critical", false, ctrRow("b", RoleBuild, "3.0")),
		mk("unfixed-runtime-low", "low", false, ctrRow("a", RoleRuntime, "")),
		mk("kev-low", "low", true, ctrRow("b", RoleBuild, "")),
		mk("mixed-high", "high", false, ctrRow("a", RoleRuntime, ""), ctrRow("b", RoleBuild, "1.2")),
	}
	for round := range 10 {
		got := slices.Clone(list)
		rand.Shuffle(len(got), func(i, j int) { got[i], got[j] = got[j], got[i] })
		sortAdvisories(got)
		want := []string{"kev-low", "lib-medium", "build-critical", "mixed-high", "unfixed-runtime-low", "kernel-high", "closed-critical"}
		if !slices.Equal(advisoryIDs(got), want) {
			t.Fatalf("round %d: %v", round, advisoryIDs(got))
		}
	}
	got := AdvisoryFilter{Target: "b"}.Apply(slices.Clone(list))
	if want := []string{"kev-low", "build-critical", "mixed-high"}; !slices.Equal(advisoryIDs(got), want) {
		t.Fatalf("narrowed to b: %v, want %v", advisoryIDs(got), want)
	}
}
