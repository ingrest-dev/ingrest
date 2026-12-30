package alerts

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/fsutil"

	"github.com/nicholas-fedor/shoutrrr/pkg/router"

	"github.com/ingrest-dev/ingrest/internal/metrics"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	seededKey    = "alerts.seeded"
	seedVersion  = "28"
	probeTimeout = 10 * time.Second
	probeReuse   = 55 * time.Second
	meshReuse    = 2 * time.Minute
	nodeErrorMax = 200
	minRequests  = 20
)

var errNotReady = errors.New("not enough data yet")

type finding struct {
	Key, Title, Detail, Link string
	Value                    *float64
}

type probeResult struct {
	ok     bool
	detail string
	at     time.Time
}

type memo[T any] struct {
	v   T
	err error
	ok  bool
}

func (m *memo[T]) get(fn func() (T, error)) (T, error) {
	if !m.ok {
		m.v, m.err = fn()
		m.ok = true
	}
	return m.v, m.err
}

type tickCache struct {
	sites      memo[[]SiteTarget]
	containers memo[[]ContainerTarget]
	pools      memo[[]PgPoolTarget]
	replicas   memo[[]PgReplicaTarget]
	down       map[string]error
}

func (s *Service) deliver(ctx context.Context, row db.AlertChannel, m Message) error {
	if s.tick != nil {
		if err, ok := s.tick.down[row.ID]; ok {
			return err
		}
	}
	t, err := s.target(row)
	if err == nil {
		err = s.send.send(ctx, t, m)
	}
	var ne net.Error
	if s.tick != nil && (errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, router.ErrServiceTimeout)) {
		s.tick.down[row.ID] = err
	}
	return err
}

func (s *Service) sites(ctx context.Context) ([]SiteTarget, error) {
	return s.tick.sites.get(func() ([]SiteTarget, error) { return s.deps.Sites(ctx) })
}

func (s *Service) pgPools(ctx context.Context) ([]PgPoolTarget, error) {
	return s.tick.pools.get(func() ([]PgPoolTarget, error) { return s.deps.PgPools(ctx) })
}

func (s *Service) pgReplicas(ctx context.Context) ([]PgReplicaTarget, error) {
	return s.tick.replicas.get(func() ([]PgReplicaTarget, error) { return s.deps.PgReplicas(ctx) })
}

func (s *Service) containers(ctx context.Context) ([]ContainerTarget, error) {
	return s.tick.containers.get(func() ([]ContainerTarget, error) { return s.deps.Containers(ctx) })
}

func (s *Service) meshPeers(ctx context.Context, now time.Time) ([]MeshPeerTarget, error) {
	if s.mesh.ok && now.Sub(s.meshAt) < meshReuse {
		return s.mesh.v, s.mesh.err
	}
	s.mesh = memo[[]MeshPeerTarget]{}
	s.meshAt = now
	return s.mesh.get(func() ([]MeshPeerTarget, error) { return s.deps.MeshPeers(ctx) })
}

type evalCtx struct {
	lang     string
	now      time.Time
	loc      *time.Location
	settings AlertSettings
	open     map[string]db.AlertIncident
	silent   bool
	channels []db.AlertChannel
	chanErr  error
}

func (s *Service) newEvalCtx(ctx context.Context, settings AlertSettings) evalCtx {
	ec := evalCtx{lang: settings.Language, now: s.now(), loc: s.location(), settings: settings}
	ec.channels, ec.chanErr = s.deps.Store.Q.ListAlertChannels(ctx, store.LocalNode)
	if ec.chanErr != nil && ctx.Err() == nil {
		slog.Warn("alert channels", "err", ec.chanErr)
	}
	return ec
}

func routes(r AlertRule, severity string, ch db.AlertChannel) bool {
	return slices.Contains(r.Channels, ch.ID) || !r.ChannelsOnly && subscribed(ch.MinSeverity, severity)
}

func targets(r AlertRule, severity string, chans []db.AlertChannel) []db.AlertChannel {
	var out []db.AlertChannel
	for _, ch := range chans {
		if ch.Enabled == 1 && routes(r, severity, ch) {
			out = append(out, ch)
		}
	}
	return out
}

func val(v float64) *float64 {
	r := math.Round(v*100) / 100
	return &r
}

func (s *Service) Run(ctx context.Context) {
	s.mu.Lock()
	s.aiCtx = ctx
	s.mu.Unlock()
	if err := s.seed(ctx); err != nil && ctx.Err() == nil {
		slog.Warn("seed alert rules", "err", err)
	}
	if err := s.dropLegacyChannels(ctx); err != nil && ctx.Err() == nil {
		slog.Warn("drop old alert channels", "err", err)
	}
	s.seededOnce.Do(func() { close(s.seeded) })
	s.consoleResets(ctx)
	s.accountChanges(ctx)
	t := time.NewTicker(s.evalEvery())
	defer t.Stop()
	lastPrune := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.wake:
		}
		s.Evaluate(ctx)
		s.consoleResets(ctx)
		s.accountChanges(ctx)
		if time.Since(lastPrune) > time.Hour {
			lastPrune = time.Now()
			_ = s.deps.Store.Q.PruneResolvedIncidents(ctx, sql.NullTime{Time: s.now().Add(-ResolvedKeep), Valid: true})
		}
	}
}

func defaultRules() []AlertRuleInput {
	off := false
	return []AlertRuleInput{
		{Kind: KindMetric, Params: AlertRuleParams{Metric: "cpu", Op: ">", Threshold: 90, Window: 300}, Severity: SeverityWarning},
		{Kind: KindMetric, Params: AlertRuleParams{Metric: "mem", Op: ">", Threshold: 90, Window: 300}, Severity: SeverityWarning},
		{Kind: KindMetric, Params: AlertRuleParams{Metric: "conntrack", Op: ">", Threshold: 80, Window: 60}, Severity: SeverityCrit},
		{Kind: KindDisk, Params: AlertRuleParams{Threshold: 85}, Severity: SeverityCrit},
		{Kind: KindRestarts, Params: AlertRuleParams{Threshold: 3}, Severity: SeverityCrit},
		{Kind: KindUnhealthy, Params: AlertRuleParams{Window: 90}, Severity: SeverityWarning},
		{Kind: KindOOM, Severity: SeverityWarning},
		{Kind: KindSiteDown, Params: AlertRuleParams{Window: 120}, Severity: SeverityCrit, Enabled: &off},
		{Kind: KindSite5xx, Params: AlertRuleParams{Threshold: 2, Window: 300}, Severity: SeverityWarning},
		{Kind: KindSiteP95, Params: AlertRuleParams{Threshold: 2000, Window: 300}, Severity: SeverityWarning},
		{Kind: KindNewCountry, Params: AlertRuleParams{Threshold: 20}, Severity: SeverityInfo, Enabled: &off},
		{Kind: KindCert, Params: AlertRuleParams{Threshold: 14}, Severity: SeverityWarning},
		{Kind: KindBackup, Params: AlertRuleParams{Threshold: 26}, Severity: SeverityCrit},
		{Kind: KindCron, Severity: SeverityWarning},
		{Kind: KindDeploy, Severity: SeverityWarning},
		{Kind: KindLogin, Severity: SeverityInfo},
		{Kind: KindAutoban, Params: AlertRuleParams{Threshold: 20}, Severity: SeverityInfo, Enabled: &off},
		{Kind: KindProcess, Params: AlertRuleParams{Window: 60}, Severity: SeverityWarning},
		{Kind: KindMeshPeer, Params: AlertRuleParams{Window: 300}, Severity: SeverityWarning},
		{Kind: KindNodeOffline, Params: AlertRuleParams{Window: 300}, Severity: SeverityWarning},
		{Kind: KindCtlOutdated, Severity: SeverityWarning},
		{Kind: KindDevSettings, Severity: SeverityCrit},
		{Kind: KindUpstream, Params: AlertRuleParams{Window: 60}, Severity: SeverityWarning},
		{Kind: KindOSUpdates, Severity: SeverityInfo},
		{Kind: KindLibrary, Severity: SeverityInfo},
		{Kind: KindCtrUpdates, Severity: SeverityInfo},
		{Kind: KindMCPApproval, Severity: SeverityWarning},
		{Kind: KindVuln, Severity: SeverityWarning},
		{Kind: KindVulnAction, Severity: SeverityCrit},
		{Kind: KindDrift, Severity: SeverityWarning},
		{Kind: KindEgressNew, Severity: SeverityWarning},
		{Kind: KindEgressNoDNS, Severity: SeverityInfo, Enabled: &off},
		{Kind: KindEgressBlock, Severity: SeverityWarning},
		{Kind: KindRuntime, Severity: SeverityCrit},
		{Kind: KindEdgeDenied, Severity: SeverityCrit},
		{Kind: KindDNSNXDomain, Severity: SeverityWarning},
		{Kind: KindDNSEntropy, Severity: SeverityWarning},
		{Kind: KindReboot, Severity: SeverityWarning},
		{Kind: KindPanelCrash, Severity: SeverityWarning},
		{Kind: KindConsole, Severity: SeverityCrit},
		{Kind: KindPasskeyOff, Severity: SeverityCrit},
		{Kind: KindAccount, Severity: SeverityWarning},
		{Kind: KindSSHLogin, Params: AlertRuleParams{Mode: SSHNewIP}, Severity: SeverityWarning},
		{Kind: KindTokenNewIP, Params: AlertRuleParams{Mode: TokenNewASN}, Severity: SeverityWarning},
		{Kind: KindTimeSync, Params: AlertRuleParams{Window: 900}, Severity: SeverityWarning},
		{Kind: KindHostUnits, Params: AlertRuleParams{Window: 120}, Severity: SeverityWarning, Enabled: &off},
		{Kind: KindPgPool, Params: AlertRuleParams{Threshold: 5, Window: 120}, Severity: SeverityWarning},
		{Kind: KindPgReplLag, Params: AlertRuleParams{Threshold: 30, Window: 120}, Severity: SeverityWarning},
	}
}

var seedAdded = map[string][]string{
	"2":  {KindProcess, KindMeshPeer, KindOSUpdates},
	"3":  {KindMCPApproval},
	"4":  {KindSiteP95, KindNewCountry},
	"5":  {KindVuln, KindVulnAction},
	"6":  {KindDrift},
	"7":  {KindUpstream},
	"8":  {KindEgressNew, KindEgressNoDNS, KindEgressBlock, KindDNSNXDomain, KindDNSEntropy},
	"9":  {KindLibrary},
	"10": {KindDeploy},
	"11": {KindReboot},
	"12": {KindPgPool},
	"13": {},
	"14": {seedKey(KindMetric, "conntrack")},
	"15": {KindPgReplLag},
	"16": {KindRuntime},
	"17": {KindPanelCrash},
	"18": {KindConsole},
	"19": {KindPasskeyOff},
	"20": {KindCtrUpdates},
	"21": {KindNodeOffline},
	"22": {KindTimeSync, KindHostUnits},
	"23": {KindAccount},
	"24": {KindSSHLogin},
	"25": {KindEdgeDenied},
	"26": {KindCtlOutdated},
	"27": {KindTokenNewIP},
	"28": {KindDevSettings},
}

func seedKey(kind, metric string) string {
	if kind == KindMetric {
		return kind + ":" + metric
	}
	return kind
}

func addedSince(v, key string) bool {
	have, err := strconv.Atoi(v)
	if err != nil {
		return false
	}
	for ver, kinds := range seedAdded {
		if n, _ := strconv.Atoi(ver); n > have && slices.Contains(kinds, key) {
			return true
		}
	}
	return false
}

func (s *Service) seed(ctx context.Context) error {
	v, err := s.deps.Store.Q.GetSetting(ctx, seededKey)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if v == seedVersion {
		return nil
	}
	rules, err := s.deps.Store.Q.ListAlertRules(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, r := range rules {
		var p AlertRuleParams
		_ = json.Unmarshal([]byte(r.Params), &p)
		have[seedKey(r.Kind, p.Metric)] = true
	}
	for _, in := range defaultRules() {
		key := seedKey(in.Kind, in.Params.Metric)
		fresh := len(rules) == 0 || addedSince(v, key) && !have[key]
		if !fresh {
			continue
		}
		if _, err := s.CreateRule(ctx, in); err != nil {
			return err
		}
	}
	return s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: seededKey, Value: seedVersion, UpdatedAt: store.Now()})
}

func (s *Service) Evaluate(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	settings, err := s.Settings(ctx)
	if err != nil {
		slog.Warn("alert settings", "err", err)
		settings = DefaultSettings()
	}
	rows, err := s.deps.Store.Q.ListAlertRules(ctx, store.LocalNode)
	if err != nil {
		return
	}
	firing, err := s.deps.Store.Q.ListFiringIncidents(ctx)
	if err != nil {
		return
	}
	byRule := map[string]map[string]db.AlertIncident{}
	for _, f := range firing {
		if byRule[f.RuleID] == nil {
			byRule[f.RuleID] = map[string]db.AlertIncident{}
		}
		byRule[f.RuleID][f.Key] = f
	}
	ec := s.newEvalCtx(ctx, settings)
	ec.silent = s.silenced(ctx, ec.now)
	s.tick = &tickCache{down: map[string]error{}}
	defer func() { s.tick = nil }()
	changed := false
	rules := map[string]AlertRule{}
	for _, row := range rows {
		r := ruleView(row)
		rules[r.ID] = r
		ec.open = byRule[r.ID]
		if !r.Enabled {
			for _, inc := range ec.open {
				_ = s.deps.Store.Q.ResolveIncident(ctx, db.ResolveIncidentParams{ResolvedAt: sql.NullTime{Time: ec.now, Valid: true}, ID: inc.ID})
				changed = true
			}
			continue
		}
		if r.Kind == KindLogin || r.Kind == KindMCPApproval || r.Kind == KindReboot || r.Kind == KindPanelCrash || r.Kind == KindConsole || r.Kind == KindAccount || r.Kind == KindSSHLogin || r.Kind == KindTokenNewIP {
			continue
		}
		found, err := s.evalRule(ctx, r, ec)
		if err != nil {
			if !errors.Is(err, errNotReady) && ctx.Err() == nil {
				slog.Debug("evaluate alert rule", "rule", r.ID, "kind", r.Kind, "err", err)
			}
			continue
		}
		if ec.silent && slices.Contains(silencedKinds, r.Kind) {
			found = keepOpen(found, ec.open)
		}
		if s.reconcile(ctx, r, ec, found) {
			changed = true
		}
	}
	if s.followUp(ctx, rules, ec) {
		changed = true
	}
	if changed {
		s.changed("evaluateAlerts", "")
	}
}

func (s *Service) reconcile(ctx context.Context, r AlertRule, ec evalCtx, found []finding) bool {
	changed := false
	seen := map[string]bool{}
	for _, f := range found {
		if seen[f.Key] {
			continue
		}
		seen[f.Key] = true
		value := sql.NullFloat64{}
		if f.Value != nil {
			value = sql.NullFloat64{Float64: *f.Value, Valid: true}
		}
		if inc, ok := ec.open[f.Key]; ok {
			if inc.Title != f.Title || inc.Detail != f.Detail || inc.Value != value || inc.Severity != r.Severity || inc.Link != f.Link {
				_ = s.deps.Store.Q.UpdateIncidentState(ctx, db.UpdateIncidentStateParams{Title: f.Title, Detail: f.Detail, Link: f.Link, Value: value, Severity: r.Severity, ID: inc.ID})
				changed = changed || inc.Title != f.Title || inc.Severity != r.Severity
			}
			continue
		}
		inc := db.AlertIncident{ID: newID(), RuleID: r.ID, Key: f.Key, Severity: r.Severity, Title: f.Title, Detail: f.Detail, Link: f.Link, Value: value, Status: StatusFiring, StartedAt: ec.now}
		if err := s.deps.Store.Q.InsertAlertIncident(ctx, db.InsertAlertIncidentParams{ID: inc.ID, RuleID: inc.RuleID, Key: inc.Key, Severity: inc.Severity, Title: inc.Title, Detail: inc.Detail, Link: inc.Link, Value: value, Status: StatusFiring, StartedAt: ec.now}); err != nil {
			slog.Warn("open alert incident", "err", err)
			continue
		}
		changed = true
		if !s.consider(ctx, r, &inc, ec, false) {
			s.notify(ctx, r, inc, "firing", ec)
		}
	}
	for key, inc := range ec.open {
		if seen[key] {
			continue
		}
		if err := s.deps.Store.Q.ResolveIncident(ctx, db.ResolveIncidentParams{ResolvedAt: sql.NullTime{Time: ec.now, Valid: true}, ID: inc.ID}); err != nil {
			continue
		}
		changed = true
		if ec.settings.Resolved && (inc.Notifications > 0 || inc.Digest == 1) {
			s.notify(ctx, r, inc, "resolved", ec)
		}
	}
	return changed
}

func (s *Service) followUp(ctx context.Context, rules map[string]AlertRule, ec evalCtx) bool {
	firing, err := s.deps.Store.Q.ListFiringIncidents(ctx)
	if err != nil {
		return false
	}
	changed := false
	for _, inc := range firing {
		r, ok := rules[inc.RuleID]
		if !ok || !r.Enabled || len(targets(r, inc.Severity, ec.channels)) == 0 || inc.Digest == 1 || muted(inc, ec.now) || s.thinking[inc.ID] {
			continue
		}
		switch {
		case !inc.NotifiedAt.Valid && !inc.AckedAt.Valid:
			changed = s.notify(ctx, r, inc, "firing", ec) || changed
		case !inc.AckedAt.Valid && ec.settings.Repeat > 0 && ec.now.Sub(inc.NotifiedAt.Time) >= time.Duration(ec.settings.Repeat)*time.Minute:
			changed = s.notify(ctx, r, inc, "repeat", ec) || changed
		}
	}
	if ec.settings.Quiet.active(ec.now.In(ec.loc)) {
		return changed
	}
	pending, err := s.deps.Store.Q.ListDigestIncidents(ctx)
	if err != nil || len(pending) == 0 {
		return changed
	}
	byChannel := map[string][]db.AlertIncident{}
	delivered := map[string]bool{}
	for _, inc := range pending {
		for _, ch := range targets(rules[inc.RuleID], inc.Severity, ec.channels) {
			byChannel[ch.ID] = append(byChannel[ch.ID], inc)
		}
	}
	for _, row := range ec.channels {
		ch, list := row.ID, byChannel[row.ID]
		if len(list) == 0 {
			continue
		}
		lines := make([]string, 0, len(list))
		worst := SeverityInfo
		for _, inc := range list {
			line := fmt.Sprintf("• %s %s", inc.StartedAt.In(ec.loc).Format("15:04"), inc.Title)
			if inc.Status == StatusResolved {
				line += " (" + tr(ec.lang, "digest.resolved") + ")"
			}
			if inc.Severity == SeverityWarning {
				worst = SeverityWarning
			}
			lines = append(lines, line)
		}
		err = s.deliver(ctx, row, Message{Event: "digest", Severity: worst, Title: tr(ec.lang, "digest.title", len(list)), Text: strings.Join(lines, "\n"), Link: ec.settings.link("/alerts"), Host: s.deps.Hostname(), At: ec.now})
		s.recordSend(ctx, ch, err)
		if err != nil {
			slog.Warn("send alert digest", "channel", row.Name, "err", err)
			continue
		}
		for _, inc := range list {
			delivered[inc.ID] = true
		}
	}
	for id := range delivered {
		_ = s.deps.Store.Q.MarkIncidentNotified(ctx, db.MarkIncidentNotifiedParams{NotifiedAt: sql.NullTime{Time: ec.now, Valid: true}, ID: id})
	}
	return len(delivered) > 0 || changed
}

func muted(inc db.AlertIncident, now time.Time) bool {
	return inc.MutedUntil.Valid && inc.MutedUntil.Time.After(now)
}

func (s *Service) notify(ctx context.Context, r AlertRule, inc db.AlertIncident, event string, ec evalCtx) bool {
	chans := targets(r, inc.Severity, ec.channels)
	if len(chans) == 0 || muted(inc, ec.now) {
		return false
	}
	if inc.Severity != SeverityCrit && ec.settings.Quiet.active(ec.now.In(ec.loc)) {
		_ = s.deps.Store.Q.SetIncidentDigest(ctx, db.SetIncidentDigestParams{Digest: 1, ID: inc.ID})
		return true
	}
	title := inc.Title
	if event == "resolved" {
		title = tr(ec.lang, "resolved", title)
	}
	text, explained := inc.Detail, ""
	if event != "resolved" {
		text, explained = withAI(ec.lang, inc.Detail, inc.Ai)
	}
	msg := Message{Event: event, Severity: inc.Severity, Title: title, Text: text, AIText: explained, Rule: ruleName(ec.lang, r), Incident: inc.ID, Link: ec.settings.link(inc.Link), Host: s.deps.Hostname(), At: ec.now}
	sent := false
	for _, row := range chans {
		err := s.deliver(ctx, row, msg)
		if err != nil {
			slog.Warn("send alert", "channel", row.Name, "err", err)
		}
		s.recordSend(ctx, row.ID, err)
		sent = sent || err == nil
	}
	if sent {
		_ = s.deps.Store.Q.MarkIncidentNotified(ctx, db.MarkIncidentNotifiedParams{NotifiedAt: sql.NullTime{Time: ec.now, Valid: true}, ID: inc.ID})
	}
	return sent
}

func (s *Service) Login(ctx context.Context, ip, userAgent string, newIP bool) {
	if !newIP {
		return
	}
	s.event(ctx, KindLogin, ip, "/settings#sessions", func(lang string) (string, string) {
		return tr(lang, "login.title", ip), userAgent
	})
	s.changed("loginAlert", ip)
}

func (s *Service) MCPApproval(ctx context.Context, id, summary, actor string) {
	s.event(ctx, KindMCPApproval, id, "/tokens#approvals", func(lang string) (string, string) {
		return tr(lang, "mcp.title", summary), tr(lang, "mcp.detail", actor)
	})
	s.changed("mcpApprovalAlert", id)
}

type unsent struct {
	rule AlertRule
	inc  db.AlertIncident
}

func (s *Service) event(ctx context.Context, kind, key, link string, text func(lang string) (string, string)) []unsent {
	out, _ := s.recordEvent(ctx, kind, key, link, text)
	return out
}

func (s *Service) recordEvent(ctx context.Context, kind, key, link string, text func(lang string) (string, string)) ([]unsent, error) {
	return s.recordEventFor(ctx, kind, key, link, text, nil)
}

func (s *Service) recordEventFor(ctx context.Context, kind, key, link string, text func(lang string) (string, string), keep func(AlertRule) bool) ([]unsent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.deps.Store.Q.ListAlertRules(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	settings, _ := s.Settings(ctx)
	ec := s.newEvalCtx(ctx, settings)
	title, detail := text(ec.lang)
	if r := []rune(detail); len(r) > 600 {
		detail = string(r[:600])
	}
	var fired []unsent
	for _, row := range rows {
		r := ruleView(row)
		if r.Kind != kind || !r.Enabled || keep != nil && !keep(r) {
			continue
		}
		fired = append(fired, unsent{rule: r, inc: db.AlertIncident{ID: newID(), RuleID: r.ID, Key: key, Severity: r.Severity, Title: title, Detail: detail, Link: link, Status: StatusResolved, StartedAt: ec.now}})
	}
	if len(fired) == 0 {
		return nil, nil
	}
	err = s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		for _, f := range fired {
			inc := f.inc
			if err := q.InsertAlertIncident(ctx, db.InsertAlertIncidentParams{ID: inc.ID, RuleID: inc.RuleID, Key: key, Severity: inc.Severity, Title: title, Detail: detail, Link: link, Status: StatusResolved, StartedAt: ec.now, ResolvedAt: sql.NullTime{Time: ec.now, Valid: true}}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var out []unsent
	for _, f := range fired {
		s.consider(ctx, f.rule, &f.inc, ec, true)
		if !s.notify(ctx, f.rule, f.inc, "firing", ec) && (ec.chanErr != nil || len(targets(f.rule, f.inc.Severity, ec.channels)) > 0) {
			out = append(out, f)
		}
	}
	return out, nil
}

func (s *Service) evalDisk(ctx context.Context, p AlertRuleParams, ec evalCtx) ([]finding, error) {
	if s.deps.Mounts == nil {
		return nil, errNotReady
	}
	out := []finding{}
	for _, m := range diskTargets(s.deps.Mounts(ctx), p.Target) {
		if m.Used+m.Free <= 0 {
			continue
		}
		key := openKey(ec.open, "", m)
		pct := float64(m.Used) / float64(m.Used+m.Free) * 100
		if pct > openLimit(ec.open, key, p.Threshold) {
			out = append(out, finding{Key: key, Title: tr(ec.lang, "disk.title", m.Path, num(math.Round(pct))), Detail: tr(ec.lang, "disk.detail", bytesText(m.Free), bytesText(m.Total)), Link: "/metrics", Value: val(pct)})
		}
		if m.Inodes <= 0 {
			continue
		}
		key = openKey(ec.open, "inodes:", m)
		ipct := float64(m.IUsed) / float64(m.Inodes) * 100
		if ipct > openLimit(ec.open, key, p.Threshold) {
			out = append(out, finding{Key: key, Title: tr(ec.lang, "disk.inodes_title", m.Path, num(math.Round(ipct))), Detail: tr(ec.lang, "disk.inodes_detail", m.Inodes-m.IUsed, m.Inodes), Link: "/metrics", Value: val(ipct)})
		}
	}
	return out, nil
}

func diskTargets(ms []metrics.MetricsMount, target string) []metrics.MetricsMount {
	if target == "" {
		return slices.DeleteFunc(ms, func(m metrics.MetricsMount) bool { return m.Remote })
	}
	target = filepath.Clean(target)
	best, depth := -1, -1
	for i, m := range ms {
		for _, p := range append([]string{m.Path}, m.Also...) {
			if fsutil.Within(p, target) && len(p) > depth {
				best, depth = i, len(p)
			}
		}
	}
	if best < 0 {
		return nil
	}
	return ms[best : best+1]
}

func openKey(open map[string]db.AlertIncident, prefix string, m metrics.MetricsMount) string {
	for _, p := range m.Also {
		if _, ok := open[prefix+p]; ok {
			return prefix + p
		}
	}
	return prefix + m.Path
}

func openLimit(open map[string]db.AlertIncident, key string, limit float64) float64 {
	if _, ok := open[key]; ok {
		return limit - 1
	}
	return limit
}

func matches(target string, names ...string) bool {
	if target == "" {
		return true
	}
	for _, n := range names {
		if strings.EqualFold(n, target) {
			return true
		}
	}
	return false
}

func (s *Service) held(key string, cond bool, now time.Time, d time.Duration, open *db.AlertIncident) (time.Duration, bool) {
	if !cond {
		delete(s.since, key)
		return 0, false
	}
	at, ok := s.since[key]
	if !ok {
		at = now
		if open != nil && open.StartedAt.Add(-d).Before(now) {
			at = open.StartedAt.Add(-d)
		}
		s.since[key] = at
	}
	return now.Sub(at), now.Sub(at) >= d
}

func human(lang string, d time.Duration) string {
	h, m, sec := "h", "m", "s"
	sep := ""
	if lang == "ru" {
		h, m, sec, sep = "ч", "мин", "с", " "
	}
	switch {
	case d >= time.Hour && int(d.Minutes())%60 == 0:
		return strconv.Itoa(int(d.Hours())) + sep + h
	case d >= time.Hour:
		return strconv.Itoa(int(d.Hours())) + sep + h + " " + strconv.Itoa(int(d.Minutes())%60) + sep + m
	case d >= time.Minute:
		return strconv.Itoa(int(d.Minutes())) + sep + m
	}
	return strconv.Itoa(int(d.Seconds())) + sep + sec
}

func bytesText(v int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	f := float64(v)
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	return strconv.FormatFloat(math.Round(f*10)/10, 'f', -1, 64) + " " + units[i]
}

func peakMetric(m string) bool { return m == "conntrack" }

func metricHolds(p AlertRuleParams, w, recent metrics.WindowStats, open bool) bool {
	if peakMetric(p.Metric) {
		return p.Op == ">" && w.Max > p.Threshold || p.Op == "<" && w.Min < p.Threshold
	}
	if p.Op == ">" && w.Min > p.Threshold || p.Op == "<" && w.Max < p.Threshold {
		return true
	}
	return open && (p.Op == ">" && recent.Max > p.Threshold || p.Op == "<" && recent.Min < p.Threshold)
}

func (s *Service) evalRule(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	switch r.Kind {
	case KindMetric:
		return s.evalMetric(r, ec)
	case KindDisk:
		return s.evalDisk(ctx, r.Params, ec)
	case KindCert:
		return s.evalCert(ctx, r, ec)
	case KindSiteDown:
		return s.evalSiteDown(ctx, r, ec)
	case KindSite5xx:
		return s.evalSite5xx(ctx, r, ec)
	case KindSiteP95:
		return s.evalSiteP95(ctx, r, ec)
	case KindNewCountry:
		return s.evalNewCountry(ctx, r, ec)
	case KindRestarts, KindUnhealthy, KindOOM:
		return s.evalContainers(ctx, r, ec)
	case KindBackup:
		return s.evalBackup(ctx, r, ec)
	case KindCron:
		return s.evalCron(ctx, r, ec)
	case KindDeploy:
		return s.evalDeploy(ctx, r, ec)
	case KindProcess:
		return s.evalProcess(ctx, r, ec)
	case KindTimeSync:
		return s.evalTimeSync(ctx, r, ec)
	case KindHostUnits:
		return s.evalHostUnits(ctx, r, ec)
	case KindMeshPeer:
		return s.evalMeshPeer(ctx, r, ec)
	case KindNodeOffline:
		return s.evalNodeOffline(ctx, r, ec)
	case KindUpstream:
		return s.evalUpstream(ctx, r, ec)
	case KindPgPool:
		return s.evalPgPool(ctx, r, ec)
	case KindPgReplLag:
		return s.evalPgReplLag(ctx, r, ec)
	case KindVuln, KindVulnAction:
		return s.evalVuln(ctx, r, ec)
	case KindPasskeyOff:
		return s.evalPasskeyOff(ctx, ec)
	case KindCtlOutdated:
		return s.evalCtlOutdated(ctx, ec)
	case KindDevSettings:
		return s.evalDevSettings(ec)
	case KindOSUpdates:
		return s.evalOSUpdates(ctx, r, ec)
	case KindLibrary:
		return s.evalLibrary(ctx, ec)
	case KindCtrUpdates:
		return s.evalCtrUpdates(ctx, r, ec)
	case KindEgressNew, KindEgressNoDNS, KindEgressBlock, KindDNSNXDomain, KindDNSEntropy:
		return s.evalEgress(r, ec)
	case KindRuntime:
		return s.evalRuntime(r, ec)
	case KindEdgeDenied:
		return s.evalEdgeDenied(r, ec)
	case KindDrift:
		return s.evalDrift(r, ec)
	case KindAutoban:
		return s.evalAutoban(ctx, r, ec)
	}
	return nil, errNotReady
}

func (s *Service) evalMetric(r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	name := ruleName(ec.lang, r)
	if s.deps.Metrics == nil {
		return nil, errNotReady
	}
	w, ok := s.deps.Metrics.Window(p.Metric, time.Duration(p.Window)*time.Second)
	if !ok || !w.Covered {
		return nil, errNotReady
	}
	_, open := ec.open["host"]
	var recent metrics.WindowStats
	if open {
		recent, _ = s.deps.Metrics.Window(p.Metric, min(time.Duration(p.Window)*time.Second, 2*time.Minute))
	}
	if !metricHolds(p, w, recent, open) {
		return nil, nil
	}
	unit := metricUnits[p.Metric]
	detailKey := "metric.above"
	if p.Op == "<" {
		detailKey = "metric.below"
	}
	if peakMetric(p.Metric) {
		detailKey = "metric.peak"
	}
	v := math.Round(w.Avg*10) / 10
	if peakMetric(p.Metric) {
		v = math.Round(w.Max*10) / 10
	}
	return []finding{{Key: "host", Title: tr(ec.lang, "metric.title", name, num(v)+unit), Detail: tr(ec.lang, detailKey, num(p.Threshold)+unit, human(ec.lang, time.Duration(p.Window)*time.Second)), Link: "/metrics", Value: val(w.Avg)}}, nil
}

func (s *Service) evalCert(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.Certs == nil {
		return nil, errNotReady
	}
	certs, err := s.deps.Certs(ctx)
	if err != nil {
		return nil, err
	}
	out := []finding{}
	for _, c := range certs {
		if c.NotAfter == nil || !matches(p.Target, c.Name, c.ID) {
			continue
		}
		days := c.NotAfter.Sub(ec.now).Hours() / 24
		if days >= p.Threshold {
			continue
		}
		title := tr(ec.lang, "cert.title", c.Name, int(math.Ceil(days)))
		if days <= 0 {
			title = tr(ec.lang, "cert.expired", c.Name)
		}
		out = append(out, finding{Key: c.ID, Title: title, Detail: c.Error, Link: "/certificates?id=" + c.ID, Value: val(math.Floor(days))})
	}
	return out, nil
}

func (s *Service) evalSiteDown(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.Sites == nil {
		return nil, errNotReady
	}
	sites, err := s.sites(ctx)
	if err != nil {
		return nil, err
	}
	results := s.probeAll(ctx, sites, ec.now)
	out := []finding{}
	for _, site := range sites {
		res, ok := results[site.Name]
		if !ok || !matches(p.Target, site.Name) {
			continue
		}
		down, fire := s.held(r.ID+"|"+site.Name, !res.ok, ec.now, time.Duration(p.Window)*time.Second, ec.incident(site.Name))
		if fire {
			out = append(out, finding{Key: site.Name, Title: tr(ec.lang, "site_down.title", site.Name), Detail: tr(ec.lang, "site_down.detail", res.detail, human(ec.lang, down)), Link: siteLink(site.ID)})
		}
	}
	return out, nil
}

func (s *Service) evalSite5xx(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.Metrics == nil {
		return nil, errNotReady
	}
	ids := s.siteIDs(ctx)
	out := []finding{}
	for site, w := range s.deps.Metrics.SiteWindows(time.Duration(p.Window) * time.Second) {
		if !matches(p.Target, site) || w.Requests < minRequests {
			continue
		}
		pct := float64(w.Errors) / float64(w.Requests) * 100
		if pct > p.Threshold {
			out = append(out, finding{Key: site, Title: tr(ec.lang, "site_5xx.title", site, num(math.Round(pct*10)/10)), Detail: tr(ec.lang, "site_5xx.detail", w.Errors, w.Requests, human(ec.lang, time.Duration(p.Window)*time.Second)), Link: siteLink(ids[site]), Value: val(pct)})
		}
	}
	return out, nil
}

func (s *Service) evalSiteP95(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.Metrics == nil {
		return nil, errNotReady
	}
	ids := s.siteIDs(ctx)
	out := []finding{}
	for site, w := range s.deps.Metrics.SiteWindows(time.Duration(p.Window) * time.Second) {
		if !matches(p.Target, site) || w.Requests < minRequests || w.P95 <= p.Threshold {
			continue
		}
		ms := math.Round(w.P95)
		out = append(out, finding{Key: site, Title: tr(ec.lang, "site_p95.title", site, num(ms)), Detail: tr(ec.lang, "site_p95.detail", human(ec.lang, time.Duration(p.Window)*time.Second), w.Requests), Link: siteLink(ids[site]), Value: val(ms)})
	}
	return out, nil
}

func (s *Service) evalNewCountry(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.NewCountries == nil {
		return nil, errNotReady
	}
	list, err := s.deps.NewCountries(ctx, int64(p.Threshold))
	if err != nil {
		return nil, err
	}
	ids := s.siteIDs(ctx)
	out := []finding{}
	for _, c := range list {
		if !matches(p.Target, c.Site) {
			continue
		}
		out = append(out, finding{Key: c.Site + "|" + c.Country, Title: tr(ec.lang, "new_country.title", c.Site, c.Country), Detail: tr(ec.lang, "new_country.detail", c.Requests), Link: siteLink(ids[c.Site]), Value: val(float64(c.Requests))})
	}
	return out, nil
}

func (s *Service) evalContainers(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.Containers == nil {
		return nil, errNotReady
	}
	list, err := s.containers(ctx)
	if err != nil {
		return nil, err
	}
	out := []finding{}
	for _, c := range list {
		if !matches(p.Target, c.Name) {
			continue
		}
		link := "/containers?c=" + c.ID
		switch r.Kind {
		case KindRestarts:
			if float64(c.RecentDies) >= p.Threshold {
				out = append(out, finding{Key: c.Name, Title: tr(ec.lang, "restarts.title", c.Name), Detail: tr(ec.lang, "restarts.detail", c.RecentDies), Link: link, Value: val(float64(c.RecentDies))})
			}
		case KindUnhealthy:
			if _, fire := s.held(r.ID+"|"+c.Name, c.State == "running" && c.Health == "unhealthy", ec.now, time.Duration(p.Window)*time.Second, ec.incident(c.Name)); fire {
				out = append(out, finding{Key: c.Name, Title: tr(ec.lang, "unhealthy.title", c.Name), Detail: tr(ec.lang, "unhealthy.detail", c.FailingStreak), Link: link})
			}
		case KindOOM:
			if c.OOMKilled && (c.State == "exited" || c.State == "dead" || c.State == "restarting") {
				out = append(out, finding{Key: c.Name, Title: tr(ec.lang, "oom.title", c.Name), Detail: tr(ec.lang, "oom.detail", c.ExitCode), Link: link})
			}
		}
	}
	return out, nil
}

func (s *Service) evalBackup(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.Backups == nil {
		return nil, errNotReady
	}
	sets, err := s.deps.Backups(ctx)
	if err != nil {
		return nil, err
	}
	out := []finding{}
	for _, h := range sets {
		if !h.Notify || !matches(p.Target, h.Name, h.ID) {
			continue
		}
		link := "/backups?set=" + h.ID
		for _, f := range h.Failures {
			out = append(out, finding{Key: h.ID + ":" + f.Kind, Title: tr(ec.lang, "backup."+f.Kind, h.Name), Detail: f.Error, Link: link})
		}
		if p.Threshold <= 0 || !h.Scheduled {
			continue
		}
		limit := int(p.Threshold)
		if h.Device {
			limit = max(limit, int(backups.DeviceStale/time.Hour))
		}
		last := h.CreatedAt
		detail := tr(ec.lang, "backup.never")
		if h.LastSuccess != nil {
			last = *h.LastSuccess
			detail = tr(ec.lang, "backup.last", last.In(ec.loc).Format("2006-01-02 15:04"))
		}
		if ec.now.Sub(last) > time.Duration(limit)*time.Hour {
			out = append(out, finding{Key: h.ID + ":age", Title: tr(ec.lang, "backup.age", h.Name, limit), Detail: detail, Link: link})
		}
	}
	return out, nil
}

func (s *Service) evalCron(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.Cron == nil {
		return nil, errNotReady
	}
	jobs, err := s.deps.Cron(ctx)
	if err != nil {
		return nil, err
	}
	out := []finding{}
	for _, j := range jobs {
		if !matches(p.Target, j.Name, j.ID) {
			continue
		}
		detail := tr(ec.lang, "cron.status", j.Status)
		if j.Error != "" {
			detail += ": " + j.Error
		}
		title := tr(ec.lang, "cron.title", j.Name)
		if j.Status == "missed" {
			title = tr(ec.lang, "cron.missed", j.Name)
		}
		out = append(out, finding{Key: j.ID, Title: title, Detail: detail, Link: "/cron?job=" + j.ID})
	}
	return out, nil
}

func (s *Service) evalDeploy(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.Deploys == nil {
		return nil, errNotReady
	}
	list, err := s.deps.Deploys(ctx)
	if err != nil {
		return nil, err
	}
	out := []finding{}
	for _, f := range list {
		if !matches(p.Target, f.Name, f.AppID) {
			continue
		}
		out = append(out, finding{Key: f.AppID + ":" + strconv.Itoa(f.Seq), Title: tr(ec.lang, "deploy.title", f.Name, f.Seq), Detail: shorten(f.Error, deployErrorMax), Link: "/deploy/" + f.AppID})
	}
	return out, nil
}

func (s *Service) evalProcess(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.Processes == nil {
		return nil, errNotReady
	}
	list, err := s.deps.Processes(ctx)
	if err != nil {
		return nil, err
	}
	out := []finding{}
	for _, pr := range list {
		if !matches(p.Target, pr.Name, pr.ID) {
			continue
		}
		if _, fire := s.held(r.ID+"|"+pr.Name, pr.Failed, ec.now, time.Duration(p.Window)*time.Second, ec.incident(pr.Name)); fire {
			out = append(out, finding{Key: pr.Name, Title: tr(ec.lang, "process.title", pr.Name), Detail: pr.Detail, Link: "/processes?p=" + pr.ID})
		}
	}
	return out, nil
}

func (s *Service) evalTimeSync(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.ClockSynced == nil {
		return nil, errNotReady
	}
	synced, err := s.deps.ClockSynced(ctx)
	if err != nil {
		return nil, err
	}
	out := []finding{}
	if _, fire := s.held(r.ID+"|clock", !synced, ec.now, time.Duration(p.Window)*time.Second, ec.incident("clock")); fire {
		detail := tr(ec.lang, "clock.detail")
		if s.deps.TimeService != nil && !s.deps.TimeService() {
			detail = tr(ec.lang, "clock.no_service")
		}
		out = append(out, finding{Key: "clock", Title: tr(ec.lang, "clock.title"), Detail: detail, Link: "/logs?sources=system&q=" + url.QueryEscape("who:systemd-timesyncd")})
	}
	return out, nil
}

func (s *Service) evalHostUnits(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.FailedUnits == nil {
		return nil, errNotReady
	}
	units, err := s.deps.FailedUnits(ctx)
	if err != nil {
		return nil, err
	}
	prefix := r.ID + "|unit|"
	failed := map[string]bool{}
	out := []finding{}
	for _, u := range units {
		if !matches(p.Target, u.Name, strings.TrimSuffix(u.Name, ".service")) {
			continue
		}
		failed[prefix+u.Name] = true
		if _, fire := s.held(prefix+u.Name, true, ec.now, time.Duration(p.Window)*time.Second, ec.incident(u.Name)); fire {
			out = append(out, finding{Key: u.Name, Title: tr(ec.lang, "unit.title", u.Name), Detail: u.Description, Link: "/logs?sources=system&q=" + url.QueryEscape("unit:"+u.Name)})
		}
	}
	for k := range s.since {
		if strings.HasPrefix(k, prefix) && !failed[k] {
			delete(s.since, k)
		}
	}
	return out, nil
}

func (s *Service) evalMeshPeer(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.MeshPeers == nil {
		return nil, errNotReady
	}
	peers, err := s.meshPeers(ctx, ec.now)
	if err != nil {
		return nil, err
	}
	out := []finding{}
	for _, pe := range peers {
		if p.Target == "" && !pe.Used || p.Target != "" && !matches(p.Target, append([]string{pe.Name}, pe.Addrs...)...) {
			continue
		}
		off, fire := s.held(r.ID+"|"+pe.Name, !pe.Online, ec.now, time.Duration(p.Window)*time.Second, ec.incident(pe.Name))
		if fire {
			out = append(out, finding{Key: pe.Name, Title: tr(ec.lang, "mesh_peer.title", pe.Name), Detail: tr(ec.lang, "mesh_peer.detail", strings.Join(pe.Addrs, ", "), human(ec.lang, off)), Link: "/mesh"})
		}
	}
	return out, nil
}

func (s *Service) evalNodeOffline(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.Nodes == nil {
		return nil, errNotReady
	}
	nodes, err := s.deps.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	out := []finding{}
	for _, n := range nodes {
		if !matches(p.Target, n.Name) {
			continue
		}
		open := ec.incident(n.ID)
		if n.Unknown {
			if open != nil {
				out = append(out, finding{Key: n.ID, Title: open.Title, Detail: open.Detail, Link: open.Link})
			}
			continue
		}
		off, fire := s.held(r.ID+"|"+n.ID, !n.Online, ec.now, time.Duration(p.Window)*time.Second, open)
		if fire {
			out = append(out, finding{Key: n.ID, Title: tr(ec.lang, "node_offline.title", n.Name), Detail: tr(ec.lang, "node_offline.detail", human(ec.lang, off), shorten(n.Error, nodeErrorMax)), Link: "/nodes"})
		}
	}
	return out, nil
}

func (s *Service) evalUpstream(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.Upstreams == nil {
		return nil, errNotReady
	}
	list, err := s.deps.Upstreams(ctx)
	if err != nil {
		return nil, err
	}
	out := []finding{}
	for _, u := range list {
		if p.Target != "" && !matches(p.Target, u.Site) {
			continue
		}
		key := u.Site + "/" + u.Upstream + "/" + u.Server
		bad, fire := s.held(r.ID+"|"+key, !u.Healthy, ec.now, time.Duration(p.Window)*time.Second, ec.incident(key))
		if fire {
			out = append(out, finding{Key: key, Title: tr(ec.lang, "upstream_health.title", u.Server, u.Site), Detail: tr(ec.lang, "upstream_health.detail", u.Upstream, human(ec.lang, bad)), Link: siteLink(u.SiteID)})
		}
	}
	return out, nil
}

func (s *Service) evalPgPool(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.PgPools == nil {
		return nil, errNotReady
	}
	list, err := s.pgPools(ctx)
	if err != nil {
		return nil, err
	}
	out := []finding{}
	unknown := map[string]bool{}
	seen := map[string]bool{}
	for _, pl := range list {
		if !matches(p.Target, pl.Instance) {
			continue
		}
		if pl.Unknown {
			unknown[pl.Instance] = true
			continue
		}
		key := pl.Instance + "/" + pl.Database + "/" + pl.User
		seen[r.ID+"|"+key] = true
		waited, fire := s.held(r.ID+"|"+key, pl.MaxWait >= p.Threshold, ec.now, time.Duration(p.Window)*time.Second, ec.incident(key))
		if fire {
			v := pl.MaxWait
			out = append(out, finding{Key: key, Title: tr(ec.lang, "pg_pool_wait.title", pl.Instance, pl.Database), Detail: tr(ec.lang, "pg_pool_wait.detail", pl.Waiting, pl.User, int(pl.MaxWait), human(ec.lang, waited)), Value: &v, Link: "/database/" + pl.InstanceID + "#pooler"})
		}
	}
	for k := range s.since {
		inst, _, _ := strings.Cut(strings.TrimPrefix(k, r.ID+"|"), "/")
		if strings.HasPrefix(k, r.ID+"|") && !seen[k] && !unknown[inst] {
			delete(s.since, k)
		}
	}
	for key, inc := range ec.open {
		if inst, _, _ := strings.Cut(key, "/"); unknown[inst] {
			out = append(out, finding{Key: key, Title: inc.Title, Detail: inc.Detail, Link: inc.Link})
		}
	}
	return out, nil
}

func (s *Service) evalPgReplLag(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.PgReplicas == nil {
		return nil, errNotReady
	}
	list, err := s.pgReplicas(ctx)
	if err != nil {
		return nil, err
	}
	out := []finding{}
	unknown := map[string]bool{}
	seen := map[string]bool{}
	for _, rp := range list {
		if !matches(p.Target, rp.Instance) {
			continue
		}
		key := rp.Instance + "/" + rp.ReplicaID
		if rp.Unknown {
			unknown[key] = true
			continue
		}
		seen[r.ID+"|"+key] = true
		behind, fire := s.held(r.ID+"|"+key, rp.Lag >= p.Threshold, ec.now, time.Duration(p.Window)*time.Second, ec.incident(key))
		if fire {
			v := rp.Lag
			out = append(out, finding{Key: key, Title: tr(ec.lang, "pg_repl_lag.title", rp.Instance, rp.Replica), Detail: tr(ec.lang, "pg_repl_lag.detail", int(rp.Lag), bytesText(rp.LagBytes), human(ec.lang, behind)), Value: &v, Link: "/database/" + rp.InstanceID + "#replication"})
		}
	}
	for k := range s.since {
		if strings.HasPrefix(k, r.ID+"|") && !seen[k] && !unknown[strings.TrimPrefix(k, r.ID+"|")] {
			delete(s.since, k)
		}
	}
	for key, inc := range ec.open {
		if unknown[key] {
			out = append(out, finding{Key: key, Title: inc.Title, Detail: inc.Detail, Link: inc.Link})
		}
	}
	return out, nil
}

func (s *Service) evalVuln(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.Vulns == nil {
		return nil, errNotReady
	}
	list, err := s.deps.Vulns(ctx)
	if err != nil {
		return nil, err
	}
	out := []finding{}
	for _, v := range list {
		if (r.Kind == KindVuln) != (v.Kind == "notify" || v.State == "open") || !matches(p.Target, v.Subject) {
			continue
		}
		if f, ok := vulnFinding(ec, v); ok {
			out = append(out, f)
		}
	}
	return out, nil
}

func (s *Service) evalPasskeyOff(ctx context.Context, ec evalCtx) ([]finding, error) {
	if s.deps.PasskeyFallback == nil {
		return nil, errNotReady
	}
	on, err := s.deps.PasskeyFallback(ctx)
	if err != nil {
		return nil, err
	}
	if !on {
		return []finding{}, nil
	}
	return []finding{{Key: "passkey", Title: tr(ec.lang, "passkey.fallback"), Detail: tr(ec.lang, "passkey.fallback_detail"), Link: "/settings#security", Value: val(1)}}, nil
}

func (s *Service) evalCtlOutdated(ctx context.Context, ec evalCtx) ([]finding, error) {
	if s.deps.Controllers == nil {
		return nil, errNotReady
	}
	list, err := s.deps.Controllers(ctx)
	if err != nil {
		return nil, err
	}
	out := []finding{}
	for _, c := range list {
		runs := c.Version
		if runs == "" {
			runs = tr(ec.lang, "controller_outdated.unknown")
		}
		out = append(out, finding{Key: c.ID, Title: tr(ec.lang, "controller_outdated.title", c.Name), Detail: tr(ec.lang, "controller_outdated.detail", runs, c.Node), Link: "/nodes"})
	}
	return out, nil
}

func (s *Service) evalDevSettings(ec evalCtx) ([]finding, error) {
	if s.deps.DevSettings == nil {
		return nil, errNotReady
	}
	out := []finding{}
	for _, name := range s.deps.DevSettings() {
		out = append(out, finding{Key: "dev." + name, Title: tr(ec.lang, "dev_settings.title", "dev."+name), Detail: tr(ec.lang, "dev_settings.detail", tr(ec.lang, "dev_settings."+name))})
	}
	return out, nil
}

func (s *Service) evalOSUpdates(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.OSUpdates == nil {
		return nil, errNotReady
	}
	u, err := s.deps.OSUpdates(ctx)
	if err != nil {
		return nil, err
	}
	if !u.Checked {
		return nil, nil
	}
	out := []finding{}
	if u.Security > 0 || p.Threshold > 0 && float64(u.Total) >= p.Threshold {
		title := tr(ec.lang, "os.title", u.Total)
		if u.Security > 0 {
			title = tr(ec.lang, "os.security", u.Security, u.Total)
		}
		out = append(out, finding{Key: "os", Title: title, Link: "/updates", Value: val(float64(u.Total))})
	}
	if u.Reboot {
		out = append(out, finding{Key: "os.reboot", Title: tr(ec.lang, "os.reboot"), Link: "/updates"})
	}
	return out, nil
}

func (s *Service) evalLibrary(ctx context.Context, ec evalCtx) ([]finding, error) {
	if s.deps.LibraryUpdates == nil {
		return nil, errNotReady
	}
	list, err := s.deps.LibraryUpdates(ctx)
	if err != nil {
		return nil, err
	}
	out := []finding{}
	for _, u := range list {
		out = append(out, finding{Key: "library." + u.Name + "." + u.Latest, Title: tr(ec.lang, "library.update", u.Name, u.Latest, u.Version), Link: "/library"})
	}
	return out, nil
}

func (s *Service) evalCtrUpdates(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.ContainerUpdates == nil {
		return nil, errNotReady
	}
	list, err := s.deps.ContainerUpdates(ctx)
	if err != nil {
		return nil, err
	}
	out := []finding{}
	for _, u := range list {
		if !matches(p.Target, u.Name) {
			continue
		}
		f := finding{Key: "container." + u.Runtime + "." + u.Name + "." + u.Target, Title: tr(ec.lang, "container.update", u.Name, u.Target), Link: "/containers#updates"}
		if u.Failed {
			f.Key = "container.failed." + u.Runtime + "." + u.Name + "." + u.Target
			f.Title, f.Detail = tr(ec.lang, "container.update_failed", u.Name, u.Target), u.Reason
		}
		out = append(out, f)
	}
	return out, nil
}

func (s *Service) evalEgress(r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.Egress == nil {
		return nil, errNotReady
	}
	out := []finding{}
	for _, f := range s.deps.Egress(r.Kind) {
		if !matches(p.Target, f.Workload) {
			continue
		}
		key := f.Workload + "|" + f.Target
		if r.Kind == KindDNSNXDomain {
			key = f.Workload
		}
		out = append(out, finding{Key: key, Title: tr(ec.lang, r.Kind+".title", f.Workload, f.Target), Detail: tr(ec.lang, r.Kind+".detail"), Link: egressLink(r.Kind), Value: val(1)})
	}
	return out, nil
}

func (s *Service) evalRuntime(r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.Runtime == nil {
		return nil, errNotReady
	}
	out := []finding{}
	for _, f := range s.deps.Runtime() {
		if !matches(p.Target, f.Workload) || slices.Index(Severities, f.Severity) < slices.Index(Severities, r.Severity) {
			continue
		}
		title := tr(ec.lang, "runtime."+f.Rule, f.Workload, f.Target)
		if f.Name != "" {
			title = tr(ec.lang, "runtime.custom", f.Name, f.Workload, f.Target)
		}
		out = append(out, finding{Key: f.Rule + "|" + f.Workload + "|" + f.Target, Title: title, Detail: tr(ec.lang, "runtime.detail"), Link: "/runtime", Value: val(1)})
	}
	return out, nil
}

func (s *Service) evalEdgeDenied(r AlertRule, ec evalCtx) ([]finding, error) {
	if s.deps.EdgeDenials == nil {
		return nil, errNotReady
	}
	out := []finding{}
	for _, d := range s.deps.EdgeDenials() {
		severity := SeverityCrit
		if d.Class == "read" {
			severity = SeverityWarning
		}
		if !matches(r.Params.Target, d.Site, d.Path) || slices.Index(Severities, severity) < slices.Index(Severities, r.Severity) {
			continue
		}
		out = append(out, finding{Key: d.Class + "|" + d.Path, Title: tr(ec.lang, "edge_denied."+d.Class, d.Path), Detail: tr(ec.lang, "edge_denied.detail", d.Command), Link: "/webserver#files", Value: val(1)})
	}
	return out, nil
}

func (s *Service) evalDrift(r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.Drift == nil {
		return nil, errNotReady
	}
	out := []finding{}
	for _, it := range s.deps.Drift() {
		if !matches(p.Target, append([]string{it.Key}, it.Args...)...) {
			continue
		}
		args := make([]any, len(it.Args))
		for i, a := range it.Args {
			args[i] = a
		}
		out = append(out, finding{Key: it.Key, Title: tr(ec.lang, "drift."+it.Code, args...), Detail: tr(ec.lang, "drift.detail", it.At.In(ec.loc).Format("2006-01-02 15:04")), Link: it.Link})
	}
	return out, nil
}

func (s *Service) evalAutoban(ctx context.Context, r AlertRule, ec evalCtx) ([]finding, error) {
	p := r.Params
	if s.deps.Autobans == nil {
		return nil, errNotReady
	}
	n, err := s.deps.Autobans(ctx, ec.now.Add(-time.Hour))
	if err != nil {
		return nil, err
	}
	if float64(n) <= p.Threshold {
		return nil, nil
	}
	return []finding{{Key: "shield", Title: tr(ec.lang, "autoban.title", n), Detail: tr(ec.lang, "autoban.detail", n), Link: "/shield", Value: val(float64(n))}}, nil
}

func (s *Service) probeAll(ctx context.Context, sites []SiteTarget, now time.Time) map[string]probeResult {
	out := map[string]probeResult{}
	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	sem := make(chan struct{}, 8)
	serving := s.serving()
	for _, site := range sites {
		if site.Maintenance || site.Skip {
			continue
		}
		host := probeHost(site.Domains)
		if host == "" {
			continue
		}
		if serving[site.Name] {
			mu.Lock()
			out[site.Name] = probeResult{ok: true, detail: "serving traffic", at: now}
			mu.Unlock()
			continue
		}
		if prev, ok := s.probes[site.Name]; ok && prev.ok && now.Sub(prev.at) < probeReuse {
			mu.Lock()
			out[site.Name] = prev
			mu.Unlock()
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(site SiteTarget) {
			defer wg.Done()
			defer func() { <-sem }()
			res := s.probe(ctx, site.Addr, host, site.TLS)
			res.at = now
			mu.Lock()
			out[site.Name] = res
			mu.Unlock()
		}(site)
	}
	wg.Wait()
	for name := range s.probes {
		if _, ok := out[name]; !ok {
			delete(s.probes, name)
		}
	}
	for name, res := range out {
		s.probes[name] = res
	}
	return out
}

func (s *Service) serving() map[string]bool {
	out := map[string]bool{}
	if s.deps.Metrics == nil {
		return out
	}
	for name, w := range s.deps.Metrics.SiteWindows(time.Minute) {
		if w.Requests > 0 && w.Errors == 0 {
			out[name] = true
		}
	}
	return out
}

func probeHost(domains []string) string {
	for _, d := range domains {
		if !strings.HasPrefix(d, "*.") {
			return d
		}
	}
	if len(domains) > 0 {
		return "probe." + strings.TrimPrefix(domains[0], "*.")
	}
	return ""
}

func (s *Service) probe(ctx context.Context, target, host string, secure bool) probeResult {
	scheme, port := "http", "80"
	if secure {
		scheme, port = "https", "443"
	}
	if target == "" {
		target = s.deps.ProbeHost
	}
	addr := net.JoinHostPort(target, port)
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, addr)
		},
		TLSClientConfig:   &tls.Config{ServerName: host, InsecureSkipVerify: true, MinVersion: tls.VersionTLS12},
		DisableKeepAlives: true,
	}
	client := &http.Client{Transport: transport, Timeout: probeTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+"://"+host+"/", nil)
	if err != nil {
		return probeResult{detail: err.Error()}
	}
	req.Header.Set("User-Agent", ProbeUA)
	res, err := client.Do(req)
	if err != nil {
		msg := err.Error()
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			msg = "timeout"
		} else if i := strings.LastIndex(msg, ": "); i >= 0 {
			msg = msg[i+2:]
		}
		return probeResult{detail: msg}
	}
	_ = res.Body.Close()
	return probeResult{ok: res.StatusCode < 500, detail: "HTTP " + strconv.Itoa(res.StatusCode)}
}

const ProbeUA = "Ingrest-Probe"

func siteLink(id string) string {
	if id == "" {
		return "/sites"
	}
	return "/sites/" + id
}

func (ec evalCtx) incident(key string) *db.AlertIncident {
	if inc, ok := ec.open[key]; ok {
		return &inc
	}
	return nil
}

func (s *Service) siteIDs(ctx context.Context) map[string]string {
	ids := map[string]string{}
	if s.deps.Sites != nil {
		if list, err := s.sites(ctx); err == nil {
			for _, t := range list {
				ids[t.Name] = t.ID
			}
		}
	}
	return ids
}

func vulnFinding(ec evalCtx, v VulnResponseTarget) (finding, bool) {
	ids := v.Vulns
	more := ""
	if len(ids) > 5 {
		more = " " + tr(ec.lang, "vuln.more", len(ids)-5)
		ids = ids[:5]
	}
	detail := strings.Join(ids, ", ") + more
	key := v.Kind + "." + v.State
	var title string
	switch v.State {
	case "open":
		title = tr(ec.lang, "vuln.open", v.Subject, len(v.Vulns))
		if v.Note != "" {
			detail = v.Note + "; " + detail
		}
	case "pending":
		due := ec.now
		if v.DueAt != nil {
			due = *v.DueAt
		}
		title = tr(ec.lang, "vuln."+key, v.Subject, due.In(ec.loc).Format("15:04"))
	case "active", "skipped":
		title = tr(ec.lang, "vuln."+key, v.Subject)
	case "failed":
		title = tr(ec.lang, "vuln."+key, v.Subject)
		detail = v.Note + "; " + detail
	default:
		return finding{}, false
	}
	return finding{Key: v.ID + "|" + v.State, Title: title, Detail: detail, Link: "/vulns?r=" + v.ID}, true
}

func egressLink(kind string) string {
	if kind == KindDNSNXDomain || kind == KindDNSEntropy {
		return "/dns#names"
	}
	return "/outbound"
}

const deployErrorMax = 300

func shorten(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}
