package vulns

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	StatePending  = "pending"
	StateActive   = "active"
	StateOpen     = "open"
	StateSkipped  = "skipped"
	StateCanceled = "canceled"
	StateRestored = "restored"
	StateClosed   = "closed"
	StateFailed   = "failed"
	StateKept     = "kept"

	respondEvery   = time.Minute
	respondFull    = 15 * time.Minute
	suppressFor    = 7 * 24 * time.Hour
	responsesKeep  = 90 * 24 * time.Hour
	systemActor    = "vulns"
	maxResponseIDs = 50
	maxConsults    = 5
	maxDecisions   = 50
)

var (
	ErrState         = errors.New("the response is not in a state that allows this")
	ErrContainerGone = errors.New("the container no longer exists")
	ErrAdvisorOff    = errors.New("the AI advisor is off")
	ErrNoAdvice      = errors.New("the AI advisor has nothing to review here: the findings behind this response are gone or belong to the server itself")
	liveState        = []string{StatePending, StateActive, StateOpen, StateSkipped, StateFailed}
)

type VulnResponse struct {
	ID          string         `json:"id"`
	Kind        string         `json:"kind" enum:"notify,quarantine,stop"`
	Subject     string         `json:"subject" doc:"site:<id> or target:<id>"`
	SubjectID   string         `json:"subject_id"`
	SubjectName string         `json:"subject_name"`
	PolicyID    string         `json:"policy_id,omitempty"`
	PolicyName  string         `json:"policy_name,omitempty"`
	Vulns       []string       `json:"vulns"`
	State       string         `json:"state" enum:"pending,active,open,skipped,canceled,restored,closed,failed,kept" doc:"kept: the scanner was turned off while the quarantine or stop was in force; it stays in force and can be restored by hand"`
	DueAt       *time.Time     `json:"due_at,omitempty"`
	AutoRestore bool           `json:"auto_restore"`
	Note        string         `json:"note,omitempty"`
	AI          *VulnAIVerdict `json:"ai,omitempty"`
	Advisable   bool           `json:"advisable" doc:"The AI advisor can review this response now"`
	Actor       string         `json:"actor,omitempty"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	ActedAt     *time.Time     `json:"acted_at,omitempty"`
	ClosedAt    *time.Time     `json:"closed_at,omitempty"`
}

type VulnAIVerdict struct {
	Action     string         `json:"action" enum:"notify,quarantine,stop"`
	Confidence float64        `json:"confidence"`
	Reasoning  string         `json:"reasoning"`
	Conditions string         `json:"conditions,omitempty" doc:"What an attacker needs for the exploit"`
	Applied    bool           `json:"applied" doc:"The verdict changed the policy action"`
	Signals    []VulnAISignal `json:"signals,omitempty" doc:"Per-vulnerability probabilities from a decision model"`
	Model      string         `json:"model"`
	At         time.Time      `json:"at"`
	Error      string         `json:"error,omitempty"`
}

func responseFromRow(r db.VulnResponse) VulnResponse {
	v := VulnResponse{
		ID: r.ID, Kind: r.Kind, Subject: r.Subject, SubjectID: r.SubjectID, SubjectName: r.SubjectName, PolicyID: r.PolicyID, PolicyName: r.PolicyName,
		Vulns: []string{}, State: r.State, AutoRestore: r.AutoRestore == 1, Note: r.Note, Actor: r.Actor, CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
	}
	_ = json.Unmarshal([]byte(r.Vulns), &v.Vulns)
	if r.Ai != "" {
		var ai VulnAIVerdict
		if json.Unmarshal([]byte(r.Ai), &ai) == nil {
			v.AI = &ai
		}
	}
	for src, dst := range map[*sql.NullTime]**time.Time{&r.DueAt: &v.DueAt, &r.ActedAt: &v.ActedAt, &r.ClosedAt: &v.ClosedAt} {
		if src.Valid {
			t := src.Time.UTC()
			*dst = &t
		}
	}
	return v
}

func nullTime(t *time.Time) sql.NullTime {
	if t == nil {
		return sql.NullTime{}
	}
	return sql.NullTime{Time: t.UTC(), Valid: true}
}

func (s *Service) updateResponse(ctx context.Context, q *db.Queries, v VulnResponse, prev bool) error {
	vulns, _ := json.Marshal(v.Vulns)
	ai := ""
	if v.AI != nil {
		raw, _ := json.Marshal(v.AI)
		ai = string(raw)
	}
	return q.UpdateVulnResponse(ctx, db.UpdateVulnResponseParams{
		Vulns: string(vulns), State: v.State, DueAt: nullTime(v.DueAt), PrevMaintenance: boolInt(prev),
		AutoRestore: boolInt(v.AutoRestore), Note: textx.Clip(v.Note, 500), Ai: ai, Actor: v.Actor, UpdatedAt: store.Now(), ActedAt: nullTime(v.ActedAt), ClosedAt: nullTime(v.ClosedAt), ID: v.ID,
	})
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func (s *Service) Responses(ctx context.Context, live bool) ([]VulnResponse, error) {
	var rows []db.VulnResponse
	var err error
	if live {
		rows, err = s.d.Store.Q.ListVulnResponses(ctx, db.ListVulnResponsesParams{NodeID: store.LocalNode, States: liveState})
	} else {
		rows, err = s.d.Store.Q.ListRecentVulnResponses(ctx, db.ListRecentVulnResponsesParams{NodeID: store.LocalNode, Limit: 200})
	}
	if err != nil {
		return nil, err
	}
	out := make([]VulnResponse, 0, len(rows))
	for _, r := range rows {
		out = append(out, responseFromRow(r))
	}
	if err := s.markAdvisable(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) markAdvisable(ctx context.Context, list []VulnResponse) error {
	rows, err := s.d.Store.Q.ListVulnTargets(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	targets := make(map[string]db.VulnTarget, len(rows))
	for _, r := range rows {
		targets[r.ID] = r
	}
	for i := range list {
		v := &list[i]
		v.Advisable = slices.Contains(liveState, v.State)
		if id, ok := strings.CutPrefix(v.Subject, "target:"); ok {
			tg, found := targets[id]
			v.Advisable = v.Advisable && found && tg.Gone == 0 && tg.Kind != KindHost
		}
	}
	return nil
}

func (s *Service) kick() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) Loop(ctx context.Context) {
	t := time.NewTicker(respondEvery)
	defer t.Stop()
	s.respondLoop(ctx, t.C, nil)
}

func (s *Service) respondLoop(ctx context.Context, tick <-chan time.Time, passes chan<- bool) {
	var last time.Time
	full := true
	for {
		var err error
		if full {
			last = s.d.Now()
			err = s.Respond(ctx)
		} else {
			err = s.respondDue(ctx)
		}
		if err != nil && ctx.Err() == nil {
			slog.Error("vulnerability response", "err", err)
		}
		if passes != nil {
			passes <- full
		}
		select {
		case <-ctx.Done():
			return
		case <-tick:
			full = s.d.Now().Sub(last) >= respondFull
		case <-s.wake:
			full = true
		}
	}
}

func (s *Service) respondDue(ctx context.Context) error {
	s.respondMu.Lock()
	defer s.respondMu.Unlock()
	if src, err := s.storedSources(ctx); err != nil || src.Disabled {
		return err
	}
	acted, err := s.executeDue(ctx)
	if acted {
		s.changed("respondVulns", "")
	}
	return err
}

type candidate struct {
	kind, subject, subjectID, name string
	policy                         *VulnPolicy
	vulns                          map[string]bool
	advs                           map[string]*VulnAdvisory
	finds                          []*VulnAffected
	exposed                        bool
	host                           bool
}

func (c *candidate) severity(id string) string {
	if a := c.advs[id]; a != nil {
		return a.Severity
	}
	return ""
}

func (c *candidate) list() []string {
	out := make([]string, 0, len(c.vulns))
	for id := range c.vulns {
		out = append(out, id)
	}
	slices.SortFunc(out, func(a, b string) int {
		return cmp.Or(cmp.Compare(rank(c.severity(a)), rank(c.severity(b))), cmp.Compare(a, b))
	})
	if len(out) > maxResponseIDs {
		out = out[:maxResponseIDs]
	}
	return out
}

func (s *Service) candidates(ctx context.Context, set VulnResponseSettings) (map[string]*candidate, error) {
	advs, err := s.Advisories(ctx, false)
	if err != nil {
		return nil, err
	}
	sites := map[string]siteInfo{}
	if s.d.Sites != nil {
		list, err := s.d.Sites(ctx)
		if err != nil {
			return nil, err
		}
		for _, site := range list {
			sites[site.ID] = siteInfo{name: site.Name, private: site.Spec.Private != ""}
		}
	}
	rows, err := s.d.Store.Q.ListVulnTargets(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	targets := map[string]db.VulnTarget{}
	for _, r := range rows {
		targets[r.ID] = r
	}
	now := func() float64 { return float64(s.d.Now().Unix()) }
	out := map[string]*candidate{}
	var a *VulnAdvisory
	var f *VulnAffected
	var exposed bool
	var system map[string]bool
	add := func(kind, subject, id, name string, p *VulnPolicy) {
		k := kind + "|" + subject
		c := out[k]
		if c == nil {
			c = &candidate{kind: kind, subject: subject, subjectID: id, name: name, policy: p, vulns: map[string]bool{}, advs: map[string]*VulnAdvisory{}}
			out[k] = c
		}
		c.vulns[a.ID], c.advs[a.ID] = true, a
		c.finds = append(c.finds, f)
		c.exposed = c.exposed || exposed
	}
	for i := range advs {
		a = &advs[i]
		for j := range a.Affected {
			f = &a.Affected[j]
			tg, ok := targets[f.TargetID]
			if !ok || tg.Gone == 1 || tg.Kind == KindImage {
				continue
			}
			exposed = tg.Exposed == 1
			for k := range set.Policies {
				p := &set.Policies[k]
				if !p.Enabled || !p.matchFinding(f) || !p.targetOK(f, tg.Exposed == 1, sites) || !p.matchAdvisory(a, now) {
					continue
				}
				target := "target:" + f.TargetID
				if tg.Kind == KindHost {
					add(ActionNotify, target, f.TargetID, f.TargetName, p)
					out[ActionNotify+"|"+target].host = true
					break
				}
				switch p.Action {
				case ActionQuarantine:
					placed := false
					for _, ref := range f.Sites {
						if p.siteOK(ref.ID, sites) && !slices.Contains(set.Exempt, ref.ID) {
							add(ActionQuarantine, "site:"+ref.ID, ref.ID, sites[ref.ID].name, p)
							placed = true
						}
					}
					if !placed {
						add(ActionNotify, target, f.TargetID, f.TargetName, p)
					}
				case ActionStop:
					if system == nil {
						var err error
						if system, err = s.systemTargets(ctx); err != nil {
							return nil, err
						}
					}
					if f.TargetKind == KindContainer && !system[tg.Key] {
						add(ActionStop, target, f.TargetID, f.TargetName, p)
					} else {
						add(ActionNotify, target, f.TargetID, f.TargetName, p)
					}
				default:
					add(ActionNotify, target, f.TargetID, f.TargetName, p)
				}
				break
			}
		}
	}
	return out, nil
}

func (s *Service) systemTargets(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	if s.d.Containers == nil {
		return out, nil
	}
	list, err := s.d.Containers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	for _, c := range list {
		if c.System {
			out[containerKey(c.Runtime, c.Name)] = true
		}
	}
	return out, nil
}

func (s *Service) Respond(ctx context.Context) error {
	s.respondMu.Lock()
	defer s.respondMu.Unlock()
	set, err := s.Response(ctx)
	if err != nil {
		return err
	}
	rows, err := s.d.Store.Q.ListRecentVulnResponses(ctx, db.ListRecentVulnResponsesParams{NodeID: store.LocalNode, Limit: 1000})
	if err != nil {
		return err
	}
	src, err := s.storedSources(ctx)
	if err != nil {
		return err
	}
	off := src.Disabled
	if (off || !slices.ContainsFunc(set.Policies, func(p VulnPolicy) bool { return p.Enabled })) && !slices.ContainsFunc(rows, func(r db.VulnResponse) bool { return slices.Contains(liveState, r.State) }) {
		return nil
	}
	cands := map[string]*candidate{}
	if !off {
		if cands, err = s.candidates(ctx, set); err != nil {
			return err
		}
	}
	now := s.d.Now()
	live := map[string]db.VulnResponse{}
	var closed []db.VulnResponse
	for _, r := range rows {
		k := r.Kind + "|" + r.Subject
		switch {
		case slices.Contains(liveState, r.State):
			if _, dup := live[k]; !dup {
				live[k] = r
			}
		case (r.State == StateCanceled || r.State == StateRestored) && r.ClosedAt.Valid && now.Sub(r.ClosedAt.Time) < suppressFor:
			closed = append(closed, r)
		}
	}
	changed := false
	started, consults, budget := 0, 0, s.consultBudget(ctx)
	keys := make([]string, 0, len(cands))
	for k := range cands {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		c := cands[k]
		ids := c.list()
		if r, ok := live[k]; ok {
			delete(live, k)
			v := responseFromRow(r)
			if slices.Equal(v.Vulns, ids) {
				continue
			}
			fresh := slices.ContainsFunc(ids, func(id string) bool { return !slices.Contains(v.Vulns, id) })
			v.Vulns = ids
			rearm := v.State == StateOpen && v.Kind != ActionNotify && started < set.MaxSites
			if fresh && c.policy.AI != AIOff && !c.host && consults < budget && (v.State == StatePending || rearm) {
				consults++
				if rearm {
					started++
					d := now.Add(time.Duration(c.policy.GraceMinutes) * time.Minute)
					v.State, v.DueAt, v.Note = StatePending, &d, ""
				}
				s.decide(ctx, c, &v)
			}
			if err := s.updateResponse(ctx, s.d.Store.Q, v, r.PrevMaintenance == 1); err != nil {
				return err
			}
			changed = true
			continue
		}
		if c.kind != ActionNotify && suppressed(closed, c.kind, c.subject, ids) {
			continue
		}
		state := StateOpen
		var due *time.Time
		note := ""
		if c.kind != ActionNotify {
			if started >= set.MaxSites {
				state, note = StateSkipped, fmt.Sprintf("limit of %d actions per evaluation reached", set.MaxSites)
			} else {
				started++
				state = StatePending
				d := now.Add(time.Duration(c.policy.GraceMinutes) * time.Minute)
				due = &d
			}
		}
		v := VulnResponse{
			ID: uuid.Must(uuid.NewV7()).String(), Kind: c.kind, Subject: c.subject, SubjectID: c.subjectID, SubjectName: c.name, PolicyID: c.policy.ID,
			PolicyName: c.policy.Name, Vulns: ids, State: state, DueAt: due, AutoRestore: c.policy.AutoRestore && c.kind == ActionQuarantine, Note: note, Actor: systemActor,
		}
		if c.policy.AI != AIOff && !c.host && state != StateSkipped && consults < budget {
			consults++
			s.decide(ctx, c, &v)
		}
		if err := s.insertResponse(ctx, v); err != nil {
			return err
		}
		changed = true
	}
	for _, r := range live {
		v := responseFromRow(r)
		at := now
		switch {
		case off && r.State == StateActive:
			v.State, v.ClosedAt, v.Actor, v.Note = StateKept, &at, systemActor, offNote(r)
		case off:
			v.State, v.ClosedAt, v.Actor, v.Note = closedState(r.State), &at, systemActor, offNote(r)
		case r.State == StatePending, r.State == StateOpen, r.State == StateSkipped, r.State == StateFailed && r.Kind == ActionNotify:
			v.State, v.ClosedAt, v.Note = closedState(r.State), &at, "no finding matches any more"
		case r.State == StateActive && r.Kind == ActionQuarantine && r.AutoRestore == 1:
			if err := s.restore(ctx, &v, r.PrevMaintenance == 1, systemActor); err != nil {
				v.Note = "automatic restore failed: " + err.Error()
			}
		case r.State == StateActive:
			if v.Note == "" {
				v.Note = "no finding matches any more; restore by hand"
				if err := s.updateResponse(ctx, s.d.Store.Q, v, r.PrevMaintenance == 1); err != nil {
					return err
				}
				changed = true
			}
			continue
		default:
			continue
		}
		if err := s.updateResponse(ctx, s.d.Store.Q, v, r.PrevMaintenance == 1); err != nil {
			return err
		}
		changed = true
	}
	acted := false
	if !off {
		if acted, err = s.executeDue(ctx); err != nil {
			return err
		}
	}
	if changed || acted {
		s.changed("respondVulns", "")
	}
	_ = s.d.Store.Q.PruneVulnResponses(ctx, db.PruneVulnResponsesParams{NodeID: store.LocalNode, ClosedAt: sql.NullTime{Time: now.Add(-responsesKeep), Valid: true}})
	return nil
}

func offNote(r db.VulnResponse) string {
	switch {
	case r.State != StateActive:
		return "the vulnerability scanner is turned off"
	case r.Kind == ActionQuarantine:
		return "the vulnerability scanner is turned off; the site stays in maintenance"
	case r.Kind == ActionStop:
		return "the vulnerability scanner is turned off; the container stays stopped"
	}
	return "the vulnerability scanner is turned off"
}

func closedState(state string) string {
	if state == StatePending {
		return StateCanceled
	}
	return StateClosed
}

func suppressed(closed []db.VulnResponse, kind, subject string, ids []string) bool {
	for _, r := range closed {
		if r.Kind != kind || r.Subject != subject || r.Actor == systemActor {
			continue
		}
		var prev []string
		_ = json.Unmarshal([]byte(r.Vulns), &prev)
		if !slices.ContainsFunc(ids, func(id string) bool { return !slices.Contains(prev, id) }) {
			return true
		}
	}
	return false
}

func (s *Service) insertResponse(ctx context.Context, v VulnResponse) error {
	vulns, _ := json.Marshal(v.Vulns)
	ai := ""
	if v.AI != nil {
		raw, _ := json.Marshal(v.AI)
		ai = string(raw)
	}
	now := store.Now()
	return s.d.Store.Q.InsertVulnResponse(ctx, db.InsertVulnResponseParams{
		ID: v.ID, NodeID: store.LocalNode, Kind: v.Kind, Subject: v.Subject, SubjectID: v.SubjectID,
		SubjectName: v.SubjectName, PolicyID: v.PolicyID, PolicyName: v.PolicyName, Vulns: string(vulns), State: v.State, DueAt: nullTime(v.DueAt),
		AutoRestore: boolInt(v.AutoRestore), Note: textx.Clip(v.Note, 500), Ai: ai, Actor: v.Actor, CreatedAt: now, UpdatedAt: now,
	})
}

func (s *Service) executeDue(ctx context.Context) (bool, error) {
	rows, err := s.d.Store.Q.ListVulnResponses(ctx, db.ListVulnResponsesParams{NodeID: store.LocalNode, States: []string{StatePending}})
	if err != nil {
		return false, err
	}
	now := s.d.Now()
	acted := false
	for _, r := range rows {
		if !r.DueAt.Valid || r.DueAt.Time.After(now) {
			continue
		}
		v := responseFromRow(r)
		prev, err := s.act(ctx, &v, systemActor)
		if err != nil {
			v.State, v.Note = StateFailed, err.Error()
		}
		if err := s.updateResponse(ctx, s.d.Store.Q, v, prev); err != nil {
			return acted, err
		}
		acted = true
	}
	return acted, nil
}

func (s *Service) act(ctx context.Context, v *VulnResponse, actor string) (bool, error) {
	at := s.d.Now()
	var prev bool
	switch v.Kind {
	case ActionQuarantine:
		if s.d.SetMaintenance == nil {
			return false, errors.New("quarantine is not available")
		}
		p, err := s.d.SetMaintenance(ctx, v.SubjectID, true, actor)
		if err != nil {
			return false, err
		}
		prev = p
	case ActionStop:
		row, err := s.d.Store.Q.GetVulnTarget(ctx, v.SubjectID)
		if err != nil {
			return false, err
		}
		if row.Kind != KindContainer {
			return false, errors.New("only containers can be stopped")
		}
		if s.d.ContainerAction == nil {
			return false, errors.New("stopping containers is not available")
		}
		if err := s.d.ContainerAction(ctx, row.Runtime, row.Name, "stop"); err != nil {
			return false, err
		}
	default:
		return false, ErrState
	}
	kept, err := s.takeOverKept(ctx, v)
	if err != nil {
		return false, err
	}
	if kept != nil {
		prev = kept.PrevMaintenance == 1
	}
	v.State, v.ActedAt, v.DueAt, v.Actor = StateActive, &at, nil, actor
	return prev, nil
}

func (s *Service) takeOverKept(ctx context.Context, v *VulnResponse) (*db.VulnResponse, error) {
	rows, err := s.d.Store.Q.ListVulnResponses(ctx, db.ListVulnResponsesParams{NodeID: store.LocalNode, States: []string{StateKept}})
	if err != nil {
		return nil, err
	}
	var first *db.VulnResponse
	for i := range rows {
		r := rows[i]
		if r.Kind != v.Kind || r.Subject != v.Subject || r.ID == v.ID {
			continue
		}
		if first == nil {
			first = &rows[i]
		}
		old := responseFromRow(r)
		at := s.d.Now()
		old.State, old.ClosedAt, old.Note = StateClosed, &at, "a new response took this over"
		if err := s.updateResponse(ctx, s.d.Store.Q, old, r.PrevMaintenance == 1); err != nil {
			return nil, err
		}
	}
	return first, nil
}

func (s *Service) restore(ctx context.Context, v *VulnResponse, prev bool, actor string) error {
	switch v.Kind {
	case ActionQuarantine:
		if !prev {
			if _, err := s.d.SetMaintenance(ctx, v.SubjectID, false, actor); err != nil {
				return err
			}
		}
	case ActionStop:
		row, err := s.d.Store.Q.GetVulnTarget(ctx, v.SubjectID)
		if err == nil {
			err = s.d.ContainerAction(ctx, row.Runtime, row.Name, "start")
		}
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, ErrContainerGone) {
			at := s.d.Now()
			v.State, v.ClosedAt, v.Actor, v.Note = StateClosed, &at, actor, ErrContainerGone.Error()
			return nil
		}
		if err != nil {
			return err
		}
	}
	at := s.d.Now()
	v.State, v.ClosedAt, v.Actor = StateRestored, &at, actor
	return nil
}

func (s *Service) Control(ctx context.Context, id, op string, minutes int, actor string) (*VulnResponse, error) {
	v, err := s.control(ctx, id, op, minutes, actor)
	if err != nil {
		return nil, err
	}
	list := []VulnResponse{*v}
	if err := s.markAdvisable(ctx, list); err != nil {
		slog.Warn("vulnerability response", "err", err)
	}
	return &list[0], nil
}

func (s *Service) control(ctx context.Context, id, op string, minutes int, actor string) (*VulnResponse, error) {
	if op == "advise" {
		return s.advise(ctx, id)
	}
	s.respondMu.Lock()
	defer s.respondMu.Unlock()
	r, err := s.localResponse(ctx, id)
	if err != nil {
		return nil, err
	}
	v := responseFromRow(r)
	prev := r.PrevMaintenance == 1
	at := s.d.Now()
	switch {
	case op == "cancel" && (v.State == StatePending || v.State == StateSkipped):
		v.State, v.ClosedAt, v.DueAt, v.Actor = StateCanceled, &at, nil, actor
	case op == "postpone" && v.State == StatePending:
		if minutes < 1 || minutes > 7*24*60 {
			return nil, invalid("minutes", "between 1 minute and 7 days")
		}
		base := at
		if v.DueAt != nil && v.DueAt.After(at) {
			base = *v.DueAt
		}
		d := base.Add(time.Duration(minutes) * time.Minute)
		v.DueAt, v.Actor = &d, actor
	case op == "act" && v.Kind != ActionNotify && slices.Contains([]string{StatePending, StateSkipped, StateFailed, StateOpen}, v.State):
		p, err := s.act(ctx, &v, actor)
		if err != nil {
			return nil, err
		}
		prev = p
	case op == "restore" && (v.State == StateActive || v.State == StateKept):
		if err := s.restore(ctx, &v, prev, actor); err != nil {
			return nil, err
		}
	case op == "dismiss" && (v.State == StateOpen || v.State == StateFailed):
		v.State, v.ClosedAt, v.Actor = StateClosed, &at, actor
	default:
		return nil, ErrState
	}
	if err := s.updateResponse(ctx, s.d.Store.Q, v, prev); err != nil {
		return nil, err
	}
	s.changed("controlVulnResponse", id)
	return &v, nil
}

func (s *Service) advise(ctx context.Context, id string) (*VulnResponse, error) {
	if _, _, ok := s.aiConfig(ctx); !ok {
		return nil, ErrAdvisorOff
	}
	c, err := s.adviseCandidate(ctx, id)
	if err != nil {
		return nil, err
	}
	if c.host {
		return nil, ErrNoAdvice
	}
	verdict := s.consult(ctx, c)
	if verdict == nil {
		return nil, ErrAdvisorOff
	}
	s.respondMu.Lock()
	defer s.respondMu.Unlock()
	r, err := s.localResponse(ctx, id)
	if err != nil {
		return nil, err
	}
	v := responseFromRow(r)
	if !slices.Contains(liveState, v.State) {
		return nil, ErrState
	}
	if v.State == StatePending {
		applyVerdict(c, &v, verdict)
	} else {
		v.AI = verdict
	}
	if err := s.updateResponse(ctx, s.d.Store.Q, v, r.PrevMaintenance == 1); err != nil {
		return nil, err
	}
	s.changed("controlVulnResponse", id)
	return &v, nil
}

func (s *Service) localResponse(ctx context.Context, id string) (db.VulnResponse, error) {
	r, err := s.d.Store.Q.GetVulnResponse(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && r.NodeID != store.LocalNode {
		return db.VulnResponse{}, ErrNotFound
	}
	return r, err
}

func (s *Service) adviseCandidate(ctx context.Context, id string) (*candidate, error) {
	s.respondMu.Lock()
	defer s.respondMu.Unlock()
	r, err := s.localResponse(ctx, id)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(liveState, r.State) {
		return nil, ErrState
	}
	set, err := s.Response(ctx)
	if err != nil {
		return nil, err
	}
	cands, err := s.candidates(ctx, set)
	if err != nil {
		return nil, err
	}
	c := cands[r.Kind+"|"+r.Subject]
	if c == nil {
		return nil, ErrNoAdvice
	}
	return c, nil
}

func (s *Service) consultBudget(ctx context.Context) int {
	if cfg, _, ok := s.aiConfig(ctx); ok && cfg.Decision() {
		return maxDecisions
	}
	return maxConsults
}
