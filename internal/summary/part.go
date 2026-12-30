package summary

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	maxRaw       = 128 << 10
	maxText      = 300
	maxKind      = 64
	maxIncidents = 50
	maxDevices   = 50
)

var severities = []string{"info", "warning", "critical"}

type SummaryUsage struct {
	Used  uint64 `json:"used"`
	Total uint64 `json:"total"`
}

type SummaryBackup struct {
	At *time.Time `json:"at,omitempty" doc:"When the last backup with a snapshot finished"`
	OK bool       `json:"ok" doc:"The last run of every enabled backup set went through"`
}

type SummaryIncident struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind" doc:"Kind of the alert rule"`
	Severity   string     `json:"severity" enum:"info,warning,critical"`
	Title      string     `json:"title"`
	StartedAt  time.Time  `json:"started_at"`
	MutedUntil *time.Time `json:"muted_until,omitempty"`
}

type SummaryDevice struct {
	ID     string `json:"id"`
	Due    bool   `json:"due" doc:"A backup waits for this computer"`
	Wanted bool   `json:"wanted" doc:"Somebody reads the copies of this computer in the panel"`
}

type Part struct {
	CPU       *float64          `json:"cpu,omitempty"`
	Memory    *SummaryUsage     `json:"memory,omitempty"`
	Disk      *SummaryUsage     `json:"disk,omitempty"`
	Backup    *SummaryBackup    `json:"backup,omitempty"`
	Incidents []SummaryIncident `json:"incidents,omitzero"`
	Devices   []SummaryDevice   `json:"devices,omitzero"`
}

func rank(severity string) int { return slices.Index(severities, severity) }

func (p *Part) tidy() {
	slices.SortStableFunc(p.Incidents, func(a, b SummaryIncident) int {
		return cmp.Or(cmp.Compare(rank(b.Severity), rank(a.Severity)), b.StartedAt.Compare(a.StartedAt))
	})
	if len(p.Incidents) > maxIncidents {
		p.Incidents = p.Incidents[:maxIncidents]
	}
	if len(p.Devices) > maxDevices {
		p.Devices = p.Devices[:maxDevices]
	}
}

func worst(incidents []SummaryIncident, now time.Time) string {
	top := -1
	for _, i := range incidents {
		if i.MutedUntil == nil || !i.MutedUntil.After(now) {
			top = max(top, rank(i.Severity))
		}
	}
	if top < 0 {
		return ""
	}
	return severities[top]
}

func clip(s string, limit int) string {
	s = strings.TrimSpace(textx.Printable(s))
	if len(s) <= limit {
		return s
	}
	return textx.Cut(s, limit) + "…"
}

func Parse(raw json.RawMessage) *Part {
	if len(raw) == 0 || len(raw) > maxRaw || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var p Part
	if json.Unmarshal(raw, &p) != nil {
		return nil
	}
	if p.CPU != nil {
		v := min(max(*p.CPU, 0), 100)
		p.CPU = &v
	}
	p.Incidents = slices.DeleteFunc(p.Incidents, func(i SummaryIncident) bool { return uuid.Validate(i.ID) != nil || rank(i.Severity) < 0 })
	for n := range p.Incidents {
		i := &p.Incidents[n]
		i.Kind, i.Title = clip(i.Kind, maxKind), clip(i.Title, maxText)
	}
	p.Devices = slices.DeleteFunc(p.Devices, func(d SummaryDevice) bool { return uuid.Validate(d.ID) != nil })
	p.tidy()
	return &p
}
