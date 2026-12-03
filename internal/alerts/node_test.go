package alerts

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestNodeOffline(t *testing.T) {
	nodes := []NodeTarget{
		{ID: "n1", Name: "berlin", Unknown: true},
		{ID: "n2", Name: "paris", Unknown: true},
	}
	s := newTestService(t, Deps{Nodes: func(context.Context) ([]NodeTarget, error) { return slices.Clone(nodes), nil }})
	ctx := t.Context()
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	rule, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindNodeOffline, Severity: SeverityWarning, Params: AlertRuleParams{Window: 300}})
	if err != nil {
		t.Fatal(err)
	}
	if rule.Expression != "node offline for 5m" {
		t.Fatalf("expression %q", rule.Expression)
	}
	step := func(name string, d time.Duration, want ...string) {
		t.Helper()
		now = now.Add(d)
		s.Evaluate(ctx)
		list, _, err := s.Incidents(ctx, 20)
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, f := range list {
			got = append(got, f.Key+" "+f.Title+" / "+f.Detail)
		}
		slices.Sort(got)
		if !slices.Equal(got, append([]string{}, want...)) {
			t.Fatalf("%s: %q", name, got)
		}
	}
	down := "the agent of this node is not connected"
	berlin := func(name, d string) string {
		return fmt.Sprintf("n1 Node %s is offline / unreachable for %s: %s", name, d, down)
	}

	step("not checked yet", 10*time.Minute)
	nodes[0] = NodeTarget{ID: "n1", Name: "berlin", Error: down}
	nodes[1] = NodeTarget{ID: "n2", Name: "paris", Online: true}
	step("offline, inside the window", 0)
	step("still inside", 4*time.Minute)
	nodes[0].Online, nodes[0].Error = true, ""
	step("back before the window ends", 30*time.Second)
	nodes[0].Online, nodes[0].Error = false, down
	step("down again, the clock restarts", 30*time.Second)
	step("window not over since the second drop", 4*time.Minute)
	step("window over", time.Minute, berlin("berlin", "5m"))
	step("detail follows the duration", 5*time.Minute, berlin("berlin", "10m"))
	nodes[0].Name = "berlin-1"
	step("rename keeps the incident", 0, berlin("berlin-1", "10m"))

	s = NewService(s.deps)
	s.now = func() time.Time { return now }
	nodes[0] = NodeTarget{ID: "n1", Name: "berlin-1", Unknown: true}
	nodes[1] = NodeTarget{ID: "n2", Name: "paris", Unknown: true}
	step("restart before the first check keeps it open", time.Minute, berlin("berlin-1", "10m"))
	nodes[0] = NodeTarget{ID: "n1", Name: "berlin-1", Error: down}
	nodes[1] = NodeTarget{ID: "n2", Name: "paris", Online: true}
	step("restart, still down: no new window", 30*time.Second, berlin("berlin-1", "11m"))

	if _, err := s.UpdateRule(ctx, rule.ID, AlertRuleInput{Kind: KindNodeOffline, Severity: SeverityWarning, Params: AlertRuleParams{Window: 300, Target: "paris"}}); err != nil {
		t.Fatal(err)
	}
	step("target excludes the node", 0)
	nodes[1] = NodeTarget{ID: "n2", Name: "paris", Error: "context deadline exceeded"}
	step("target node down", 0)
	step("target node past the window", 5*time.Minute, "n2 Node paris is offline / unreachable for 5m: context deadline exceeded")
	nodes[1] = NodeTarget{ID: "n2", Name: "paris", Online: true}
	step("back online resolves", 30*time.Second)

	if _, err := s.UpdateRule(ctx, rule.ID, AlertRuleInput{Kind: KindNodeOffline, Severity: SeverityWarning, Params: AlertRuleParams{Window: 3601}}); fieldOf(err) != "params.window" {
		t.Fatalf("window over an hour: %v", err)
	}
}
