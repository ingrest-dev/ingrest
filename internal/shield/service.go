package shield

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/waf"
)

const (
	configKey   = "shield.config"
	powKey      = "shield.pow_key"
	driftAttack = "shield.attack"
	attackFails = 3
)

var errAttackKept = errors.New("attack mode was extended")

type Sites interface {
	List(ctx context.Context) ([]sites.Site, error)
	ApplyGuard(ctx context.Context, opts sites.Options, message string, build func(context.Context) (sites.Guard, error), commit edge.Commit) (*sites.Result, error)
	Refresh(ctx context.Context, message string) error
	GuardConflicts(ctx context.Context, g sites.Guard) ([]sites.FileConflict, error)
}

type CRS interface {
	Status(ctx context.Context) (waf.CRSStatus, error)
	Current(ctx context.Context) (rules, version string, err error)
	Ensure(ctx context.Context) error
	Latest(ctx context.Context) (string, error)
	Switch(ctx context.Context, version string) (string, error)
}

type Deps struct {
	Sites       Sites
	Allowlist   func(ctx context.Context) ([]string, error)
	GeoIP       func(ctx context.Context) (country, asn string)
	CRS         CRS
	WAFModule   func(ctx context.Context) bool
	WAFRules    string
	WAFLog      string
	BotsFile    string
	BotsNow     func()
	TrustedBots func(ctx context.Context) bool
	Preview     func(ctx context.Context, req PreviewRequest) (*RulePreview, error)
	Drift       *drift.Board
	Now         func() time.Time
}

type Service struct {
	st     *store.Store
	deps   Deps
	mu     sync.Mutex
	botsMu sync.Mutex
	stuck  int
}

type Options = sites.Options

type Result struct {
	Rule    *ShieldRule
	Version string
	Changed bool
	Diff    string
	Files   []sites.FileConflict
	Notes   []string
}

func NewService(st *store.Store, deps Deps) *Service {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	return &Service{st: st, deps: deps}
}

func (s *Service) powKey(ctx context.Context) (string, error) {
	key, err := s.st.Q.GetSetting(ctx, powKey)
	if err == nil {
		return key, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	err = s.st.Tx(ctx, func(q *db.Queries) error {
		cur, err := q.GetSetting(ctx, powKey)
		if err == nil {
			key = cur
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return err
		}
		key = hex.EncodeToString(b)
		return q.SetSetting(ctx, db.SetSettingParams{Key: powKey, Value: key, UpdatedAt: store.Now()})
	})
	return key, err
}

func (s *Service) Config(ctx context.Context) (Config, error) {
	var cfg Config
	if _, err := store.LoadJSON(ctx, s.st.Q, configKey, &cfg); err != nil {
		return cfg, err
	}
	cfg.normalize()
	return cfg, nil
}

func save(ctx context.Context, q *db.Queries, cfg Config) error {
	return store.SaveJSON(ctx, q, configKey, cfg)
}

func (s *Service) env(ctx context.Context) (Env, error) {
	env := Env{Now: s.deps.Now()}
	key, err := s.powKey(ctx)
	if err != nil {
		return env, err
	}
	env.PowKey = key
	if s.deps.Allowlist != nil {
		trusted, err := s.deps.Allowlist(ctx)
		if err != nil {
			return env, err
		}
		env.Trusted = trusted
	}
	if s.deps.GeoIP != nil {
		env.Country, env.ASN = s.deps.GeoIP(ctx)
	}
	env.Bots = LoadBots(s.deps.BotsFile)
	env.TrustedBots = s.trustedBots(ctx)
	if s.deps.CRS != nil {
		env.WAFModule = s.deps.WAFModule != nil && s.deps.WAFModule(ctx)
		rules, version, err := s.deps.CRS.Current(ctx)
		if err != nil {
			return env, err
		}
		env.CRS, env.CRSVersion = rules, waf.SetupVersion(version)
		env.WAFRules, env.WAFLog = s.deps.WAFRules, s.deps.WAFLog
	}
	return env, nil
}

func (s *Service) Guard(ctx context.Context) (*Guard, error) {
	cfg, err := s.Config(ctx)
	if err != nil {
		return nil, err
	}
	env, err := s.env(ctx)
	if err != nil {
		return nil, err
	}
	return NewGuard(cfg, env), nil
}

func (s *Service) SitesGuard(ctx context.Context) (sites.Guard, error) {
	g, err := s.Guard(ctx)
	if err != nil {
		return nil, fmt.Errorf("shield settings: %w", err)
	}
	return g, nil
}

func (s *Service) Refresh(ctx context.Context, message string) error {
	return s.deps.Sites.Refresh(ctx, message)
}

func clone(cfg Config) (Config, error) {
	var out Config
	raw, err := json.Marshal(cfg)
	if err != nil {
		return out, err
	}
	err = json.Unmarshal(raw, &out)
	out.normalize()
	return out, err
}

func knownIDs(list []sites.Site) map[string]bool {
	known := map[string]bool{}
	for _, site := range list {
		known[site.ID] = true
	}
	return known
}

func pruneSites(cfg *Config, known map[string]bool) {
	for i := range cfg.Rules {
		r := &cfg.Rules[i]
		scoped := len(r.Sites) > 0
		r.Sites = slices.DeleteFunc(r.Sites, func(id string) bool { return !known[id] })
		if scoped && len(r.Sites) == 0 {
			r.Disabled, r.Orphaned = true, true
		}
		if len(r.Sites) > 0 {
			r.Orphaned = false
		}
	}
}

func validateConfig(cfg *Config, list []sites.Site) error {
	known := knownIDs(list)
	for id, mode := range cfg.Sites {
		if !known[id] || mode == ModeOff {
			delete(cfg.Sites, id)
			continue
		}
		if mode != ModeOn && mode != ModeLog && mode != ModeChallenge {
			return invalid("mode", "off, log, on or challenge")
		}
	}
	if err := validateWAF(&cfg.WAF, known); err != nil {
		return err
	}
	if err := cfg.Challenge.validate(); err != nil {
		var fe *fielderr.Error
		if errors.As(err, &fe) {
			fe.Field = "challenge." + fe.Field
		}
		return err
	}
	if len(cfg.Rules) > maxRules {
		return invalid("rules", "at most %d rules", maxRules)
	}
	pruneSites(cfg, known)
	ids := map[string]bool{}
	for i := range cfg.Rules {
		r := &cfg.Rules[i]
		if ids[r.ID] {
			return invalid(fmt.Sprintf("rules[%d].id", i), "duplicate id")
		}
		ids[r.ID] = true
		if r.Orphaned && !r.Disabled {
			return invalid(fmt.Sprintf("rules[%d].disabled", i), "the sites of this rule were deleted: choose sites before turning it on")
		}
		if err := validateRule(fmt.Sprintf("rules[%d]", i), r, known); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) mutate(ctx context.Context, opts Options, message string, fn func(cfg *Config) (*ShieldRule, error)) (*Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.Config(ctx)
	if err != nil {
		return nil, err
	}
	next, err := clone(cur)
	if err != nil {
		return nil, err
	}
	list, err := s.deps.Sites.List(ctx)
	if err != nil {
		return nil, err
	}
	pruneSites(&next, knownIDs(list))
	target, err := fn(&next)
	if err != nil {
		return nil, err
	}
	if err := validateConfig(&next, list); err != nil {
		return nil, relative(err, next, target)
	}
	if !opts.Sudo {
		base, err := clone(cur)
		if err != nil {
			return nil, err
		}
		_ = validateConfig(&base, list)
		if was, will := base.rendered(), next.rendered(); addsBans(was, will) || exposesToBans(was, will, list, s.deps.Now()) {
			return nil, ErrBanSudo
		}
	}
	if target != nil {
		if _, r := next.rule(target.ID); r != nil {
			target = r
		}
	}
	build := func(ctx context.Context) (sites.Guard, error) {
		env, err := s.env(ctx)
		if err != nil {
			return nil, err
		}
		return NewGuard(next, env), nil
	}
	res, err := s.deps.Sites.ApplyGuard(ctx, opts, message, build, func(ctx context.Context, q *db.Queries) error {
		return save(ctx, q, next)
	})
	if err != nil {
		return nil, err
	}
	if !opts.DryRun && s.deps.BotsNow != nil {
		bots := LoadBots(s.deps.BotsFile)
		on := s.trustedBots(ctx)
		if usesBots(next) && !usesBots(cur) && bots.UpdatedAt == nil || on && wantsTrusted(next) && !wantsTrusted(cur) && len(bots.Trusted) == 0 {
			s.deps.BotsNow()
		}
	}
	out := &Result{Version: res.Version, Changed: res.Changed, Diff: res.Diff, Files: res.Files}
	if target != nil {
		r := *target
		out.Rule = &r
		out.Notes = idleNotes(next, r, list)
	}
	return out, nil
}

func (r ShieldRule) bans() bool {
	return r.Ban && r.Action == ActionBlock && !r.Disabled && !r.LogOnly
}

func (c Config) rendered() Config {
	c.Rules = slices.Clone(c.Rules)
	for i, r := range c.Rules {
		c.Rules[i].Disabled = r.Disabled || c.noFingerprint(r)
	}
	return c
}

func addsBans(cur, next Config) bool {
	return slices.ContainsFunc(next.Rules, func(r ShieldRule) bool {
		if !r.bans() {
			return false
		}
		_, was := cur.rule(r.ID)
		if was == nil || !was.bans() || !reflect.DeepEqual(was.Conditions, r.Conditions) {
			return true
		}
		return len(was.Sites) > 0 && (len(r.Sites) == 0 || slices.ContainsFunc(r.Sites, func(id string) bool { return !slices.Contains(was.Sites, id) }))
	})
}

func exposesToBans(cur, next Config, list []sites.Site, now time.Time) bool {
	times := []time.Time{now}
	for _, end := range []*time.Time{cur.Attack, next.Attack} {
		if end != nil && end.After(now) {
			times = append(times, *end)
		}
	}
	for _, site := range list {
		if siteGuardError(site) != nil {
			continue
		}
		for i, r := range next.Rules {
			if !r.bans() || !r.covers(site.ID) {
				continue
			}
			lost := losesCover(cur, next.Rules[:i], r.ID, site.ID)
			if slices.ContainsFunc(times, func(at time.Time) bool {
				return next.actsOn(site.ID, at) && (lost || !cur.actsOn(site.ID, at))
			}) {
				return true
			}
		}
	}
	return false
}

func losesCover(cur Config, above []ShieldRule, ban, site string) bool {
	at, _ := cur.rule(ban)
	if at < 0 {
		return false
	}
	return slices.ContainsFunc(cur.Rules[:at], func(was ShieldRule) bool {
		return was.shields(site) && !slices.ContainsFunc(above, func(r ShieldRule) bool {
			return r.ID == was.ID && r.shields(site) && matchesAll(was.Conditions, r.Conditions)
		})
	})
}

func (r ShieldRule) covers(site string) bool {
	return len(r.Sites) == 0 || slices.Contains(r.Sites, site)
}

func (r ShieldRule) shields(site string) bool {
	return !r.Disabled && !r.bans() && r.covers(site)
}

func matchesAll(was, next []ShieldCondition) bool {
	return !slices.ContainsFunc(next, func(n ShieldCondition) bool {
		return !slices.ContainsFunc(was, func(w ShieldCondition) bool {
			if w.Field != n.Field || w.Header != n.Header || w.Op != n.Op {
				return false
			}
			less, more := w.Values, n.Values
			if n.negated() {
				less, more = more, less
			}
			return !slices.ContainsFunc(less, func(v string) bool { return !slices.Contains(more, v) })
		})
	})
}

func idleNotes(cfg Config, r ShieldRule, list []sites.Site) []string {
	if r.Disabled {
		return nil
	}
	var off, logged []string
	for _, site := range list {
		if len(r.Sites) > 0 && !slices.Contains(r.Sites, site.ID) {
			continue
		}
		switch cfg.Mode(site.ID) {
		case ModeOff:
			off = append(off, site.Name)
		case ModeLog:
			logged = append(logged, site.Name)
		}
	}
	const how = "set the site mode to on or challenge with PUT /shield/sites/{id}"
	var notes []string
	switch {
	case len(r.Sites) == 0 && len(off) == len(list) && len(list) > 0:
		notes = append(notes, "Shield is off on every site, so this rule acts nowhere: "+how)
	case len(r.Sites) > 0 && len(off) > 0:
		notes = append(notes, "Shield is off on "+strings.Join(off, ", ")+", so this rule does not act there: "+how)
	}
	if len(r.Sites) > 0 && len(logged) > 0 && r.Action != ActionAllow && !r.LogOnly {
		notes = append(notes, "Shield only logs on "+strings.Join(logged, ", ")+", so matches there are recorded, not acted on: "+how)
	}
	return notes
}

func relative(err error, cfg Config, target *ShieldRule) error {
	var fe *fielderr.Error
	if target == nil || !errors.As(err, &fe) {
		return err
	}
	i, _ := cfg.rule(target.ID)
	prefix := fmt.Sprintf("rules[%d].", i)
	if rest, ok := strings.CutPrefix(fe.Field, prefix); ok {
		return &fielderr.Error{Field: rest, Msg: fe.Msg, Err: ErrInvalid}
	}
	return err
}

func rebase(err error, from, to string) error {
	var fe *fielderr.Error
	if !errors.As(err, &fe) {
		return err
	}
	if rest, ok := strings.CutPrefix(fe.Field, from); ok {
		return &fielderr.Error{Field: to + rest, Msg: fe.Msg, Err: fe.Err}
	}
	return err
}

func (s *Service) CreateRule(ctx context.Context, opts Options, r ShieldRule) (*Result, error) {
	return s.mutate(ctx, opts, "shield: add rule "+cleanName(r.Name), func(cfg *Config) (*ShieldRule, error) {
		if err := s.knownSites(ctx, r.Sites); err != nil {
			return nil, err
		}
		r.ID, r.Managed = NewID(), ""
		cfg.Rules = append(cfg.Rules, r)
		return &r, nil
	})
}

func (s *Service) guardedSite(ctx context.Context, id string) error {
	list, err := s.deps.Sites.List(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(x sites.Site) bool { return x.ID == id })
	if i < 0 {
		return ErrNotFound
	}
	return siteGuardError(list[i])
}

func (s *Service) knownSites(ctx context.Context, ids []string) error {
	list, err := s.deps.Sites.List(ctx)
	if err != nil {
		return err
	}
	known := knownIDs(list)
	for i, id := range ids {
		if !known[id] {
			return invalid(fmt.Sprintf("sites[%d]", i), "unknown site")
		}
	}
	return nil
}

func siteGuardError(site sites.Site) error {
	switch {
	case site.Type == sites.TypeStream:
		return invalid("mode", "%s is a stream site: Shield and WAF work on HTTP sites", site.Name)
	case site.Spec.Custom != "":
		return invalid("mode", "%s has a custom configuration, so the panel adds no Shield or WAF lines to it", site.Name)
	}
	return nil
}

func (s *Service) UpdateRule(ctx context.Context, opts Options, id string, r ShieldRule) (*Result, error) {
	return s.mutate(ctx, opts, "shield: update rule "+cleanName(r.Name), func(cfg *Config) (*ShieldRule, error) {
		i, cur := cfg.rule(id)
		if cur == nil {
			return nil, ErrNotFound
		}
		if err := s.knownSites(ctx, r.Sites); err != nil {
			return nil, err
		}
		next := r
		if cur.Managed != "" {
			next = *cur
			next.Disabled, next.LogOnly, next.Sites = r.Disabled, r.LogOnly, r.Sites
		}
		next.ID, next.Managed, next.Orphaned = cur.ID, cur.Managed, cur.Orphaned
		cfg.Rules[i] = next
		return &next, nil
	})
}

func (s *Service) SetRuleEnabled(ctx context.Context, opts Options, id string, enabled bool) (*Result, error) {
	return s.mutate(ctx, opts, "shield: toggle rule", func(cfg *Config) (*ShieldRule, error) {
		_, cur := cfg.rule(id)
		if cur == nil {
			return nil, ErrNotFound
		}
		cur.Disabled = !enabled
		return cur, nil
	})
}

func (s *Service) DeleteRule(ctx context.Context, opts Options, id string) (*Result, error) {
	return s.mutate(ctx, opts, "shield: delete rule", func(cfg *Config) (*ShieldRule, error) {
		i, cur := cfg.rule(id)
		if cur == nil {
			return nil, ErrNotFound
		}
		if cur.Managed != "" {
			return nil, ErrManaged
		}
		cfg.Rules = slices.Delete(cfg.Rules, i, i+1)
		return nil, nil
	})
}

func (s *Service) OrderRules(ctx context.Context, opts Options, ids []string) (*Result, error) {
	return s.mutate(ctx, opts, "shield: reorder rules", func(cfg *Config) (*ShieldRule, error) {
		if len(ids) != len(cfg.Rules) {
			return nil, invalid("ids", "list every rule exactly once")
		}
		next := make([]ShieldRule, 0, len(ids))
		seen := map[string]bool{}
		for i, id := range ids {
			_, r := cfg.rule(id)
			if r == nil || seen[id] {
				return nil, invalid(fmt.Sprintf("ids[%d]", i), "unknown or repeated rule")
			}
			seen[id] = true
			next = append(next, *r)
		}
		cfg.Rules = next
		return nil, nil
	})
}

func (s *Service) SetSiteMode(ctx context.Context, opts Options, site, mode string) (*Result, error) {
	return s.mutate(ctx, opts, "shield: site mode "+mode, func(cfg *Config) (*ShieldRule, error) {
		if err := s.guardedSite(ctx, site); err != nil && (mode != ModeOff || errors.Is(err, ErrNotFound)) {
			return nil, err
		}
		switch mode {
		case ModeOff:
			delete(cfg.Sites, site)
		case ModeOn, ModeLog, ModeChallenge:
			cfg.Sites[site] = mode
		default:
			return nil, invalid("mode", "off, log, on or challenge")
		}
		return nil, nil
	})
}

type PresetScope struct {
	All   bool
	Sites []string
}

func (s *Service) SetPreset(ctx context.Context, opts Options, key string, enabled bool, scope PresetScope) (*Result, error) {
	p := findPreset(key)
	if p == nil {
		return nil, ErrNotFound
	}
	verb := "disable"
	if enabled {
		verb = "enable"
		if scope.All {
			scope.Sites = nil
		} else if len(scope.Sites) == 0 {
			return nil, invalid("sites", "choose the sites or all sites")
		}
		list, err := s.deps.Sites.List(ctx)
		if err != nil {
			return nil, err
		}
		for _, id := range scope.Sites {
			if !slices.ContainsFunc(list, func(site sites.Site) bool { return site.ID == id }) {
				return nil, invalid("sites", "unknown site %s", id)
			}
		}
	}
	return s.mutate(ctx, opts, fmt.Sprintf("shield: %s preset %s", verb, key), func(cfg *Config) (*ShieldRule, error) {
		prev := map[string]ShieldRule{}
		for _, r := range cfg.Rules {
			if r.Managed != "" && PresetOf(r.Managed) == key {
				prev[r.Managed] = r
			}
		}
		cfg.Rules = slices.DeleteFunc(cfg.Rules, func(r ShieldRule) bool { return r.Managed != "" && PresetOf(r.Managed) == key })
		cfg.Presets = slices.DeleteFunc(cfg.Presets, func(k string) bool { return k == key })
		if !enabled {
			return nil, nil
		}
		cfg.Presets = append(cfg.Presets, key)
		var managed []ShieldRule
		for _, r := range p.Rules {
			r.ID = NewID()
			if old, ok := prev[r.Managed]; ok {
				r.ID, r.Disabled, r.LogOnly = old.ID, old.Disabled && !old.Orphaned, old.LogOnly
			}
			r.Sites = slices.Clone(scope.Sites)
			r.Conditions = slices.Clone(r.Conditions)
			for j := range r.Conditions {
				r.Conditions[j].Values = slices.Clone(r.Conditions[j].Values)
			}
			if r.Limit != nil {
				l := *r.Limit
				r.Limit = &l
			}
			managed = append(managed, r)
		}
		cfg.Rules = append(managed, cfg.Rules...)
		return nil, nil
	})
}

func (s *Service) SetWAF(ctx context.Context, opts Options, w WAFConfig) (*Result, error) {
	if s.deps.CRS == nil {
		return nil, errors.New("WAF is not available")
	}
	cfg, err := clone(Config{WAF: w})
	if err != nil {
		return nil, err
	}
	list, err := s.deps.Sites.List(ctx)
	if err != nil {
		return nil, err
	}
	if err := cmp.Or(checkWAFPaths(w.Exclusions), validateWAF(&cfg.WAF, knownIDs(list))); err != nil {
		return nil, rebase(err, "waf.", "")
	}
	if len(cfg.WAF.Sites) > 0 && !opts.DryRun {
		if err := s.deps.CRS.Ensure(ctx); err != nil {
			return nil, &crsError{Op: "install OWASP CRS", Err: err}
		}
	}
	res, err := s.mutate(ctx, opts, "shield: WAF settings", func(cfg *Config) (*ShieldRule, error) {
		for _, site := range list {
			_, added := w.Sites[site.ID]
			_, had := cfg.WAF.Sites[site.ID]
			if err := siteGuardError(site); err != nil && added && !had {
				return nil, rebase(err, "mode", "waf.sites."+site.ID+".mode")
			}
		}
		cfg.WAF = w
		cfg.normalize()
		return nil, nil
	})
	return res, rebase(err, "waf.", "")
}

func (s *Service) SetSiteWAF(ctx context.Context, opts Options, id string, in SiteWAF) (*Result, error) {
	if s.deps.CRS == nil {
		return nil, errors.New("WAF is not available")
	}
	list, err := s.deps.Sites.List(ctx)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	var target *sites.Site
	for i, site := range list {
		known[site.ID] = true
		if site.ID == id {
			target = &list[i]
		}
	}
	if target == nil {
		return nil, ErrNotFound
	}
	own := WAFConfig{Sites: map[string]WAFSite{}, Exclusions: slices.Clone(in.Exclusions)}
	if in.Profile != nil {
		own.Sites[id] = *in.Profile
	}
	for i := range own.Exclusions {
		own.Exclusions[i].Sites = []string{id}
	}
	if err := cmp.Or(checkWAFPaths(in.Exclusions), validateWAF(&own, known)); err != nil {
		return nil, rebase(rebase(err, "waf.sites."+id+".", "profile."), "waf.", "")
	}
	if in.Profile != nil && !opts.DryRun {
		if err := s.deps.CRS.Ensure(ctx); err != nil {
			return nil, &crsError{Op: "install OWASP CRS", Err: err}
		}
	}
	res, err := s.mutate(ctx, opts, "shield: WAF settings of a site", func(cfg *Config) (*ShieldRule, error) {
		_, had := cfg.WAF.Sites[id]
		if in.Profile != nil && !had {
			now, err := s.deps.Sites.List(ctx)
			if err != nil {
				return nil, err
			}
			i := slices.IndexFunc(now, func(v sites.Site) bool { return v.ID == id })
			if i < 0 {
				return nil, ErrNotFound
			}
			if err := siteGuardError(now[i]); err != nil {
				return nil, rebase(err, "mode", "waf.sites."+id+".mode")
			}
		}
		for i, e := range own.Exclusions {
			if slices.ContainsFunc(cfg.WAF.Exclusions, func(x WAFExclusion) bool { return x.ID == e.ID && !siteOnly(x, id) }) {
				return nil, invalid(fmt.Sprintf("exclusions[%d].id", i), "belongs to another exclusion")
			}
		}
		if cfg.WAF.Sites == nil {
			cfg.WAF.Sites = map[string]WAFSite{}
		}
		delete(cfg.WAF.Sites, id)
		maps.Copy(cfg.WAF.Sites, own.Sites)
		cfg.WAF.Exclusions = append(slices.DeleteFunc(cfg.WAF.Exclusions, func(e WAFExclusion) bool {
			return siteOnly(e, id)
		}), own.Exclusions...)
		cfg.normalize()
		return nil, nil
	})
	return res, siteWAFField(err, id)
}

func siteWAFField(err error, id string) error {
	var fe *fielderr.Error
	if errors.As(err, &fe) && fe.Field == "waf.exclusions" {
		return &fielderr.Error{Field: "exclusions", Msg: fe.Msg, Err: fe.Err}
	}
	return rebase(err, "waf.sites."+id+".", "profile.")
}

type crsError struct {
	Op  string
	Err error
}

func (e *crsError) Error() string { return e.Op + ": " + e.Err.Error() }

func (e *crsError) Unwrap() error { return e.Err }

func siteOnly(e WAFExclusion, id string) bool {
	return len(e.Sites) == 1 && e.Sites[0] == id
}

func (s *Service) UpdateCRS(ctx context.Context, version string) (waf.CRSStatus, error) {
	if s.deps.CRS == nil {
		return waf.CRSStatus{}, errors.New("WAF is not available")
	}
	var err error
	if version == "" {
		if version, err = s.deps.CRS.Latest(ctx); err != nil {
			return waf.CRSStatus{}, &crsError{Op: "find the latest OWASP CRS", Err: err}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, err := s.deps.CRS.Status(ctx); err == nil && cur.Installed && cur.Version == version {
		return cur, nil
	}
	prev, err := s.deps.CRS.Switch(ctx, version)
	if err != nil {
		return waf.CRSStatus{}, &crsError{Op: "install OWASP CRS " + version, Err: err}
	}
	if err := s.Refresh(ctx, "shield: OWASP CRS "+version); err != nil {
		err = fmt.Errorf("apply OWASP CRS %s: %w", version, err)
		if prev == version || prev == "" {
			return waf.CRSStatus{}, err
		}
		bg := context.WithoutCancel(ctx)
		_, rerr := s.deps.CRS.Switch(bg, prev)
		if rerr == nil {
			rerr = s.Refresh(bg, "shield: OWASP CRS rollback to "+prev)
		}
		if rerr != nil {
			err = errors.Join(err, fmt.Errorf("roll back to %s: %w", prev, rerr))
		}
		return waf.CRSStatus{}, err
	}
	return s.deps.CRS.Status(ctx)
}

func (s *Service) SetChallenge(ctx context.Context, opts Options, c Challenge) (*Result, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	return s.mutate(ctx, opts, "shield: challenge settings", func(cfg *Config) (*ShieldRule, error) {
		cfg.Challenge = c
		return nil, nil
	})
}

func (s *Service) SetFingerprints(ctx context.Context, opts Options, on bool) (*Result, error) {
	msg := "shield: TLS fingerprints off"
	if on {
		msg = "shield: TLS fingerprints on"
	}
	return s.mutate(ctx, opts, msg, func(cfg *Config) (*ShieldRule, error) {
		cfg.Fingerprints = on
		return nil, nil
	})
}

func (s *Service) SetAttack(ctx context.Context, opts Options, minutes int) (*Result, error) {
	if minutes < 0 || minutes > 1440 {
		return nil, invalid("minutes", "between 0 and 1440")
	}
	msg := "shield: attack mode off"
	if minutes > 0 {
		msg = fmt.Sprintf("shield: attack mode for %d min", minutes)
	}
	return s.mutate(ctx, opts, msg, func(cfg *Config) (*ShieldRule, error) {
		cfg.Attack = nil
		if minutes > 0 {
			until := s.deps.Now().UTC().Add(time.Duration(minutes) * time.Minute).Truncate(time.Second)
			cfg.Attack = &until
		}
		return nil, nil
	})
}

func (s *Service) expireAttack(ctx context.Context) error {
	cfg, err := s.Config(ctx)
	if err != nil || cfg.Attack == nil || s.deps.Now().Before(*cfg.Attack) {
		return err
	}
	_, err = s.mutate(ctx, Options{Actor: "system"}, "shield: attack mode expired", func(cfg *Config) (*ShieldRule, error) {
		if cfg.Attack == nil || s.deps.Now().Before(*cfg.Attack) {
			return nil, errAttackKept
		}
		cfg.Attack = nil
		return nil, nil
	})
	if errors.Is(err, errAttackKept) {
		return nil
	}
	return err
}

func (s *Service) tickAttack(ctx context.Context) {
	err := s.expireAttack(ctx)
	if err == nil {
		s.stuck = 0
		s.deps.Drift.Clear(driftAttack)
		return
	}
	slog.Error("expire shield attack mode", "err", err)
	if s.stuck++; s.stuck >= attackFails {
		s.deps.Drift.Set(drift.Item{Key: driftAttack, Code: "shield_attack", Args: []string{err.Error()}, Link: "/shield"})
	}
}

func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tickAttack(ctx)
		}
	}
}
