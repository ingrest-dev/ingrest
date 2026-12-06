package alerts

import (
	"context"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestTargets(t *testing.T) {
	chans := []db.AlertChannel{
		{ID: "a", Enabled: 1, MinSeverity: SeverityNone},
		{ID: "b", Enabled: 1, MinSeverity: SeverityWarning},
		{ID: "c", Enabled: 1, MinSeverity: SeverityCrit},
		{ID: "d", Enabled: 0, MinSeverity: SeverityInfo},
		{ID: "e", Enabled: 1, MinSeverity: SeverityInfo},
	}
	ids := func(list []db.AlertChannel) string {
		out := []string{}
		for _, c := range list {
			out = append(out, c.ID)
		}
		return strings.Join(out, ",")
	}
	cases := []struct {
		rule AlertRule
		sev  string
		want string
	}{
		{AlertRule{}, SeverityInfo, "e"},
		{AlertRule{}, SeverityWarning, "b,e"},
		{AlertRule{}, SeverityCrit, "b,c,e"},
		{AlertRule{Channels: []string{"a"}}, SeverityInfo, "a,e"},
		{AlertRule{Channels: []string{"e", "b"}}, SeverityCrit, "b,c,e"},
		{AlertRule{Channels: []string{"d"}}, SeverityCrit, "b,c,e"},
		{AlertRule{ChannelsOnly: true}, SeverityCrit, ""},
		{AlertRule{ChannelsOnly: true, Channels: []string{"c", "a"}}, SeverityInfo, "a,c"},
		{AlertRule{}, "", ""},
	}
	for _, tc := range cases {
		if got := ids(targets(tc.rule, tc.sev, chans)); got != tc.want {
			t.Errorf("%+v %s: got %q, want %q", tc.rule, tc.sev, got, tc.want)
		}
	}
	if subscribed("", SeverityCrit) || subscribed(SeverityNone, SeverityCrit) || subscribed("bogus", SeverityCrit) {
		t.Fatal("unknown or empty min severity subscribed")
	}
}

type routeRig struct {
	t       *testing.T
	s       *Service
	h       *hook
	mu      sync.Mutex
	names   []string
	hookURL string
}

func newRouteRig(t *testing.T) *routeRig {
	t.Helper()
	r := &routeRig{t: t, h: &hook{}}
	srv := httptest.NewServer(r.h)
	t.Cleanup(srv.Close)
	r.s = newTestService(t, Deps{Containers: func(context.Context) ([]ContainerTarget, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		out := []ContainerTarget{}
		for _, n := range r.names {
			out = append(out, oom(n))
		}
		return out, nil
	}})
	r.hookURL = srv.URL
	return r
}

func (r *routeRig) fail(names ...string) {
	r.mu.Lock()
	r.names = append(r.names, names...)
	r.mu.Unlock()
	r.s.Evaluate(r.t.Context())
}

func (r *routeRig) sent() map[string]int {
	r.h.mu.Lock()
	defer r.h.mu.Unlock()
	out := map[string]int{}
	for _, m := range r.h.msgs {
		if m.Event == "firing" {
			out[m.Title]++
		}
	}
	return out
}

func (r *routeRig) check(step string, want map[string]int, rules int) {
	r.t.Helper()
	got := r.sent()
	for title, n := range got {
		if n != 1 {
			r.t.Fatalf("%s: %q sent %d times", step, title, n)
		}
	}
	names := []string{}
	for title := range got {
		names = append(names, title)
	}
	wantNames := []string{}
	for title := range want {
		wantNames = append(wantNames, title)
	}
	slices.Sort(names)
	slices.Sort(wantNames)
	if !slices.Equal(names, wantNames) {
		r.t.Fatalf("%s: sent %q, want %q", step, names, wantNames)
	}
	list, err := r.s.ChannelList(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	for _, c := range list {
		if c.Rules != rules {
			r.t.Fatalf("%s: channel %s counts %d rules, want %d", step, c.Name, c.Rules, rules)
		}
	}
}

func oomTitle(name string) string { return "Container " + name + " was killed: out of memory" }

func TestRoutingEditSequence(t *testing.T) {
	r := newRouteRig(t)
	ctx := t.Context()
	ch, err := r.s.CreateChannel(ctx, hookInput(r.hookURL))
	if err != nil {
		t.Fatal(err)
	}
	if ch.MinSeverity != SeverityNone {
		t.Fatalf("default min severity %q", ch.MinSeverity)
	}
	if _, err := r.s.CreateChannel(ctx, AlertChannelInput{Name: "bad", Service: "generic", MinSeverity: "loud", Fields: map[string]string{"url": r.hookURL}}); fieldOf(err) != "min_severity" {
		t.Fatalf("bad min severity: %v", err)
	}
	oomRule, err := r.s.CreateRule(ctx, AlertRuleInput{Kind: KindOOM, Severity: SeverityWarning})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.CreateRule(ctx, AlertRuleInput{Kind: KindLogin, Severity: SeverityInfo}); err != nil {
		t.Fatal(err)
	}
	sent := map[string]int{}

	r.fail("a")
	r.s.Login(ctx, "198.51.100.7", "curl", true)
	r.check("no subscription", sent, 0)

	if ch, err = r.s.UpdateChannel(ctx, ch.ID, AlertChannelInput{Name: "hook", MinSeverity: SeverityWarning}); err != nil || ch.MinSeverity != SeverityWarning {
		t.Fatalf("subscribe: %+v %v", ch, err)
	}
	r.s.Evaluate(ctx)
	sent[oomTitle("a")] = 1
	r.s.Login(ctx, "198.51.100.8", "curl", true)
	r.check("warning subscription", sent, 1)

	if ch, err = r.s.UpdateChannel(ctx, ch.ID, AlertChannelInput{Name: "hook"}); err != nil || ch.MinSeverity != SeverityWarning {
		t.Fatalf("update without min severity changed it: %+v %v", ch, err)
	}

	if _, err := r.s.UpdateRule(ctx, oomRule.ID, AlertRuleInput{Kind: KindOOM, Severity: SeverityWarning, ChannelsOnly: true}); err != nil {
		t.Fatal(err)
	}
	r.fail("b")
	r.check("channels only, none listed", sent, 0)

	if _, err := r.s.UpdateRule(ctx, oomRule.ID, AlertRuleInput{Kind: KindOOM, Severity: SeverityWarning, ChannelsOnly: true, Channels: []string{ch.ID}}); err != nil {
		t.Fatal(err)
	}
	r.fail("c")
	sent[oomTitle("b")], sent[oomTitle("c")] = 1, 1
	r.check("channels only, listed", sent, 1)

	if _, err := r.s.UpdateRule(ctx, oomRule.ID, AlertRuleInput{Kind: KindOOM, Severity: SeverityWarning, Channels: []string{ch.ID}}); err != nil {
		t.Fatal(err)
	}
	r.fail("d")
	sent[oomTitle("d")] = 1
	r.check("listed and subscribed", sent, 1)

	if _, err := r.s.UpdateChannel(ctx, ch.ID, AlertChannelInput{Name: "hook", Enabled: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	r.fail("e")
	r.check("channel off", sent, 1)

	if _, err := r.s.UpdateRule(ctx, oomRule.ID, AlertRuleInput{Kind: KindOOM, Severity: SeverityWarning, ChannelsOnly: true, Channels: []string{ch.ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.DeleteChannel(ctx, ch.ID); err != nil {
		t.Fatal(err)
	}
	got, err := r.s.Rule(ctx, oomRule.ID)
	if err != nil || len(got.Channels) != 0 || !got.ChannelsOnly || !got.Enabled {
		t.Fatalf("rule after channel delete: %+v %v", got, err)
	}
}

func TestRoutingQuietDigest(t *testing.T) {
	r := newRouteRig(t)
	ctx := t.Context()
	now := time.Date(2026, 10, 23, 23, 30, 0, 0, time.UTC)
	r.s.now = func() time.Time { return now }
	if _, err := r.s.SetSettings(ctx, AlertSettings{Repeat: 0, Resolved: true, Quiet: AlertQuietHours{Enabled: true, From: "23:00", To: "08:00"}, Language: "en"}); err != nil {
		t.Fatal(err)
	}
	in := hookInput(r.hookURL)
	in.MinSeverity = SeverityWarning
	if _, err := r.s.CreateChannel(ctx, in); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.CreateRule(ctx, AlertRuleInput{Kind: KindOOM, Severity: SeverityWarning}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.CreateRule(ctx, AlertRuleInput{Kind: KindOOM, Name: "loud", Severity: SeverityCrit}); err != nil {
		t.Fatal(err)
	}
	r.fail("night")
	if got := r.h.events(); len(got) != 1 || got[0] != "firing" || r.h.msgs[0].Severity != SeverityCrit {
		t.Fatalf("critical during quiet hours: %v", got)
	}
	now = time.Date(2026, 10, 24, 8, 0, 30, 0, time.UTC)
	r.s.Evaluate(ctx)
	if got := r.h.events(); len(got) != 2 || got[1] != "digest" || !strings.Contains(r.h.raw[1], "night") {
		t.Fatalf("digest by subscription: %v", got)
	}
}

func TestRoutingSeededRules(t *testing.T) {
	r := newRouteRig(t)
	ctx := t.Context()
	if err := r.s.seed(ctx); err != nil {
		t.Fatal(err)
	}
	in := hookInput(r.hookURL)
	in.MinSeverity = SeverityWarning
	if _, err := r.s.CreateChannel(ctx, in); err != nil {
		t.Fatal(err)
	}
	r.fail("seeded")
	if r.sent()[oomTitle("seeded")] != 1 {
		t.Fatalf("seeded rule did not reach a subscribed channel: %v", r.sent())
	}
}

func TestIncidentAIHoldBySubscription(t *testing.T) {
	r := newAIRig(t)
	ctx := t.Context()
	chans, err := r.s.ChannelList(ctx)
	if err != nil || len(chans) != 1 {
		t.Fatalf("channels %v %v", chans, err)
	}
	if _, err := r.s.UpdateChannel(ctx, chans[0].ID, AlertChannelInput{Name: chans[0].Name, MinSeverity: SeverityWarning}); err != nil {
		t.Fatal(err)
	}
	rules, _ := r.s.Rules(ctx)
	for _, rule := range rules {
		if _, err := r.s.UpdateRule(ctx, rule.ID, AlertRuleInput{Kind: rule.Kind, Severity: rule.Severity}); err != nil {
			t.Fatal(err)
		}
	}
	r.set(AIPlan{Explain: true}, explained("Out of memory in"), oom("sub"))
	r.s.Evaluate(ctx)
	if got := r.waitSent("held by subscription", 1); !strings.Contains(got[0], "AI: Out of memory in sub") {
		t.Fatalf("incident was not held for AI: %q", got)
	}
}

func TestRoutingRetriesEventWhenChannelsFailToLoad(t *testing.T) {
	r := newRouteRig(t)
	ctx := t.Context()
	r.s.retry = 200 * time.Millisecond
	r.s.seededOnce.Do(func() { close(r.s.seeded) })
	in := hookInput(r.hookURL)
	in.MinSeverity = SeverityWarning
	if _, err := r.s.CreateChannel(ctx, in); err != nil {
		t.Fatal(err)
	}
	for _, sev := range []string{SeverityWarning, SeverityInfo} {
		if _, err := r.s.CreateRule(ctx, AlertRuleInput{Kind: KindPanelCrash, Severity: sev}); err != nil {
			t.Fatal(err)
		}
	}
	db := r.s.deps.Store.DB
	if _, err := db.ExecContext(ctx, "ALTER TABLE alert_channels RENAME TO alert_channels_off"); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.s.Crash(ctx, CrashNotice{ID: "c1", Kind: "panic", Source: "jobs", Message: "boom"})
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, resolved, _ := r.s.Incidents(ctx, 10)
		if len(resolved) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("crash incident not recorded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := len(r.h.events()); n != 0 {
		t.Fatalf("sent %d messages without a channel list", n)
	}
	if _, err := db.ExecContext(ctx, "ALTER TABLE alert_channels_off RENAME TO alert_channels"); err != nil {
		t.Fatal(err)
	}
	back := time.Now()
	<-done
	if waited := time.Since(back); waited > 4*r.s.retry {
		t.Fatalf("an event with no channel kept retrying for %s after the list came back", waited)
	}
	if got := r.h.events(); len(got) != 1 || got[0] != "firing" {
		t.Fatalf("crash alert was not retried after the channel list came back: %v", got)
	}
}

func TestRoutingSkipsAckedOnSubscribe(t *testing.T) {
	r := newRouteRig(t)
	ctx := t.Context()
	if _, err := r.s.SetSettings(ctx, AlertSettings{Repeat: 5, Resolved: true, Language: "en"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.CreateRule(ctx, AlertRuleInput{Kind: KindOOM, Severity: SeverityWarning}); err != nil {
		t.Fatal(err)
	}
	r.fail("a", "b")
	firing, err := r.s.deps.Store.Q.ListFiringIncidents(ctx)
	if err != nil || len(firing) != 2 {
		t.Fatalf("firing: %d %v", len(firing), err)
	}
	for _, inc := range firing {
		if inc.Title == oomTitle("a") {
			if _, err := r.s.Ack(ctx, inc.ID, "admin"); err != nil {
				t.Fatal(err)
			}
		}
	}
	in := hookInput(r.hookURL)
	in.MinSeverity = SeverityWarning
	if _, err := r.s.CreateChannel(ctx, in); err != nil {
		t.Fatal(err)
	}
	sent := map[string]int{oomTitle("b"): 1}
	r.s.Evaluate(ctx)
	r.check("subscribed after ack", sent, 1)
	r.s.Evaluate(ctx)
	r.check("next pass", sent, 1)
	r.s.now = func() time.Time { return time.Now().Add(time.Hour) }
	r.s.Evaluate(ctx)
	r.check("repeat window passed", sent, 1)
	r.fail("c")
	sent[oomTitle("c")] = 1
	r.check("new incident", sent, 1)
	r.mu.Lock()
	r.names = []string{"b", "c"}
	r.mu.Unlock()
	r.s.Evaluate(ctx)
	r.check("acked incident resolved", sent, 1)
	for _, ev := range r.h.events() {
		if ev != "firing" && ev != "repeat" {
			t.Fatalf("unexpected %s message: %v", ev, r.h.events())
		}
	}
	for _, m := range r.h.msgs {
		if strings.Contains(m.Title, oomTitle("a")) {
			t.Fatalf("acked incident reached the channel: %+v", m)
		}
	}
}
