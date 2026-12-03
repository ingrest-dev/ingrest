package vulns

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const (
	ActionNotify     = "notify"
	ActionQuarantine = "quarantine"
	ActionStop       = "stop"

	AIOff       = "off"
	AIAdvise    = "advise"
	AIDowngrade = "downgrade"

	responseKey = "vulns.response"
)

func invalid(field, msg string) error { return &fielderr.Error{Field: field, Msg: msg} }

type VulnSignals struct {
	KEV      bool    `json:"kev" doc:"Listed in the CISA KEV catalog"`
	EPSS     float64 `json:"epss" minimum:"0" maximum:"1" doc:"EPSS at least this value; 0 turns the signal off"`
	NewHours int     `json:"new_hours" minimum:"0" maximum:"720" doc:"Advisory published within this many hours; 0 turns the signal off"`
}

func (s VulnSignals) any() bool { return s.KEV || s.EPSS > 0 || s.NewHours > 0 }

type VulnPolicy struct {
	ID           string      `json:"id,omitempty"`
	Name         string      `json:"name" minLength:"1" maxLength:"80"`
	Enabled      bool        `json:"enabled"`
	MinSeverity  string      `json:"min_severity" enum:"critical,high,medium,low"`
	MinCVSS      float64     `json:"min_cvss" minimum:"0" maximum:"10"`
	Signals      VulnSignals `json:"signals" doc:"At least one enabled signal must hold; with none enabled every advisory passes"`
	Roles        []string    `json:"roles" doc:"runtime: containers and PHP vendor of PHP sites; build: lock files of other site directories"`
	IncludeDev   bool        `json:"include_dev" doc:"Match development dependencies too"`
	FixAvailable bool        `json:"fix_available" doc:"Only findings with a fixed version"`
	Exposure     string      `json:"exposure" enum:"any,public" doc:"public: sites without a private network and containers with ports published beyond loopback"`
	Sites        []string    `json:"sites" maxItems:"200" doc:"Site ids; empty means every site and target"`
	Packages     []string    `json:"packages" maxItems:"50" doc:"Package name globs; empty means any"`
	Action       string      `json:"action" enum:"notify,quarantine,stop"`
	GraceMinutes int         `json:"grace_minutes" minimum:"0" maximum:"1440" doc:"Delay before quarantine or stop; the alert goes out at once and the action can be canceled or postponed meanwhile"`
	AutoRestore  bool        `json:"auto_restore" doc:"End the quarantine once no finding matches any more (stops are never undone automatically)"`
	AI           string      `json:"ai" enum:"off,advise,downgrade" doc:"Ask the AI advisor: advise only records its verdict; downgrade also lets it turn quarantine or stop into a notification, except for advisories listed in CISA KEV"`
	AIConfidence float64     `json:"ai_confidence" minimum:"0" maximum:"1" doc:"Minimum confidence for a downgrade to apply"`
}

type VulnResponseSettings struct {
	Policies []VulnPolicy `json:"policies" maxItems:"30" doc:"Evaluated in order; the first policy matching a finding decides"`
	MaxSites int          `json:"max_sites" minimum:"1" maximum:"100" doc:"Quarantines one evaluation may start; further matches only notify"`
	Exempt   []string     `json:"exempt" maxItems:"200" doc:"Site ids that are never quarantined"`
}

func DefaultResponse() VulnResponseSettings {
	return VulnResponseSettings{
		MaxSites: 3,
		Exempt:   []string{},
		Policies: []VulnPolicy{
			{
				ID: "01a16e00-0000-7000-8000-000000000001", Name: "Critical and exploitable", Enabled: false, MinSeverity: "critical",
				Signals: VulnSignals{KEV: true, EPSS: 0.2, NewHours: 48}, Roles: []string{RoleRuntime}, Exposure: "public",
				Sites: []string{}, Packages: []string{}, Action: ActionQuarantine, GraceMinutes: 15, AutoRestore: true, AI: AIOff, AIConfidence: 0.8,
			},
			{
				ID: "01a16e00-0000-7000-8000-000000000002", Name: "High with exploitation signals", Enabled: true, MinSeverity: "high",
				Signals: VulnSignals{KEV: true, EPSS: 0.05, NewHours: 72}, Roles: []string{RoleRuntime}, Exposure: "any",
				Sites: []string{}, Packages: []string{}, Action: ActionNotify, AI: AIOff, AIConfidence: 0.8,
			},
		},
	}
}

func (in *VulnResponseSettings) normalize() error {
	if in.MaxSites == 0 {
		in.MaxSites = 3
	}
	if in.MaxSites < 1 || in.MaxSites > 100 {
		return invalid("max_sites", "between 1 and 100")
	}
	if in.Exempt == nil {
		in.Exempt = []string{}
	}
	if len(in.Policies) > 30 {
		return invalid("policies", "at most 30 policies")
	}
	if in.Policies == nil {
		in.Policies = []VulnPolicy{}
	}
	ids := map[string]bool{}
	for i := range in.Policies {
		p := &in.Policies[i]
		f := fmt.Sprintf("policies[%d].", i)
		p.Name = strings.TrimSpace(p.Name)
		if p.Name == "" || utf8.RuneCountInString(p.Name) > 80 {
			return invalid(f+"name", "1 to 80 characters")
		}
		if p.ID == "" {
			p.ID = uuid.Must(uuid.NewV7()).String()
		}
		if _, err := uuid.Parse(p.ID); err != nil || ids[p.ID] {
			return invalid(f+"id", "must be a unique uuid")
		}
		ids[p.ID] = true
		if p.MinSeverity == "" {
			p.MinSeverity = "critical"
		}
		if !slices.Contains(severities[:4], p.MinSeverity) {
			return invalid(f+"min_severity", "critical, high, medium or low")
		}
		if p.MinCVSS < 0 || p.MinCVSS > 10 {
			return invalid(f+"min_cvss", "between 0 and 10")
		}
		if p.Signals.EPSS < 0 || p.Signals.EPSS > 1 {
			return invalid(f+"signals.epss", "between 0 and 1")
		}
		if p.Signals.NewHours < 0 || p.Signals.NewHours > 720 {
			return invalid(f+"signals.new_hours", "between 0 and 720")
		}
		if len(p.Roles) == 0 {
			p.Roles = []string{RoleRuntime}
		}
		for _, r := range p.Roles {
			if r != RoleRuntime && r != RoleBuild {
				return invalid(f+"roles", "runtime or build")
			}
		}
		if p.Exposure == "" {
			p.Exposure = "any"
		}
		if p.Exposure != "any" && p.Exposure != "public" {
			return invalid(f+"exposure", "any or public")
		}
		if p.Sites == nil {
			p.Sites = []string{}
		}
		if p.Packages == nil {
			p.Packages = []string{}
		}
		for j, g := range p.Packages {
			if _, err := path.Match(g, ""); err != nil || g == "" || len(g) > 200 {
				return invalid(fmt.Sprintf("%spackages[%d]", f, j), "invalid glob")
			}
		}
		if !slices.Contains([]string{ActionNotify, ActionQuarantine, ActionStop}, p.Action) {
			return invalid(f+"action", "notify, quarantine or stop")
		}
		if p.GraceMinutes < 0 || p.GraceMinutes > 1440 {
			return invalid(f+"grace_minutes", "between 0 and 1440")
		}
		if p.AI == "" {
			p.AI = AIOff
		}
		if !slices.Contains([]string{AIOff, AIAdvise, AIDowngrade}, p.AI) {
			return invalid(f+"ai", "off, advise or downgrade")
		}
		if p.AIConfidence == 0 {
			p.AIConfidence = 0.8
		}
		if p.AIConfidence < 0 || p.AIConfidence > 1 {
			return invalid(f+"ai_confidence", "between 0 and 1")
		}
	}
	return nil
}

func (s *Service) Response(ctx context.Context) (VulnResponseSettings, error) {
	var out VulnResponseSettings
	ok, err := store.LoadJSON(ctx, s.d.Store.Q, responseKey, &out)
	if !ok || err != nil {
		return DefaultResponse(), err
	}
	err = out.normalize()
	return out, err
}

func (s *Service) SaveResponse(ctx context.Context, in VulnResponseSettings) (VulnResponseSettings, error) {
	if err := in.normalize(); err != nil {
		return in, err
	}
	if err := store.SaveJSON(ctx, s.d.Store.Q, responseKey, in); err != nil {
		return in, err
	}
	s.changed("updateVulnResponse", "")
	s.kick()
	return in, nil
}

type siteInfo struct {
	name    string
	private bool
}

func (p *VulnPolicy) matchAdvisory(a *VulnAdvisory, now func() float64) bool {
	if rank(a.Severity) > rank(p.MinSeverity) || a.CVSS < p.MinCVSS && p.MinCVSS > 0 {
		return false
	}
	if !p.Signals.any() {
		return true
	}
	if p.Signals.KEV && a.Intel.KEV {
		return true
	}
	if p.Signals.EPSS > 0 && a.Intel.EPSS >= p.Signals.EPSS {
		return true
	}
	if p.Signals.NewHours > 0 && a.Published != nil && now()-float64(a.Published.Unix()) <= float64(p.Signals.NewHours)*3600 {
		return true
	}
	return false
}

func (p *VulnPolicy) matchFinding(f *VulnAffected) bool {
	if f.Status != StatusOpen || !slices.Contains(p.Roles, f.Role) || f.Dev && !p.IncludeDev || p.FixAvailable && f.FixedVersion == "" {
		return false
	}
	if len(p.Packages) > 0 && !slices.ContainsFunc(p.Packages, func(g string) bool { ok, _ := path.Match(g, f.Pkg); return ok }) {
		return false
	}
	return true
}

func (p *VulnPolicy) siteOK(id string, sites map[string]siteInfo) bool {
	info, ok := sites[id]
	if !ok {
		return false
	}
	if len(p.Sites) > 0 && !slices.Contains(p.Sites, id) {
		return false
	}
	return p.Exposure == "any" || !info.private
}

func (p *VulnPolicy) targetOK(f *VulnAffected, exposed bool, sites map[string]siteInfo) bool {
	if len(f.Sites) > 0 {
		return slices.ContainsFunc(f.Sites, func(r VulnSiteRef) bool { return p.siteOK(r.ID, sites) })
	}
	if len(p.Sites) > 0 {
		return false
	}
	return p.Exposure == "any" || exposed
}
