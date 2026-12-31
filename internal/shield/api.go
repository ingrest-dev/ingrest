package shield

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/waf"
)

type ShieldRuleSpec struct {
	Name       string            `json:"name" minLength:"1" maxLength:"80"`
	Disabled   bool              `json:"disabled,omitempty"`
	LogOnly    bool              `json:"log_only,omitempty" doc:"Record matches without acting on them"`
	Sites      []string          `json:"sites,omitempty" doc:"Site ids; empty applies the rule to every site with Shield enabled"`
	Conditions []ShieldCondition `json:"conditions" minItems:"1" maxItems:"8"`
	Action     string            `json:"action" enum:"allow,block,limit,challenge"`
	Ban        bool              `json:"ban,omitempty" doc:"Also ban the source address in the firewall when the rule blocks"`
	Limit      *ShieldLimit      `json:"limit,omitempty"`
}

func (b ShieldRuleSpec) rule() ShieldRule {
	return ShieldRule{
		Name: b.Name, Disabled: b.Disabled, LogOnly: b.LogOnly, Sites: b.Sites,
		Conditions: b.Conditions, Action: b.Action, Ban: b.Ban, Limit: b.Limit,
	}
}

type ShieldRuleItem struct {
	ShieldRule
	Inactive string `json:"inactive,omitempty" enum:"geoip,orphaned,fingerprints" doc:"Why the rule is not rendered: geoip means a country or ASN condition without the GeoIP database, orphaned means every site of the rule was deleted, fingerprints means a ja4, tls or spoofed bot condition while TLS fingerprints are off"`
}

type ShieldSiteItem struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Domain   string `json:"domain"`
	Enabled  bool   `json:"enabled"`
	Mode     string `json:"mode" enum:"off,log,on,challenge"`
	Inactive string `json:"inactive,omitempty" enum:"custom" doc:"Why Shield and WAF settings do not reach the site: custom means its server blocks are written by hand"`
	Conflict bool   `json:"conflict,omitempty" doc:"The configuration file was edited by hand where generated lines live, so a Shield change may not have reached this site"`
}

type ShieldPresetItem struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Rules   int    `json:"rules"`
}

type ShieldWAF struct {
	WAFConfig
	Available bool           `json:"available"`
	CRS       *waf.CRSStatus `json:"crs,omitempty"`
	Module    bool           `json:"module" doc:"The modsecurity web server module is enabled"`
	Inactive  string         `json:"inactive,omitempty" enum:"module,crs" doc:"Why WAF profiles are not applied: the web server module is off or the OWASP CRS is not installed"`
}

type ShieldChallenge struct {
	Challenge
	AttackUntil *time.Time `json:"attack_until,omitempty" doc:"Attack mode sends every visitor of every site through the browser check until this time"`
	AttackEnded *time.Time `json:"attack_ended,omitempty" doc:"Attack mode ran out at this time, but turning it off in the web server has not succeeded yet, so visitors still get the browser check"`
}

type ShieldState struct {
	WAF          ShieldWAF          `json:"waf"`
	Challenge    ShieldChallenge    `json:"challenge"`
	Fingerprints bool               `json:"fingerprints" doc:"The web server computes the JA4 TLS fingerprint of each client connection and logs it with the request"`
	Rules        []ShieldRuleItem   `json:"rules"`
	Sites        []ShieldSiteItem   `json:"sites"`
	Presets      []ShieldPresetItem `json:"presets"`
	GeoIP        struct {
		Country bool `json:"country"`
		ASN     bool `json:"asn"`
	} `json:"geoip"`
}

type ShieldConflict struct {
	ID     string   `json:"id" doc:"Site id"`
	Name   string   `json:"name"`
	Fields []string `json:"fields" doc:"Settings that could not be written to the file"`
}

type ShieldChange struct {
	Rule      *ShieldRule      `json:"rule,omitempty"`
	Version   string           `json:"version,omitempty"`
	Changed   bool             `json:"changed"`
	Diff      string           `json:"diff,omitempty"`
	Conflicts []ShieldConflict `json:"conflicts" doc:"Sites whose configuration file was edited by hand where the change belongs. The change is not live on them; it is retried on every apply and goes in once the file allows it"`
	Notes     []string         `json:"notes,omitempty" doc:"Why the rule does not act everywhere it targets, such as Shield being off on a target site"`
}

type shieldEmpty struct{}

type shieldStateOut struct {
	Body ShieldState
}

type shieldChangeOut struct {
	Body ShieldChange
}

type shieldCreateIn struct {
	DryRun bool `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
	Body   ShieldRuleSpec
}

type shieldUpdateIn struct {
	ID     string `path:"id" format:"uuid"`
	DryRun bool   `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
	Body   ShieldRuleSpec
}

type shieldIDIn struct {
	ID     string `path:"id" format:"uuid"`
	DryRun bool   `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
}

type shieldRuleEnabledIn struct {
	ID     string `path:"id" format:"uuid"`
	DryRun bool   `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
	Body   struct {
		Enabled bool `json:"enabled"`
	}
}

type shieldOrderIn struct {
	DryRun bool `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
	Body   struct {
		IDs []string `json:"ids" maxItems:"200" doc:"Every rule id in the new order"`
	}
}

type shieldSiteIn struct {
	ID     string `path:"id" format:"uuid"`
	DryRun bool   `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
	Body   struct {
		Mode string `json:"mode" enum:"off,log,on,challenge" doc:"log records decisions without blocking; challenge also sends visitors without a solved proof-of-work through the browser check"`
	}
}

type shieldWAFIn struct {
	DryRun bool `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
	Body   WAFConfig
}

type shieldSiteWAFIn struct {
	ID     string `path:"id" format:"uuid"`
	DryRun bool   `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
	Body   SiteWAF
}

type shieldCRSIn struct {
	Body struct {
		Version string `json:"version,omitempty" pattern:"^v4\\.[0-9]{1,3}\\.[0-9]{1,3}$" doc:"Release tag such as v4.30.0; empty installs the latest release"`
	}
}

type shieldCRSOut struct {
	Body waf.CRSStatus
}

type shieldChallengeIn struct {
	DryRun bool `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
	Body   Challenge
}

type shieldFingerprintsIn struct {
	DryRun bool `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
	Body   struct {
		Enabled bool `json:"enabled"`
	}
}

type shieldAttackIn struct {
	Body struct {
		Minutes int `json:"minutes" minimum:"0" maximum:"1440" doc:"How long attack mode lasts; 0 turns it off"`
	}
}

type shieldPresetIn struct {
	Key    string `path:"key" maxLength:"32"`
	DryRun bool   `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
	Body   struct {
		Enabled bool     `json:"enabled"`
		All     bool     `json:"all,omitempty" doc:"Apply to every site; otherwise sites is required when enabling"`
		Sites   []string `json:"sites,omitempty" maxItems:"1000" doc:"Site ids the preset applies to"`
	}
}

func apiErr(err error) error {
	var fe *fielderr.Error
	var ce *sites.ConfigError
	var cf *sites.ConflictError
	var crs *crsError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &cf):
		return api.Conflict("conf_conflict", err.Error())
	case errors.As(err, &fe):
		return api.Invalid("invalid_shield", "body."+fe.Field, fe.Msg, err.Error())
	case errors.As(err, &ce):
		return sites.ConfigProblem(ce, "")
	case errors.Is(err, ErrNotFound):
		return api.NotFound()
	case errors.Is(err, waf.ErrVersion):
		return invalidCRS(err)
	case errors.As(err, &crs):
		return api.NewError(http.StatusBadGateway, "crs_download", err.Error())
	case errors.Is(err, ErrManaged):
		return api.Conflict("managed", "rules of a preset are removed by disabling the preset")
	case errors.Is(err, ErrBanSudo):
		return api.Forbidden("sudo_required", "confirm with a second factor: the change can ban visitors in the firewall")
	case errors.Is(err, edge.ErrActivation):
		return api.NewError(http.StatusBadGateway, "activation_failed", err.Error())
	case errors.Is(err, edge.ErrKernelRules):
		return api.Conflict("kernel_rules_failed", err.Error())
	}
	return err
}

func invalidCRS(err error) error {
	return api.Invalid("invalid_shield", "body.version", err.Error(), err.Error())
}

func opts(ctx context.Context, dry bool) Options {
	if dry {
		audit.Detail(ctx, "dry_run", true)
	}
	return Options{Actor: auth.ActorOf(ctx), DryRun: dry, Sudo: auth.Elevated(ctx)}
}

func auditDetails(ctx context.Context, details map[string]any) {
	for k, v := range details {
		audit.Detail(ctx, k, v)
	}
}

func auditRule(ctx context.Context, s *Service, id string) {
	audit.SetTarget(ctx, id)
	if cfg, err := s.Config(ctx); err == nil {
		if _, r := cfg.rule(id); r != nil {
			audit.Detail(ctx, "name", r.Name)
		}
	}
}

func (w SiteWAF) mode() string {
	if w.Profile == nil {
		return "off"
	}
	return w.Profile.Mode
}

func changeOut(ctx context.Context, res *Result, err error) (*shieldChangeOut, error) {
	if err != nil {
		return nil, apiErr(err)
	}
	if res.Version != "" {
		audit.Detail(ctx, "version", res.Version)
	}
	out := ShieldChange{Rule: res.Rule, Version: res.Version, Changed: res.Changed, Diff: res.Diff, Conflicts: []ShieldConflict{}, Notes: res.Notes}
	for _, f := range res.Files {
		out.Conflicts = append(out.Conflicts, ShieldConflict{ID: f.SiteID, Name: f.Site, Fields: f.Fields})
	}
	return &shieldChangeOut{Body: out}, nil
}

func (s *Service) State(ctx context.Context) (*ShieldState, error) {
	g, err := s.Guard(ctx)
	if err != nil {
		return nil, err
	}
	list, err := s.deps.Sites.List(ctx)
	if err != nil {
		return nil, err
	}
	out := &ShieldState{Rules: []ShieldRuleItem{}, Sites: []ShieldSiteItem{}, Presets: []ShieldPresetItem{}}
	out.GeoIP.Country, out.GeoIP.ASN = g.env.Country != "", g.env.ASN != ""
	out.Challenge = ShieldChallenge{Challenge: g.cfg.Challenge, AttackUntil: g.AttackUntil()}
	out.Fingerprints = g.cfg.Fingerprints
	if out.Challenge.AttackUntil == nil {
		out.Challenge.AttackEnded = g.cfg.Attack
	}
	out.WAF = ShieldWAF{WAFConfig: g.cfg.WAF, Available: s.deps.CRS != nil, Module: g.env.WAFModule, Inactive: g.WAFInactive()}
	if s.deps.CRS != nil {
		st, err := s.deps.CRS.Status(ctx)
		if err != nil {
			return nil, err
		}
		out.WAF.CRS = &st
	}
	for _, r := range g.cfg.Rules {
		out.Rules = append(out.Rules, ShieldRuleItem{ShieldRule: r, Inactive: g.Inactive(r)})
	}
	files, err := s.deps.Sites.GuardConflicts(ctx, g)
	if err != nil {
		return nil, err
	}
	for _, site := range list {
		if site.Type == sites.TypeStream {
			continue
		}
		item := ShieldSiteItem{ID: site.ID, Name: site.Name, Enabled: site.Enabled, Mode: g.cfg.Mode(site.ID)}
		item.Conflict = slices.ContainsFunc(files, func(f sites.FileConflict) bool { return f.SiteID == site.ID })
		if site.Spec.Custom != "" {
			item.Inactive = "custom"
		}
		if len(site.Spec.Domains) > 0 {
			item.Domain = site.Spec.Domains[0]
		}
		out.Sites = append(out.Sites, item)
	}
	for _, p := range Presets {
		out.Presets = append(out.Presets, ShieldPresetItem{Key: p.Key, Name: p.Name, Enabled: slices.Contains(g.cfg.Presets, p.Key), Rules: len(p.Rules)})
	}
	return out, nil
}

func Register(r *api.Registry, s *Service) {
	tag := "Shield"
	registerBots(r, s, tag)
	registerWAF(r, s, tag)

	api.Register(r, api.Op{
		ID: "getShield", Method: http.MethodGet, Path: "/shield", Tag: tag, Scope: "shield:read", ReadOnly: true,
		Summary: "Shield rules, presets and per-site modes",
	}, func(ctx context.Context, _ *shieldEmpty) (*shieldStateOut, error) {
		st, err := s.State(ctx)
		if err != nil {
			return nil, err
		}
		return &shieldStateOut{Body: *st}, nil
	})

	api.Register(r, api.Op{
		ID: "createShieldRule", Method: http.MethodPost, Path: "/shield/rules", Tag: tag, Scope: "shield:write", Status: http.StatusCreated, Destructive: true, External: true, SudoIf: "the rule bans visitors",
		Summary:     "Add a Shield rule",
		Description: "Rules run top to bottom and the first match decides. New rules are appended; reorder with PUT /shield/rules/order.",
	}, func(ctx context.Context, in *shieldCreateIn) (*shieldChangeOut, error) {
		audit.Detail(ctx, "name", cleanName(in.Body.Name))
		res, err := s.CreateRule(ctx, opts(ctx, in.DryRun), in.Body.rule())
		if err == nil && res.Rule != nil {
			audit.SetTarget(ctx, res.Rule.ID)
		}
		return changeOut(ctx, res, err)
	})

	api.Register(r, api.Op{
		ID: "updateShieldRule", Method: http.MethodPut, Path: "/shield/rules/{id}", Tag: tag, Scope: "shield:write", Idempotent: true, Destructive: true, External: true, SudoIf: "the rule starts to ban visitors, or its conditions or sites cover more than before, or a rule above one that bans visitors covers less",
		Summary:     "Replace a Shield rule",
		Description: "Preset rules accept only disabled, log_only and sites.",
	}, func(ctx context.Context, in *shieldUpdateIn) (*shieldChangeOut, error) {
		audit.SetTarget(ctx, in.ID)
		audit.Detail(ctx, "name", cleanName(in.Body.Name))
		res, err := s.UpdateRule(ctx, opts(ctx, in.DryRun), in.ID, in.Body.rule())
		return changeOut(ctx, res, err)
	})

	api.Register(r, api.Op{
		ID: "setShieldRuleEnabled", Method: http.MethodPut, Path: "/shield/rules/{id}/enabled", Tag: tag, Scope: "shield:write", Idempotent: true, Destructive: true, SudoIf: "it turns on a rule that bans visitors, or turns off a rule above one",
		Summary:     "Turn a Shield rule on or off",
		Description: "Changes only this flag, so it cannot overwrite a concurrent edit of the rule.",
	}, func(ctx context.Context, in *shieldRuleEnabledIn) (*shieldChangeOut, error) {
		audit.SetTarget(ctx, in.ID)
		audit.Detail(ctx, "enabled", in.Body.Enabled)
		res, err := s.SetRuleEnabled(ctx, opts(ctx, in.DryRun), in.ID, in.Body.Enabled)
		return changeOut(ctx, res, err)
	})

	api.Register(r, api.Op{
		ID: "deleteShieldRule", Method: http.MethodDelete, Path: "/shield/rules/{id}", Tag: tag, Scope: "shield:write", Idempotent: true, Destructive: true, SudoIf: "the rule is above one that bans visitors",
		Summary: "Delete a Shield rule",
	}, func(ctx context.Context, in *shieldIDIn) (*shieldChangeOut, error) {
		auditRule(ctx, s, in.ID)
		res, err := s.DeleteRule(ctx, opts(ctx, in.DryRun), in.ID)
		return changeOut(ctx, res, err)
	})

	api.Register(r, api.Op{
		ID: "orderShieldRules", Method: http.MethodPut, Path: "/shield/rules/order", Tag: tag, Scope: "shield:write", Idempotent: true, Destructive: true, SudoIf: "a rule that bans visitors moves above another rule",
		Summary: "Reorder Shield rules",
	}, func(ctx context.Context, in *shieldOrderIn) (*shieldChangeOut, error) {
		res, err := s.OrderRules(ctx, opts(ctx, in.DryRun), in.Body.IDs)
		return changeOut(ctx, res, err)
	})

	api.Register(r, api.Op{
		ID: "setShieldSiteMode", Method: http.MethodPut, Path: "/shield/sites/{id}", Tag: tag, Scope: "shield:write", Idempotent: true, Destructive: true, SudoIf: "the mode becomes on or challenge and a rule bans visitors of the site",
		Summary: "Turn Shield off, to log-only or on for a site",
	}, func(ctx context.Context, in *shieldSiteIn) (*shieldChangeOut, error) {
		audit.SetTarget(ctx, in.ID)
		audit.Detail(ctx, "mode", in.Body.Mode)
		res, err := s.SetSiteMode(ctx, opts(ctx, in.DryRun), in.ID, in.Body.Mode)
		return changeOut(ctx, res, err)
	})

	api.Register(r, api.Op{
		ID: "setShieldPreset", Method: http.MethodPut, Path: "/shield/presets/{key}", Tag: tag, Scope: "shield:write", Idempotent: true, Destructive: true, SudoIf: "it turns on rules that ban visitors, adds sites to them, or removes or moves rules above one",
		Summary:     "Enable or disable a preset",
		Description: "Enabling adds the preset rules at the top of the list for the chosen sites; disabling removes them.",
	}, func(ctx context.Context, in *shieldPresetIn) (*shieldChangeOut, error) {
		audit.SetTarget(ctx, in.Key)
		auditDetails(ctx, map[string]any{"enabled": in.Body.Enabled, "all": in.Body.All, "sites": in.Body.Sites})
		res, err := s.SetPreset(ctx, opts(ctx, in.DryRun), in.Key, in.Body.Enabled, PresetScope{All: in.Body.All, Sites: in.Body.Sites})
		return changeOut(ctx, res, err)
	})

	api.Register(r, api.Op{
		ID: "setShieldChallenge", Method: http.MethodPut, Path: "/shield/challenge", Tag: tag, Scope: "shield:write", Idempotent: true, Destructive: true,
		Summary:     "Set browser check difficulty and lifetime",
		Description: "The browser check is a JavaScript proof-of-work page served by the web server. Visitors that solve it get a signed cookie bound to their address and, with TLS fingerprints on, to the TLS stack family of a script library, so a pass copied from a browser into curl or Python is asked again.",
	}, func(ctx context.Context, in *shieldChallengeIn) (*shieldChangeOut, error) {
		auditDetails(ctx, map[string]any{"bits": in.Body.Bits, "ttl": in.Body.TTL})
		res, err := s.SetChallenge(ctx, opts(ctx, in.DryRun), in.Body)
		return changeOut(ctx, res, err)
	})

	api.Register(r, api.Op{
		ID: "setShieldFingerprints", Method: http.MethodPut, Path: "/shield/fingerprints", Tag: tag, Scope: "shield:write", Idempotent: true, SudoIf: "rules on TLS fingerprints ban visitors or stand above one that does",
		Summary:     "Turn TLS fingerprints on or off",
		Description: "The web server computes the JA4 fingerprint of every TLS client hello and logs it with each request of that connection to an enabled HTTP site whose server block the panel renders, whatever its Shield mode (sites with hand-written server blocks are skipped). It costs about 7 to 8 percent of CPU per new TLS connection. Requests that reach a site through a proxy trusted for the client address get no fingerprint, since it would describe the proxy.",
	}, func(ctx context.Context, in *shieldFingerprintsIn) (*shieldChangeOut, error) {
		audit.Detail(ctx, "enabled", fmt.Sprint(in.Body.Enabled))
		res, err := s.SetFingerprints(ctx, opts(ctx, in.DryRun), in.Body.Enabled)
		return changeOut(ctx, res, err)
	})

	api.Register(r, api.Op{
		ID: "setShieldAttack", Method: http.MethodPut, Path: "/shield/attack", Tag: tag, Scope: "shield:write", Idempotent: true, Destructive: true, SudoIf: "attack mode starts or ends later and a rule bans visitors of a site where Shield is off or only logs",
		Summary:     "Turn attack mode on or off",
		Description: "Attack mode sends every visitor of every enabled HTTP site without a solved check through the browser check and turns itself off after the given minutes. Sites with a custom configuration are not covered.",
	}, func(ctx context.Context, in *shieldAttackIn) (*shieldChangeOut, error) {
		audit.Detail(ctx, "minutes", fmt.Sprint(in.Body.Minutes))
		res, err := s.SetAttack(ctx, opts(ctx, false), in.Body.Minutes)
		return changeOut(ctx, res, err)
	})
}

func registerWAF(r *api.Registry, s *Service, tag string) {
	api.Register(r, api.Op{
		ID: "setShieldWAF", Method: http.MethodPut, Path: "/shield/waf", Tag: tag, Scope: "shield:write", Idempotent: true, Destructive: true, External: true,
		Summary:     "Replace WAF profiles and rule exclusions",
		Description: "ModSecurity with the OWASP Core Rule Set inspects sites that have a profile; files a static site serves from disk skip it, unless it falls back to an SPA or PHP front controller or serves hidden files (site exceptions, or groups of the web server list switched off). detect logs requests above the anomaly threshold; block answers them with 403. The CRS is downloaded on first use. Requires the modsecurity web server module.",
	}, func(ctx context.Context, in *shieldWAFIn) (*shieldChangeOut, error) {
		audit.Detail(ctx, "sites", fmt.Sprint(len(in.Body.Sites)))
		res, err := s.SetWAF(ctx, opts(ctx, in.DryRun), in.Body)
		return changeOut(ctx, res, err)
	})

	api.Register(r, api.Op{
		ID: "setShieldSiteWAF", Method: http.MethodPut, Path: "/shield/waf/sites/{id}", Tag: tag, Scope: "shield:write", Idempotent: true, Destructive: true, External: true,
		Summary:     "Set the WAF profile and rule exclusions of one site",
		Description: "Replaces the profile and the exclusions that apply only to this site; other sites and shared exclusions stay as they are. The CRS is downloaded on first use. Requires the modsecurity web server module.",
	}, func(ctx context.Context, in *shieldSiteWAFIn) (*shieldChangeOut, error) {
		audit.SetTarget(ctx, in.ID)
		audit.Detail(ctx, "mode", in.Body.mode())
		res, err := s.SetSiteWAF(ctx, opts(ctx, in.DryRun), in.ID, in.Body)
		return changeOut(ctx, res, err)
	})

	api.Register(r, api.Op{
		ID: "updateShieldCRS", Method: http.MethodPost, Path: "/shield/waf/crs", Tag: tag, Scope: "shield:write", Sudo: true, Destructive: true, External: true,
		Summary:     "Install another OWASP CRS release",
		Description: "Downloads the release, re-renders the configuration and rolls back to the previous release when the web server rejects it.",
	}, func(ctx context.Context, in *shieldCRSIn) (*shieldCRSOut, error) {
		st, err := s.UpdateCRS(ctx, in.Body.Version)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "version", st.Version)
		return &shieldCRSOut{Body: st}, nil
	})
}
