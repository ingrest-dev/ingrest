package egress

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/resolver"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	maxCommentLength = 120
	maxNoteLength    = 200
)

var namePattern = regexp.MustCompile(`^(\*\.)?[a-z0-9_]([a-z0-9_-]*[a-z0-9_])?(\.[a-z0-9_]([a-z0-9_-]*[a-z0-9_])?)*$`)

type OutboundRule struct {
	ID        string    `json:"id"`
	Workload  string    `json:"workload" doc:"Empty for every workload"`
	Name      string    `json:"name" doc:"Domain; *.example.com covers the domain and its subdomains"`
	Action    string    `json:"action" enum:"block,override"`
	Answers   []string  `json:"answers" doc:"IP addresses for override"`
	Note      string    `json:"note"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type OutboundRuleInput struct {
	Workload string   `json:"workload" maxLength:"200"`
	Name     string   `json:"name" minLength:"1" maxLength:"253"`
	Action   string   `json:"action" enum:"block,override"`
	Answers  []string `json:"answers,omitempty" maxItems:"8"`
	Note     string   `json:"note,omitempty" maxLength:"200"`
	Enabled  bool     `json:"enabled"`
}

func validDomain(s string) bool { return len(s) <= 253 && namePattern.MatchString(s) }

func (in *OutboundRuleInput) normalize() error {
	in.Name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(in.Name), "."))
	if !validDomain(in.Name) {
		return invalid("name", "%q is not a domain", in.Name)
	}
	if in.Workload != "" && !validWorkload(in.Workload) {
		return invalid("workload", "unknown workload")
	}
	switch in.Action {
	case resolver.ActionBlock:
		in.Answers = []string{}
	case resolver.ActionOverride:
		if len(in.Answers) == 0 {
			return invalid("answers", "at least one address is required")
		}
		for i, a := range in.Answers {
			if ip, err := netip.ParseAddr(strings.TrimSpace(a)); err != nil || ip.Zone() != "" {
				return invalid(fmt.Sprintf("answers[%d]", i), "%q is not an IP address", a)
			}
			in.Answers[i] = strings.TrimSpace(a)
		}
	default:
		return invalid("action", "use block or override")
	}
	if in.Note = strings.TrimSpace(textx.Printable(in.Note)); utf8.RuneCountInString(in.Note) > maxNoteLength {
		return invalid("note", "at most %d characters", maxNoteLength)
	}
	return nil
}

func ruleFrom(r db.EgressRule) OutboundRule {
	out := OutboundRule{ID: r.ID, Workload: r.Workload, Name: r.Name, Action: r.Action, Note: r.Note, Enabled: r.Enabled != 0, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	_ = json.Unmarshal([]byte(r.Answers), &out.Answers)
	if out.Answers == nil {
		out.Answers = []string{}
	}
	return out
}

func (s *Service) rules(ctx context.Context) ([]OutboundRule, error) {
	rows, err := s.d.Store.Q.ListEgressRules(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := make([]OutboundRule, 0, len(rows))
	for _, r := range rows {
		out = append(out, ruleFrom(r))
	}
	return out, nil
}

func (s *Service) Rules(ctx context.Context) ([]OutboundRule, error) { return s.rules(ctx) }

func (s *Service) requireDNS(ctx context.Context) error {
	st, err := s.load(ctx)
	if err != nil {
		return err
	}
	if !st.DNS.Enabled {
		return ErrDisabled
	}
	return nil
}

func (s *Service) CreateRule(ctx context.Context, in OutboundRuleInput) (*OutboundRule, error) {
	if err := in.normalize(); err != nil {
		return nil, err
	}
	if err := s.requireDNS(ctx); err != nil {
		return nil, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	answers, _ := json.Marshal(in.Answers)
	now := store.Now()
	row := db.CreateEgressRuleParams{ID: id.String(), NodeID: store.LocalNode, Workload: in.Workload, Name: in.Name, Action: in.Action, Answers: string(answers), Note: in.Note, Enabled: boolInt(in.Enabled), CreatedAt: now, UpdatedAt: now}
	if err := s.d.Store.Q.CreateEgressRule(ctx, row); err != nil {
		return nil, err
	}
	undo := func(ctx context.Context) error {
		_, err := s.d.Store.Q.DeleteEgressRule(ctx, db.DeleteEgressRuleParams{ID: row.ID, NodeID: store.LocalNode})
		return err
	}
	if err := s.pushOrUndo(ctx, undo); err != nil {
		return nil, err
	}
	s.changed()
	r := ruleFrom(db.EgressRule(row))
	return &r, nil
}

func (s *Service) pushOrUndo(ctx context.Context, undo func(context.Context) error) error {
	err := s.pushConfig(ctx)
	if err == nil {
		return nil
	}
	bg := context.WithoutCancel(ctx)
	return errors.Join(err, undo(bg), s.pushConfig(bg))
}

func (s *Service) restoreRule(ctx context.Context, r db.EgressRule) error {
	return s.d.Store.Q.CreateEgressRule(ctx, db.CreateEgressRuleParams(r))
}

func (s *Service) UpdateRule(ctx context.Context, id string, in OutboundRuleInput) (*OutboundRule, error) {
	if err := in.normalize(); err != nil {
		return nil, err
	}
	prev, err := s.ruleRow(ctx, id)
	if err != nil {
		return nil, err
	}
	answers, _ := json.Marshal(in.Answers)
	n, err := s.d.Store.Q.UpdateEgressRule(ctx, db.UpdateEgressRuleParams{Workload: in.Workload, Name: in.Name, Action: in.Action, Answers: string(answers), Note: in.Note, Enabled: boolInt(in.Enabled), UpdatedAt: store.Now(), ID: id, NodeID: store.LocalNode})
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, ErrNotFound
	}
	row, err := s.ruleRow(ctx, id)
	if err != nil {
		return nil, err
	}
	undo := func(ctx context.Context) error {
		_, err := s.d.Store.Q.UpdateEgressRule(ctx, db.UpdateEgressRuleParams{Workload: prev.Workload, Name: prev.Name, Action: prev.Action, Answers: prev.Answers, Note: prev.Note, Enabled: prev.Enabled, UpdatedAt: prev.UpdatedAt, ID: id, NodeID: store.LocalNode})
		return err
	}
	if err := s.pushOrUndo(ctx, undo); err != nil {
		return nil, err
	}
	s.changed()
	r := ruleFrom(row)
	return &r, nil
}

func (s *Service) ruleRow(ctx context.Context, id string) (db.EgressRule, error) {
	row, err := s.d.Store.Q.GetEgressRule(ctx, db.GetEgressRuleParams{ID: id, NodeID: store.LocalNode})
	if errors.Is(err, sql.ErrNoRows) {
		return row, ErrNotFound
	}
	return row, err
}

func (s *Service) DeleteRule(ctx context.Context, id string) error {
	prev, err := s.ruleRow(ctx, id)
	if err != nil {
		return err
	}
	n, err := s.d.Store.Q.DeleteEgressRule(ctx, db.DeleteEgressRuleParams{ID: id, NodeID: store.LocalNode})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	if err := s.pushOrUndo(ctx, func(ctx context.Context) error { return s.restoreRule(ctx, prev) }); err != nil {
		return err
	}
	s.changed()
	return nil
}

type OutboundDryRunHit struct {
	Workload string `json:"workload"`
	Name     string `json:"name"`
	Queries  int64  `json:"queries"`
}

type OutboundDryRun struct {
	Hits      []OutboundDryRunHit `json:"hits" doc:"Names seen in the last 7 days that the rule would affect"`
	Workloads []string            `json:"workloads"`
	Conflict  string              `json:"conflict,omitempty" doc:"Name of an existing enabled rule that wins over this one"`
}

func (s *Service) DryRunRule(ctx context.Context, in OutboundRuleInput) (*OutboundDryRun, error) {
	if err := in.normalize(); err != nil {
		return nil, err
	}
	since := s.now().AddDate(0, 0, -7)
	rows, err := s.d.Store.Q.ListDNSNames(ctx, db.ListDNSNamesParams{NodeID: store.LocalNode, Since: since, Workload: in.Workload, Query: "", Lim: 5000})
	if err != nil {
		return nil, err
	}
	out := &OutboundDryRun{Hits: []OutboundDryRunHit{}, Workloads: []string{}}
	rule := []resolver.Rule{{Name: in.Name, Workload: in.Workload, Action: in.Action}}
	for _, r := range rows {
		if resolver.Match(rule, r.Workload, r.Name) != nil {
			out.Hits = append(out.Hits, OutboundDryRunHit{Workload: r.Workload, Name: r.Name, Queries: r.Queries})
			if !slices.Contains(out.Workloads, r.Workload) {
				out.Workloads = append(out.Workloads, r.Workload)
			}
		}
	}
	existing, err := s.rules(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range existing {
		if r.Enabled && r.Name == in.Name && r.Workload == in.Workload {
			out.Conflict = r.Name
		}
	}
	return out, nil
}

func policyFrom(p db.EgressPolicy) OutboundPolicy {
	out := OutboundPolicy{ID: p.ID, Workload: p.Workload, Mode: p.Mode, UpdatedAt: p.UpdatedAt}
	_ = json.Unmarshal([]byte(p.Domains), &out.Domains)
	_ = json.Unmarshal([]byte(p.Cidrs), &out.CIDRs)
	if out.Domains == nil {
		out.Domains = []string{}
	}
	if out.CIDRs == nil {
		out.CIDRs = []string{}
	}
	return out
}

func (s *Service) policies(ctx context.Context) ([]OutboundPolicy, error) {
	rows, err := s.d.Store.Q.ListEgressPolicies(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := make([]OutboundPolicy, 0, len(rows))
	for _, p := range rows {
		out = append(out, policyFrom(p))
	}
	return out, nil
}

func (s *Service) Policies(ctx context.Context) ([]OutboundPolicy, error) { return s.policies(ctx) }

func (s *Service) policyMap(ctx context.Context) (map[string]OutboundPolicy, error) {
	list, err := s.policies(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]OutboundPolicy, len(list))
	for _, p := range list {
		out[p.Workload] = p
	}
	return out, nil
}

type OutboundPolicyInput struct {
	Mode    string   `json:"mode" enum:"off,report,enforce"`
	Domains []string `json:"domains" maxItems:"500"`
	CIDRs   []string `json:"cidrs" maxItems:"500"`
}

func cidrPrefix(c string) (netip.Prefix, bool) {
	if p, err := netip.ParsePrefix(c); err == nil {
		return p, true
	}
	if a, err := netip.ParseAddr(c); err == nil {
		return netip.PrefixFrom(a, a.BitLen()), true
	}
	return netip.Prefix{}, false
}

func (in *OutboundPolicyInput) normalize() error {
	if !slices.Contains([]string{ModeOff, ModeReport, ModeEnforce}, in.Mode) {
		return invalid("mode", "use off, report or enforce")
	}
	for i, d := range in.Domains {
		in.Domains[i] = strings.ToLower(strings.TrimSpace(d))
		if !validDomain(in.Domains[i]) {
			return invalid(fmt.Sprintf("domains[%d]", i), "%q is not a domain", d)
		}
	}
	for i, c := range in.CIDRs {
		in.CIDRs[i] = strings.TrimSpace(c)
		if _, ok := cidrPrefix(in.CIDRs[i]); !ok {
			return invalid(fmt.Sprintf("cidrs[%d]", i), "%q is not an address or a subnet", c)
		}
	}
	return nil
}

func (s *Service) hostNetworked(ctx context.Context, workload string) (bool, error) {
	inv, err := s.d.Containers(ctx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(inv.Items, func(c containers.ContainerSummary) bool {
		return c.HostNetwork && rootful(c) && containerWorkload(c) == workload
	}), nil
}

func (s *Service) applyPolicies(ctx context.Context) error {
	if err := s.addSets(ctx); err != nil {
		return err
	}
	if err := s.pushLocked(ctx); err != nil {
		return err
	}
	st, err := s.load(ctx)
	if err != nil || !st.Conn.Enabled {
		return err
	}
	if err := s.applyLocked(ctx); err != nil {
		return err
	}
	s.restoreSets(ctx)
	return nil
}

func (s *Service) SavePolicy(ctx context.Context, workload string, in OutboundPolicyInput) (*OutboundPolicy, error) {
	if err := in.normalize(); err != nil {
		return nil, err
	}
	if !validWorkload(workload) || (!strings.HasPrefix(workload, prefixContainer) && !strings.HasPrefix(workload, prefixStack)) {
		return nil, invalid("workload", "allowlists work for rootful containers and stacks only")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	if !st.DNS.Enabled || !st.Conn.Enabled {
		return nil, ErrDisabled
	}
	host, err := s.hostNetworked(ctx, workload)
	if err != nil {
		return nil, err
	}
	if host {
		return nil, invalid("workload", "this container uses the host network, so its traffic cannot be told apart from the host")
	}
	if in.Mode == ModeEnforce {
		pending, err := s.pending(ctx, st)
		if pending == nil && err != nil {
			return nil, err
		}
		if slices.ContainsFunc(pending, func(c OutboundContainer) bool { return c.Workload == workload }) {
			return nil, invalid("mode", "restart the container first: it does not use the resolver yet, so allowed names would be blocked")
		}
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	q := s.d.Store.Q
	prev, err := s.policyMap(ctx)
	if err != nil {
		return nil, err
	}
	domains, _ := json.Marshal(in.Domains)
	cidrs, _ := json.Marshal(in.CIDRs)
	row := db.UpsertEgressPolicyParams{ID: id.String(), NodeID: store.LocalNode, Workload: workload, Mode: in.Mode, Domains: string(domains), Cidrs: string(cidrs), UpdatedAt: store.Now()}
	if err := q.UpsertEgressPolicy(ctx, row); err != nil {
		return nil, err
	}
	if err := s.applyPolicies(ctx); err != nil {
		bg := context.WithoutCancel(ctx)
		undo := s.restorePolicy(bg, workload, prev[workload])
		return nil, errors.Join(err, undo, s.applyPolicies(bg))
	}
	s.changed()
	saved, err := s.policyMap(ctx)
	if err != nil {
		return nil, err
	}
	out := saved[workload]
	return &out, nil
}

func (s *Service) restorePolicy(ctx context.Context, workload string, p OutboundPolicy) error {
	if p.ID == "" {
		_, err := s.d.Store.Q.DeleteEgressPolicy(ctx, db.DeleteEgressPolicyParams{NodeID: store.LocalNode, Workload: workload})
		return err
	}
	domains, _ := json.Marshal(p.Domains)
	cidrs, _ := json.Marshal(p.CIDRs)
	return s.d.Store.Q.UpsertEgressPolicy(ctx, db.UpsertEgressPolicyParams{ID: p.ID, NodeID: store.LocalNode, Workload: workload, Mode: p.Mode, Domains: string(domains), Cidrs: string(cidrs), UpdatedAt: p.UpdatedAt})
}

func (s *Service) DeletePolicy(ctx context.Context, workload string) error {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	prev, err := s.policyMap(ctx)
	if err != nil {
		return err
	}
	n, err := s.d.Store.Q.DeleteEgressPolicy(ctx, db.DeleteEgressPolicyParams{NodeID: store.LocalNode, Workload: workload})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	if err := s.applyPolicies(ctx); err != nil {
		bg := context.WithoutCancel(ctx)
		return errors.Join(err, s.restorePolicy(bg, workload, prev[workload]), s.applyPolicies(bg))
	}
	s.changed()
	return nil
}

type OutboundBaseline struct {
	Domains []string `json:"domains"`
	CIDRs   []string `json:"cidrs" doc:"Direct IP destinations without a name"`
}

func (s *Service) Baseline(ctx context.Context, workload string) (*OutboundBaseline, error) {
	hosts, err := s.d.Store.Q.ListEgressPatterns(ctx, db.ListEgressPatternsParams{NodeID: store.LocalNode, Workload: workload})
	if err != nil {
		return nil, err
	}
	ips, err := s.d.Store.Q.ListEgressIPs(ctx, db.ListEgressIPsParams{NodeID: store.LocalNode, Workload: workload})
	if err != nil {
		return nil, err
	}
	out := &OutboundBaseline{Domains: hosts, CIDRs: ips}
	slices.Sort(out.Domains)
	return out, nil
}

type policySet struct {
	sets, rules string
	names       []string
}

func denyComment(workload, base string) string {
	if len(workload) <= maxCommentLength {
		return workload
	}
	return base
}

func (s *Service) policyRules(ctx context.Context) (policySet, error) {
	var out policySet
	list, err := s.policies(ctx)
	if err != nil {
		return out, err
	}
	var sets, rules strings.Builder
	t := resolver.NftTable
	peers := `oifname != "docker*" oifname != "br-*"`
	for _, name := range s.tables.bridgeList() {
		peers += fmt.Sprintf(" oifname != %q", name)
	}
	for _, p := range list {
		if p.Mode != ModeEnforce {
			continue
		}
		base := setName(p.Workload)
		deny := denyName(p.Workload)
		out.names = append(out.names, base+"4", base+"6", deny+"4", deny+"6")
		fmt.Fprintf(&sets, "add set inet %s %s4 { type ipv4_addr; flags timeout; }\n", t, base)
		fmt.Fprintf(&sets, "add set inet %s %s6 { type ipv6_addr; flags timeout; }\n", t, base)
		fmt.Fprintf(&sets, "add set inet %s %s4 { type ipv4_addr; flags dynamic,timeout; timeout 1h; size 4096; }\n", t, deny)
		fmt.Fprintf(&sets, "add set inet %s %s6 { type ipv6_addr; flags dynamic,timeout; timeout 1h; size 4096; }\n", t, deny)
		ips := s.tables.containerIPs(p.Workload)
		if len(ips) == 0 {
			continue
		}
		var src4, src6, fix4, fix6 []string
		for _, ip := range ips {
			if ip.Is4() {
				src4 = append(src4, ip.String())
			} else {
				src6 = append(src6, ip.String())
			}
		}
		for _, c := range p.CIDRs {
			pfx, ok := cidrPrefix(c)
			switch {
			case !ok:
			case pfx.Addr().Is4():
				fix4 = append(fix4, c)
			default:
				fix6 = append(fix6, c)
			}
		}
		emit := func(family, set, denied string, src, fixed []string) {
			if len(src) == 0 {
				return
			}
			cond := fmt.Sprintf(`%s saddr { %s } %s ct state new`, family, strings.Join(src, ", "), peers)
			if len(fixed) > 0 {
				fmt.Fprintf(&rules, "add rule inet %s forward %s %s daddr { %s } accept\n", t, cond, family, strings.Join(fixed, ", "))
			}
			fmt.Fprintf(&rules, "add rule inet %s forward %s %s daddr @%s accept\n", t, cond, family, set)
			fmt.Fprintf(&rules, "add rule inet %s forward %s add @%s { %s daddr }\n", t, cond, denied, family)
			fmt.Fprintf(&rules, "add rule inet %s forward %s counter drop comment %q\n", t, cond, denyComment(p.Workload, base))
		}
		emit("ip", base+"4", deny+"4", src4, fix4)
		emit("ip6", base+"6", deny+"6", src6, fix6)
	}
	out.sets, out.rules = sets.String(), rules.String()
	return out, nil
}
