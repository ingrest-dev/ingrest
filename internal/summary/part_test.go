package summary

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/auth"
)

func TestParseKeepsUnknownApartFromEmpty(t *testing.T) {
	for raw, want := range map[string]string{
		`{}`:                               `{}`,
		`{"incidents":[]}`:                 `{"incidents":[]}`,
		`{"incidents":null,"devices":[]}`:  `{"devices":[]}`,
		`{"cpu":-5}`:                       `{"cpu":0}`,
		`{"devices":[{"id":"../../etc"}]}`: `{"devices":[]}`,
	} {
		p := Parse(json.RawMessage(raw))
		if p == nil {
			t.Fatalf("%s: refused", raw)
		}
		if got, _ := json.Marshal(p); string(got) != want {
			t.Errorf("%s: %s, want %s", raw, got, want)
		}
	}
	for _, raw := range []string{"", "null", "[]", `"x"`, `{"cpu":"high"}`, `{"backup":{"at":"` + strings.Repeat("x", maxRaw) + `"}}`} {
		if p := Parse(json.RawMessage(raw)); p != nil {
			t.Errorf("%.40s: accepted as %+v", raw, p)
		}
	}
}

func TestIncidentsAreCutWorstFirst(t *testing.T) {
	var p Part
	start := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	for n := range 120 {
		p.Incidents = append(p.Incidents, SummaryIncident{ID: fmt.Sprintf("01a16e00-0000-7000-8000-%012d", n), Severity: severities[n%3], StartedAt: start.Add(time.Duration(n) * time.Minute)})
	}
	raw, _ := json.Marshal(p)
	got := Parse(raw).Incidents
	if len(got) != maxIncidents || got[0].ID != "01a16e00-0000-7000-8000-000000000119" || got[39].Severity != "critical" || got[40].Severity != "warning" {
		t.Fatalf("%d incidents, first %+v", len(got), got[0])
	}
}

func TestSeverityIgnoresMuted(t *testing.T) {
	now := time.Now()
	later, before := now.Add(time.Hour), now.Add(-time.Hour)
	list := []SummaryIncident{{Severity: "info"}, {Severity: "critical", MutedUntil: &later}}
	for want, more := range map[string][]SummaryIncident{
		"info":     nil,
		"warning":  {{Severity: "warning", MutedUntil: &before}},
		"critical": {{Severity: "critical"}},
	} {
		if got := worst(append(list[:2:2], more...), now); got != want {
			t.Errorf("severity %q, want %q", got, want)
		}
	}
	if got := worst(list[1:], now); got != "" {
		t.Errorf("only muted: %q", got)
	}
}

func TestPartFollowsRights(t *testing.T) {
	cpu := 5.0
	full := Part{CPU: &cpu, Memory: &SummaryUsage{}, Disk: &SummaryUsage{}, Backup: &SummaryBackup{OK: true}, Incidents: []SummaryIncident{}, Devices: []SummaryDevice{}}
	for _, c := range []struct {
		scopes []string
		want   string
	}{
		{[]string{"nodes:read"}, "backup"},
		{[]string{"nodes:read", "alerts:read"}, "backup,incidents"},
		{[]string{"nodes:read", "metrics:read"}, "cpu,memory,disk,backup"},
		{[]string{"*"}, "cpu,memory,disk,backup,incidents"},
		{[]string{"nodes:read", "backups:device"}, "backup,devices"},
	} {
		raw, _ := json.Marshal(full.visible(&auth.Principal{Scopes: c.scopes, TokenID: "t"}))
		var got map[string]json.RawMessage
		_ = json.Unmarshal(raw, &got)
		var names []string
		for _, k := range []string{"cpu", "memory", "disk", "backup", "incidents", "devices"} {
			if _, ok := got[k]; ok {
				names = append(names, k)
			}
		}
		if s := strings.Join(names, ","); s != c.want {
			t.Errorf("%v sees %s, want %s", c.scopes, s, c.want)
		}
	}
}
