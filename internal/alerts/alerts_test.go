package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/metrics"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type hook struct {
	mu   sync.Mutex
	msgs []Message
	raw  []string
	hdr  []http.Header
}

func hookInput(url string) AlertChannelInput {
	return AlertChannelInput{Name: "hook", Service: "generic", Fields: map[string]string{"url": url}}
}

func (h *hook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var m Message
	_ = json.Unmarshal(body, &m)
	var text struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &text)
	m.Text = text.Message
	h.mu.Lock()
	h.msgs = append(h.msgs, m)
	h.raw = append(h.raw, r.URL.Path+" "+string(body))
	h.hdr = append(h.hdr, r.Header.Clone())
	h.mu.Unlock()
}

func (h *hook) events() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []string{}
	for _, m := range h.msgs {
		out = append(out, m.Event)
	}
	return out
}

func newTestService(t *testing.T, deps Deps) *Service {
	t.Helper()
	st := storetest.Open(t)
	box, err := secrets.New(make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	deps.Store, deps.Box, deps.Hostname = st, box, func() string { return "test-host" }
	if deps.Timezone == nil {
		deps.Timezone = func() string { return "UTC" }
	}
	return NewService(deps)
}

func fieldOf(err error) string {
	var fe *fielderr.Error
	if errors.As(err, &fe) {
		return fe.Field
	}
	return ""
}

func ptr[T any](v T) *T { return &v }

func TestNormalizeRule(t *testing.T) {
	cases := []struct {
		in    AlertRuleInput
		field string
		expr  string
	}{
		{AlertRuleInput{Kind: KindMetric, Severity: SeverityWarning, Params: AlertRuleParams{Metric: "cpu", Op: ">", Threshold: 90, Window: 300}}, "", "cpu > 90% for 5m"},
		{AlertRuleInput{Kind: KindMetric, Severity: SeverityWarning, Params: AlertRuleParams{Metric: "cpu", Op: ">", Threshold: 120, Window: 300}}, "params.threshold", ""},
		{AlertRuleInput{Kind: KindMetric, Severity: SeverityWarning, Params: AlertRuleParams{Metric: "nope", Op: ">", Window: 300}}, "params.metric", ""},
		{AlertRuleInput{Kind: KindMetric, Severity: SeverityWarning, Params: AlertRuleParams{Metric: "net_rx", Op: "<", Threshold: 1, Window: 30}}, "params.window", ""},
		{AlertRuleInput{Kind: KindDisk, Severity: SeverityCrit, Params: AlertRuleParams{Threshold: 85, Target: "/var", Window: 99}}, "", "disk.used{/var} > 85%"},
		{AlertRuleInput{Kind: KindCert, Severity: SeverityWarning, Params: AlertRuleParams{Threshold: 14}}, "", "cert.expires < 14d"},
		{AlertRuleInput{Kind: KindSite5xx, Severity: SeverityWarning, Params: AlertRuleParams{Threshold: 2, Window: 330}}, "", "http.5xx_ratio > 2% for 5m"},
		{AlertRuleInput{Kind: KindSiteP95, Severity: SeverityWarning, Params: AlertRuleParams{Threshold: 1500.7, Window: 330, Target: "shop"}}, "", "http.p95{shop} > 1500ms for 5m"},
		{AlertRuleInput{Kind: KindSiteP95, Severity: SeverityWarning, Params: AlertRuleParams{Threshold: 5, Window: 300}}, "params.threshold", ""},
		{AlertRuleInput{Kind: KindNewCountry, Severity: SeverityInfo, Params: AlertRuleParams{Threshold: 20, Window: 99}}, "", "geo.new_country, requests today >= 20"},
		{AlertRuleInput{Kind: KindNewCountry, Severity: SeverityInfo}, "params.threshold", ""},
		{AlertRuleInput{Kind: KindBackup, Severity: SeverityCrit, Params: AlertRuleParams{Threshold: 26}}, "", "backup.failed or age > 26h"},
		{AlertRuleInput{Kind: KindLogin, Severity: SeverityInfo, Params: AlertRuleParams{Target: "x"}}, "", "login.new_ip"},
		{AlertRuleInput{Kind: KindLogin, Severity: "loud"}, "severity", ""},
		{AlertRuleInput{Kind: KindCron, Severity: SeverityInfo, Channels: []string{"missing"}}, "channels", ""},
		{AlertRuleInput{Name: strings.Repeat("ш", 100), Kind: KindLogin, Severity: SeverityInfo}, "", "login.new_ip"},
		{AlertRuleInput{Name: strings.Repeat("ш", 101), Kind: KindLogin, Severity: SeverityInfo}, "name", ""},
	}
	for i, c := range cases {
		err := normalizeRule(&c.in, map[string]bool{})
		if fieldOf(err) != c.field {
			t.Fatalf("case %d: field %q, err %v", i, c.field, err)
		}
		if c.field == "" && expression(c.in.Kind, c.in.Params) != c.expr {
			t.Fatalf("case %d: expression %q", i, expression(c.in.Kind, c.in.Params))
		}
	}
}

func TestQuietHours(t *testing.T) {
	q := AlertQuietHours{Enabled: true, From: "23:00", To: "08:00"}
	at := func(h, m int) time.Time { return time.Date(2026, 1, 1, h, m, 0, 0, time.UTC) }
	if !q.active(at(23, 30)) || !q.active(at(3, 0)) || q.active(at(8, 0)) || q.active(at(12, 0)) {
		t.Fatal("wrapping window")
	}
	q = AlertQuietHours{Enabled: true, From: "12:00", To: "13:00"}
	if !q.active(at(12, 59)) || q.active(at(13, 0)) {
		t.Fatal("day window")
	}
	q.Enabled = false
	if q.active(at(12, 30)) {
		t.Fatal("disabled window")
	}
	bad := AlertSettings{Quiet: AlertQuietHours{Enabled: true, From: "25:00"}}
	if fieldOf(bad.normalize()) != "quiet.from" {
		t.Fatal("bad clock accepted")
	}
}

func TestSeed(t *testing.T) {
	s := newTestService(t, Deps{})
	ctx := t.Context()
	if err := s.seed(ctx); err != nil {
		t.Fatal(err)
	}
	rules, _ := s.Rules(ctx)
	if len(rules) != len(defaultRules()) {
		t.Fatalf("seeded %d rules", len(rules))
	}
	for _, r := range rules {
		if _, err := s.DeleteRule(ctx, r.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.seed(ctx); err != nil {
		t.Fatal(err)
	}
	if rules, _ := s.Rules(ctx); len(rules) != 0 {
		t.Fatal("seeded again after the rules were deleted")
	}
}

func TestChannelDownKeepsNotificationPending(t *testing.T) {
	h := &hook{}
	var down atomic.Bool
	down.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	var mu sync.Mutex
	names := []string{"web"}
	s := newTestService(t, Deps{Containers: func(context.Context) ([]ContainerTarget, error) {
		mu.Lock()
		defer mu.Unlock()
		out := []ContainerTarget{}
		for _, n := range names {
			out = append(out, ContainerTarget{ID: n, Name: n, State: "exited", OOMKilled: true, ExitCode: 137})
		}
		return out, nil
	}})
	ctx := t.Context()
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if _, err := s.SetSettings(ctx, AlertSettings{Quiet: AlertQuietHours{Enabled: true, From: "23:00", To: "08:00"}, Language: "en"}); err != nil {
		t.Fatal(err)
	}
	ch, err := s.CreateChannel(ctx, hookInput(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindOOM, Severity: SeverityWarning, Channels: []string{ch.ID}}); err != nil {
		t.Fatal(err)
	}
	notifications := func(want int) {
		t.Helper()
		firing, _, _ := s.Incidents(ctx, 10)
		for _, f := range firing {
			if f.Notifications != want {
				t.Fatalf("notifications of %s: %d, want %d", f.Title, f.Notifications, want)
			}
		}
	}
	for range 3 {
		s.Evaluate(ctx)
		now = now.Add(time.Minute)
		notifications(0)
	}
	if got := h.events(); len(got) != 0 {
		t.Fatalf("events while down: %v", got)
	}
	down.Store(false)
	s.Evaluate(ctx)
	notifications(1)
	s.Evaluate(ctx)
	if got := h.events(); len(got) != 1 || got[0] != "firing" {
		t.Fatalf("after recovery: %v", got)
	}

	down.Store(true)
	now = time.Date(2026, 10, 23, 23, 30, 0, 0, time.UTC)
	mu.Lock()
	names = []string{"web", "night"}
	mu.Unlock()
	s.Evaluate(ctx)
	now = time.Date(2026, 10, 24, 8, 0, 30, 0, time.UTC)
	for range 3 {
		s.Evaluate(ctx)
		now = now.Add(time.Minute)
	}
	if got := h.events(); len(got) != 1 {
		t.Fatalf("events while down: %v", got)
	}
	down.Store(false)
	s.Evaluate(ctx)
	s.Evaluate(ctx)
	got := h.events()
	got = slices.DeleteFunc(got, func(e string) bool { return e != "digest" })
	if len(got) != 1 {
		t.Fatalf("digest was not delivered once: %v", h.events())
	}
}

func TestIncidentLifecycle(t *testing.T) {
	h := &hook{}
	srv := httptest.NewServer(h)
	defer srv.Close()
	var mu sync.Mutex
	dies := 5
	s := newTestService(t, Deps{Containers: func(context.Context) ([]ContainerTarget, error) {
		mu.Lock()
		defer mu.Unlock()
		return []ContainerTarget{{ID: "c1", Name: "n8n", State: "restarting", RecentDies: dies}}, nil
	}})
	ctx := t.Context()
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	ch, err := s.CreateChannel(ctx, AlertChannelInput{Name: "hook", Service: "generic", Fields: map[string]string{"url": srv.URL, "token": "sign"}})
	if err != nil {
		t.Fatal(err)
	}
	rule, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindRestarts, Severity: SeverityCrit, Params: AlertRuleParams{Threshold: 3}, Channels: []string{ch.ID}})
	if err != nil {
		t.Fatal(err)
	}
	s.Evaluate(ctx)
	firing, _, _ := s.Incidents(ctx, 10)
	if len(firing) != 1 || firing[0].Title != "Container n8n is in a restart loop" || firing[0].Link != "/containers?c=c1" || firing[0].Notifications != 1 {
		t.Fatalf("firing %+v", firing)
	}
	if got := h.events(); len(got) != 1 || got[0] != "firing" || h.hdr[0].Get("Authorization") != "Bearer sign" {
		t.Fatalf("events %v", got)
	}
	s.Evaluate(ctx)
	if got := h.events(); len(got) != 1 {
		t.Fatalf("duplicate notification %v", got)
	}
	now = now.Add(61 * time.Minute)
	s.Evaluate(ctx)
	if got := h.events(); len(got) != 2 || got[1] != "repeat" {
		t.Fatalf("repeat %v", got)
	}
	if _, err := s.Ack(ctx, firing[0].ID, "admin"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(61 * time.Minute)
	s.Evaluate(ctx)
	if got := h.events(); len(got) != 2 {
		t.Fatalf("repeat after ack %v", got)
	}
	mu.Lock()
	dies = 0
	mu.Unlock()
	s.Evaluate(ctx)
	firing, resolved, _ := s.Incidents(ctx, 10)
	if len(firing) != 0 || len(resolved) != 1 || resolved[0].RuleKind != KindRestarts {
		t.Fatalf("firing %+v resolved %+v", firing, resolved)
	}
	if got := h.events(); len(got) != 3 || got[2] != "resolved" || !strings.HasPrefix(h.msgs[2].Title, "Resolved: ") {
		t.Fatalf("resolved %v", got)
	}
	if _, err := s.Ack(ctx, resolved[0].ID, "admin"); !errors.Is(err, ErrResolved) {
		t.Fatalf("ack resolved: %v", err)
	}
	mu.Lock()
	dies = 4
	mu.Unlock()
	if _, err := s.SetRuleEnabled(ctx, rule.ID, false); err != nil {
		t.Fatal(err)
	}
	s.Evaluate(ctx)
	if firing, _, _ := s.Incidents(ctx, 10); len(firing) != 0 {
		t.Fatal("disabled rule opened an incident")
	}
}

func TestQuietDigestAndMute(t *testing.T) {
	h := &hook{}
	srv := httptest.NewServer(h)
	defer srv.Close()
	var mu sync.Mutex
	failing := []string{"nightly"}
	s := newTestService(t, Deps{Cron: nil})
	s.deps.Containers = func(context.Context) ([]ContainerTarget, error) {
		mu.Lock()
		defer mu.Unlock()
		out := []ContainerTarget{}
		for _, n := range failing {
			out = append(out, ContainerTarget{ID: n, Name: n, State: "exited", OOMKilled: true, ExitCode: 137})
		}
		return out, nil
	}
	ctx := t.Context()
	now := time.Date(2026, 10, 23, 23, 30, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if _, err := s.SetSettings(ctx, AlertSettings{Repeat: 60, Resolved: true, Quiet: AlertQuietHours{Enabled: true, From: "23:00", To: "08:00"}, Language: "ru"}); err != nil {
		t.Fatal(err)
	}
	ch, _ := s.CreateChannel(ctx, hookInput(srv.URL))
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindOOM, Severity: SeverityWarning, Channels: []string{ch.ID}}); err != nil {
		t.Fatal(err)
	}
	s.Evaluate(ctx)
	firing, _, _ := s.Incidents(ctx, 10)
	if len(firing) != 1 || !firing[0].Pending || firing[0].Title != "Контейнер nightly убит: нехватка памяти" || len(h.events()) != 0 {
		t.Fatalf("quiet: %+v %v", firing, h.events())
	}
	mu.Lock()
	failing = []string{"nightly", "worker"}
	mu.Unlock()
	now = time.Date(2026, 10, 24, 1, 0, 0, 0, time.UTC)
	s.Evaluate(ctx)
	now = time.Date(2026, 10, 24, 8, 0, 30, 0, time.UTC)
	s.Evaluate(ctx)
	h.mu.Lock()
	raw := strings.Join(h.raw, "\n")
	n := len(h.raw)
	h.mu.Unlock()
	if n != 1 || !strings.Contains(raw, "2 алертов за тихие часы") || !strings.Contains(raw, "worker") {
		t.Fatalf("digest %d %s", n, raw)
	}
	firing, _, _ = s.Incidents(ctx, 10)
	for _, f := range firing {
		if f.Pending || f.Notifications != 1 {
			t.Fatalf("after digest %+v", f)
		}
	}
	if _, err := s.Mute(ctx, firing[0].ID, 120); err != nil {
		t.Fatal(err)
	}
	now = now.Add(61 * time.Minute)
	s.Evaluate(ctx)
	h.mu.Lock()
	n = len(h.raw)
	h.mu.Unlock()
	if n != 2 {
		t.Fatalf("muted incident repeated: %d messages", n)
	}
}

func TestLogin(t *testing.T) {
	h := &hook{}
	srv := httptest.NewServer(h)
	defer srv.Close()
	s := newTestService(t, Deps{})
	ctx := t.Context()
	ch, _ := s.CreateChannel(ctx, hookInput(srv.URL))
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindLogin, Severity: SeverityInfo, Channels: []string{ch.ID}}); err != nil {
		t.Fatal(err)
	}
	s.Login(ctx, "203.0.113.7", "curl/8", false)
	s.Login(ctx, "203.0.113.7", "curl/8", true)
	_, resolved, _ := s.Incidents(ctx, 10)
	if len(resolved) != 1 || resolved[0].Title != "Sign-in from a new IP 203.0.113.7" || len(h.events()) != 1 {
		t.Fatalf("login %+v %v", resolved, h.events())
	}
}

func TestHeldSurvivesRestart(t *testing.T) {
	state := "running"
	deps := Deps{Containers: func(context.Context) ([]ContainerTarget, error) {
		return []ContainerTarget{{ID: "c1", Name: "kuma", State: state, Health: "unhealthy", FailingStreak: 3}}, nil
	}}
	s := newTestService(t, deps)
	ctx := t.Context()
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindUnhealthy, Severity: SeverityWarning, Params: AlertRuleParams{Window: 90}}); err != nil {
		t.Fatal(err)
	}
	s.Evaluate(ctx)
	now = now.Add(2 * time.Minute)
	s.Evaluate(ctx)
	firing, _, _ := s.Incidents(ctx, 10)
	if len(firing) != 1 {
		t.Fatalf("firing %+v", firing)
	}
	s.since = map[string]time.Time{}
	now = now.Add(30 * time.Second)
	s.Evaluate(ctx)
	after, resolved, _ := s.Incidents(ctx, 10)
	if len(after) != 1 || after[0].ID != firing[0].ID || len(resolved) != 0 {
		t.Fatalf("after restart firing %+v resolved %+v", after, resolved)
	}
	state = "exited"
	now = now.Add(30 * time.Second)
	s.Evaluate(ctx)
	if left, _, _ := s.Incidents(ctx, 10); len(left) != 0 {
		t.Fatalf("a stopped container stays unhealthy: %+v", left)
	}
}

func TestPanelURL(t *testing.T) {
	for _, bad := range []string{"ftp://x", "panel.example.com", "https://x/?a=1", "https://u:p@x"} {
		s := AlertSettings{PanelURL: bad}
		if err := s.normalize(); fieldOf(err) != "panel_url" {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	s := AlertSettings{}
	if err := s.normalize(); err != nil || s.link("/alerts") != "/alerts" {
		t.Fatalf("empty %v", err)
	}
}

func TestHuman(t *testing.T) {
	cases := []struct {
		lang string
		d    time.Duration
		want string
	}{
		{"en", 45 * time.Second, "45s"},
		{"en", 8 * time.Minute, "8m"},
		{"en", 125 * time.Minute, "2h 5m"},
		{"ru", 8 * time.Minute, "8 мин"},
		{"ru", 2 * time.Hour, "2 ч"},
	}
	for _, c := range cases {
		if got := human(c.lang, c.d); got != c.want {
			t.Fatalf("%s %v: %q", c.lang, c.d, got)
		}
	}
}

func TestSeedUpgrade(t *testing.T) {
	s := newTestService(t, Deps{})
	ctx := t.Context()
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindCron, Severity: SeverityWarning}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindOSUpdates, Severity: SeverityCrit}); err != nil {
		t.Fatal(err)
	}
	if err := s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: seededKey, Value: "1", UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := s.seed(ctx); err != nil {
		t.Fatal(err)
	}
	rules, _ := s.Rules(ctx)
	kinds := map[string]int{}
	for _, r := range rules {
		kinds[r.Kind]++
	}
	if len(rules) != 36 || kinds[KindDevSettings] != 1 || kinds[KindTokenNewIP] != 1 || kinds[KindCtlOutdated] != 1 || kinds[KindEdgeDenied] != 1 || kinds[KindSSHLogin] != 1 || kinds[KindAccount] != 1 || kinds[KindTimeSync] != 1 || kinds[KindHostUnits] != 1 || kinds[KindNodeOffline] != 1 || kinds[KindCtrUpdates] != 1 || kinds[KindPasskeyOff] != 1 || kinds[KindConsole] != 1 || kinds[KindPanelCrash] != 1 || kinds[KindRuntime] != 1 || kinds[KindMetric] != 1 || kinds[KindPgPool] != 1 || kinds[KindPgReplLag] != 1 || kinds[KindReboot] != 1 || kinds[KindDeploy] != 1 || kinds[KindLibrary] != 1 || kinds[KindEgressNew] != 1 || kinds[KindDNSEntropy] != 1 || kinds[KindUpstream] != 1 || kinds[KindDrift] != 1 || kinds[KindVuln] != 1 || kinds[KindVulnAction] != 1 || kinds[KindSiteP95] != 1 || kinds[KindNewCountry] != 1 || kinds[KindMCPApproval] != 1 || kinds[KindProcess] != 1 || kinds[KindMeshPeer] != 1 || kinds[KindOSUpdates] != 1 {
		t.Fatalf("rules %v", kinds)
	}
}

func TestNewKinds(t *testing.T) {
	failed, online := true, false
	upd := OSUpdatesTarget{Checked: true, Total: 7, Security: 2, Reboot: true}
	s := newTestService(t, Deps{
		Processes: func(context.Context) ([]ProcessTarget, error) {
			return []ProcessTarget{{ID: "p1", Name: "worker", Failed: failed, Detail: "exit 1"}, {ID: "p2", Name: "ok"}}, nil
		},
		MeshPeers: func(context.Context) ([]MeshPeerTarget, error) {
			return []MeshPeerTarget{{Name: "db", Addrs: []string{"100.64.0.5"}, Online: online, Used: true}, {Name: "phone", Addrs: []string{"100.64.0.9"}}}, nil
		},
		OSUpdates: func(context.Context) (OSUpdatesTarget, error) { return upd, nil },
	})
	ctx := t.Context()
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	for _, in := range []AlertRuleInput{
		{Kind: KindProcess, Severity: SeverityWarning, Params: AlertRuleParams{Window: 60}},
		{Kind: KindMeshPeer, Severity: SeverityWarning, Params: AlertRuleParams{Window: 300}},
		{Kind: KindOSUpdates, Severity: SeverityInfo},
	} {
		if _, err := s.CreateRule(ctx, in); err != nil {
			t.Fatal(in.Kind, err)
		}
	}
	titles := func() []string {
		firing, _, _ := s.Incidents(ctx, 20)
		out := []string{}
		for _, f := range firing {
			out = append(out, f.Title)
		}
		slices.Sort(out)
		return out
	}
	s.Evaluate(ctx)
	if got := titles(); !slices.Equal(got, []string{"2 security updates pending (7 in total)", "A reboot is required"}) {
		t.Fatalf("first %v", got)
	}
	now = now.Add(5 * time.Minute)
	s.Evaluate(ctx)
	if got := titles(); !slices.Equal(got, []string{"2 security updates pending (7 in total)", "A reboot is required", "Private network peer db is offline", "Process worker failed"}) {
		t.Fatalf("held %v", got)
	}
	failed, online, upd = false, true, OSUpdatesTarget{Checked: true, Total: 7}
	now = now.Add(meshReuse)
	s.Evaluate(ctx)
	if got := titles(); len(got) != 0 {
		t.Fatalf("resolved %v", got)
	}
	upd = OSUpdatesTarget{Checked: true, Reboot: true}
	s.Evaluate(ctx)
	if got := titles(); !slices.Equal(got, []string{"A reboot is required"}) {
		t.Fatalf("reboot only %v", got)
	}
	upd = OSUpdatesTarget{Checked: true}
	s.Evaluate(ctx)
	if got := titles(); len(got) != 0 {
		t.Fatalf("rebooted %v", got)
	}
}

func TestVulnKinds(t *testing.T) {
	now := time.Date(2026, 10, 23, 3, 0, 0, 0, time.UTC)
	due := now.Add(15 * time.Minute)
	list := []VulnResponseTarget{
		{ID: "r1", Kind: "quarantine", State: "pending", Subject: "shop", Vulns: []string{"CVE-1"}, DueAt: &due},
		{ID: "r2", Kind: "notify", State: "open", Subject: "n8n", Vulns: []string{"CVE-1", "CVE-2", "CVE-3", "CVE-4", "CVE-5", "CVE-6"}},
	}
	s := newTestService(t, Deps{Vulns: func(context.Context) ([]VulnResponseTarget, error) { return list, nil }})
	s.now = func() time.Time { return now }
	ctx := t.Context()
	for _, in := range []AlertRuleInput{{Kind: KindVuln, Severity: SeverityWarning}, {Kind: KindVulnAction, Severity: SeverityCrit}} {
		if _, err := s.CreateRule(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	titles := func() []string {
		firing, _, _ := s.Incidents(ctx, 20)
		out := []string{}
		for _, f := range firing {
			out = append(out, f.Title+" / "+f.Detail)
		}
		slices.Sort(out)
		return out
	}
	s.Evaluate(ctx)
	want := []string{"Site shop will be quarantined at 03:15 / CVE-1", "n8n: 6 vulnerabilities match a response policy / CVE-1, CVE-2, CVE-3, CVE-4, CVE-5 and 1 more"}
	if got := titles(); !slices.Equal(got, want) {
		t.Fatalf("first %v", got)
	}
	list[0].State, list[0].DueAt = "active", nil
	now = now.Add(15 * time.Minute)
	s.Evaluate(ctx)
	if got := titles(); len(got) != 2 || got[0] != "Site shop is quarantined / CVE-1" {
		t.Fatalf("active %v", got)
	}
}

func TestNotificationsRead(t *testing.T) {
	s := newTestService(t, Deps{})
	ctx := t.Context()
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindLogin, Severity: SeverityInfo}); err != nil {
		t.Fatal(err)
	}
	s.Login(ctx, "203.0.113.5", "curl", true)
	s.Login(ctx, "203.0.113.6", "curl", true)
	n, err := s.Notifications(ctx, "admin")
	if err != nil || len(n.Items) != 2 || n.Unread != 2 {
		t.Fatalf("notifications %+v %v", n, err)
	}
	if err := s.MarkRead(ctx, "admin", []string{n.Items[0].ID, "missing"}, false); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Notifications(ctx, "admin"); n.Unread != 1 || !n.Items[0].Read {
		t.Fatalf("one read %+v", n)
	}
	if n, _ := s.Notifications(ctx, "other"); n.Unread != 2 {
		t.Fatalf("other user %+v", n)
	}
	if err := s.MarkRead(ctx, "admin", nil, true); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Notifications(ctx, "admin"); n.Unread != 0 {
		t.Fatalf("all read %+v", n)
	}
}

func TestDriftMessages(t *testing.T) {
	for _, code := range []string{"firewall_removed", "firewall_changed", "forward_removed", "only_shrunk", "firewall_ssh", "firewall_other", "bans_full", "cert_missing", "cert_lost", "backup_repo", "app_stopped", "app_missing", "pg_missing", "pg_stopped", "pg_crashing", "pg_auth", "pg_standby_down", "pg_standby_failed", "pg_fenced", "pg_fenced_running", "pg_replica_down", "pg_slot_lost", "pitr_failing", "rootless_linger", "terminal_user_missing", "terminal_user_replaced", "terminal_user_shell", "terminal_user_sudo", "terminal_user_sudo_added", "net_docker", "net_docker_restarted", "guard_agent_down", "dns_host", "dns_host_override"} {
		for _, lang := range []string{"en", "ru"} {
			if catalog[lang]["drift."+code] == "" {
				t.Errorf("%s: no text for drift.%s", lang, code)
			}
		}
	}
}

func TestWebhookURLStaysHome(t *testing.T) {
	s := newTestService(t, Deps{})
	ctx := t.Context()
	hook, err := s.CreateChannel(ctx, hookInput("https://hooks.example.com/api/1/TOKEN?wait=true"))
	view, _ := json.Marshal(hook)
	if err != nil || strings.Contains(string(view), "TOKEN") || !slices.Contains(hook.SecretFields, "url") {
		t.Fatalf("webhook view %s %v", view, err)
	}
	if _, err = s.UpdateChannel(ctx, hook.ID, AlertChannelInput{Name: "hook2"}); err != nil {
		t.Fatal(err)
	}
	row, _ := s.channelRow(ctx, hook.ID)
	tgt, _ := s.target(row)
	if _, vals, _ := readURL(tgt.secret.URL); vals["url"] != "https://hooks.example.com/api/1/TOKEN?wait=true" {
		t.Fatalf("stored url %q", tgt.secret.URL)
	}
}

func TestUpstreamHealth(t *testing.T) {
	healthy := false
	s := newTestService(t, Deps{Upstreams: func(context.Context) ([]UpstreamTarget, error) {
		return []UpstreamTarget{{SiteID: "s1", Site: "shop", Upstream: "app", Server: "10.0.0.2:80", Healthy: healthy}, {SiteID: "s1", Site: "shop", Upstream: "app", Server: "10.0.0.3:80", Healthy: true}}, nil
	}})
	ctx := t.Context()
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindUpstream, Severity: SeverityWarning, Params: AlertRuleParams{Window: 60}}); err != nil {
		t.Fatal(err)
	}
	firing := func() []AlertIncident {
		f, _, _ := s.Incidents(ctx, 20)
		return f
	}
	s.Evaluate(ctx)
	if got := firing(); len(got) != 0 {
		t.Fatalf("fired before the window: %+v", got)
	}
	now = now.Add(2 * time.Minute)
	s.Evaluate(ctx)
	got := firing()
	if len(got) != 1 || got[0].Title != "Server 10.0.0.2:80 of site shop fails health checks" || got[0].Detail != "upstream app, for 2m" || got[0].Link != "/sites/s1" {
		t.Fatalf("held %+v", got)
	}
	healthy = true
	now = now.Add(time.Minute)
	s.Evaluate(ctx)
	if got := firing(); len(got) != 0 {
		t.Fatalf("not resolved %+v", got)
	}
}

func TestLibraryUpdatesSequence(t *testing.T) {
	now := time.Date(2026, 11, 2, 3, 0, 0, 0, time.UTC)
	var list []LibraryUpdate
	var failure error
	s := newTestService(t, Deps{LibraryUpdates: func(context.Context) ([]LibraryUpdate, error) { return list, failure }})
	s.now = func() time.Time { return now }
	ctx := t.Context()
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindLibrary, Severity: SeverityInfo}); err != nil {
		t.Fatal(err)
	}
	titles := func() []string {
		firing, _, _ := s.Incidents(ctx, 20)
		out := []string{}
		for _, f := range firing {
			out = append(out, f.Title)
		}
		slices.Sort(out)
		return out
	}
	s.Evaluate(ctx)
	if got := titles(); len(got) != 0 {
		t.Fatalf("up to date: %v", got)
	}
	list = []LibraryUpdate{{Name: "notes", Version: "1.0", Latest: "1.1"}}
	s.Evaluate(ctx)
	if got := titles(); !slices.Equal(got, []string{"notes: version 1.1 is available (installed 1.0)"}) {
		t.Fatalf("new version: %v", got)
	}
	failure = errors.New("catalog read failed")
	now = now.Add(time.Minute)
	s.Evaluate(ctx)
	if got := titles(); len(got) != 1 {
		t.Fatalf("a failed read must not close the incident: %v", got)
	}
	failure = nil
	list = []LibraryUpdate{{Name: "notes", Version: "1.0", Latest: "1.2"}}
	now = now.Add(time.Minute)
	s.Evaluate(ctx)
	if got := titles(); !slices.Equal(got, []string{"notes: version 1.2 is available (installed 1.0)"}) {
		t.Fatalf("newer version: %v", got)
	}
	list = nil
	now = now.Add(time.Minute)
	s.Evaluate(ctx)
	if got := titles(); len(got) != 0 {
		t.Fatalf("updated: %v", got)
	}
}

func TestContainerUpdatesSequence(t *testing.T) {
	now := time.Date(2026, 11, 22, 3, 0, 0, 0, time.UTC)
	var list []ContainerUpdate
	var failure error
	s := newTestService(t, Deps{ContainerUpdates: func(context.Context) ([]ContainerUpdate, error) { return list, failure }})
	s.now = func() time.Time { return now }
	ctx := t.Context()
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindCtrUpdates, Severity: SeverityInfo}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindCtrUpdates, Severity: SeverityWarning, Params: AlertRuleParams{Target: "db"}}); err != nil {
		t.Fatal(err)
	}
	titles := func() []string {
		firing, _, _ := s.Incidents(ctx, 20)
		out := []string{}
		for _, f := range firing {
			out = append(out, f.Severity+" "+f.Title)
		}
		slices.Sort(out)
		return out
	}
	step := func(name string, want ...string) {
		t.Helper()
		now = now.Add(time.Minute)
		s.Evaluate(ctx)
		if want == nil {
			want = []string{}
		}
		if got := titles(); !slices.Equal(got, want) {
			t.Fatalf("%s: %v, want %v", name, got, want)
		}
	}
	step("nothing to update")
	list = []ContainerUpdate{{Name: "web", Runtime: "docker", Target: "1.0.1"}}
	step("tag offered", "info web: update to 1.0.1 is available")
	failure = errors.New("docker is down")
	step("a failed read keeps the incident", "info web: update to 1.0.1 is available")
	failure = nil
	list = []ContainerUpdate{{Name: "web", Runtime: "docker", Repo: "docker.io/org/web", Target: "1.0.1", Failed: true, Reason: "unhealthy"}, {Name: "web", Runtime: "docker", Target: "1.1.0"}}
	step("failed and the next offered", "info web: update to 1.0.1 failed and was rolled back", "info web: update to 1.1.0 is available")
	list = []ContainerUpdate{{Name: "db", Runtime: "docker", Target: "17.2"}}
	step("target rule", "info db: update to 17.2 is available", "warning db: update to 17.2 is available")
	list = []ContainerUpdate{{Name: "db", Runtime: "docker", Repo: "docker.io/library/postgres", Target: "17.3", Failed: true, Reason: "unhealthy"}, {Name: "db-replica", Runtime: "docker", Repo: "docker.io/library/postgres", Target: "17.3", Failed: true, Reason: "unhealthy"}}
	step("failures per container", "info db-replica: update to 17.3 failed and was rolled back", "info db: update to 17.3 failed and was rolled back", "warning db: update to 17.3 failed and was rolled back")
	list = nil
	step("updated")
}

func TestDeployFailuresSequence(t *testing.T) {
	now := time.Date(2026, 11, 3, 3, 0, 0, 0, time.UTC)
	var list []DeployFailure
	var failure error
	s := newTestService(t, Deps{Deploys: func(context.Context) ([]DeployFailure, error) { return list, failure }})
	s.now = func() time.Time { return now }
	ctx := t.Context()
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindDeploy, Severity: SeverityWarning}); err != nil {
		t.Fatal(err)
	}
	firing := func() []AlertIncident {
		f, _, _ := s.Incidents(ctx, 20)
		return f
	}
	step := func(name string, want ...string) {
		t.Helper()
		now = now.Add(time.Minute)
		s.Evaluate(ctx)
		got := []string{}
		for _, f := range firing() {
			got = append(got, f.Title)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("%s: %v, want %v", name, got, want)
		}
	}
	step("nothing failed")
	list = []DeployFailure{{AppID: "a1", Name: "shop", Seq: 3, Error: strings.Repeat("x", 400)}}
	step("failed deploy", "Deploy of shop failed (release #3)")
	if f := firing(); len([]rune(f[0].Detail)) > deployErrorMax+1 || f[0].Link != "/deploy/a1" {
		t.Fatalf("detail %d runes, link %q", len([]rune(f[0].Detail)), f[0].Link)
	}
	failure = errors.New("db locked")
	step("a failed read keeps the incident", "Deploy of shop failed (release #3)")
	failure = nil
	list = []DeployFailure{{AppID: "a1", Name: "shop", Seq: 4, Error: "health"}}
	step("a new failed release replaces the old one", "Deploy of shop failed (release #4)")
	list = nil
	step("success resolves")
}

func TestSeedUpgradeFromEveryVersion(t *testing.T) {
	for v := 1; v < 10; v++ {
		s := newTestService(t, Deps{})
		ctx := t.Context()
		if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindCron, Severity: SeverityWarning}); err != nil {
			t.Fatal(err)
		}
		if err := s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: seededKey, Value: strconv.Itoa(v), UpdatedAt: store.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := s.seed(ctx); err != nil {
			t.Fatal(err)
		}
		rules, _ := s.Rules(ctx)
		kinds := map[string]int{}
		for _, r := range rules {
			kinds[r.Kind]++
		}
		if kinds[KindDeploy] != 1 {
			t.Fatalf("from version %d: deploy rule not added: %v", v, kinds)
		}
		if v >= 9 && kinds[KindLibrary] != 0 {
			t.Fatalf("from version %d: rule of an older version added again: %v", v, kinds)
		}
		if got, _ := s.deps.Store.Q.GetSetting(ctx, seededKey); got != seedVersion {
			t.Fatalf("seed version %q", got)
		}
	}
}

func TestPgPoolWaitSequence(t *testing.T) {
	wait := 0.0
	var failure error
	unknown, gone, calls := false, false, 0
	s := newTestService(t, Deps{PgPools: func(context.Context) ([]PgPoolTarget, error) {
		calls++
		other := PgPoolTarget{InstanceID: "i2", Instance: "other", Database: "blog", User: "blog", Waiting: 1, MaxWait: 60}
		switch {
		case unknown:
			return []PgPoolTarget{{InstanceID: "i1", Instance: "main", Unknown: true}, other}, failure
		case gone:
			return []PgPoolTarget{other}, failure
		}
		return []PgPoolTarget{{InstanceID: "i1", Instance: "main", Database: "shop", User: "shop", Waiting: 7, MaxWait: wait}, other}, failure
	}})
	ctx := t.Context()
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindPgPool, Severity: SeverityWarning, Params: AlertRuleParams{Threshold: 0, Window: 120}}); err == nil {
		t.Fatal("a zero threshold was accepted")
	}
	rule, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindPgPool, Severity: SeverityWarning, Params: AlertRuleParams{Threshold: 5.7, Window: 120, Target: "main", Metric: "cpu"}})
	if err != nil {
		t.Fatal(err)
	}
	if rule.Params.Threshold != 5 || rule.Params.Metric != "" || rule.Expression != "pg.pool.max_wait{main} > 5s for 2m" {
		t.Fatalf("normalized rule %+v %q", rule.Params, rule.Expression)
	}
	firing := func() []AlertIncident {
		f, _, _ := s.Incidents(ctx, 20)
		return f
	}
	step := func(name string, d time.Duration, w float64, want int) []AlertIncident {
		t.Helper()
		now, wait = now.Add(d), w
		s.Evaluate(ctx)
		got := firing()
		if len(got) != want {
			t.Fatalf("%s: firing %+v", name, got)
		}
		return got
	}
	step("short waits", 0, 2, 0)
	step("long wait starts", time.Minute, 9, 0)
	step("inside the window", time.Minute, 9, 0)
	got := step("held past the window", 90*time.Second, 9, 1)
	if got[0].Key != "main/shop/shop" || got[0].Title != "PostgreSQL main: clients of database shop wait for a connection" || got[0].Link != "/database/i1#pooler" || !strings.Contains(got[0].Detail, "7 waiting as shop, the oldest for 9 s") {
		t.Fatalf("incident %+v", got[0])
	}
	failure = errors.New("pooler down")
	now = now.Add(time.Minute)
	s.Evaluate(ctx)
	if got := firing(); len(got) != 1 {
		t.Fatalf("a read error must keep the incident: %+v", got)
	}
	failure = nil
	unknown = true
	now = now.Add(time.Minute)
	s.Evaluate(ctx)
	if got := firing(); len(got) != 1 || got[0].Key != "main/shop/shop" {
		t.Fatalf("an unreadable pooler must keep its incident: %+v", got)
	}
	unknown = false
	step("waits are short again", time.Minute, 1, 0)
	step("a new long wait restarts the window", time.Minute, 9, 0)
	gone = true
	step("the pool goes away while waiting", time.Minute, 9, 0)
	gone = false
	step("it comes back with a long wait, the window starts again", time.Minute, 9, 0)
	step("inside the new window", time.Minute, 9, 0)
	step("past the new window", time.Minute, 9, 1)
	calls = 0
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindPgPool, Severity: SeverityCrit, Params: AlertRuleParams{Threshold: 30, Window: 0}}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	s.Evaluate(ctx)
	if calls != 1 {
		t.Fatalf("two rules read the pools %d times in one pass", calls)
	}
}

func TestSeedAddsConntrackRuleOnce(t *testing.T) {
	s := newTestService(t, Deps{})
	ctx := t.Context()
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindMetric, Params: AlertRuleParams{Metric: "cpu", Op: ">", Threshold: 95, Window: 60}, Severity: SeverityWarning}); err != nil {
		t.Fatal(err)
	}
	conntrack := func() int {
		rules, _ := s.Rules(ctx)
		n := 0
		for _, r := range rules {
			if r.Kind == KindMetric && r.Params.Metric == "conntrack" {
				n++
				if r.Params.Threshold != 80 || r.Params.Op != ">" {
					t.Fatalf("conntrack rule %+v", r.Params)
				}
			}
		}
		return n
	}
	for i, v := range []string{"13", "13", seedVersion} {
		if err := s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: seededKey, Value: v, UpdatedAt: store.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := s.seed(ctx); err != nil {
			t.Fatal(err)
		}
		if n := conntrack(); n != 1 {
			t.Fatalf("step %d from version %s: %d conntrack rules", i, v, n)
		}
	}
	rules, _ := s.Rules(ctx)
	for _, r := range rules {
		if r.Kind == KindMetric && r.Params.Metric == "conntrack" {
			if _, err := s.DeleteRule(ctx, r.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.seed(ctx); err != nil {
		t.Fatal(err)
	}
	if n := conntrack(); n != 0 {
		t.Fatal("a deleted default rule came back")
	}
	if n := len(rules); n != 17 || !slices.ContainsFunc(rules, func(r AlertRule) bool { return r.Kind == KindDevSettings }) || !slices.ContainsFunc(rules, func(r AlertRule) bool { return r.Kind == KindTokenNewIP }) || !slices.ContainsFunc(rules, func(r AlertRule) bool { return r.Kind == KindCtlOutdated }) || !slices.ContainsFunc(rules, func(r AlertRule) bool { return r.Kind == KindEdgeDenied }) || !slices.ContainsFunc(rules, func(r AlertRule) bool { return r.Kind == KindNodeOffline }) || !slices.ContainsFunc(rules, func(r AlertRule) bool { return r.Kind == KindCtrUpdates }) || !slices.ContainsFunc(rules, func(r AlertRule) bool { return r.Kind == KindPasskeyOff }) || !slices.ContainsFunc(rules, func(r AlertRule) bool { return r.Kind == KindPgReplLag }) || !slices.ContainsFunc(rules, func(r AlertRule) bool { return r.Kind == KindRuntime }) || !slices.ContainsFunc(rules, func(r AlertRule) bool { return r.Kind == KindPanelCrash }) || !slices.ContainsFunc(rules, func(r AlertRule) bool { return r.Kind == KindConsole }) {
		t.Fatalf("upgrade from 13 left %d rules, want cpu, conntrack, pg_repl_lag, runtime, panel_crash, console_reset, passkey_fallback, container_updates, node_offline, time_sync, host_units, account_change, ssh_login, edge_denied, controller_outdated, token_new_ip and dev_settings only", n)
	}
}

func TestMetricHoldsSequence(t *testing.T) {
	ct := AlertRuleParams{Metric: "conntrack", Op: ">", Threshold: 80, Window: 60}
	cpu := AlertRuleParams{Metric: "cpu", Op: ">", Threshold: 80, Window: 60}
	steps := []struct {
		name          string
		w, recent     metrics.WindowStats
		open          bool
		conntrack, cp bool
	}{
		{"quiet", metrics.WindowStats{Min: 10, Max: 30}, metrics.WindowStats{}, false, false, false},
		{"sawtooth of a full table", metrics.WindowStats{Min: 74, Max: 100}, metrics.WindowStats{}, false, true, false},
		{"one sample above", metrics.WindowStats{Min: 40, Max: 81}, metrics.WindowStats{}, false, true, false},
		{"above all the window", metrics.WindowStats{Min: 85, Max: 95}, metrics.WindowStats{}, false, true, true},
		{"open, falling", metrics.WindowStats{Min: 60, Max: 79}, metrics.WindowStats{Max: 90}, true, false, true},
		{"open, gone", metrics.WindowStats{Min: 10, Max: 20}, metrics.WindowStats{Max: 20}, true, false, false},
	}
	for _, s := range steps {
		if got := metricHolds(ct, s.w, s.recent, s.open); got != s.conntrack {
			t.Fatalf("%s: conntrack holds %v", s.name, got)
		}
		if got := metricHolds(cpu, s.w, s.recent, s.open); got != s.cp {
			t.Fatalf("%s: cpu holds %v", s.name, got)
		}
	}
}

func TestPgReplLagSequence(t *testing.T) {
	lag := 0.0
	var failure error
	unknown, gone, calls := false, false, 0
	s := newTestService(t, Deps{PgReplicas: func(context.Context) ([]PgReplicaTarget, error) {
		calls++
		other := PgReplicaTarget{InstanceID: "i2", Instance: "other", ReplicaID: "r2", Replica: "far", Lag: 500, LagBytes: 1 << 30}
		switch {
		case unknown:
			return []PgReplicaTarget{{InstanceID: "i1", Instance: "main", ReplicaID: "r1", Replica: "second", Unknown: true}, other}, failure
		case gone:
			return []PgReplicaTarget{other}, failure
		}
		return []PgReplicaTarget{{InstanceID: "i1", Instance: "main", ReplicaID: "r1", Replica: "second", Lag: lag, LagBytes: 3 << 20}, other}, failure
	}})
	ctx := t.Context()
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	for _, bad := range []float64{0, 601} {
		if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindPgReplLag, Severity: SeverityWarning, Params: AlertRuleParams{Threshold: bad, Window: 120}}); err == nil {
			t.Fatalf("threshold %v was accepted", bad)
		}
	}
	rule, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindPgReplLag, Severity: SeverityWarning, Params: AlertRuleParams{Threshold: 30.4, Window: 120, Target: "main", Op: ">"}})
	if err != nil {
		t.Fatal(err)
	}
	if rule.Params.Threshold != 30 || rule.Params.Op != "" || rule.Expression != "pg.replica.lag{main} > 30s for 2m" {
		t.Fatalf("normalized rule %+v %q", rule.Params, rule.Expression)
	}
	firing := func() []AlertIncident {
		f, _, _ := s.Incidents(ctx, 20)
		return f
	}
	step := func(name string, d time.Duration, v float64, want int) []AlertIncident {
		t.Helper()
		now, lag = now.Add(d), v
		s.Evaluate(ctx)
		got := firing()
		if len(got) != want {
			t.Fatalf("%s: firing %+v", name, got)
		}
		return got
	}
	step("in sync", 0, 0, 0)
	step("falls behind", time.Minute, 45, 0)
	step("inside the window", time.Minute, 50, 0)
	got := step("held past the window", 90*time.Second, 60, 1)
	if got[0].Key != "main/r1" || got[0].Title != "PostgreSQL main: replica second is behind" || got[0].Link != "/database/i1#replication" || !strings.Contains(got[0].Detail, "60 s behind, 3 MB of WAL not replayed") {
		t.Fatalf("incident %+v", got[0])
	}
	failure = errors.New("primary down")
	now = now.Add(time.Minute)
	s.Evaluate(ctx)
	if got := firing(); len(got) != 1 {
		t.Fatalf("a read error must keep the incident: %+v", got)
	}
	failure = nil
	unknown = true
	now = now.Add(time.Minute)
	s.Evaluate(ctx)
	if got := firing(); len(got) != 1 || got[0].Key != "main/r1" {
		t.Fatalf("a disconnected replica must keep its incident: %+v", got)
	}
	unknown = false
	step("caught up", time.Minute, 2, 0)
	step("behind again restarts the window", time.Minute, 40, 0)
	gone = true
	step("the replica is removed while behind", time.Minute, 40, 0)
	gone = false
	step("added back behind, the window starts again", time.Minute, 40, 0)
	step("inside the new window", time.Minute, 40, 0)
	step("past the new window", time.Minute, 40, 1)
	calls = 0
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindPgReplLag, Severity: SeverityCrit, Params: AlertRuleParams{Threshold: 300, Window: 0}}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	s.Evaluate(ctx)
	if calls != 1 {
		t.Fatalf("two rules read the replicas %d times in one pass", calls)
	}
	if got := firing(); len(got) != 2 {
		t.Fatalf("the unfiltered rule must fire for the far replica only: %+v", got)
	}
}

func TestRuntimeRuleSeverityIsAThreshold(t *testing.T) {
	found := []RuntimeTarget{
		{Rule: "web_shell", Severity: SeverityCrit, Workload: "container:wp", Target: "php-fpm → sh"},
		{Rule: "code_write", Severity: SeverityWarning, Workload: "container:wp", Target: "/var/www/x.php"},
		{Rule: "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b", Name: "Info rule", Severity: SeverityInfo, Workload: "host", Target: "/etc/hosts"},
	}
	s := newTestService(t, Deps{Runtime: func() []RuntimeTarget { return found }})
	ctx := t.Context()
	rule, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindRuntime, Severity: SeverityCrit})
	if err != nil {
		t.Fatal(err)
	}
	keys := func() []string {
		t.Helper()
		firing, _, err := s.Incidents(ctx, 10)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, f := range firing {
			out = append(out, f.Key)
		}
		slices.Sort(out)
		return out
	}
	s.Evaluate(ctx)
	if got := keys(); !slices.Equal(got, []string{"web_shell|container:wp|php-fpm → sh"}) {
		t.Fatalf("critical rule: %v", got)
	}
	if _, err := s.UpdateRule(ctx, rule.ID, AlertRuleInput{Kind: KindRuntime, Severity: SeverityWarning}); err != nil {
		t.Fatal(err)
	}
	s.Evaluate(ctx)
	if got := keys(); !slices.Equal(got, []string{"code_write|container:wp|/var/www/x.php", "web_shell|container:wp|php-fpm → sh"}) {
		t.Fatalf("warning rule: %v", got)
	}
	firing, _, _ := s.Incidents(ctx, 10)
	for _, f := range firing {
		if strings.Contains(f.Title, "Info rule") {
			t.Fatal("a warning rule must skip info findings")
		}
	}
	if _, err := s.UpdateRule(ctx, rule.ID, AlertRuleInput{Kind: KindRuntime, Severity: SeverityInfo}); err != nil {
		t.Fatal(err)
	}
	s.Evaluate(ctx)
	firing, _, _ = s.Incidents(ctx, 10)
	if !slices.ContainsFunc(firing, func(f AlertIncident) bool { return f.Title == "Info rule: host, /etc/hosts" }) {
		t.Fatalf("custom rule title: %+v", firing)
	}
	if _, err := s.UpdateRule(ctx, rule.ID, AlertRuleInput{Kind: KindRuntime, Severity: SeverityWarning}); err != nil {
		t.Fatal(err)
	}
	found = found[1:2]
	s.Evaluate(ctx)
	if got := keys(); !slices.Equal(got, []string{"code_write|container:wp|/var/www/x.php"}) {
		t.Fatalf("after the shell finding aged out: %v", got)
	}
}

func TestSeedAddsEdgeDeniedOnce(t *testing.T) {
	s := newTestService(t, Deps{})
	ctx := t.Context()
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindCron, Severity: SeverityWarning}); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		rules, _ := s.Rules(ctx)
		n := 0
		for _, r := range rules {
			if r.Kind == KindEdgeDenied {
				n++
			}
		}
		return n
	}
	for i, v := range []string{"24", "24", seedVersion} {
		if err := s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: seededKey, Value: v, UpdatedAt: store.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := s.seed(ctx); err != nil {
			t.Fatal(err)
		}
		if n := count(); n != 1 {
			t.Fatalf("step %d from version %s: %d edge_denied rules", i, v, n)
		}
	}
}

func TestEdgeDeniedAlertSequence(t *testing.T) {
	exec := EdgeDenialTarget{Class: "exec", Site: "", Path: "/tmp/x", Command: "nginx"}
	hidden := EdgeDenialTarget{Class: "hidden", Site: "blog", Path: "/srv/sites/blog/public/.env", Command: "nginx"}
	read := EdgeDenialTarget{Class: "read", Site: "blog", Path: "/srv/sites/blog/data/a.txt", Command: "nginx"}
	write := EdgeDenialTarget{Class: "write", Site: "blog", Path: "/srv/sites/blog/public/x.php", Command: "nginx"}
	var found []EdgeDenialTarget
	s := newTestService(t, Deps{EdgeDenials: func() []EdgeDenialTarget { return found }})
	ctx := t.Context()
	keys := func() []string {
		t.Helper()
		firing, _, err := s.Incidents(ctx, 10)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, f := range firing {
			out = append(out, f.Key)
		}
		slices.Sort(out)
		return out
	}
	rule, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindEdgeDenied, Severity: SeverityCrit})
	if err != nil {
		t.Fatal(err)
	}
	set := func(severity, target string) {
		t.Helper()
		if _, err := s.UpdateRule(ctx, rule.ID, AlertRuleInput{Kind: KindEdgeDenied, Severity: severity, Params: AlertRuleParams{Target: target}}); err != nil {
			t.Fatal(err)
		}
	}
	steps := []struct {
		name     string
		found    []EdgeDenialTarget
		severity string
		target   string
		want     []string
	}{
		{"nothing denied", nil, SeverityCrit, "", []string{}},
		{"a read outside the folders stays quiet at critical", []EdgeDenialTarget{read}, SeverityCrit, "", []string{}},
		{"a hidden file fires", []EdgeDenialTarget{read, hidden}, SeverityCrit, "", []string{"hidden|/srv/sites/blog/public/.env"}},
		{"a start fires next to it", []EdgeDenialTarget{read, hidden, exec}, SeverityCrit, "", []string{"exec|/tmp/x", "hidden|/srv/sites/blog/public/.env"}},
		{"a write is critical too", []EdgeDenialTarget{read, hidden, exec, write}, SeverityCrit, "", []string{"exec|/tmp/x", "hidden|/srv/sites/blog/public/.env", "write|/srv/sites/blog/public/x.php"}},
		{"warning adds the read", []EdgeDenialTarget{read, hidden, exec}, SeverityWarning, "", []string{"exec|/tmp/x", "hidden|/srv/sites/blog/public/.env", "read|/srv/sites/blog/data/a.txt"}},
		{"target narrows to the site", []EdgeDenialTarget{read, hidden, exec}, SeverityWarning, "blog", []string{"hidden|/srv/sites/blog/public/.env", "read|/srv/sites/blog/data/a.txt"}},
		{"aged out denials resolve", []EdgeDenialTarget{read}, SeverityWarning, "blog", []string{"read|/srv/sites/blog/data/a.txt"}},
		{"back to critical resolves the read", []EdgeDenialTarget{read}, SeverityCrit, "", []string{}},
	}
	for _, st := range steps {
		found = st.found
		set(st.severity, st.target)
		s.Evaluate(ctx)
		if got := keys(); !slices.Equal(got, st.want) {
			t.Fatalf("%s: %v, want %v", st.name, got, st.want)
		}
	}
	found = []EdgeDenialTarget{hidden}
	s.Evaluate(ctx)
	firing, _, _ := s.Incidents(ctx, 10)
	if len(firing) != 1 || firing[0].Title != "The web server tried to read hidden file /srv/sites/blog/public/.env" || firing[0].Link != "/webserver#files" {
		t.Fatalf("incident: %+v", firing)
	}
}

func TestBackupFailureTitles(t *testing.T) {
	for _, lang := range []string{"en", "ru"} {
		for _, kind := range []string{"backup", "check", "test", "storage_auth", "storage_protection"} {
			if _, ok := catalog[lang]["backup."+kind]; !ok {
				t.Errorf("%s: no title for backup failure %s", lang, kind)
			}
		}
	}
}

func TestSeedAddsEachKindOnceFromEveryVersion(t *testing.T) {
	last, _ := strconv.Atoi(seedVersion)
	for ver := range seedAdded {
		if n, _ := strconv.Atoi(ver); n > last {
			t.Fatalf("seedAdded has version %s above seedVersion %s: panels on %s never get it", ver, seedVersion, seedVersion)
		}
	}
	for v := 1; v <= last; v++ {
		s := newTestService(t, Deps{})
		ctx := t.Context()
		if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindCron, Severity: SeverityWarning}); err != nil {
			t.Fatal(err)
		}
		if err := s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: seededKey, Value: strconv.Itoa(v), UpdatedAt: store.Now()}); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := s.seed(ctx); err != nil {
				t.Fatal(err)
			}
		}
		rules, _ := s.Rules(ctx)
		kinds := map[string]int{}
		for _, r := range rules {
			kinds[seedKey(r.Kind, r.Params.Metric)]++
		}
		for ver, added := range seedAdded {
			n, _ := strconv.Atoi(ver)
			for _, key := range added {
				if want := map[bool]int{true: 1}[n > v]; kinds[key] != want {
					t.Fatalf("from version %d: %s (added in %s) present %d times, want %d", v, key, ver, kinds[key], want)
				}
			}
		}
		if got, _ := s.deps.Store.Q.GetSetting(ctx, seededKey); got != seedVersion {
			t.Fatalf("from version %d: seed version %q", v, got)
		}
	}
}
