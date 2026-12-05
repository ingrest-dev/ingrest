package vulns

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	imagesKey  = "vulns.images"
	checksKey  = "vulns.images.checks"
	keepChecks = 50

	GateOff   = "off"
	GateWarn  = "warn"
	GateBlock = "block"

	CheckGate = "gate"

	ResultPassed  = "passed"
	ResultWarned  = "warned"
	ResultBlocked = "blocked"
	ResultError   = "error"
)

var (
	ErrImageBlocked = errors.New("blocked by the image check")
	gateModes       = []string{GateOff, GateWarn, GateBlock}
)

type VulnGate struct {
	Mode         string `json:"mode" enum:"off,warn,block" doc:"Scan images before a deploy or an image update starts them; block stops the release, warn only logs"`
	MinSeverity  string `json:"min_severity" enum:"critical,high,medium,low"`
	FixAvailable bool   `json:"fix_available" doc:"Only count vulnerabilities with a fixed version"`
	KEV          bool   `json:"kev" doc:"Count advisories listed in CISA KEV whatever their severity"`
}

type VulnImageSettings struct {
	ScanUnused bool     `json:"scan_unused" doc:"Scan tagged images no running container uses; findings only inform, policies never act on them"`
	Gate       VulnGate `json:"gate"`
}

type VulnGateFinding struct {
	VulnID       string `json:"vuln_id"`
	Severity     string `json:"severity" enum:"critical,high,medium,low,unknown"`
	Pkg          string `json:"pkg"`
	Version      string `json:"version"`
	FixedVersion string `json:"fixed_version,omitempty"`
	KEV          bool   `json:"kev"`
}

type VulnImageCheck struct {
	ID       string            `json:"id"`
	At       time.Time         `json:"at"`
	Kind     string            `json:"kind" enum:"gate"`
	Subject  string            `json:"subject" doc:"App or container the image is for"`
	Image    string            `json:"image"`
	Runtime  string            `json:"runtime,omitempty"`
	Result   string            `json:"result" enum:"passed,warned,blocked,error"`
	Message  string            `json:"message,omitempty"`
	Counts   VulnCounts        `json:"counts" doc:"Vulnerabilities over the threshold by severity"`
	Findings []VulnGateFinding `json:"findings" doc:"Up to 20, most severe first"`
}

type VulnImagesView struct {
	VulnImageSettings
	Checks []VulnImageCheck `json:"checks" doc:"Latest image checks, newest first"`
}

func DefaultImageSettings() VulnImageSettings {
	return VulnImageSettings{
		Gate: VulnGate{Mode: GateOff, MinSeverity: "critical", KEV: true},
	}
}

func (s *Service) ImageSettings(ctx context.Context) (VulnImageSettings, error) {
	set := DefaultImageSettings()
	if _, err := store.LoadJSON(ctx, s.d.Store.Q, imagesKey, &set); errors.Is(err, store.ErrDamaged) {
		set = DefaultImageSettings()
	} else if err != nil {
		return set, err
	}
	if !slices.Contains(gateModes, set.Gate.Mode) {
		set.Gate.Mode = GateOff
	}
	if !slices.Contains(severities[:4], set.Gate.MinSeverity) {
		set.Gate.MinSeverity = "critical"
	}
	return set, nil
}

func (s *Service) ImagesView(ctx context.Context) (VulnImagesView, error) {
	set, err := s.ImageSettings(ctx)
	if err != nil {
		return VulnImagesView{}, err
	}
	checks, err := s.imageChecks(ctx)
	if err != nil {
		return VulnImagesView{}, err
	}
	return VulnImagesView{VulnImageSettings: set, Checks: checks}, nil
}

func (s *Service) SaveImageSettings(ctx context.Context, in VulnImageSettings) (VulnImageSettings, error) {
	if !slices.Contains(gateModes, in.Gate.Mode) {
		return in, invalid("gate.mode", "must be off, warn or block")
	}
	if !slices.Contains(severities[:4], in.Gate.MinSeverity) {
		return in, invalid("gate.min_severity", "must be critical, high, medium or low")
	}
	if err := store.SaveJSON(ctx, s.d.Store.Q, imagesKey, in); err != nil {
		return in, err
	}
	s.changed("updateVulnImages", "")
	return in, nil
}

func (s *Service) imageChecks(ctx context.Context) ([]VulnImageCheck, error) {
	out := []VulnImageCheck{}
	if _, err := store.LoadJSON(ctx, s.d.Store.Q, checksKey, &out); errors.Is(err, store.ErrDamaged) {
		slog.Warn("image check history is damaged, starting over", "err", err)
		return []VulnImageCheck{}, nil
	} else if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(out, func(c VulnImageCheck) bool { return c.Kind != CheckGate }), nil
}

func (s *Service) recordCheck(ctx context.Context, c VulnImageCheck) {
	c.ID, c.At = uuid.Must(uuid.NewV7()).String(), s.d.Now()
	if c.Findings == nil {
		c.Findings = []VulnGateFinding{}
	}
	c.Message = textx.Clip(c.Message, 500)
	store.LogErr("record image check", s.saveCheck(context.WithoutCancel(ctx), c))
	s.changed("checkImage", c.Image)
}

func (s *Service) saveCheck(ctx context.Context, c VulnImageCheck) error {
	s.checksMu.Lock()
	defer s.checksMu.Unlock()
	old, err := s.imageChecks(ctx)
	if err != nil {
		return err
	}
	list := append([]VulnImageCheck{c}, old...)
	if len(list) > keepChecks {
		list = list[:keepChecks]
	}
	return store.SaveJSON(ctx, s.d.Store.Q, checksKey, list)
}

func (s *Service) CheckImage(ctx context.Context, logf func(string, ...any), runtime, image, subject string) error {
	set, err := s.ImageSettings(ctx)
	if err != nil {
		return err
	}
	g := set.Gate
	if g.Mode == GateOff {
		return nil
	}
	src, err := s.Sources(ctx)
	if err != nil {
		return err
	}
	if !src.active() {
		logf("The vulnerability scanner is off: %s starts without an image check", image)
		return nil
	}
	check := VulnImageCheck{Kind: CheckGate, Subject: subject, Image: image, Runtime: runtime}
	logf("Scanning %s for vulnerabilities before it starts", image)
	rep, err := s.gateScan(ctx, runtime, image, logf)
	if errors.Is(err, ErrDisabled) {
		logf("The vulnerability scanner is off: %s starts without an image check", image)
		return nil
	}
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		check.Result, check.Message = ResultError, err.Error()
		s.recordCheck(ctx, check)
		if g.Mode == GateBlock {
			return fmt.Errorf("image check failed: %w (set the pre-start check to warn to release anyway)", err)
		}
		logf("warning: the image check failed: %v", err)
		return nil
	}
	found, err := s.gateFindings(ctx, g, rep)
	if err != nil {
		return err
	}
	for _, f := range found {
		check.Counts.add(f.Severity)
	}
	check.Findings = found[:min(len(found), 20)]
	if len(found) == 0 {
		check.Result = ResultPassed
		s.recordCheck(ctx, check)
		logf("No vulnerabilities at or above %s", g.MinSeverity)
		return nil
	}
	for _, f := range found[:min(len(found), 10)] {
		line := fmt.Sprintf("  %s %s %s %s", f.VulnID, f.Severity, f.Pkg, f.Version)
		if f.FixedVersion != "" {
			line += " → " + f.FixedVersion
		}
		if f.KEV {
			line += " (KEV)"
		}
		logf("%s", line)
	}
	if len(found) > 10 {
		logf("  … and %d more", len(found)-10)
	}
	check.Message = fmt.Sprintf("%d vulnerabilities at or above %s", len(found), g.MinSeverity)
	if g.Mode == GateBlock {
		check.Result = ResultBlocked
		s.recordCheck(ctx, check)
		return fmt.Errorf("%w: %s", ErrImageBlocked, check.Message)
	}
	check.Result = ResultWarned
	s.recordCheck(ctx, check)
	logf("warning: %s; starting anyway", check.Message)
	return nil
}

func (s *Service) gateScan(ctx context.Context, runtime, image string, logf func(string, ...any)) (*report, error) {
	set, err := s.Sources(ctx)
	if err != nil {
		return nil, err
	}
	if set.Engine != EngineTrivy {
		return nil, errors.New("the image check needs the Trivy engine")
	}
	t, err := s.trivy(false)
	if err != nil {
		return nil, err
	}
	if err := s.ensureDB(ctx, t, set.DBRepositories, logf); err != nil {
		return nil, err
	}
	s.dbMu.RLock()
	defer s.dbMu.RUnlock()
	if src, err := s.Sources(ctx); err != nil || !src.active() {
		return nil, cmp.Or(err, ErrDisabled)
	}
	return s.scanImage(ctx, t, runtime, image, 0, "")
}

func (s *Service) ensureDB(ctx context.Context, t *trivy, repos []string, logf func(string, ...any)) error {
	if _, err := t.dbMeta(); err == nil {
		return nil
	}
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if _, err := t.dbMeta(); err == nil {
		return nil
	}
	if src, err := s.Sources(ctx); err != nil || !src.active() || src.Engine != EngineTrivy {
		return cmp.Or(err, ErrDisabled)
	}
	if err := hostres.CheckFree(s.dir("cache"), "vulnerability database", dbSize); err != nil {
		return err
	}
	logf("Downloading the vulnerability database")
	repo, d, authed, derr := s.dbDigest(ctx, repos)
	order, logins := s.dbSources(ctx, repos, repo, authed, derr)
	if err := t.updateDB(ctx, false, order, logins); err != nil {
		return err
	}
	if derr != nil {
		return nil
	}
	return s.editState(context.WithoutCancel(ctx), func(st *scanState) { st.DBDigest = repo + "@" + d })
}

func (s *Service) gateFindings(ctx context.Context, g VulnGate, rep *report) ([]VulnGateFinding, error) {
	ignores, err := s.d.Store.Q.ListVulnIgnores(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	now := s.d.Now()
	ignored := func(id, pkg string) bool {
		return slices.ContainsFunc(ignores, func(r db.VulnIgnore) bool { return ignoreCovers(r, id, pkg, "", now) })
	}
	s.ensureIntel()
	limit := rank(g.MinSeverity)
	seen := map[string]bool{}
	epss := map[string]float64{}
	var out []VulnGateFinding
	for _, r := range rep.Results {
		dev := map[string]bool{}
		for _, p := range r.Packages {
			dev[p.Identifier.UID] = p.Dev
		}
		for _, v := range r.Vulnerabilities {
			sev := v.severity()
			in := s.intel.lookup(v.VulnerabilityID)
			kev := in.KEV
			switch {
			case dev[v.PkgIdentifier.UID], g.FixAvailable && v.FixedVersion == "", rank(sev) > limit && (!g.KEV || !kev), ignored(v.VulnerabilityID, v.PkgName):
				continue
			}
			k := findingKey(v.VulnerabilityID, v.PkgName, v.InstalledVersion, "")
			if seen[k] {
				continue
			}
			seen[k] = true
			epss[v.VulnerabilityID] = in.EPSS
			out = append(out, VulnGateFinding{VulnID: v.VulnerabilityID, Severity: sev, Pkg: v.PkgName, Version: v.InstalledVersion, FixedVersion: textx.Clip(v.FixedVersion, 200), KEV: kev})
		}
	}
	slices.SortStableFunc(out, func(a, b VulnGateFinding) int {
		return compareRisk(risk{a.Severity, a.KEV, epss[a.VulnID], a.VulnID}, risk{b.Severity, b.KEV, epss[b.VulnID], b.VulnID})
	})
	return out, nil
}

func (s *Service) Fixable(ctx context.Context, logf func(string, ...any), runtime, image string) (map[string]bool, error) {
	set, err := s.ImageSettings(ctx)
	if err != nil {
		return nil, err
	}
	src, err := s.Sources(ctx)
	if err != nil {
		return nil, err
	}
	if !src.active() {
		return nil, ErrDisabled
	}
	g := VulnGate{MinSeverity: set.Gate.MinSeverity, FixAvailable: true}
	rep, err := s.gateScan(ctx, runtime, image, logf)
	if err != nil {
		return nil, err
	}
	found, err := s.gateFindings(ctx, g, rep)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(found))
	for _, f := range found {
		out[f.VulnID+"|"+f.Pkg] = true
	}
	return out, nil
}
