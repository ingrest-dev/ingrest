package aievents

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/ai"
	"github.com/ingrest-dev/ingrest/internal/alerts"
	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/metrics"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type plainBox struct{}

func (plainBox) Seal(p []byte, c string) ([]byte, error) { return append([]byte(c+":"), p...), nil }

func (plainBox) Open(p []byte, c string) ([]byte, error) {
	return []byte(strings.TrimPrefix(string(p), c+":")), nil
}

type fakeMetrics struct{}

func (fakeMetrics) Window(m string, _ time.Duration) (metrics.WindowStats, bool) {
	if m == "mem" {
		return metrics.WindowStats{Avg: 91.24, Max: 99.5, Last: 98, Covered: true}, true
	}
	return metrics.WindowStats{}, false
}

func (fakeMetrics) SiteWindows(time.Duration) map[string]metrics.SiteWindow {
	return map[string]metrics.SiteWindow{"shop": {Requests: 900, Errors: 120, P95: 2400}}
}

type model struct {
	mu     sync.Mutex
	answer string
	users  []string
}

func (m *model) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &body)
	m.mu.Lock()
	m.users = append(m.users, body.Messages[len(body.Messages)-1].Content)
	answer := m.answer
	m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": answer}, "finish_reason": "stop"}}})
}

func (m *model) last() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.users) == 0 {
		return ""
	}
	return m.users[len(m.users)-1]
}

type rig struct {
	t      *testing.T
	st     *store.Store
	s      *Service
	al     *alerts.Service
	ai     *ai.Service
	model  *model
	url    string
	msgs   chan alerts.Message
	chID   string
	mu     sync.Mutex
	down   []alerts.ContainerTarget
	logged []LogRef
}

func newRig(t *testing.T) *rig {
	t.Helper()
	ctx := t.Context()
	st := storetest.Open(t)
	box, err := secrets.New(make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, st: st, model: &model{}, msgs: make(chan alerts.Message, 20)}
	modelSrv := httptest.NewServer(r.model)
	t.Cleanup(modelSrv.Close)
	r.url = modelSrv.URL
	hookSrv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		var m alerts.Message
		_ = json.NewDecoder(req.Body).Decode(&m)
		r.msgs <- m
	}))
	t.Cleanup(hookSrv.Close)
	r.ai = ai.NewService(ai.Deps{Store: st, Box: plainBox{}})
	r.al = alerts.NewService(alerts.Deps{
		Store: st, Box: box, Hostname: func() string { return "h" }, Timezone: func() string { return "UTC" },
		Containers: func(context.Context) ([]alerts.ContainerTarget, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return append([]alerts.ContainerTarget(nil), r.down...), nil
		},
		AIWants: func(ctx context.Context, kind string) alerts.AIPlan { return r.s.Wants(ctx, kind) },
		Assess:  func(ctx context.Context, f alerts.IncidentFacts) *alerts.IncidentAI { return r.s.Assess(ctx, f) },
	})
	r.s = New(Deps{
		Store: st, AI: r.ai, Alerts: r.al, Metrics: fakeMetrics{},
		Logs: func(_ context.Context, ref LogRef, _ time.Time, n int) (string, []string) {
			r.mu.Lock()
			r.logged = append(r.logged, ref)
			r.mu.Unlock()
			return ref.Container, []string{"10:00:01 connecting to postgres://app:hunter2@db/app", "10:00:02 fatal: out of memory", strings.Repeat("x", 1000)}
		},
		Drift: func() []drift.Item {
			return []drift.Item{{Code: "firewall_restored", At: time.Now()}, {Code: "old", At: time.Now().Add(-5 * time.Hour)}}
		},
	})
	ch, err := r.al.CreateChannel(ctx, alerts.AlertChannelInput{Name: "hook", Service: "generic", Fields: map[string]string{"url": hookSrv.URL, "messagekey": "text"}})
	if err != nil {
		t.Fatal(err)
	}
	r.chID = ch.ID
	if _, err := r.al.CreateRule(ctx, alerts.AlertRuleInput{Kind: alerts.KindOOM, Severity: alerts.SeverityWarning, Channels: []string{ch.ID}}); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *rig) fire(names ...string) {
	r.mu.Lock()
	r.down = nil
	for _, n := range names {
		r.down = append(r.down, alerts.ContainerTarget{ID: n, Name: n, State: "exited", OOMKilled: true, ExitCode: 137})
	}
	r.mu.Unlock()
	r.al.Evaluate(r.t.Context())
}

func (r *rig) message(step string) alerts.Message {
	r.t.Helper()
	select {
	case m := <-r.msgs:
		return m
	case <-time.After(20 * time.Second):
		r.t.Fatalf("%s: no message", step)
	}
	return alerts.Message{}
}

func (r *rig) incident(key string) alerts.AlertIncident {
	r.t.Helper()
	firing, resolved, err := r.al.Incidents(r.t.Context(), 50)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, inc := range append(firing, resolved...) {
		if inc.Key == key {
			return inc
		}
	}
	r.t.Fatalf("no incident %s", key)
	return alerts.AlertIncident{}
}

func fieldOf(err error) string {
	var fe *fielderr.Error
	if errors.As(err, &fe) {
		return fe.Field
	}
	return ""
}

func TestExplainSequence(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()

	if _, err := r.s.SaveSettings(ctx, AlertAISettings{Explain: true, ExplainKinds: ExplainKinds}); fieldOf(err) != "explain" {
		t.Fatalf("explain without a connection: %v", err)
	}
	if r.s.Wants(ctx, alerts.KindOOM).Explain {
		t.Fatal("wants AI without a connection")
	}
	r.fire("app1")
	if m := r.message("AI off"); m.AIText != "" || strings.Contains(m.Text, "AI:") || r.model.last() != "" {
		t.Fatalf("AI off: %+v", m)
	}

	if err := r.ai.Import(ctx, ai.AIInput{Protocol: ai.ProtocolOpenAI, BaseURL: r.url, Model: "m1", APIKey: "sk-test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.SaveSettings(ctx, AlertAISettings{Explain: true, ExplainKinds: []string{alerts.KindOOM, alerts.KindLogin}}); fieldOf(err) != "explain_kinds" {
		t.Fatalf("login is an event kind and cannot be explained: %v", err)
	}
	v, err := r.s.SaveSettings(ctx, AlertAISettings{Explain: true, ExplainKinds: []string{alerts.KindOOM, alerts.KindOOM}})
	if err != nil || len(v.Settings.ExplainKinds) != 1 || !v.ExplainTask.Ready {
		t.Fatalf("save %+v %v", v, err)
	}
	if !r.s.Wants(ctx, alerts.KindOOM).Explain || r.s.Wants(ctx, alerts.KindSite5xx).Explain {
		t.Fatal("wants does not follow the kinds")
	}

	if _, err := r.al.SetSettings(ctx, alerts.AlertSettings{Language: "ru", Repeat: 60}); err != nil {
		t.Fatal(err)
	}
	r.model.answer = `{"summary":"Контейнер app2 упал по памяти.","cause":"Утечка после релиза.","checks":["лимит памяти","логи","a","b","c"]}`
	r.fire("app1", "app2")
	m := r.message("explained")
	if !strings.Contains(m.Text, "AI: Контейнер app2 упал по памяти. Утечка после релиза.\nПроверить: лимит памяти; логи; a; b") || strings.Contains(m.Text, "; c") {
		t.Fatalf("message %q", m.Text)
	}
	sent := r.model.last()
	for _, want := range []string{"Language: Russian", `"container": "app2"`, "postgres://app:***@db/app", `"mem"`, "firewall_restored", "oom"} {
		if !strings.Contains(sent, want) {
			t.Errorf("facts lack %q", want)
		}
	}
	for _, leak := range []string{"hunter2", `"old"`, strings.Repeat("x", 400)} {
		if strings.Contains(sent, leak) {
			t.Errorf("facts contain %q", leak)
		}
	}
	if inc := r.incident("app2"); inc.AI == nil || inc.AI.Model != "m1" || len(inc.AI.Explain.Checks) != 4 {
		t.Fatalf("stored %+v", inc.AI)
	}

	r.model.answer = "not json"
	r.fire("app1", "app2", "app3")
	if m := r.message("bad answer"); m.AIText != "" {
		t.Fatalf("bad answer sent: %+v", m)
	}
	if inc := r.incident("app3"); inc.AI == nil || inc.AI.Error == "" || inc.AI.Explain != nil {
		t.Fatalf("bad answer stored %+v", inc.AI)
	}

	r.model.answer = `{"summary":"Again.","cause":"","checks":[]}`
	inc, err := r.s.ExplainNow(ctx, r.incident("app3").ID)
	if err != nil || inc.AI == nil || inc.AI.Explain == nil || inc.AI.Explain.Summary != "Again." {
		t.Fatalf("explain now: %+v %v", inc.AI, err)
	}
	if _, err := r.s.ExplainNow(ctx, "01900000-0000-7000-8000-000000000000"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing incident: %v", err)
	}
	if _, err := r.s.SaveSettings(ctx, AlertAISettings{ExplainKinds: []string{alerts.KindOOM}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.ExplainNow(ctx, inc.ID); !errors.Is(err, ErrOff) {
		t.Fatalf("explain now with explanations off: %v", err)
	}
	r.fire("app1", "app2", "app3", "app4")
	if m := r.message("turned off"); m.AIText != "" || r.incident("app4").AI != nil {
		t.Fatalf("turned off: %+v", m)
	}
}

func TestFactsPerKind(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	at := time.Now().UTC()
	if err := r.st.Q.InsertApp(ctx, db.InsertAppParams{WebhookSecret: []byte{}, ID: "a1", NodeID: store.LocalNode, Name: "shop", Spec: "{}", CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	for i, ago := range []time.Duration{3 * time.Hour, 10 * time.Minute} {
		if err := r.st.Q.InsertAppRelease(ctx, db.InsertAppReleaseParams{ID: "r" + string(rune('0'+i)), AppID: "a1", Seq: int64(i + 1), Trigger: "push", Actor: "git", CommitSha: "abc", Status: "succeeded", CreatedAt: at.Add(-ago)}); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		kind, key string
		ref       LogRef
		has, not  []string
	}{
		{alerts.KindSite5xx, "shop", LogRef{Site: "shop"}, []string{`"errors_5xx": 120`, `"release": 2`}, []string{`"release": 1`}},
		{alerts.KindUpstream, "shop/up/10.0.0.2:80", LogRef{Site: "shop"}, []string{`"name": "shop"`}, nil},
		{alerts.KindEgressNew, "stack:web/api|evil.example:443", LogRef{Stack: "web", Service: "api"}, nil, nil},
		{alerts.KindEgressNew, "container:redis|1.2.3.4:6379", LogRef{Container: "redis"}, nil, nil},
		{alerts.KindEgressNew, "host|1.2.3.4:443", LogRef{}, nil, []string{"container_log_tail"}},
		{alerts.KindDisk, "/", LogRef{}, []string{`"mem"`}, []string{"container_log_tail", "site_last"}},
	}
	for _, c := range cases {
		r.mu.Lock()
		r.logged = nil
		r.mu.Unlock()
		out := encode(r.s.collect(ctx, alerts.IncidentFacts{Kind: c.kind, Key: c.key, Title: "t", StartedAt: at}))
		var ref LogRef
		if len(r.logged) > 0 {
			ref = r.logged[0]
		}
		if ref != c.ref {
			t.Errorf("%s %s: log ref %+v, want %+v", c.kind, c.key, ref, c.ref)
		}
		for _, h := range c.has {
			if !strings.Contains(out, h) {
				t.Errorf("%s %s: no %q in %s", c.kind, c.key, h, out)
			}
		}
		for _, n := range c.not {
			if strings.Contains(out, n) {
				t.Errorf("%s %s: unexpected %q", c.kind, c.key, n)
			}
		}
	}

	big := incidentFacts{}
	for range 500 {
		big.Logs = append(big.Logs, strings.Repeat("y", 290))
	}
	if out := encode(big); len(out) > maxFacts || !strings.Contains(out, "yyy") {
		t.Fatalf("encoded %d bytes", len(out))
	}
}

func TestExplainNowEdits(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if err := r.ai.Import(ctx, ai.AIInput{Protocol: ai.ProtocolOpenAI, BaseURL: r.url, Model: "m1", APIKey: "sk-test"}); err != nil {
		t.Fatal(err)
	}
	r.fire("app1")
	r.message("AI off")
	id := r.incident("app1").ID
	if _, err := r.s.SaveSettings(ctx, AlertAISettings{Explain: true, ExplainKinds: []string{alerts.KindOOM}}); err != nil {
		t.Fatal(err)
	}

	r.model.answer = `{"summary":"First.","cause":"","checks":[]}`
	inc, err := r.s.ExplainNow(ctx, id)
	if err != nil || inc.AI.Explain == nil || inc.AI.Explain.Summary != "First." {
		t.Fatalf("explain: %+v %v", inc.AI, err)
	}

	r.model.answer = "not json"
	inc, err = r.s.ExplainNow(ctx, id)
	if err != nil || inc.AI.Error == "" || inc.AI.Explain == nil || inc.AI.Explain.Summary != "First." {
		t.Fatalf("a failed explain again lost the answer: %+v %v", inc.AI, err)
	}
	if got := r.incident("app1").AI; got.Explain == nil {
		t.Fatalf("stored %+v", got)
	}

	var held []func()
	for {
		done, ok := r.al.Reserve()
		if !ok {
			break
		}
		held = append(held, done)
	}
	if _, err := r.s.ExplainNow(ctx, id); !errors.Is(err, ErrLimit) {
		t.Fatalf("explain over the limit: %v", err)
	}
	for _, done := range held {
		done()
	}
	r.model.answer = `{"summary":"Second.","cause":"","checks":[]}`
	if inc, err = r.s.ExplainNow(ctx, id); err != nil || inc.AI.Explain.Summary != "Second." || inc.AI.Error != "" {
		t.Fatalf("explain after the limit: %+v %v", inc.AI, err)
	}

	if _, err := r.al.CreateRule(ctx, alerts.AlertRuleInput{Kind: alerts.KindLogin, Severity: alerts.SeverityWarning}); err != nil {
		t.Fatal(err)
	}
	r.al.Login(ctx, "203.0.113.9", "curl", true)
	calls := len(r.model.users)
	if _, err := r.s.ExplainNow(ctx, r.incident("203.0.113.9").ID); !errors.Is(err, ErrKind) || len(r.model.users) != calls {
		t.Fatalf("explain of an event kind: %v", err)
	}
}

func TestSignInsCountFinishedLogins(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	at := time.Now().UTC()
	geo := map[string]string{"198.51.100.1": "FI", "198.51.100.2": "DE", "198.51.100.3": "RU", "198.51.100.4": "SE", "198.51.100.5": "NL"}
	r.s.d.GeoIP = func(ip netip.Addr) (string, string) { return geo[ip.String()], "" }
	rows := []struct{ ip, op string }{
		{"198.51.100.1", "loginTOTP"},
		{"198.51.100.2", "finishPasskeyLogin"},
		{"198.51.100.3", "login"},
		{"198.51.100.4", "loginRecovery"},
		{"198.51.100.5", "getAuthStatus"},
	}
	for i, row := range rows {
		if err := r.st.Q.CreateAuditEntry(ctx, db.CreateAuditEntryParams{ID: "a" + string(rune('0'+i)), CreatedAt: at.Add(-time.Hour), Actor: "admin", IP: row.ip, Operation: row.op, Status: 200}); err != nil {
			t.Fatal(err)
		}
	}
	_, usual := r.s.signIns(ctx, alerts.IncidentFacts{Kind: alerts.KindLogin, Key: "203.0.113.9", StartedAt: at})
	var got []string
	for _, u := range usual {
		got = append(got, u.Country)
	}
	slices.Sort(got)
	if strings.Join(got, ",") != "DE,FI,SE" {
		t.Fatalf("previous sign-ins %v: a password step without the second factor is not a sign-in", got)
	}
}

func TestSettingsDropRemovedKinds(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if err := r.ai.Import(ctx, ai.AIInput{Protocol: ai.ProtocolOpenAI, BaseURL: r.url, Model: "m1", APIKey: "sk-test"}); err != nil {
		t.Fatal(err)
	}
	stored := `{"explain":true,"explain_kinds":["container_oom","scan","malware"],"triage":true,"triage_kinds":["login"],"triage_confidence":0.9}`
	if err := r.st.Q.SetSetting(ctx, db.SetSettingParams{Key: settingKey, Value: stored, UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	check := func(step string, v AlertAI) {
		t.Helper()
		if !slices.Equal(v.Settings.ExplainKinds, []string{alerts.KindOOM}) || !v.Settings.Explain {
			t.Fatalf("%s: %+v", step, v.Settings)
		}
		if !r.s.Wants(ctx, alerts.KindOOM).Explain {
			t.Fatalf("%s: oom is not explained", step)
		}
	}
	v, err := r.s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	check("read", v)
	if v, err = r.s.SaveSettings(ctx, v.Settings); err != nil {
		t.Fatalf("saving what was read: %v", err)
	}
	check("saved", v)
	v.Settings.ExplainKinds = append(v.Settings.ExplainKinds, alerts.KindSite5xx)
	if v, err = r.s.SaveSettings(ctx, v.Settings); err != nil || !slices.Contains(v.Settings.ExplainKinds, alerts.KindSite5xx) {
		t.Fatalf("add a kind: %+v %v", v.Settings, err)
	}
	v.Settings.ExplainKinds = []string{alerts.KindOOM}
	if v, err = r.s.SaveSettings(ctx, v.Settings); err != nil {
		t.Fatal(err)
	}
	check("removed again", v)
}
