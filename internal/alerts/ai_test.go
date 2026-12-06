package alerts

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type aiRig struct {
	t       *testing.T
	s       *Service
	h       *hook
	mu      sync.Mutex
	targets []ContainerTarget
	plan    AIPlan
	answer  func(f IncidentFacts) *IncidentAI
	calls   atomic.Int32
}

func oom(name string) ContainerTarget {
	return ContainerTarget{ID: name, Name: name, State: "exited", OOMKilled: true, ExitCode: 137}
}

func newAIRig(t *testing.T) *aiRig {
	t.Helper()
	r := &aiRig{t: t, h: &hook{}, plan: AIPlan{Explain: true}}
	srv := httptest.NewServer(r.h)
	t.Cleanup(srv.Close)
	r.s = newTestService(t, Deps{
		Containers: func(context.Context) ([]ContainerTarget, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return append([]ContainerTarget(nil), r.targets...), nil
		},
		AIWants: func(_ context.Context, kind string) AIPlan {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.plan
		},
		Assess: func(_ context.Context, f IncidentFacts) *IncidentAI {
			r.calls.Add(1)
			r.mu.Lock()
			fn := r.answer
			r.mu.Unlock()
			return fn(f)
		},
	})
	r.s.aiWait = 300 * time.Millisecond
	ctx := t.Context()
	ch, err := r.s.CreateChannel(ctx, hookInput(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{KindOOM, KindLogin} {
		if _, err := r.s.CreateRule(ctx, AlertRuleInput{Kind: k, Severity: SeverityWarning, Channels: []string{ch.ID}}); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func (r *aiRig) set(plan AIPlan, answer func(IncidentFacts) *IncidentAI, targets ...ContainerTarget) {
	r.mu.Lock()
	r.plan, r.answer, r.targets = plan, answer, targets
	r.mu.Unlock()
}

func (r *aiRig) texts() []string {
	r.h.mu.Lock()
	defer r.h.mu.Unlock()
	out := []string{}
	for _, m := range r.h.msgs {
		out = append(out, m.Event+"|"+m.Title+"|"+m.Text+"|"+m.AIText)
	}
	return out
}

func (r *aiRig) waitSent(step string, n int) []string {
	r.t.Helper()
	end := time.Now().Add(3 * time.Second)
	for {
		got := r.texts()
		if len(got) >= n || time.Now().After(end) {
			if len(got) != n {
				r.t.Fatalf("%s: messages %q, want %d", step, got, n)
			}
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (r *aiRig) incidentAI(step, key string) *IncidentAI {
	r.t.Helper()
	end := time.Now().Add(3 * time.Second)
	for {
		firing, resolved, err := r.s.Incidents(r.t.Context(), 50)
		if err != nil {
			r.t.Fatal(err)
		}
		for _, inc := range append(firing, resolved...) {
			if inc.Key == key && inc.AI != nil {
				return inc.AI
			}
		}
		if time.Now().After(end) {
			r.t.Fatalf("%s: no AI stored on %s", step, key)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func explained(text string) func(IncidentFacts) *IncidentAI {
	return func(f IncidentFacts) *IncidentAI {
		return &IncidentAI{Model: "m", Explain: &AlertExplain{Summary: text + " " + f.Key, Checks: []string{"memory limit"}}}
	}
}

func TestIncidentAIDelivery(t *testing.T) {
	r := newAIRig(t)
	ctx := t.Context()

	r.set(AIPlan{}, nil, oom("off"))
	r.s.Evaluate(ctx)
	if got := r.waitSent("AI off", 1); !strings.HasSuffix(got[0], "|") || strings.Contains(got[0], "AI:") || r.calls.Load() != 0 {
		t.Fatalf("AI off changed the message: %q", got)
	}

	r.set(AIPlan{Explain: true}, explained("Out of memory in"), oom("off"), oom("fast"))
	r.s.Evaluate(ctx)
	got := r.waitSent("fast answer", 2)
	if !strings.Contains(got[1], "AI: Out of memory in fast\nCheck: memory limit|Out of memory in fast") {
		t.Fatalf("fast answer not in the message: %q", got[1])
	}

	release := make(chan struct{})
	r.set(AIPlan{Explain: true}, func(f IncidentFacts) *IncidentAI {
		<-release
		return explained("late")(f)
	}, oom("off"), oom("fast"), oom("slow"))
	start := time.Now()
	r.s.Evaluate(ctx)
	r.s.Evaluate(ctx)
	if n := len(r.texts()); n != 2 {
		t.Fatalf("a held incident was sent by the follow-up: %d messages", n)
	}
	got = r.waitSent("slow answer", 3)
	if time.Since(start) < r.s.aiWait || strings.Contains(got[2], "AI:") {
		t.Fatalf("slow answer: %s %q", time.Since(start), got[2])
	}
	close(release)
	if ai := r.incidentAI("late answer stored", "slow"); ai.Explain == nil || ai.Explain.Summary != "late slow" {
		t.Fatalf("late answer %+v", ai)
	}
	r.s.Evaluate(ctx)
	r.waitSent("late answer is not sent again", 3)

	r.set(AIPlan{Explain: true}, func(IncidentFacts) *IncidentAI { return &IncidentAI{Error: "HTTP 500"} }, oom("off"), oom("fast"), oom("slow"), oom("broken"))
	r.s.Evaluate(ctx)
	got = r.waitSent("model error", 4)
	if strings.Contains(got[3], "AI:") || r.incidentAI("error stored", "broken").Error != "HTTP 500" {
		t.Fatalf("model error: %q", got[3])
	}

	calls := r.calls.Load()
	r.set(AIPlan{Explain: true}, explained("again"), oom("off"), oom("slow"), oom("broken"))
	r.s.Evaluate(ctx)
	r.set(AIPlan{Explain: true}, explained("again"), oom("off"), oom("slow"), oom("broken"), oom("fast"))
	r.s.Evaluate(ctx)
	got = r.waitSent("same key again", 6)
	if r.calls.Load() != calls || !strings.HasPrefix(got[4], "resolved|") || strings.Contains(got[4], "AI:") || !strings.Contains(got[5], "AI: Out of memory in fast") {
		t.Fatalf("a repeat of the same incident was asked again (%d calls) or lost the answer: %q", r.calls.Load()-calls, got[4:])
	}
}

func TestIncidentAILimitAndRestart(t *testing.T) {
	r := newAIRig(t)
	ctx := t.Context()
	release := make(chan struct{})
	r.s.aiWait = time.Hour
	r.set(AIPlan{Explain: true}, func(f IncidentFacts) *IncidentAI {
		<-release
		return explained("late")(f)
	}, oom("a"), oom("b"), oom("c"), oom("d"))
	r.s.Evaluate(ctx)
	got := r.waitSent("over the parallel cap", 1)
	if strings.Contains(got[0], "AI:") || r.incidentAI("limit stored", "d").Error != ErrAILimit {
		t.Fatalf("fourth incident: %q", got)
	}

	restarted := NewService(r.s.deps)
	restarted.deps.AIWants = nil
	restarted.Evaluate(ctx)
	r.waitSent("panel restart sends held incidents", 4)
	close(release)
	r.incidentAI("answers stored after the restart", "a")
	time.Sleep(50 * time.Millisecond)
	r.waitSent("no second send", 4)
}

func TestIncidentAIOnEvents(t *testing.T) {
	r := newAIRig(t)
	ctx := t.Context()
	release := make(chan struct{})
	r.set(AIPlan{Explain: true}, func(IncidentFacts) *IncidentAI {
		<-release
		return &IncidentAI{Explain: &AlertExplain{Summary: "a known scanner"}}
	})
	r.s.Login(ctx, "203.0.113.5", "curl", true)
	got := r.waitSent("login sent at once", 1)
	if strings.Contains(got[0], "AI:") {
		t.Fatalf("login %q", got)
	}
	close(release)
	if ai := r.incidentAI("explanation stored", "203.0.113.5"); ai.Explain == nil || ai.Explain.Summary != "a known scanner" {
		t.Fatalf("explain %+v", ai)
	}
	if got := r.texts(); len(got) != 1 {
		t.Fatalf("an event incident was sent again after its answer: %q", got)
	}
}

func TestIncidentAIEditsDuringHold(t *testing.T) {
	r := newAIRig(t)
	ctx := t.Context()
	r.set(AIPlan{}, explained("unused"), oom("x"))
	r.s.Evaluate(ctx)
	r.waitSent("without AI the incident is not held", 1)
	if r.calls.Load() != 0 {
		t.Fatalf("AI asked while off: %d calls", r.calls.Load())
	}
	r.set(AIPlan{}, explained("unused"))
	r.s.Evaluate(ctx)
	r.waitSent("resolved", 2)

	r.set(AIPlan{Explain: true}, explained("now explained"), oom("x"))
	r.s.Evaluate(ctx)
	got := r.waitSent("explain turned on", 3)
	if r.calls.Load() != 1 || !strings.Contains(got[2], "AI: now explained x") {
		t.Fatalf("explanation after turning it on (%d calls): %q", r.calls.Load(), got[2])
	}

	rules, err := r.s.Rules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var oomRule AlertRule
	for _, rule := range rules {
		if rule.Kind == KindOOM {
			oomRule = rule
		}
	}
	release := make(chan struct{})
	r.set(AIPlan{Explain: true}, func(f IncidentFacts) *IncidentAI {
		<-release
		return explained("late")(f)
	}, oom("x"), oom("y"))
	r.s.Evaluate(ctx)
	off := false
	if _, err := r.s.UpdateRule(ctx, oomRule.ID, AlertRuleInput{Kind: KindOOM, Severity: SeverityWarning, Channels: oomRule.Channels, Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * r.s.aiWait)
	if got := r.texts(); len(got) != 3 {
		t.Fatalf("a held incident of a rule turned off was sent: %q", got[3:])
	}
	close(release)
	r.incidentAI("late answer stored", "y")

	on := true
	if _, err := r.s.UpdateRule(ctx, oomRule.ID, AlertRuleInput{Kind: KindOOM, Severity: SeverityWarning, Channels: oomRule.Channels, Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	r.s.Evaluate(ctx)
	got = r.waitSent("rule on again", 4)
	if !strings.Contains(got[3], "AI: late y") {
		t.Fatalf("held incident after the rule came back: %q", got[3])
	}
}

func TestIncidentAIReserve(t *testing.T) {
	r := newAIRig(t)
	var done []func()
	for i := range aiInFlight + 1 {
		d, ok := r.s.Reserve()
		if ok != (i < aiInFlight) {
			t.Fatalf("reserve %d: %v", i, ok)
		}
		if ok {
			done = append(done, d)
		}
	}
	done[0]()
	if _, ok := r.s.Reserve(); !ok {
		t.Fatal("a released slot was not given back")
	}
}

func TestIncidentAIAckDuringHold(t *testing.T) {
	r := newAIRig(t)
	ctx := t.Context()
	release := make(chan struct{})
	r.set(AIPlan{Explain: true}, func(f IncidentFacts) *IncidentAI {
		<-release
		return explained("late")(f)
	}, oom("held"))
	r.s.Evaluate(ctx)
	firing, _, err := r.s.Incidents(ctx, 10)
	if err != nil || len(firing) != 1 {
		t.Fatalf("firing %d %v", len(firing), err)
	}
	if _, err := r.s.Ack(ctx, firing[0].ID, "admin"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * r.s.aiWait)
	if got := r.texts(); len(got) != 0 {
		t.Fatalf("an incident acked during the hold was sent: %q", got)
	}
	close(release)
	r.incidentAI("late answer stored", "held")
	r.s.Evaluate(ctx)
	r.waitSent("acked incident after the hold", 0)
}
