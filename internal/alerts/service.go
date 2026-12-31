package alerts

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/drift"

	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/cron"
	"github.com/ingrest-dev/ingrest/internal/geoip"
	"github.com/ingrest-dev/ingrest/internal/metrics"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/nicholas-fedor/shoutrrr/pkg/services/specialized/generic"
)

var (
	ErrNotFound = errors.New("not found")
	ErrResolved = errors.New("the incident is already resolved")
)

type SiteTarget struct {
	ID          string
	Name        string
	Domains     []string
	TLS         bool
	Maintenance bool
	Addr        string
	Skip        bool
}

type ProcessTarget struct {
	ID     string
	Name   string
	Failed bool
	Detail string
}

type UpstreamTarget struct {
	SiteID   string
	Site     string
	Upstream string
	Server   string
	Healthy  bool
}

type PgPoolTarget struct {
	InstanceID string
	Instance   string
	Database   string
	User       string
	Waiting    int
	MaxWait    float64
	Unknown    bool
}

type PgReplicaTarget struct {
	InstanceID string
	Instance   string
	ReplicaID  string
	Replica    string
	Lag        float64
	LagBytes   int64
	Unknown    bool
}

type MeshPeerTarget struct {
	Name   string
	Addrs  []string
	Online bool
	Used   bool
}

type ControllerTarget struct {
	ID      string
	Name    string
	Version string
	Node    string
}

type NodeTarget struct {
	ID      string
	Name    string
	Online  bool
	Unknown bool
	Error   string
}

type VulnResponseTarget struct {
	ID      string
	Kind    string
	State   string
	Subject string
	Vulns   []string
	DueAt   *time.Time
	Note    string
}

type DeployFailure struct {
	AppID string
	Name  string
	Seq   int
	Error string
}

type ContainerUpdate struct {
	Name    string
	Runtime string
	Repo    string
	Target  string
	Failed  bool
	Reason  string
}

type LibraryUpdate struct {
	Name    string
	Version string
	Latest  string
}

type OSUpdatesTarget struct {
	Checked  bool
	Total    int
	Security int
	Reboot   bool
}

type CountryTarget struct {
	Site     string
	Country  string
	Requests int64
}

type CertTarget struct {
	ID       string
	Name     string
	NotAfter *time.Time
	Error    string
}

type ContainerTarget struct {
	ID            string
	Name          string
	State         string
	Health        string
	FailingStreak int
	RecentDies    int
	OOMKilled     bool
	ExitCode      int
}

type UnitTarget struct {
	Name        string
	Description string
}

type EgressTarget struct {
	Workload string
	Target   string
}

type RuntimeTarget struct {
	Rule     string
	Name     string
	Severity string
	Workload string
	Target   string
}

type EdgeDenialTarget struct {
	Class   string
	Site    string
	Path    string
	Command string
}

type Deps struct {
	Store            *store.Store
	Box              *secrets.Box
	Metrics          *metrics.Service
	Mounts           func(ctx context.Context) []metrics.MetricsMount
	Sites            func(ctx context.Context) ([]SiteTarget, error)
	Certs            func(ctx context.Context) ([]CertTarget, error)
	Containers       func(ctx context.Context) ([]ContainerTarget, error)
	Backups          func(ctx context.Context) ([]backups.Health, error)
	Cron             func(ctx context.Context) ([]cron.Health, error)
	Autobans         func(ctx context.Context, since time.Time) (int64, error)
	Processes        func(ctx context.Context) ([]ProcessTarget, error)
	MeshPeers        func(ctx context.Context) ([]MeshPeerTarget, error)
	Nodes            func(ctx context.Context) ([]NodeTarget, error)
	Controllers      func(ctx context.Context) ([]ControllerTarget, error)
	DevSettings      func() []string
	Upstreams        func(ctx context.Context) ([]UpstreamTarget, error)
	PgPools          func(ctx context.Context) ([]PgPoolTarget, error)
	PgReplicas       func(ctx context.Context) ([]PgReplicaTarget, error)
	OSUpdates        func(ctx context.Context) (OSUpdatesTarget, error)
	LibraryUpdates   func(ctx context.Context) ([]LibraryUpdate, error)
	ContainerUpdates func(ctx context.Context) ([]ContainerUpdate, error)
	Deploys          func(ctx context.Context) ([]DeployFailure, error)
	Vulns            func(ctx context.Context) ([]VulnResponseTarget, error)
	NewCountries     func(ctx context.Context, minRequests int64) ([]CountryTarget, error)
	Drift            func() []drift.Item
	Egress           func(kind string) []EgressTarget
	Runtime          func() []RuntimeTarget
	EdgeDenials      func() []EdgeDenialTarget
	PasskeyFallback  func(ctx context.Context) (bool, error)
	ClockSynced      func(ctx context.Context) (bool, error)
	TimeService      func() bool
	FailedUnits      func(ctx context.Context) ([]UnitTarget, error)
	SSHKeyName       func(user, fingerprint string) (name string, found bool)
	GeoIP            func(ip netip.Addr) geoip.Info
	Timezone         func() string
	Hostname         func() string
	ProbeHost        string
	OnChange         func(op, target string)
	AIWants          func(ctx context.Context, kind string) AIPlan
	Assess           func(ctx context.Context, f IncidentFacts) *IncidentAI
	Audit            *audit.Recorder
}

type Service struct {
	seeded     chan struct{}
	seededOnce sync.Once
	deps       Deps
	send       *sender
	now        func() time.Time
	mu         sync.Mutex
	since      map[string]time.Time
	refused    map[string]time.Time
	probes     map[string]probeResult
	wake       chan struct{}
	tick       *tickCache
	mesh       memo[[]MeshPeerTarget]
	meshAt     time.Time
	retry      time.Duration
	every      time.Duration

	aiWait   time.Duration
	aiCtx    context.Context
	thinking map[string]bool
	aiMu     sync.Mutex
	aiBusy   int
	aiCalls  []time.Time
}

func NewService(deps Deps) *Service {
	if deps.ProbeHost == "" {
		deps.ProbeHost = "127.0.0.1"
	}
	if deps.Hostname == nil {
		deps.Hostname = func() string { h, _ := os.Hostname(); return h }
	}
	if deps.Mounts == nil && deps.Metrics != nil {
		deps.Mounts = deps.Metrics.Mounts
	}
	return &Service{seeded: make(chan struct{}), deps: deps, send: newSender(), now: func() time.Time { return time.Now().UTC() }, since: map[string]time.Time{}, probes: map[string]probeResult{}, wake: make(chan struct{}, 1), retry: retryWait, aiWait: aiWaitDefault, thinking: map[string]bool{}}
}

func (s *Service) SetEvalInterval(d time.Duration) {
	if d > 0 {
		s.every = d
	}
}

func (s *Service) evalEvery() time.Duration { return cmp.Or(s.every, evalInterval) }

func (s *Service) changed(op, target string) {
	if s.deps.OnChange != nil {
		s.deps.OnChange(op, target)
	}
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) Settings(ctx context.Context) (AlertSettings, error) {
	out := DefaultSettings()
	_, err := store.LoadJSON(ctx, s.deps.Store.Q, settingsKey, &out)
	return out, err
}

func (s *Service) SetSettings(ctx context.Context, in AlertSettings) (AlertSettings, error) {
	if err := in.normalize(); err != nil {
		return in, err
	}
	if err := store.SaveJSON(ctx, s.deps.Store.Q, settingsKey, in); err != nil {
		return in, err
	}
	s.poke()
	return in, nil
}

func (s *Service) location() *time.Location {
	if s.deps.Timezone != nil {
		if loc, err := time.LoadLocation(s.deps.Timezone()); err == nil {
			return loc
		}
	}
	return time.UTC
}

func ruleView(r db.AlertRule) AlertRule {
	out := AlertRule{ID: r.ID, Name: r.Name, Kind: r.Kind, Severity: r.Severity, ChannelsOnly: r.ChannelsOnly == 1, Enabled: r.Enabled == 1, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Channels: []string{}}
	_ = json.Unmarshal([]byte(r.Params), &out.Params)
	_ = json.Unmarshal([]byte(r.Channels), &out.Channels)
	out.Expression = expression(out.Kind, out.Params)
	return out
}

func (s *Service) Rules(ctx context.Context) ([]AlertRule, error) {
	rows, err := s.deps.Store.Q.ListAlertRules(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	firing, err := s.deps.Store.Q.ListFiringIncidents(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]AlertRule, 0, len(rows))
	for _, r := range rows {
		v := ruleView(r)
		for _, f := range firing {
			if f.RuleID == r.ID {
				v.Firing++
			}
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Service) channelIDs(ctx context.Context) (map[string]bool, error) {
	rows, err := s.deps.Store.Q.ListAlertChannels(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, r := range rows {
		out[r.ID] = true
	}
	return out, nil
}

func (s *Service) Rule(ctx context.Context, id string) (*AlertRule, error) {
	r, err := s.deps.Store.Q.GetAlertRule(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && r.NodeID != store.LocalNode {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	v := ruleView(r)
	return &v, nil
}

func (s *Service) CreateRule(ctx context.Context, in AlertRuleInput) (*AlertRule, error) {
	chans, err := s.channelIDs(ctx)
	if err != nil {
		return nil, err
	}
	if err := normalizeRule(&in, chans); err != nil {
		return nil, err
	}
	now := store.Now()
	id := newID()
	params, _ := json.Marshal(in.Params)
	channels, _ := json.Marshal(in.Channels)
	enabled := in.Enabled == nil || *in.Enabled
	if err := s.deps.Store.Q.InsertAlertRule(ctx, db.InsertAlertRuleParams{ID: id, NodeID: store.LocalNode, Name: in.Name, Kind: in.Kind, Params: string(params), Severity: in.Severity, Channels: string(channels), ChannelsOnly: boolInt(in.ChannelsOnly), Enabled: boolInt(enabled), CreatedAt: now, UpdatedAt: now}); err != nil {
		return nil, err
	}
	s.poke()
	return s.Rule(ctx, id)
}

func (s *Service) UpdateRule(ctx context.Context, id string, in AlertRuleInput) (*AlertRule, error) {
	cur, err := s.Rule(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.Kind != cur.Kind {
		return nil, invalid("kind", "the kind of a rule cannot change")
	}
	chans, err := s.channelIDs(ctx)
	if err != nil {
		return nil, err
	}
	if err := normalizeRule(&in, chans); err != nil {
		return nil, err
	}
	enabled := cur.Enabled
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	params, _ := json.Marshal(in.Params)
	channels, _ := json.Marshal(in.Channels)
	if err := s.deps.Store.Q.UpdateAlertRule(ctx, db.UpdateAlertRuleParams{Name: in.Name, Params: string(params), Severity: in.Severity, Channels: string(channels), ChannelsOnly: boolInt(in.ChannelsOnly), Enabled: boolInt(enabled), UpdatedAt: store.Now(), ID: id}); err != nil {
		return nil, err
	}
	s.poke()
	return s.Rule(ctx, id)
}

func (s *Service) SetRulesChannels(ctx context.Context, in AlertRulesChannelsInput) ([]AlertRule, error) {
	if len(in.Add) == 0 && len(in.Remove) == 0 && in.ChannelsOnly == nil {
		return nil, invalid("add", "choose channels to add or remove, or set channels_only")
	}
	for i, id := range in.Remove {
		if slices.Contains(in.Add, id) {
			return nil, invalid(fmt.Sprintf("remove[%d]", i), "channel %s is also in add", id)
		}
	}
	err := s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		known, err := q.ListAlertChannels(ctx, store.LocalNode)
		if err != nil {
			return err
		}
		chans := map[string]bool{}
		for _, c := range known {
			chans[c.ID] = true
		}
		for _, f := range []struct {
			name string
			ids  []string
		}{{"add", in.Add}, {"remove", in.Remove}} {
			for i, id := range f.ids {
				if !chans[id] {
					return invalid(fmt.Sprintf("%s[%d]", f.name, i), "unknown channel %s", id)
				}
			}
		}
		rows, err := q.ListAlertRules(ctx, store.LocalNode)
		if err != nil {
			return err
		}
		byID := make(map[string]db.AlertRule, len(rows))
		for _, r := range rows {
			byID[r.ID] = r
		}
		seen := map[string]bool{}
		for i, id := range in.IDs {
			r, ok := byID[id]
			if !ok || seen[id] {
				return invalid(fmt.Sprintf("ids[%d]", i), "unknown or repeated rule")
			}
			seen[id] = true
			v := ruleView(r)
			next := slices.DeleteFunc(slices.Clone(v.Channels), func(c string) bool { return slices.Contains(in.Remove, c) })
			for _, c := range in.Add {
				if !slices.Contains(next, c) {
					next = append(next, c)
				}
			}
			if len(next) > 20 {
				return invalid(fmt.Sprintf("ids[%d]", i), "rule %s would have more than 20 channels", v.Expression)
			}
			only := v.ChannelsOnly
			if in.ChannelsOnly != nil {
				only = *in.ChannelsOnly
			}
			if slices.Equal(next, v.Channels) && only == v.ChannelsOnly {
				continue
			}
			channels, _ := json.Marshal(next)
			if err := q.UpdateAlertRule(ctx, db.UpdateAlertRuleParams{Name: r.Name, Params: r.Params, Severity: r.Severity, Channels: string(channels), ChannelsOnly: boolInt(only), Enabled: r.Enabled, UpdatedAt: store.Now(), ID: r.ID}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.poke()
	all, err := s.Rules(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(r AlertRule) bool { return !slices.Contains(in.IDs, r.ID) }), nil
}

func (s *Service) SetRuleEnabled(ctx context.Context, id string, enabled bool) (*AlertRule, error) {
	if _, err := s.Rule(ctx, id); err != nil {
		return nil, err
	}
	if err := s.deps.Store.Q.SetAlertRuleEnabled(ctx, db.SetAlertRuleEnabledParams{Enabled: boolInt(enabled), UpdatedAt: store.Now(), ID: id}); err != nil {
		return nil, err
	}
	s.poke()
	return s.Rule(ctx, id)
}

func (s *Service) DeleteRule(ctx context.Context, id string) (*AlertRule, error) {
	r, err := s.Rule(ctx, id)
	if err != nil {
		return nil, err
	}
	return r, s.deps.Store.Q.DeleteAlertRule(ctx, id)
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func (s *Service) channelView(r db.AlertChannel, rules []AlertRule) AlertChannel {
	var c channelConfig
	_ = json.Unmarshal([]byte(r.Config), &c)
	out := AlertChannel{
		ID: r.ID, Name: r.Name, Enabled: r.Enabled == 1, MinSeverity: r.MinSeverity, Service: c.Service, SecretFields: c.Secrets,
		HasSecret: len(r.Secret) > 0, LastError: r.LastError, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
	if len(c.Fields) > 0 {
		out.Fields = make(map[string]string, len(c.Fields))
		for k, v := range c.Fields {
			out.Fields[currentKey(c.Service, k)] = v
		}
	}
	for i, k := range out.SecretFields {
		out.SecretFields[i] = currentKey(c.Service, k)
	}
	if c.Service == generic.Scheme {
		out.Host = s.webhookHost(r)
	}
	if r.LastSentAt.Valid {
		t := r.LastSentAt.Time
		out.LastSentAt = &t
	}
	for _, rule := range rules {
		if routes(rule, rule.Severity, r) {
			out.Rules++
		}
	}
	return out
}

func (s *Service) webhookHost(r db.AlertChannel) string {
	sec, err := s.openSecret(r.ID, r.Secret)
	if err != nil || sec.URL == "" {
		return ""
	}
	_, vals, err := readURL(sec.URL)
	if err != nil {
		return ""
	}
	u, err := url.Parse(vals["url"])
	if err != nil {
		return ""
	}
	return u.Host
}

func (s *Service) ChannelList(ctx context.Context) ([]AlertChannel, error) {
	rows, err := s.deps.Store.Q.ListAlertChannels(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	rules, err := s.Rules(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]AlertChannel, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.channelView(r, rules))
	}
	return out, nil
}

func (s *Service) channelRow(ctx context.Context, id string) (db.AlertChannel, error) {
	r, err := s.deps.Store.Q.GetAlertChannel(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && r.NodeID != store.LocalNode {
		return r, ErrNotFound
	}
	return r, err
}

func (s *Service) Channel(ctx context.Context, id string) (*AlertChannel, error) {
	r, err := s.channelRow(ctx, id)
	if err != nil {
		return nil, err
	}
	rules, err := s.Rules(ctx)
	if err != nil {
		return nil, err
	}
	v := s.channelView(r, rules)
	return &v, nil
}

func (s *Service) openSecret(id string, sealed []byte) (channelSecret, error) {
	var sec channelSecret
	if len(sealed) == 0 {
		return sec, nil
	}
	raw, err := s.deps.Box.Open(sealed, "alert-channel:"+id)
	if err != nil {
		return sec, err
	}
	err = json.Unmarshal(raw, &sec)
	return sec, err
}

func (s *Service) sealSecret(id string, sec channelSecret) ([]byte, error) {
	if sec == (channelSecret{}) {
		return nil, nil
	}
	raw, _ := json.Marshal(sec)
	return s.deps.Box.Seal(raw, "alert-channel:"+id)
}

func (s *Service) prepare(r *db.AlertChannel, in *AlertChannelInput) (channelConfig, channelSecret, error) {
	var (
		old channelConfig
		cur channelSecret
	)
	if r != nil {
		_ = json.Unmarshal([]byte(r.Config), &old)
		var err error
		if cur, err = s.openSecret(r.ID, r.Secret); err != nil {
			return old, cur, err
		}
		if strings.TrimSpace(in.URL) == "" && strings.TrimSpace(in.Service) == "" {
			in.Service = old.Service
		}
	}
	if err := normalizeChannel(in); err != nil {
		return old, cur, err
	}
	raw, err := shoutrrrURL(old, cur, *in)
	if err != nil {
		return old, cur, err
	}
	scheme, vals, err := readURL(raw)
	if err != nil {
		return old, cur, err
	}
	shown, secrets := splitFields(scheme, vals)
	return channelConfig{Service: scheme, Fields: shown, Secrets: secrets}, channelSecret{URL: raw}, nil
}

func shoutrrrURL(old channelConfig, cur channelSecret, in AlertChannelInput) (string, error) {
	if in.URL != "" {
		if _, _, err := readURL(in.URL); err != nil {
			return "", err
		}
		return in.URL, nil
	}
	vals := map[string]string{}
	keep := false
	if cur.URL != "" && old.Service == in.Service {
		_, stored, err := readURL(cur.URL)
		if err != nil {
			return "", err
		}
		if in.Service == generic.Scheme {
			stored["url"] = escapeWebhookQuery(stored["url"])
		}
		vals = stored
		sp := specs()[in.Service]
		for k := range in.Fields {
			if _, ok := sp.fields[k]; !ok {
				return "", invalid(fieldKey(k), "unknown field")
			}
		}
		changed := func(f ChannelServiceField) bool {
			v, ok := in.Fields[f.Key]
			was := stored[f.Key]
			if f.Key == "port" && stored["websocketpath"] == "" {
				v, was = cmp.Or(strings.TrimSpace(v), tcpPorts[in.Service]), cmp.Or(was, tcpPorts[in.Service])
			}
			return ok && !sameValue(f, v, was)
		}
		if !slices.ContainsFunc(sp.Fields, changed) {
			return cur.URL, nil
		}
		moved := slices.ContainsFunc(sp.Fields, func(f ChannelServiceField) bool { return f.Endpoint && changed(f) })
		for _, f := range sp.Fields {
			if _, given := in.Fields[f.Key]; moved && f.Secret && !given && stored[f.Key] != "" {
				return "", invalid(fieldKey(f.Key), "enter it again: the address changed")
			}
		}
		keep = in.Service == generic.Scheme && !slices.ContainsFunc(sp.Fields, func(f ChannelServiceField) bool { return f.Key == "url" && changed(f) })
	}
	maps.Copy(vals, in.Fields)
	raw, err := buildURL(in.Service, vals)
	if err != nil || !keep {
		return raw, err
	}
	return keepGenericExtras(cur.URL, raw, in.Fields)
}

func sameValue(f ChannelServiceField, a, b string) bool {
	norm := func(v string) string {
		v = strings.TrimSpace(v)
		if v == "" {
			v = f.Default
		}
		return v
	}
	if f.Type == "bool" || len(f.Options) > 0 {
		return strings.EqualFold(norm(a), norm(b))
	}
	return norm(a) == norm(b)
}

func (s *Service) CreateChannel(ctx context.Context, in AlertChannelInput) (*AlertChannel, error) {
	cfg, sec, err := s.prepare(nil, &in)
	if err != nil {
		return nil, err
	}
	id := newID()
	sealed, err := s.sealSecret(id, sec)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(cfg)
	now := store.Now()
	enabled := in.Enabled == nil || *in.Enabled
	minSeverity := cmp.Or(in.MinSeverity, SeverityNone)
	if err := s.deps.Store.Q.InsertAlertChannel(ctx, db.InsertAlertChannelParams{ID: id, NodeID: store.LocalNode, Name: in.Name, Kind: ChannelShoutrrr, Config: string(raw), Secret: sealed, Enabled: boolInt(enabled), MinSeverity: minSeverity, CreatedAt: now, UpdatedAt: now}); err != nil {
		if store.IsUniqueViolation(err) {
			return nil, invalid("name", "a channel with this name exists")
		}
		return nil, err
	}
	return s.Channel(ctx, id)
}

func (s *Service) UpdateChannel(ctx context.Context, id string, in AlertChannelInput) (*AlertChannel, error) {
	r, err := s.channelRow(ctx, id)
	if err != nil {
		return nil, err
	}
	cfg, sec, err := s.prepare(&r, &in)
	if err != nil {
		return nil, err
	}
	sealed, err := s.sealSecret(id, sec)
	if err != nil {
		return nil, err
	}
	enabled := r.Enabled == 1
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	raw, _ := json.Marshal(cfg)
	minSeverity := cmp.Or(in.MinSeverity, r.MinSeverity)
	if err := s.deps.Store.Q.UpdateAlertChannel(ctx, db.UpdateAlertChannelParams{Name: in.Name, Config: string(raw), Secret: sealed, Enabled: boolInt(enabled), MinSeverity: minSeverity, UpdatedAt: store.Now(), ID: id}); err != nil {
		if store.IsUniqueViolation(err) {
			return nil, invalid("name", "a channel with this name exists")
		}
		return nil, err
	}
	return s.Channel(ctx, id)
}

func (s *Service) dropLegacyChannels(ctx context.Context) error {
	rows, err := s.deps.Store.Q.ListAlertChannels(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.Kind == ChannelShoutrrr {
			continue
		}
		if _, err := s.DeleteChannel(ctx, r.ID); err != nil {
			return err
		}
		slog.Info("alert channel of an old kind deleted, create it again as a Shoutrrr channel", "name", r.Name, "kind", r.Kind)
		if s.deps.Audit != nil {
			s.deps.Audit.Record(ctx, audit.Entry{
				Source: "panel", Actor: "panel", Operation: "alerts.dropLegacyChannel", Target: r.Name, Status: http.StatusOK,
				Details: map[string]any{"kind": r.Kind, "reason": "old channel kind, create it again as a Shoutrrr channel"},
			})
		}
	}
	return nil
}

func (s *Service) DeleteChannel(ctx context.Context, id string) (*AlertChannel, error) {
	ch, err := s.Channel(ctx, id)
	if err != nil {
		return nil, err
	}
	err = s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		rules, err := q.ListAlertRules(ctx, store.LocalNode)
		if err != nil {
			return err
		}
		for _, r := range rules {
			v := ruleView(r)
			if !slices.Contains(v.Channels, id) {
				continue
			}
			v.Channels = slices.DeleteFunc(v.Channels, func(c string) bool { return c == id })
			channels, _ := json.Marshal(v.Channels)
			if err := q.UpdateAlertRule(ctx, db.UpdateAlertRuleParams{Name: r.Name, Params: r.Params, Severity: r.Severity, Channels: string(channels), ChannelsOnly: r.ChannelsOnly, Enabled: r.Enabled, UpdatedAt: store.Now(), ID: r.ID}); err != nil {
				return err
			}
		}
		return q.DeleteAlertChannel(ctx, id)
	})
	return ch, err
}

func (s *Service) TestChannel(ctx context.Context, id string, in *AlertChannelInput) error {
	var t target
	var name string
	switch {
	case in != nil:
		var r *db.AlertChannel
		if id != "" {
			row, err := s.channelRow(ctx, id)
			if err != nil {
				return err
			}
			r = &row
		}
		cfg, sec, err := s.prepare(r, in)
		if err != nil {
			return err
		}
		t = target{cfg: cfg, secret: sec}
		name = in.Name
	default:
		r, err := s.channelRow(ctx, id)
		if err != nil {
			return err
		}
		if t, err = s.target(r); err != nil {
			return err
		}
		name = r.Name
	}
	settings, _ := s.Settings(ctx)
	msg := Message{Event: "test", Severity: SeverityInfo, Title: tr(settings.Language, "test.title"), Text: tr(settings.Language, "test.text", name), Host: s.deps.Hostname(), At: s.now()}
	err := s.send.send(ctx, t, msg)
	if in == nil {
		s.recordSend(ctx, id, err)
	}
	return err
}

func (s *Service) target(r db.AlertChannel) (target, error) {
	t := target{}
	if err := json.Unmarshal([]byte(r.Config), &t.cfg); err != nil {
		return t, err
	}
	sec, err := s.openSecret(r.ID, r.Secret)
	t.secret = sec
	return t, err
}

func (s *Service) recordSend(ctx context.Context, id string, err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
		if len(msg) > 500 {
			msg = msg[:500]
		}
	}
	_ = s.deps.Store.Q.SetAlertChannelResult(ctx, db.SetAlertChannelResultParams{LastSentAt: sql.NullTime{Time: s.now(), Valid: true}, LastError: msg, ID: id})
}

func incidentView(r db.AlertIncident, kinds map[string]string) AlertIncident {
	out := AlertIncident{
		ID: r.ID, RuleID: r.RuleID, RuleKind: kinds[r.RuleID], Key: r.Key, Severity: r.Severity, Title: r.Title, Detail: r.Detail, Link: r.Link,
		Status: r.Status, StartedAt: r.StartedAt, AckedBy: r.AckedBy, Notifications: int(r.Notifications), Pending: r.Digest == 1,
	}
	out.AI = parseAI(r.Ai)
	if r.Value.Valid {
		v := r.Value.Float64
		out.Value = &v
	}
	opt := func(t sql.NullTime) *time.Time {
		if !t.Valid {
			return nil
		}
		v := t.Time
		return &v
	}
	out.ResolvedAt, out.AckedAt, out.MutedUntil, out.NotifiedAt = opt(r.ResolvedAt), opt(r.AckedAt), opt(r.MutedUntil), opt(r.NotifiedAt)
	return out
}

func (s *Service) Incidents(ctx context.Context, resolved int) ([]AlertIncident, []AlertIncident, error) {
	rules, err := s.deps.Store.Q.ListAlertRules(ctx, store.LocalNode)
	if err != nil {
		return nil, nil, err
	}
	kinds := map[string]string{}
	for _, r := range rules {
		kinds[r.ID] = r.Kind
	}
	firing, err := s.deps.Store.Q.ListFiringIncidents(ctx)
	if err != nil {
		return nil, nil, err
	}
	done, err := s.deps.Store.Q.ListResolvedIncidents(ctx, int64(resolved))
	if err != nil {
		return nil, nil, err
	}
	a := make([]AlertIncident, 0, len(firing))
	for _, r := range firing {
		a = append(a, incidentView(r, kinds))
	}
	b := make([]AlertIncident, 0, len(done))
	for _, r := range done {
		b = append(b, incidentView(r, kinds))
	}
	return a, b, nil
}

func (s *Service) incident(ctx context.Context, id string) (db.AlertIncident, error) {
	r, err := s.deps.Store.Q.GetAlertIncident(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

func (s *Service) Ack(ctx context.Context, id, actor string) (db.AlertIncident, error) {
	r, err := s.incident(ctx, id)
	if err != nil {
		return r, err
	}
	if r.Status != StatusFiring {
		return r, ErrResolved
	}
	return r, s.deps.Store.Q.AckIncident(ctx, db.AckIncidentParams{AckedAt: sql.NullTime{Time: s.now(), Valid: true}, AckedBy: actor, ID: id})
}

func (s *Service) Mute(ctx context.Context, id string, minutes int) (db.AlertIncident, error) {
	r, err := s.incident(ctx, id)
	if err != nil {
		return r, err
	}
	if r.Status != StatusFiring {
		return r, ErrResolved
	}
	until := sql.NullTime{}
	if minutes > 0 {
		until = sql.NullTime{Time: s.now().Add(time.Duration(minutes) * time.Minute), Valid: true}
	}
	return r, s.deps.Store.Q.MuteIncident(ctx, db.MuteIncidentParams{MutedUntil: until, ID: id})
}

func (s *Service) Resolve(ctx context.Context, id string) (db.AlertIncident, error) {
	r, err := s.incident(ctx, id)
	if err != nil {
		return r, err
	}
	if r.Status != StatusFiring {
		return r, ErrResolved
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return r, s.deps.Store.Q.ResolveIncident(ctx, db.ResolveIncidentParams{ResolvedAt: sql.NullTime{Time: s.now(), Valid: true}, ID: id})
}
