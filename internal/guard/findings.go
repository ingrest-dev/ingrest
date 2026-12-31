package guard

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	recentFor   = time.Hour
	recentMax   = 500
	bufferMax   = 5000
	argsMax     = 1000
	ctrRefresh  = 5 * time.Second
	missFor     = time.Minute
	partialMiss = 15 * time.Second
	maxBackoff  = 5
	stableFor   = 30 * time.Minute
	sickChecks  = 4
	sickAlert   = 2
	lostChecks  = 3
	listDefault = 500
)

var (
	inspectWait = 6 * time.Second
	probeWait   = 5 * time.Second
	waitPoll    = 2 * time.Second
)

type pending struct {
	hit      hit
	workload string
	count    int64
	first    time.Time
	last     time.Time
}

type Recent struct {
	Rule     string
	Name     string
	Severity string
	Workload string
	Target   string
	At       time.Time
	fp       string
}

func (ig RuntimeIgnore) matches(h hit, workload string) bool {
	return (ig.Rule == "" || ig.Rule == h.Rule) &&
		(ig.Workload == "" || ig.Workload == workload) &&
		(ig.Binary == "" || ig.Binary == h.Binary || ig.Binary == base(h.Binary)) &&
		(ig.Parent == "" || ig.Parent == h.Parent || ig.Parent == base(h.Parent)) &&
		(ig.Path == "" || strings.Contains(h.Target, ig.Path))
}

func (rs RuntimeSettings) on(rule string) bool {
	if slices.Contains(OptIn, rule) {
		return slices.Contains(rs.Enabled, rule)
	}
	return !slices.Contains(rs.Disabled, rule)
}

func (rs RuntimeSettings) ignored(h hit, workload string) bool {
	if slices.Contains(Rules, h.Rule) && !rs.on(h.Rule) {
		return true
	}
	return slices.ContainsFunc(rs.Ignores, func(ig RuntimeIgnore) bool { return ig.matches(h, workload) })
}

func Workload(c containers.ContainerSummary) string {
	if user, ok := strings.CutPrefix(c.Runtime, "docker@"); ok {
		return "rootless:" + user + "/" + c.Name
	}
	if c.Stack != "" && c.Service != "" {
		return "stack:" + c.Stack + "/" + c.Service
	}
	return "container:" + c.Name
}

func (s *Service) container(ctx context.Context, id string) (containers.ContainerSummary, bool) {
	find := func() (containers.ContainerSummary, bool) {
		for _, c := range s.ctrs {
			if strings.HasPrefix(c.ID, id) {
				return c, true
			}
		}
		return containers.ContainerSummary{}, false
	}
	s.ctrMu.Lock()
	defer s.ctrMu.Unlock()
	if c, ok := find(); ok {
		return c, true
	}
	now := time.Now()
	if s.d.Containers == nil || now.Sub(s.ctrAt) < ctrRefresh || now.Before(s.miss[id]) {
		return containers.ContainerSummary{}, false
	}
	s.ctrAt = now
	list, err := s.d.Containers(ctx)
	partial := errors.Is(err, ErrPartialList)
	if err != nil && !partial {
		return containers.ContainerSummary{}, false
	}
	if partial {
		list = keepUnlisted(list, s.ctrs)
	}
	s.ctrs = list
	c, ok := find()
	if !ok {
		if s.miss == nil || len(s.miss) > 1000 {
			s.miss = map[string]time.Time{}
		}
		pin := missFor
		if partial {
			pin = partialMiss
		}
		s.miss[id] = now.Add(pin)
	}
	return c, ok
}

func keepUnlisted(list, old []containers.ContainerSummary) []containers.ContainerSummary {
	runtimes := map[string]bool{}
	for _, c := range list {
		runtimes[c.Runtime] = true
	}
	for _, c := range old {
		if !runtimes[c.Runtime] {
			list = append(list, c)
		}
	}
	return list
}

func (s *Service) connWorkload(ctx context.Context, id string) string {
	return s.workloadOf(ctx, id, true)
}

func (s *Service) workload(ctx context.Context, id string) string {
	return s.workloadOf(ctx, id, false)
}

func (s *Service) workloadOf(ctx context.Context, id string, hostNet bool) string {
	if id == "" {
		return "host"
	}
	c, ok := s.container(ctx, id)
	switch {
	case !ok:
		return "container:" + id[:min(len(id), 12)]
	case hostNet && c.HostNetwork && c.Runtime == "docker":
		return "host"
	}
	return Workload(c)
}

func (s *Service) skipContainer(id string) bool {
	c, ok := s.container(context.Background(), id)
	return ok && c.System && c.Name != edge.ContainerName
}

func (s *Service) edgeContainer(id string) bool {
	c, ok := s.container(context.Background(), id)
	return ok && c.Name == edge.ContainerName
}

func (s *Service) record(ctx context.Context, h hit, at time.Time) {
	workload := s.workload(ctx, h.Container)
	if h.Scope != "" && h.Scope != workload {
		return
	}
	s.setMu.Lock()
	set := s.set
	s.setMu.Unlock()
	if set.ignored(h, workload) {
		return
	}
	fp := h.fingerprint(workload)
	s.bufMu.Lock()
	defer s.bufMu.Unlock()
	folded := false
	if _, ok := s.buf[fp]; !ok {
		full := len(s.buf) >= bufferMax && h.Severity != SeverityCritical
		if folded = full || !s.limit.admit(group{h.Rule, workload}, fp, time.Now()); folded {
			h.Target = otherTargets
			fp = h.Rule + "|" + workload + "|" + otherTargets
		}
	}
	if p, ok := s.buf[fp]; ok {
		p.count++
		p.last = at
		p.hit = h
		return
	}
	s.buf[fp] = &pending{hit: h, workload: workload, count: 1, first: at, last: at}
	if !folded {
		s.recent = addRecent(s.recent, Recent{Rule: h.Rule, Name: h.Name, Severity: h.Severity, Workload: workload, Target: h.Target, At: at, fp: fp})
	}
}

func (s *Service) Recent(rule string) []Recent {
	s.bufMu.Lock()
	defer s.bufMu.Unlock()
	since := time.Now().Add(-recentFor)
	out := []Recent{}
	for _, r := range s.recent {
		if r.At.After(since) && (rule == "" || r.Rule == rule) {
			out = append(out, r)
		}
	}
	return out
}

func (s *Service) flush(ctx context.Context) error {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	s.bufMu.Lock()
	batch := s.buf
	s.buf = map[string]*pending{}
	s.bufMu.Unlock()
	if len(batch) == 0 {
		return nil
	}
	err := s.d.Store.Tx(ctx, func(q *db.Queries) error {
		for fp, p := range batch {
			id, err := uuid.NewV7()
			if err != nil {
				return err
			}
			chain, _ := json.Marshal(p.hit.Chain)
			if _, err := q.AddGuardFinding(ctx, db.AddGuardFindingParams{
				ID: id.String(), NodeID: store.LocalNode, Fingerprint: fp, Rule: p.hit.Rule, Severity: p.hit.Severity, Workload: p.workload,
				Binary: p.hit.Binary, Args: textx.Cut(p.hit.Args, argsMax), Parent: p.hit.Parent, Chain: string(chain), Target: p.hit.Target,
				Uid: int64(p.hit.UID), Count: p.count, FirstSeen: p.first.UTC(), LastSeen: p.last.UTC(),
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		s.bufMu.Lock()
		for fp, p := range batch {
			if cur, ok := s.buf[fp]; ok {
				cur.count += p.count
				cur.first = p.first
			} else {
				s.buf[fp] = p
			}
		}
		s.bufMu.Unlock()
		return err
	}
	s.changed("finding")
	return nil
}

func toFinding(r db.GuardFinding) RuntimeFinding {
	chain := []string{}
	_ = json.Unmarshal([]byte(r.Chain), &chain)
	return RuntimeFinding{
		ID: r.ID, Rule: r.Rule, Severity: r.Severity, Workload: r.Workload, Binary: r.Binary, Args: r.Args, Parent: r.Parent,
		Chain: chain, Target: r.Target, UID: r.Uid, Count: r.Count, FirstSeen: r.FirstSeen, LastSeen: r.LastSeen,
	}
}

type ListParams struct {
	Range    string
	Rule     string
	Severity string
	Query    string
	Limit    int
}

var ranges = map[string]time.Duration{"1h": time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour, "all": 0}

func (s *Service) List(ctx context.Context, p ListParams) ([]RuntimeFinding, error) {
	since := time.Time{}
	if d := ranges[p.Range]; d > 0 {
		since = store.Now().Add(-d)
	}
	if p.Limit <= 0 {
		p.Limit = listDefault
	}
	rows, err := s.d.Store.Q.ListGuardFindings(ctx, db.ListGuardFindingsParams{NodeID: store.LocalNode, Since: since, Rule: p.Rule, Severity: p.Severity, Query: p.Query, Lim: int64(p.Limit)})
	if err != nil {
		return nil, err
	}
	out := make([]RuntimeFinding, 0, len(rows))
	names := s.ruleNames()
	for _, r := range rows {
		f := toFinding(r)
		f.RuleName = names[f.Rule]
		out = append(out, f)
	}
	return out, nil
}

func (s *Service) ruleNames() map[string]string {
	out := map[string]string{}
	for _, r := range s.settingsNow().Custom {
		out[r.ID] = r.Name
	}
	return out
}

func (s *Service) Get(ctx context.Context, id string) (*RuntimeFinding, error) {
	r, err := s.d.Store.Q.GetGuardFinding(ctx, db.GetGuardFindingParams{NodeID: store.LocalNode, ID: id})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	f := toFinding(r)
	f.RuleName = s.ruleNames()[f.Rule]
	return &f, nil
}

func (s *Service) Delete(ctx context.Context, id string) error {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	fp, err := s.d.Store.Q.DeleteGuardFinding(ctx, db.DeleteGuardFindingParams{NodeID: store.LocalNode, ID: id})
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	s.bufMu.Lock()
	delete(s.buf, fp)
	s.recent = slices.DeleteFunc(s.recent, func(x Recent) bool { return x.fp == fp })
	s.bufMu.Unlock()
	s.changed("delete")
	return nil
}

func (s *Service) Clear(ctx context.Context) error {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	s.bufMu.Lock()
	s.buf = map[string]*pending{}
	s.recent, s.limit = nil, groupLimit{}
	s.bufMu.Unlock()
	if err := s.d.Store.Q.ClearGuardFindings(ctx, store.LocalNode); err != nil {
		return err
	}
	s.changed("clear")
	return nil
}

func (s *Service) counts(ctx context.Context) RuntimeCounts {
	var out RuntimeCounts
	rows, err := s.d.Store.Q.CountGuardFindings(ctx, db.CountGuardFindingsParams{NodeID: store.LocalNode, LastSeen: store.Now().Add(-24 * time.Hour)})
	if err != nil {
		return out
	}
	for _, r := range rows {
		switch r.Severity {
		case SeverityCritical:
			out.Critical = r.N
		case SeverityWarning:
			out.Warning = r.N
		}
	}
	return out
}

func (s *Service) prune(ctx context.Context) error {
	s.setMu.Lock()
	days := s.set.RetentionDays
	s.setMu.Unlock()
	if err := s.d.Store.Q.PruneGuardFindings(ctx, db.PruneGuardFindingsParams{NodeID: store.LocalNode, LastSeen: store.Now().AddDate(0, 0, -days)}); err != nil {
		return err
	}
	return s.trim(ctx, severityRows)
}

func (s *Service) Settings(ctx context.Context) (RuntimeSettings, error) {
	st, err := s.load(ctx)
	if err != nil {
		return RuntimeSettings{}, err
	}
	return st.settings(), nil
}

func validate(in *RuntimeSettings) error {
	if in.Disabled == nil {
		in.Disabled = []string{}
	}
	if in.Ignores == nil {
		in.Ignores = []RuntimeIgnore{}
	}
	if in.Enabled == nil {
		in.Enabled = []string{}
	}
	for _, r := range in.Disabled {
		if !slices.Contains(OptOut, r) {
			return &fielderr.Error{Field: "disabled", Msg: "unknown rule " + r}
		}
	}
	for _, r := range in.Enabled {
		if !slices.Contains(OptIn, r) {
			return &fielderr.Error{Field: "enabled", Msg: "not an opt-in rule: " + r}
		}
	}
	slices.Sort(in.Disabled)
	in.Disabled = slices.Compact(in.Disabled)
	slices.Sort(in.Enabled)
	in.Enabled = slices.Compact(in.Enabled)
	if in.Severity == nil {
		in.Severity = map[string]string{}
	}
	for r, v := range in.Severity {
		if !slices.Contains(Rules, r) {
			return &fielderr.Error{Field: "severity", Msg: "unknown rule " + r}
		}
		if !slices.Contains(severityLevels, v) {
			return &fielderr.Error{Field: "severity." + r, Msg: "use info, warning or critical"}
		}
		if severities[r] == v {
			delete(in.Severity, r)
		}
	}
	custom, err := validateCustom(in.Custom)
	if err != nil {
		return err
	}
	in.Custom = custom
	seen := map[RuntimeIgnore]bool{}
	out := in.Ignores[:0]
	for i, ig := range in.Ignores {
		ig.Workload, ig.Binary, ig.Path, ig.Parent = strings.TrimSpace(ig.Workload), strings.TrimSpace(ig.Binary), strings.TrimSpace(ig.Path), strings.TrimSpace(ig.Parent)
		if ig.Rule != "" && !slices.Contains(Rules, ig.Rule) && !slices.ContainsFunc(in.Custom, func(r RuntimeCustomRule) bool { return r.ID == ig.Rule }) {
			return &fielderr.Error{Field: "ignores[" + strconv.Itoa(i) + "].rule", Msg: "unknown rule " + ig.Rule}
		}
		if ig.Workload == "" && ig.Binary == "" && ig.Path == "" && ig.Parent == "" {
			return &fielderr.Error{Field: "ignores[" + strconv.Itoa(i) + "]", Msg: "set a workload, a binary, a parent or a path"}
		}
		if seen[ig] {
			continue
		}
		seen[ig] = true
		out = append(out, ig)
	}
	in.Ignores = out
	if in.RetentionDays < 1 || in.RetentionDays > 365 {
		return &fielderr.Error{Field: "retention_days", Msg: "from 1 to 365"}
	}
	return nil
}

func (s *Service) SaveSettings(ctx context.Context, in RuntimeSettings) (RuntimeSettings, error) {
	if err := validate(&in); err != nil {
		return RuntimeSettings{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load(ctx)
	if err != nil {
		return RuntimeSettings{}, err
	}
	st.Settings = &in
	if err := s.save(ctx, st); err != nil {
		return RuntimeSettings{}, err
	}
	s.setMu.Lock()
	s.set = in
	s.setMu.Unlock()
	s.rulesChanged(context.WithoutCancel(ctx))
	s.changed("settings")
	return in, nil
}
