package vulns

import (
	"cmp"
	"slices"
	"strings"
)

type AdvisoryFilter struct {
	Severity []string
	Fixable  bool
	Runtime  bool
	KEV      bool
	Target   string
	Pkg      string
}

func (f AdvisoryFilter) Apply(list []VulnAdvisory) []VulnAdvisory {
	out := make([]VulnAdvisory, 0, len(list))
	for _, a := range list {
		if len(f.Severity) > 0 && !slices.Contains(f.Severity, a.Severity) || f.KEV && !a.Intel.KEV {
			continue
		}
		if f.Target != "" || f.Pkg != "" {
			a.Affected = slices.DeleteFunc(slices.Clone(a.Affected), func(x VulnAffected) bool { return !f.matches(x) })
			if len(a.Affected) == 0 {
				continue
			}
			a.setFlags()
		}
		if f.Runtime && !a.Runtime || f.Fixable && !fixedEverywhere(a.Affected) {
			continue
		}
		out = append(out, a)
	}
	sortAdvisories(out)
	return out
}

func (f AdvisoryFilter) matches(x VulnAffected) bool {
	if f.Target != "" && x.TargetID != f.Target && !strings.EqualFold(x.TargetName, f.Target) {
		return false
	}
	return f.Pkg == "" || strings.Contains(strings.ToLower(x.Pkg), strings.ToLower(f.Pkg))
}

func (a *VulnAdvisory) setFlags() {
	a.Runtime, a.Fixable = false, true
	for _, r := range a.Affected {
		if r.Status != StatusOpen {
			continue
		}
		if r.Role == RoleRuntime && !r.Dev && r.TargetKind != KindImage && r.TargetKind != KindHost {
			a.Runtime = true
		}
		if r.FixedVersion == "" {
			a.Fixable = false
		}
	}
}

func fixedEverywhere(rows []VulnAffected) bool {
	open := 0
	for _, r := range rows {
		if r.Status != StatusOpen {
			continue
		}
		if r.FixedVersion == "" {
			return false
		}
		open++
	}
	return open > 0
}

const summaryPackages = 10

func Summarize(list []VulnAdvisory) VulnSummary {
	s := VulnSummary{Advisories: len(list), Targets: []VulnTargetCounts{}, Packages: []VulnPackageCount{}}
	targets := map[string]*VulnTargetCounts{}
	pkgs := map[string]*VulnPackageCount{}
	pkgTargets := map[string]map[string]bool{}
	for _, a := range list {
		s.Open.add(a.Severity)
		fixable := fixedEverywhere(a.Affected)
		if fixable {
			s.Fixable++
		}
		if a.Runtime {
			s.Runtime++
		}
		if a.Intel.KEV {
			s.KEV++
		}
		seenT, seenP, fixP := map[string]bool{}, map[string]bool{}, map[string]bool{}
		for _, r := range a.Affected {
			if r.Status != StatusOpen {
				continue
			}
			t := targets[r.TargetID]
			if t == nil {
				t = &VulnTargetCounts{ID: r.TargetID, Name: r.TargetName, Kind: r.TargetKind}
				targets[r.TargetID] = t
			}
			if !seenT[r.TargetID] {
				seenT[r.TargetID] = true
				t.Open.add(a.Severity)
			}
			p := pkgs[r.Pkg]
			if p == nil {
				p = &VulnPackageCount{Pkg: r.Pkg}
				pkgs[r.Pkg] = p
				pkgTargets[r.Pkg] = map[string]bool{}
			}
			pkgTargets[r.Pkg][r.TargetID] = true
			if !seenP[r.Pkg] {
				p.Advisories++
			}
			if r.FixedVersion != "" && !fixP[r.Pkg] {
				fixP[r.Pkg] = true
				p.Fixable++
			}
			seenP[r.Pkg] = true
		}
	}
	for _, t := range targets {
		s.Targets = append(s.Targets, *t)
	}
	slices.SortFunc(s.Targets, func(a, b VulnTargetCounts) int {
		return cmp.Or(compareCounts(a.Open, b.Open), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	for _, p := range pkgs {
		p.Targets = len(pkgTargets[p.Pkg])
		s.Packages = append(s.Packages, *p)
	}
	slices.SortFunc(s.Packages, func(a, b VulnPackageCount) int {
		return cmp.Or(cmp.Compare(b.Advisories, a.Advisories), cmp.Compare(a.Pkg, b.Pkg))
	})
	s.Packages = s.Packages[:min(len(s.Packages), summaryPackages)]
	return s
}

func compareCounts(a, b VulnCounts) int {
	return cmp.Or(cmp.Compare(b.Critical, a.Critical), cmp.Compare(b.High, a.High), cmp.Compare(b.Medium, a.Medium), cmp.Compare(b.Low, a.Low))
}
