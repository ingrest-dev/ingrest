package alerts

import (
	"fmt"
	"slices"
	"testing"
)

type bulkRule struct {
	channels []string
	only     bool
}

func TestRulesChannelsEditSequence(t *testing.T) {
	s := newTestService(t, Deps{})
	ctx := t.Context()
	var chans []string
	for i := range 22 {
		in := hookInput("http://127.0.0.1:9/hook")
		in.Name = fmt.Sprintf("c%d", i)
		ch, err := s.CreateChannel(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		chans = append(chans, ch.ID)
	}
	c1, c2, c3 := chans[0], chans[1], chans[2]
	var ids []string
	base := map[string]AlertRule{}
	for _, in := range []AlertRuleInput{
		{Kind: KindOOM, Severity: SeverityWarning, Name: "oom"},
		{Kind: KindLogin, Severity: SeverityInfo, Enabled: ptr(false)},
		{Kind: KindReboot, Severity: SeverityCrit, Channels: []string{c3}},
	} {
		r, err := s.CreateRule(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
		base[r.ID] = *r
	}
	r1, r2, r3 := ids[0], ids[1], ids[2]
	model := map[string]*bulkRule{r1: {channels: []string{}}, r2: {channels: []string{}}, r3: {channels: []string{c3}}}

	apply := func(in AlertRulesChannelsInput) {
		for _, id := range in.IDs {
			m := model[id]
			m.channels = slices.DeleteFunc(m.channels, func(c string) bool { return slices.Contains(in.Remove, c) })
			for _, c := range in.Add {
				if !slices.Contains(m.channels, c) {
					m.channels = append(m.channels, c)
				}
			}
			if in.ChannelsOnly != nil {
				m.only = *in.ChannelsOnly
			}
		}
	}
	check := func(step string) {
		t.Helper()
		rules, err := s.Rules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(rules) != len(model) {
			t.Fatalf("%s: %d rules", step, len(rules))
		}
		known, _ := s.channelIDs(ctx)
		for _, r := range rules {
			m, b := model[r.ID], base[r.ID]
			if !slices.Equal(r.Channels, m.channels) || r.ChannelsOnly != m.only {
				t.Fatalf("%s: rule %s channels %v only %t, want %v %t", step, r.Expression, r.Channels, r.ChannelsOnly, m.channels, m.only)
			}
			if r.Name != b.Name || r.Severity != b.Severity || r.Enabled != b.Enabled || r.Expression != b.Expression || r.Kind != b.Kind {
				t.Fatalf("%s: rule %s changed other fields: %+v", step, r.Expression, r)
			}
			if len(r.Channels) > 20 || len(slices.Compact(slices.Sorted(slices.Values(r.Channels)))) != len(r.Channels) {
				t.Fatalf("%s: rule %s channels %v", step, r.Expression, r.Channels)
			}
			for _, c := range r.Channels {
				if !known[c] {
					t.Fatalf("%s: rule %s keeps deleted channel %s", step, r.Expression, c)
				}
			}
		}
	}

	steps := []struct {
		name  string
		in    AlertRulesChannelsInput
		field string
	}{
		{"add to two", AlertRulesChannelsInput{IDs: []string{r1, r2}, Add: []string{c1}}, ""},
		{"add again to all", AlertRulesChannelsInput{IDs: []string{r1, r2, r3}, Add: []string{c1, c2}}, ""},
		{"remove from one", AlertRulesChannelsInput{IDs: []string{r2}, Remove: []string{c1}}, ""},
		{"channels only on", AlertRulesChannelsInput{IDs: []string{r1, r3}, ChannelsOnly: ptr(true)}, ""},
		{"swap and only off", AlertRulesChannelsInput{IDs: []string{r1, r2, r3}, Add: []string{c3}, Remove: []string{c2}, ChannelsOnly: ptr(false)}, ""},
		{"remove absent", AlertRulesChannelsInput{IDs: []string{r2}, Remove: []string{c2}}, ""},
		{"unknown rule", AlertRulesChannelsInput{IDs: []string{r1, "nope"}, Add: []string{c2}}, "ids[1]"},
		{"repeated rule", AlertRulesChannelsInput{IDs: []string{r1, r1}, Add: []string{c2}}, "ids[1]"},
		{"unknown channel", AlertRulesChannelsInput{IDs: []string{r1}, Add: []string{"nope"}}, "add[0]"},
		{"unknown removed channel", AlertRulesChannelsInput{IDs: []string{r1}, Remove: []string{c2, "nope"}}, "remove[1]"},
		{"add and remove", AlertRulesChannelsInput{IDs: []string{r1}, Add: []string{c2}, Remove: []string{c2}}, "remove[0]"},
		{"nothing to change", AlertRulesChannelsInput{IDs: []string{r1}}, "add"},
		{"over the cap", AlertRulesChannelsInput{IDs: []string{r2, r3}, Add: chans[2:22]}, "ids[1]"},
		{"up to the cap", AlertRulesChannelsInput{IDs: []string{r2}, Add: chans[2:22]}, ""},
	}
	check("start")
	for _, st := range steps {
		got, err := s.SetRulesChannels(ctx, st.in)
		if fieldOf(err) != st.field || st.field == "" && err != nil {
			t.Fatalf("%s: %v, want field %q", st.name, err, st.field)
		}
		if err == nil {
			apply(st.in)
			if len(got) != len(st.in.IDs) {
				t.Fatalf("%s: returned %d rules", st.name, len(got))
			}
		}
		check(st.name)
	}

	if _, err := s.DeleteChannel(ctx, c3); err != nil {
		t.Fatal(err)
	}
	for _, m := range model {
		m.channels = slices.DeleteFunc(m.channels, func(c string) bool { return c == c3 })
	}
	check("channel deleted")
	if _, err := s.SetRulesChannels(ctx, AlertRulesChannelsInput{IDs: []string{r1}, Add: []string{c3}}); fieldOf(err) != "add[0]" {
		t.Fatalf("deleted channel added: %v", err)
	}
	in := AlertRulesChannelsInput{IDs: []string{r1, r3}, Add: []string{c2}}
	if _, err := s.SetRulesChannels(ctx, in); err != nil {
		t.Fatal(err)
	}
	apply(in)
	check("add after delete")
}
